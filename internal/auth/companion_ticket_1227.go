package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"vornik.io/vornik/internal/persistence"
)

// Companion call tickets (GitHub #1227; LLD 25, Amendment 2026-12-21). A
// plugin command that Claude Code gives no key gets a ticket through the MCP
// tool call_ticket, which runs with the key Claude Code does send. The
// ticket stands for that key for one call of one tool, once, within five
// minutes.

// CompanionTicketPrefix marks a call ticket.
const CompanionTicketPrefix = "vo_tk_"

// ExtraCompanionTicketTool names, on an identity a ticket authenticated, the
// one tool the request may call.
const ExtraCompanionTicketTool = "companion_ticket_tool"

// CompanionCallTicketConsumer is the store's consume half.
type CompanionCallTicketConsumer interface {
	ConsumeCallTicket(ctx context.Context, ticketHash string, now time.Time) (*persistence.CompanionCallTicket, error)
}

// CompanionTicketBackendConfig wires the backend.
type CompanionTicketBackendConfig struct {
	Tickets CompanionCallTicketConsumer
	Keys    APIKeyByID
	Admit   *DBKeysBackend
	Now     func() time.Time
}

// CompanionTicketBackend authenticates vo_tk_ bearers.
type CompanionTicketBackend struct{ cfg CompanionTicketBackendConfig }

// NewCompanionTicketBackend builds the backend.
func NewCompanionTicketBackend(cfg CompanionTicketBackendConfig) *CompanionTicketBackend {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &CompanionTicketBackend{cfg: cfg}
}

// Name returns the audit-trail identifier for this backend.
func (b *CompanionTicketBackend) Name() string { return "companion-ticket" }

// Authenticate spends the ticket and admits its key. The ticket is spent
// here, before the rate limit, the body read and the handler, so a request
// refused later spends it too.
func (b *CompanionTicketBackend) Authenticate(ctx context.Context, cred Credential) (*Identity, error) {
	if b == nil || !strings.HasPrefix(cred.BearerToken, CompanionTicketPrefix) {
		return nil, ErrNoCredential
	}
	if b.cfg.Tickets == nil || b.cfg.Keys == nil || b.cfg.Admit == nil {
		return nil, b.refuse("disabled", errors.New("call tickets are not wired"))
	}
	tk, err := b.cfg.Tickets.ConsumeCallTicket(ctx, HashOAuthToken(cred.BearerToken), b.cfg.Now())
	if err != nil {
		return nil, b.refuse("ticket_not_live", err)
	}
	row, err := b.cfg.Keys.GetByID(ctx, tk.KeyID)
	if err != nil {
		return nil, b.refuse("key_refused", err)
	}
	if row.ClientKind == "" {
		return nil, b.refuse("key_refused", fmt.Errorf("key %s is not a companion key", row.ID))
	}
	id, err := b.cfg.Admit.admitRow(ctx, row)
	if err != nil {
		return nil, b.refuse("key_refused", err)
	}
	id.Extra[ExtraCompanionTicketTool] = tk.Tool
	log.Info().Str("component", "auth-companion-ticket").Str("key_id", row.ID).Str("tool", tk.Tool).
		Msg("companion call ticket used")
	return id, nil
}

// refuse logs the class and cause, never the ticket.
func (b *CompanionTicketBackend) refuse(class string, cause error) error {
	log.Warn().Str("component", "auth-companion-ticket").Str("class", class).Err(cause).
		Msg("companion call ticket refused")
	return fmt.Errorf("%w: companion ticket %s: %v", ErrUnauthorized, class, cause)
}
