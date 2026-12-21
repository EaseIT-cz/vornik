package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
)

// Companion call tickets (GitHub #1227; LLD 25, Amendment 2026-12-21).
// Claude Code keeps a plugin's sensitive option, the companion key, from the
// plugin's slash commands. A command that must send file bytes itself asks
// the model to call call_ticket, which runs with the key Claude Code does
// send, and gets a ticket good for one delegate call by that key, once,
// within five minutes.

const (
	callTicketTool     = "delegate"
	callTicketTTL      = 5 * time.Minute
	maxLiveCallTickets = 10
)

// WithCompanionCallTickets wires the call-ticket store.
func WithCompanionCallTickets(t persistence.CompanionCallTickets) ServerOption {
	return func(s *Server) { s.companionCallTickets = t }
}

// WithAuthCompanionCallTickets lets the auth chain accept call tickets.
func WithAuthCompanionCallTickets(t auth.CompanionCallTicketConsumer, keys auth.APIKeyByID) AuthConfigOption {
	return func(c *AuthConfig) { c.CompanionCallTickets, c.APIKeyByID = t, keys }
}

func callTicketToolDef() mcpToolDef {
	return mcpToolDef{
		Name: "call_ticket",
		Description: "Get a one-use ticket for one delegate call, valid for 5 minutes. Use it only when a " +
			"Vornik plugin command (/upload, /rag-ingest) says it has no key and asks for a ticket: pipe " +
			"the ticket into the command it names. Never paste it anywhere else.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}
}

// callTicketMintMu makes the count and the insert one step within a daemon
// (review 3606 note 3). Across daemons the cap is soft: each ticket is still
// one delegate call, once, within five minutes.
var callTicketMintMu sync.Mutex

// companionToolCallTicket mints a ticket for key.
func (s *Server) companionToolCallTicket(ctx context.Context, key *persistence.APIKey) (string, error) {
	if s.companionCallTickets == nil {
		return "", errors.New("call tickets are not available on this server")
	}
	callTicketMintMu.Lock()
	defer callTicketMintMu.Unlock()
	now := time.Now().UTC()
	n, err := s.companionCallTickets.CountLiveCallTickets(ctx, key.ID, now)
	if err != nil {
		return "", fmt.Errorf("count tickets: %w", err)
	}
	if n >= maxLiveCallTickets {
		return "", fmt.Errorf("this key has %d unused call tickets; use one, or wait up to 5 minutes for them to expire", maxLiveCallTickets)
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	raw := auth.CompanionTicketPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	if err := s.companionCallTickets.CreateCallTicket(ctx, persistence.CompanionCallTicket{
		TicketHash: hashTicket(raw), KeyID: key.ID, Tool: callTicketTool, CreatedAt: now, ExpiresAt: now.Add(callTicketTTL),
	}); err != nil {
		return "", fmt.Errorf("store ticket: %w", err)
	}
	s.logger.Info().Str("key_id", key.ID).Str("tool", callTicketTool).Msg("companion call ticket minted")
	out, _ := json.Marshal(map[string]any{"ticket": raw, "expires_in": int(callTicketTTL.Seconds()), "tool": callTicketTool})
	return string(out), nil
}

func hashTicket(raw string) string { return auth.HashOAuthToken(raw) }

// refuseOutsideTicket writes the refusal and returns true when a
// ticket-authenticated request is anything but one tools/call of the
// ticket's tool; otherwise it returns false.
func refuseOutsideTicket(w http.ResponseWriter, r *http.Request, req jsonRPCRequest) bool {
	id := IdentityFromContext(r.Context())
	if id == nil {
		return false
	}
	tool, _ := id.Extra[auth.ExtraCompanionTicketTool].(string)
	if tool == "" {
		return false
	}
	var p struct {
		Name string `json:"name"`
	}
	if req.Method == "tools/call" && json.Unmarshal(req.Params, &p) == nil && p.Name == tool {
		return false
	}
	writeJSONRPCError(w, req.ID, -32000, "a call ticket allows one "+tool+" call and nothing else")
	return true
}
