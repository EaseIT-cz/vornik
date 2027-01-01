// Package companionsub is the state machine of a companion key's event
// subscription (GitHub #1115 stage 3): the subscribe and unsubscribe tools,
// and what an approval, rejection or expiry of its target does.
//
// Design of record: https://docs.vornik.io
// 2026-12-16-companion-event-subscriptions-design.md, amendment 2026-12-16,
// section D (the state table) and its "As built (stage 3)" note. The rows
// are persistence.CompanionSubscriptionRepository; delivery is
// companionpush's subscription phase.
package companionsub

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/persistence"
)

// Refusal codes. Each is the prefix of the tool error a client sees.
const (
	CodeNeedsAgentAdmin = "SUBSCRIBE_NEEDS_AGENT_ADMIN"
	CodeBadURL          = "SUBSCRIBE_BAD_URL"
	CodeBadKinds        = "SUBSCRIBE_BAD_KINDS"
	CodeBadCredential   = "SUBSCRIBE_BAD_CREDENTIAL"
	CodeTokenNotAllowed = "SUBSCRIBE_TOKEN_NOT_ALLOWED"
)

// Refusal is a subscribe the service refused before any write.
type Refusal struct{ Code, Reason string }

func (r *Refusal) Error() string { return r.Code + ": " + r.Reason }

func refuse(code, format string, args ...any) error {
	return &Refusal{Code: code, Reason: fmt.Sprintf(format, args...)}
}

// Target is what a person approves: the URL, and the namespace credential
// sent as its bearer (TokenFrom, "secret://<ns>/<NAME>", "" for none). A
// credential is part of the target because the approved URL receives its
// value: an inert credential change would let a key send any namespace
// secret to a URL approved for another one.
type Target struct {
	URL       string
	TokenFrom string
}

// Filer files and withdraws the approval request of a target on the paired
// phone (a widening_change request, as a schedule's notify files).
type Filer interface {
	// File files the request that approves sending key's events to t and
	// returns its id and approval URL.
	File(ctx context.Context, key *persistence.APIKey, t Target) (requestID, approvalURL string, err error)
	// ApprovalURL is the phone link of a filed request.
	ApprovalURL(requestID string) string
	// Withdraw withdraws a request the key no longer needs (best effort).
	Withdraw(ctx context.Context, requestID string)
}

// Service runs the state machine.
type Service struct {
	Subs   persistence.CompanionSubscriptionRepository
	Events persistence.CompanionEventRepository
	Filer  Filer
	// Allowed is a project's companion_push.allowed_cidrs; nil: public
	// addresses only. The key's home project's list applies.
	Allowed func(projectID string) []netip.Prefix
	// Kick asks the pusher for a pass (a newly active subscription). Optional.
	Kick func()
}

// Input is subscribe's arguments.
type Input struct {
	URL        string
	Token      string
	Credential string
	Kinds      []string
}

// Effects of a subscribe.
const (
	EffectApplied  = "applied"
	EffectAwaiting = "awaiting_approval"
)

// Result is subscribe's answer. RequestID and ApprovalURL are set when a
// person must approve a target on the phone.
type Result struct {
	Effect      string   `json:"effect"`
	State       string   `json:"state"`
	Kinds       []string `json:"kinds"`
	URL         string   `json:"url"`
	PendingURL  string   `json:"pending_url,omitempty"`
	RequestID   string   `json:"request_id,omitempty"`
	ApprovalURL string   `json:"approval_url,omitempty"`
	Sentence    string   `json:"sentence,omitempty"`
}

// View is how whoami and list_my_setup show a subscription: never a token
// or a credential's value.
type View struct {
	State        string     `json:"state"`
	Kinds        []string   `json:"kinds"`
	URL          string     `json:"url"`
	Credential   string     `json:"credential,omitempty"`
	PendingURL   string     `json:"pending_url,omitempty"`
	FailingSince *time.Time `json:"failing_since,omitempty"`
	LastDelivery *time.Time `json:"last_delivered_at,omitempty"`
}

// MaxURLBytes bounds a subscription target (GitHub #1150 C1-F6): the length
// browsers and most HTTP servers accept.
const MaxURLBytes = 2048

