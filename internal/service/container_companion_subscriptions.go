package service

// GitHub #1115 stage 3: a companion key's event subscription wired into the
// daemon (event-subscriptions design, amendment 2026-12-16, sections D to
// G). The state machine is internal/companionsub; a target's approval is a
// widening_change request on the paired phone, filed and decided through
// the agent admin service as a schedule's notify is; delivery is the
// companion pusher's subscription phase.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
)

// subscriptionApproval is a target request's typed content: the key and the
// target the person approves. It rides in approvalPayload.Subscription, so
// the canonical document the phone shows and hashes names the URL and the
// credential.
type subscriptionApproval struct {
	APIKeyID  string `json:"api_key_id"`
	URL       string `json:"url"`
	TokenFrom string `json:"token_from,omitempty"`
}

// subscriptionsWired is the one condition for subscriptions: the push loop
// runs and both repositories exist.
func (c *Container) subscriptionsWired() bool {
	return c.companionPushWired() && c.repos.CompanionEvents != nil && c.repos.CompanionSubscriptions != nil
}

// companionSubscriptions returns the state machine, built once, or nil when
// subscriptions are not wired.
func (c *Container) companionSubscriptions() *companionsub.Service {
	if !c.subscriptionsWired() {
		return nil
	}
	c.companionSubsOnce.Do(func() {
		c.companionSubs = &companionsub.Service{
			Subs:   c.repos.CompanionSubscriptions,
			Events: c.repos.CompanionEvents,
			Filer:  subscriptionFiler{c: c},
			Allowed: func(projectID string) []netip.Prefix {
				if c.Registry == nil {
					return nil
				}
				return c.Registry.GetProject(projectID).CompanionPushAllowed()
			},
			// Read at call time: the pusher is built in Run.
			Kick: func() { c.companionPusher.Kick() },
		}
	})
	return c.companionSubs
}

// subscriptionPhase is the pusher's subscription configuration, or nil.
func (c *Container) subscriptionPhase(metrics *companionpush.Metrics) *companionpush.SubscriptionConfig {
	if !c.subscriptionsWired() || c.repos.APIKeys == nil {
		return nil
	}
	var leader func() bool
	if c.subscriptionElector = c.initWorkerElector("companion_subscriptions"); c.subscriptionElector != nil {
		c.RegisterExtraElector(c.subscriptionElector)
		leader = c.subscriptionElector.IsLeader
	}
	return &companionpush.SubscriptionConfig{
		Leader: leader,
		Subs:   c.repos.CompanionSubscriptions,
		Events: c.repos.CompanionEvents,
		Key:    c.repos.APIKeys.GetByID,
		Secret: func(name string) (string, bool) { return c.currentSecretSource().Get(name) },
		OnResult: func(kind, result string) {
			metrics.RecordSubscription(kind, result)
		},
	}
}

// subscriptionFiler files a target's approval through the agent admin
// service, which is built lazily (it waits for the agent templates).
type subscriptionFiler struct{ c *Container }

var errSubscriptionsNoApprover = errors.New("SUBSCRIBE_UNAVAILABLE: the agent admin service is not running, so no target can be approved; try again shortly")

func (f subscriptionFiler) File(ctx context.Context, key *persistence.APIKey, t companionsub.Target) (string, string, error) {
	s := f.c.agentAdmin()
	if s == nil {
		return "", "", errSubscriptionsNoApprover
	}
	return s.fileSubscriptionRequest(ctx, key, t)
}

func (f subscriptionFiler) ApprovalURL(id string) string {
	return strings.TrimRight(f.c.Config.PublicOrigin(), "/") + "/ui/approve/" + id
}

// subscriptionWithdrawer is the actor a superseded target request is
// withdrawn by.
const subscriptionWithdrawer = "companion-subscription"

