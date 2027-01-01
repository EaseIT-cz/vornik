package sqlite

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
		VALUES (?, ?, ?, ?, ?)`, t.TicketHash, t.KeyID, t.Tool, sqliteTime(t.CreatedAt), sqliteTime(t.ExpiresAt))
	return err
}

// ConsumeCallTicket implements persistence.CompanionCallTickets: one
// conditional UPDATE, so of concurrent consumers exactly one gets the row.
func (r *CompanionOAuthRepository) ConsumeCallTicket(ctx context.Context, ticketHash string, now time.Time) (*persistence.CompanionCallTicket, error) {
	at := sqliteTime(now)
	var t persistence.CompanionCallTicket
	var created, expires string
	err := r.db.QueryRowContext(ctx, `UPDATE companion_call_tickets SET used_at = ?
		WHERE ticket_hash = ? AND used_at IS NULL AND expires_at > ?
		RETURNING ticket_hash, key_id, tool, created_at, expires_at`, at, ticketHash, at).
		Scan(&t.TicketHash, &t.KeyID, &t.Tool, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt, t.ExpiresAt = oauthTime(created), oauthTime(expires)
	used := now
	t.UsedAt = &used
	return &t, flushCommits(ctx, r.db)
}

// CountLiveCallTickets implements persistence.CompanionCallTickets.
func (r *CompanionOAuthRepository) CountLiveCallTickets(ctx context.Context, keyID string, now time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM companion_call_tickets
		WHERE key_id = ? AND used_at IS NULL AND expires_at > ?`, keyID, sqliteTime(now)).Scan(&n)
	return n, err
}