// Subscribe creates or changes key's subscription, following section D's
// table. Every refusal is returned before any write.
func (s *Service) Subscribe(ctx context.Context, key *persistence.APIKey, in Input) (Result, error) {
	if key == nil || !key.AgentAdmin || key.AgentNamespace == "" {
		return Result{}, refuse(CodeNeedsAgentAdmin, "only an agent admin key may subscribe, because only it has the paired phone that approves a new target")
	}
	if strings.TrimSpace(in.Token) != "" {
		return Result{}, refuse(CodeTokenNotAllowed, "an agent admin key names a credential, never a token value; ask the user to store the bearer with request_credential and pass its name as credential")
	}
	kinds, err := companionevents.NormalizeKinds(in.Kinds)
	if err != nil {
		return Result{}, refuse(CodeBadKinds, "%s", err.Error())
	}
	url := strings.TrimSpace(in.URL)
	if len(url) > MaxURLBytes {
		return Result{}, refuse(CodeBadURL, "url is %d bytes; the limit is %d", len(url), MaxURLBytes)
	}
	var allowed []netip.Prefix
	if s.Allowed != nil {
		allowed = s.Allowed(key.ProjectID)
	}
	if err := companionpush.ValidateNotifyURL(url, allowed); err != nil {
		return Result{}, refuse(CodeBadURL, "%s", strings.Replace(err.Error(), "notify.url", "url", 1))
	}
	target := Target{URL: url}
	if c := strings.TrimSpace(in.Credential); c != "" {
		if !agentns.ValidSecretName(c) {
			return Result{}, refuse(CodeBadCredential, "credential %q must be A-Z, 0-9 or _ and start with a letter", c)
		}
		if err := companionpush.ValidateBearerURL(url); err != nil { // GitHub #1705
			return Result{}, refuse(CodeBadURL, "%s", strings.Replace(err.Error(), "notify.url", "url", 1))
		}
		target.TokenFrom = "secret://" + key.AgentNamespace + "/" + c
	}

	row, err := s.Subs.GetByKey(ctx, key.ID)
	if errors.Is(err, persistence.ErrNotFound) {
		return s.subscribeNew(ctx, key, target, kinds)
	}
	if err != nil {
		return Result{}, err
	}
	if row.State == persistence.CompanionSubscriptionPendingApproval {
		return s.subscribePending(ctx, key, row, target, kinds)
	}
	return s.subscribeLive(ctx, key, row, target, kinds)
}

// subscribeNew: none -> pending_approval, a request filed; nothing is sent.
func (s *Service) subscribeNew(ctx context.Context, key *persistence.APIKey, t Target, kinds []string) (Result, error) {
	id, link, err := s.Filer.File(ctx, key, t)
	if err != nil {
		return Result{}, err
	}
	if err := s.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key.ID, URL: t.URL, TokenFrom: t.TokenFrom,
		Kinds: kinds, State: persistence.CompanionSubscriptionPendingApproval, ApprovalRequestID: id}); err != nil {
		s.Filer.Withdraw(ctx, id)
		return Result{}, err
	}
	return Result{Effect: EffectAwaiting, State: persistence.CompanionSubscriptionPendingApproval, Kinds: kinds, URL: t.URL,
		RequestID: id, ApprovalURL: link, Sentence: Sentence(key.AgentNamespace, t)}, nil
}

