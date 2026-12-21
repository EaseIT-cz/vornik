package persistence

import (
	"context"
	"time"
)

// CompanionCallTicket is a one-use credential for one companion MCP tool
// call by one key (GitHub #1227; LLD 25, Amendment 2026-12-21). Only the
// SHA-256 hex of the ticket is stored.
type CompanionCallTicket struct {
	TicketHash string
	KeyID      string
	Tool       string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsedAt     *time.Time
}

// CompanionCallTickets stores call tickets. Expired rows are pruned by the
// retention sweeper, not here.
type CompanionCallTickets interface {
	CreateCallTicket(ctx context.Context, t CompanionCallTicket) error
	// ConsumeCallTicket marks a live, unused ticket used and returns it. A
	// ticket that is unknown, used or expired returns ErrNotFound; of
	// concurrent consumers exactly one succeeds.
	ConsumeCallTicket(ctx context.Context, ticketHash string, now time.Time) (*CompanionCallTicket, error)
	// CountLiveCallTickets counts keyID's unused, unexpired tickets.
	CountLiveCallTickets(ctx context.Context, keyID string, now time.Time) (int, error)
}
