package api

// GitHub #1115 stage 3: subscribe and unsubscribe, a companion key's
// per-key event webhook (event-subscriptions design, amendment 2026-12-16,
// section D). Only an agent admin key may subscribe: only it has the paired
// phone that approves a new target. The state machine is
// internal/companionsub; delivery is companionpush's subscription phase.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
)

// CompanionSubscriber is the subscription state machine behind the tools.
type CompanionSubscriber interface {
	Subscribe(ctx context.Context, key *persistence.APIKey, in companionsub.Input) (companionsub.Result, error)
	Unsubscribe(ctx context.Context, key *persistence.APIKey) (bool, error)
	Get(ctx context.Context, key *persistence.APIKey) (*companionsub.View, error)
}

// WithCompanionSubscriber wires subscribe and unsubscribe. Wire it only
// when the push loop runs, or a subscription would never be delivered.
func WithCompanionSubscriber(sub CompanionSubscriber) ServerOption {
	return func(srv *Server) { srv.companionSubscriber = sub }
}

// companionSubscriptionTools are subscribe and unsubscribe.
var companionSubscriptionTools = map[string]bool{"subscribe": true, "unsubscribe": true}

// errSubscribeNeedsAgentAdmin is the gate's refusal for an ordinary or
// broker key.
func errSubscribeNeedsAgentAdmin(tool string) error {
	return fmt.Errorf("%s: %s is available to an agent admin key only; its new target is approved on the paired phone",
		companionsub.CodeNeedsAgentAdmin, tool)
}

type subscribeArgs struct {
	URL        string   `json:"url"`
	Token      string   `json:"token"`
	Credential string   `json:"credential"`
	Kinds      []string `json:"kinds"`
}

func companionSubscriptionToolDefs() []mcpToolDef {
	return []mcpToolDef{
		{
			Name: "subscribe",
			Description: "Register this key's one webhook for event notices: Vornik POSTs {event_id, kind, state, subject_id, project_id?} " +
				"to url each time an event of a subscribed kind in your namespace changes state (ids and closed states only, never content). " +
				"Kinds: " + strings.Join(companionevents.Kinds, ", ") + ". A new or changed url or credential is approved by the user on their phone " +
				"(effect awaiting_approval, with approval_url); until then nothing is sent to it, and an approved url keeps receiving. " +
				"Changing only kinds applies at once. Delivery is at least once, in event order; a {kind: gap, state: events_lost, " +
				"from_event_id, to_event_id} body names events lost after 7 days offline. Calling it again with the approved target " +
				"re-enables a disabled subscription. Agent admin keys only.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"url":        map[string]any{"type": "string", "description": "An absolute http(s) URL the daemon can reach: public, or inside your home project's companion_push.allowed_cidrs."},
					"credential": map[string]any{"type": "string", "description": "Optional: the name of a namespace credential (A-Z, 0-9, _) sent as the bearer; its value is read at each send. Never a token value."},
					"kinds":      map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": companionevents.Kinds}, "minItems": 1},
				},
				"required": []string{"url", "kinds"},
			},
		},
		{
			Name:        "unsubscribe",
			Description: "Delete this key's event subscription, and withdraw any approval it waits on. Agent admin keys only.",
			InputSchema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}},
		},
	}
}

func (s *Server) companionToolSubscribe(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	var args subscribeArgs
	if err := decodeToolArgs("subscribe", raw, &args); err != nil {
		return "", err
	}
	if s.companionSubscriber == nil {
		return "", errors.New("SUBSCRIBE_UNAVAILABLE: this daemon does not push (companion push is off), so it takes no subscription")
	}
	res, err := s.companionSubscriber.Subscribe(ctx, key, companionsub.Input{URL: args.URL, Token: args.Token,
		Credential: args.Credential, Kinds: args.Kinds})
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(res)
	return string(b), err
}

func (s *Server) companionToolUnsubscribe(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	if err := decodeToolArgs("unsubscribe", raw, &noArgs{}); err != nil {
		return "", err
	}
	if s.companionSubscriber == nil {
		return "", errors.New("SUBSCRIBE_UNAVAILABLE: this daemon does not push (companion push is off), so it holds no subscription")
	}
	deleted, err := s.companionSubscriber.Unsubscribe(ctx, key)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]bool{"deleted": deleted})
	return string(b), err
}

// companionSubscriptionView is whoami's subscription field: nil when the
// key has none or the daemon takes none.
func (s *Server) companionSubscriptionView(ctx context.Context, key *persistence.APIKey) *companionsub.View {
	if s.companionSubscriber == nil || key == nil || !key.AgentAdmin {
		return nil
	}
	v, err := s.companionSubscriber.Get(ctx, key)
	if err != nil {
		s.logger.Warn().Err(err).Str("key_id", key.ID).Msg("companion: could not read the key's subscription for whoami")
		return nil
	}
	return v
}