// subscribePending: the same target keeps its request (kinds replaced); a
// new target replaces the request, and the old one is withdrawn.
func (s *Service) subscribePending(ctx context.Context, key *persistence.APIKey, row *persistence.CompanionSubscription, t Target, kinds []string) (Result, error) {
	next := *row
	next.Kinds = kinds
	if t == (Target{URL: row.URL, TokenFrom: row.TokenFrom}) {
		if err := s.Subs.Upsert(ctx, next); err != nil {
			return Result{}, err
		}
		return Result{Effect: EffectAwaiting, State: row.State, Kinds: kinds, URL: t.URL, RequestID: row.ApprovalRequestID,
			ApprovalURL: s.Filer.ApprovalURL(row.ApprovalRequestID), Sentence: Sentence(key.AgentNamespace, t)}, nil
	}
	id, link, err := s.Filer.File(ctx, key, t)
	if err != nil {
		return Result{}, err
	}
	next.URL, next.TokenFrom, next.ApprovalRequestID = t.URL, t.TokenFrom, id
	if err := s.Subs.Upsert(ctx, next); err != nil {
		s.Filer.Withdraw(ctx, id)
		return Result{}, err
	}
	s.Filer.Withdraw(ctx, row.ApprovalRequestID)
	return Result{Effect: EffectAwaiting, State: row.State, Kinds: kinds, URL: t.URL, RequestID: id, ApprovalURL: link,
		Sentence: Sentence(key.AgentNamespace, t)}, nil
}

// subscribeLive handles an active or disabled row. Kinds change at once
// (inert). The approved target again: a held new target is dropped, and a
// disabled row is active again with its cursor (a gap follows if it fell
// behind retention). Another target: the row keeps its state and its URL,
// the new URL is held as pending_url, and a request is filed.
func (s *Service) subscribeLive(ctx context.Context, key *persistence.APIKey, row *persistence.CompanionSubscription, t Target, kinds []string) (Result, error) {
	if _, err := s.Subs.UpdateKinds(ctx, key.ID, kinds); err != nil {
		return Result{}, err
	}
	if t == (Target{URL: row.URL, TokenFrom: row.TokenFrom}) {
		if row.PendingApprovalRequestID != "" {
			if _, err := s.Subs.ClearPendingURL(ctx, key.ID, row.PendingApprovalRequestID); err != nil {
				return Result{}, err
			}
			s.Filer.Withdraw(ctx, row.PendingApprovalRequestID)
		}
		if row.State == persistence.CompanionSubscriptionDisabled {
			hit, err := s.Subs.SetState(ctx, key.ID, row.State, persistence.CompanionSubscriptionActive)
			if err != nil {
				return Result{}, err
			}
			if hit {
				s.kick()
			}
		}
		// The reply states the row as it now is, not what this call meant to
		// write: a concurrent subscribe may have won a compare-and-set
		// (GitHub #1150 C1-F3).
		now, err := s.Subs.GetByKey(ctx, key.ID)
		if err != nil {
			return Result{}, fmt.Errorf("the subscription changed while subscribing; call subscribe again: %w", err)
		}
		return Result{Effect: EffectApplied, State: now.State, Kinds: now.Kinds, URL: now.URL}, nil
	}
	id, link, err := s.Filer.File(ctx, key, t)
	if err != nil {
		return Result{}, err
	}
	held, err := s.Subs.HoldPendingURL(ctx, key.ID, t.URL, id)
	if err != nil || !held {
		s.Filer.Withdraw(ctx, id)
		if err == nil {
			err = fmt.Errorf("the subscription changed while subscribing; call subscribe again")
		}
		return Result{}, err
	}
	if row.PendingApprovalRequestID != "" {
		s.Filer.Withdraw(ctx, row.PendingApprovalRequestID)
	}
	return Result{Effect: EffectAwaiting, State: row.State, Kinds: kinds, URL: row.URL, PendingURL: t.URL, RequestID: id,
		ApprovalURL: link, Sentence: Sentence(key.AgentNamespace, t)}, nil
}