func (f subscriptionFiler) Withdraw(ctx context.Context, id string) {
	s := f.c.agentAdmin()
	if s == nil || id == "" {
		return
	}
	if _, err := s.devices.Withdraw(ctx, id, subscriptionWithdrawer, "the assistant changed or removed this event subscription"); err != nil {
		f.c.Logger.Warn().Err(err).Str("request_id", id).Msg("companion subscriptions: could not withdraw a superseded target request; it will expire")
	}
}

// fileSubscriptionRequest files the widening_change request that approves
// a target. Its sentence and plain view come from typed fields only.
func (s *agentAdminService) fileSubscriptionRequest(ctx context.Context, key *persistence.APIKey, t companionsub.Target) (string, string, error) {
	sentence := companionsub.Sentence(key.AgentNamespace, t)
	view := agentadmin.PlainView{
		Summary: "Your assistant asks Vornik to send event notices to " + t.URL + ".",
		Level:   agentadmin.LevelMedium,
		Reasons: []string{"a new address receives the ids and states of your assistant's approvals, runs, write actions and connections"},
	}
	if t.TokenFrom != "" {
		// GitHub #1705: a connection's credential is not a push's bearer, and
		// the phone's first text says that one is sent.
		credential := t.TokenFrom[strings.LastIndex(t.TokenFrom, "/")+1:]
		st, err := s.loadState(ctx, key.AgentNamespace, key.ProjectID)
		if err != nil {
			return "", "", err
		}
		if why := agentadmin.PushCredentialRefusal(st, credential); why != "" {
			return "", "", &companionsub.Refusal{Code: companionsub.CodeBadCredential, Reason: why}
		}
		view.Summary = "Your assistant asks Vornik to send event notices, and your stored credential " + credential + " with each, to " + t.URL + "."
		view.Reasons = append(view.Reasons, agentadmin.SendsCredential(credential, t.URL))
	}
	plain, err := json.Marshal(map[string]any{"plain": view})
	if err != nil {
		return "", "", err
	}
	payload := approvalPayload{Change: plain,
		Subscription: &subscriptionApproval{APIKeyID: key.ID, URL: t.URL, TokenFrom: t.TokenFrom}}
	row, err := requestRowOf(persistence.ApprovalKindWideningChange, payload,
		agentadmin.Change{Namespace: key.AgentNamespace, Sentence: sentence})
	if err != nil {
		return "", "", err
	}
	if err := s.devices.FileRequest(ctx, row); err != nil {
		return "", "", err
	}
	return row.ID, subscriptionFiler{c: s.c}.ApprovalURL(row.ID), nil
}

// applySubscription is the widening_change effect of a target request.
func (s *agentAdminService) applySubscription(ctx context.Context, r persistence.AgentApprovalRequestRow, a *subscriptionApproval) error {
	svc := s.c.companionSubscriptions()
	if svc == nil {
		return fmt.Errorf("%w: this daemon takes no event subscription (companion push is off)", approverdevice.ErrPermanent)
	}
	return svc.Approved(ctx, a.APIKeyID, r.ID, companionsub.Target{URL: a.URL, TokenFrom: a.TokenFrom})
}

// subscriptionRequestEnded is the widening_change terminal observer for a
// target request that ended without applying: a first request's row is
// deleted, a held URL dropped (design section D).
func (s *agentAdminService) subscriptionRequestEnded(ctx context.Context, r persistence.AgentApprovalRequestRow, status string) {
	if status == persistence.ApprovalApproved {
		return
	}
	a := subscriptionOf(r)
	svc := s.c.companionSubscriptions()
	if a == nil || svc == nil {
		return
	}
	if err := svc.Closed(ctx, a.APIKeyID, r.ID); err != nil {
		s.c.Logger.Warn().Err(err).Str("request_id", r.ID).Str("status", status).
			Msg("companion subscriptions: could not settle a target request that ended; the row keeps waiting on it")
	}
}

// subscriptionOf is the request's subscription target, or nil.
func subscriptionOf(r persistence.AgentApprovalRequestRow) *subscriptionApproval {
	var pl approvalPayload
	if json.Unmarshal(r.Rendered, &pl) != nil {
		return nil
	}
	return pl.Subscription
}
