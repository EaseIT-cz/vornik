package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Companion call tickets (GitHub #1227; LLD 25, Amendment 2026-12-21).

// CreateCallTicket implements persistence.CompanionCallTickets.
func (r *CompanionOAuthRepository) CreateCallTicket(ctx context.Context, t persistence.CompanionCallTicket) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO companion_call_tickets (ticket_hash, key_id, tool, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, t.TicketHash, t.KeyID, t.Tool, t.CreatedAt.UTC(), t.ExpiresAt.UTC())
	return err
}

// ConsumeCallTicket implements persistence.CompanionCallTickets: one
// conditional UPDATE, so of concurrent consumers exactly one gets the row.
func (r *CompanionOAuthRepository) ConsumeCallTicket(ctx context.Context, ticketHash string, now time.Time) (*persistence.CompanionCallTicket, error) {
	var t persistence.CompanionCallTicket
	var used time.Time
	err := r.db.QueryRowContext(ctx, `UPDATE companion_call_tickets SET used_at = $1
		WHERE ticket_hash = $2 AND used_at IS NULL AND expires_at > $1
		RETURNING ticket_hash, key_id, tool, created_at, expires_at, used_at`, now.UTC(), ticketHash).
		Scan(&t.TicketHash, &t.KeyID, &t.Tool, &t.CreatedAt, &t.ExpiresAt, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.UsedAt = &used
	return &t, nil
}

// CountLiveCallTickets implements persistence.CompanionCallTickets.
func (r *CompanionOAuthRepository) CountLiveCallTickets(ctx context.Context, keyID string, now time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM companion_call_tickets
		WHERE key_id = $1 AND used_at IS NULL AND expires_at > $2`, keyID, now.UTC()).Scan(&n)
	return n, err
}