// Unsubscribe deletes key's subscription and withdraws any request it
// waits on. deleted is false when there was none.
func (s *Service) Unsubscribe(ctx context.Context, key *persistence.APIKey) (deleted bool, err error) {
	if key == nil || !key.AgentAdmin {
		return false, refuse(CodeNeedsAgentAdmin, "only an agent admin key has a subscription")
	}
	row, err := s.Subs.GetByKey(ctx, key.ID)
	if errors.Is(err, persistence.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if deleted, err = s.Subs.DeleteByKey(ctx, key.ID); err != nil {
		return false, err
	}
	for _, id := range []string{row.ApprovalRequestID, row.PendingApprovalRequestID} {
		if id != "" {
			s.Filer.Withdraw(ctx, id)
		}
	}
	return deleted, nil
}

// Get returns key's subscription view, or nil for none.
func (s *Service) Get(ctx context.Context, key *persistence.APIKey) (*View, error) {
	if key == nil {
		return nil, nil
	}
	row, err := s.Subs.GetByKey(ctx, key.ID)
	if errors.Is(err, persistence.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v := &View{State: row.State, Kinds: row.Kinds, URL: row.URL, PendingURL: row.PendingURL,
		FailingSince: row.FailingSince, LastDelivery: row.LastDeliveredAt}
	if row.TokenFrom != "" {
		v.Credential = row.TokenFrom[strings.LastIndex(row.TokenFrom, "/")+1:]
	}
	return v, nil
}

// Approved is the effect of an approved target request. The approved
// document must name the target the row holds for that request, or nothing
// changes. A first request activates the row at the newest event id (no
// backlog); a held URL becomes the URL, keeping the cursor. Idempotent: a
// second call finds nothing to change.
func (s *Service) Approved(ctx context.Context, apiKeyID, requestID string, t Target) error {
	row, err := s.rowFor(ctx, apiKeyID, requestID)
	if errors.Is(err, persistence.ErrNotFound) {
		return nil // unsubscribed or the key was revoked meanwhile
	}
	if err != nil {
		return err
	}
	apiKeyID = row.APIKeyID // a rotation moved it to the fresh key (#1150 C1-F4)
	switch {
	case row.State == persistence.CompanionSubscriptionPendingApproval && row.ApprovalRequestID == requestID:
		if row.URL != t.URL || row.TokenFrom != t.TokenFrom {
			return nil
		}
		newest, err := s.Events.NewestID(ctx)
		if err != nil {
			return err
		}
		if _, err := s.Subs.Activate(ctx, apiKeyID, requestID, newest); err != nil {
			return err
		}
	case row.PendingApprovalRequestID == requestID:
		if row.PendingURL != t.URL {
			return nil
		}
		if _, err := s.Subs.PromotePendingURL(ctx, apiKeyID, requestID, t.TokenFrom); err != nil {
			return err
		}
	default:
		return nil // superseded by a later subscribe
	}
	s.kick()
	return nil
}

// Closed handles a target request that ended without applying (rejected,
// expired, withdrawn or failed). A first request's row is deleted; a held
// URL is dropped and the old URL stays active. A request the row no
// longer waits on changes nothing.
func (s *Service) Closed(ctx context.Context, apiKeyID, requestID string) error {
	row, err := s.rowFor(ctx, apiKeyID, requestID)
	if errors.Is(err, persistence.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	apiKeyID = row.APIKeyID // a rotation moved it to the fresh key (#1150 C1-F4)
	if _, err := s.Subs.DeletePending(ctx, apiKeyID, requestID); err != nil {
		return err
	}
	_, err = s.Subs.ClearPendingURL(ctx, apiKeyID, requestID)
	return err
}

// rowFor finds the row a request decides: the key's row, else the row
// waiting on the request, which a rotation moved to the fresh key while the
// request still names the old one (GitHub #1150 C1-F4).
func (s *Service) rowFor(ctx context.Context, apiKeyID, requestID string) (*persistence.CompanionSubscription, error) {
	row, err := s.Subs.GetByKey(ctx, apiKeyID)
	if errors.Is(err, persistence.ErrNotFound) {
		return s.Subs.GetByRequest(ctx, requestID)
	}
	return row, err
}

func (s *Service) kick() {
	if s.Kick != nil {
		s.Kick()
	}
}

// Sentence is the approval sentence of a target, from typed fields only.
func Sentence(ns string, t Target) string {
	out := fmt.Sprintf("Your assistant (%s) wants Vornik to send %s a notice each time one of its approvals, "+
		"write actions, scheduled runs, inbox items, credentials or connections changes state: the event's id, kind "+
		"and state and the ids it names, never any content", ns, t.URL)
	if t.TokenFrom != "" {
		out += fmt.Sprintf(", with the credential %s as the bearer", t.TokenFrom[strings.LastIndex(t.TokenFrom, "/")+1:])
	} else {
		out += ", with no bearer"
	}
	return out + "."
}
