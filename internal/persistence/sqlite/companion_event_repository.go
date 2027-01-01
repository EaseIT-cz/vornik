package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Companion event subscriptions on SQLite (GitHub #1115, design
// 2026-12-16-companion-event-subscriptions-design.md, amendment sections B
// and D). SQLite allows one writer at a time, so event ids commit in id order
// without the advisory lock the Postgres Record takes.

// CompanionEventRepository implements persistence.CompanionEventRepository.
type CompanionEventRepository struct{ db DBTX }

// NewCompanionEventRepository builds the repository over db.
func NewCompanionEventRepository(db DBTX) *CompanionEventRepository {
	return &CompanionEventRepository{db: db}
}

// Record implements persistence.CompanionEventRepository: one statement, on
// the caller's transaction when q is one.
func (r *CompanionEventRepository) Record(ctx context.Context, q DBTX, ev persistence.CompanionEvent) (int64, bool, error) {
	if q == nil {
		q = r.db
	}
	at := ev.CreatedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	var id int64
	err := q.QueryRowContext(ctx, `
		INSERT INTO companion_events (kind, subject_id, state, project_id, namespace, created_at, dedupe_key)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (dedupe_key) DO NOTHING
		RETURNING id`,
		ev.Kind, ev.SubjectID, ev.State, nullableString(ev.ProjectID), nullableString(ev.Namespace),
		sqliteTime(at), nullableString(ev.DedupeKey)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil // the dedupe_key already has its event
	}
	if err != nil {
		return 0, false, fmt.Errorf("record companion event: %w", err)
	}
	return id, true, nil
}

// ReadAfter implements persistence.CompanionEventRepository.
func (r *CompanionEventRepository) ReadAfter(ctx context.Context, cursor int64, limit int) ([]persistence.CompanionEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, kind, subject_id, state, COALESCE(project_id, ''), COALESCE(namespace, ''), created_at, COALESCE(dedupe_key, '')
		FROM companion_events WHERE id > ? ORDER BY id LIMIT ?`, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.CompanionEvent
	for rows.Next() {
		var ev persistence.CompanionEvent
		var at sqlTime
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.SubjectID, &ev.State, &ev.ProjectID, &ev.Namespace, &at, &ev.DedupeKey); err != nil {
			return nil, err
		}
		ev.CreatedAt = at.Time
		out = append(out, ev)
	}
	return out, rows.Err()
}

// NewestID implements persistence.CompanionEventRepository.
func (r *CompanionEventRepository) NewestID(ctx context.Context) (int64, error) {
	var id int64
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM companion_events`).Scan(&id)
	return id, err
}

// RetentionFloor implements persistence.CompanionEventRepository.
func (r *CompanionEventRepository) RetentionFloor(ctx context.Context) (int64, error) {
	var floor int64
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT retention_floor FROM companion_events_floor WHERE id = 1), 0)`).Scan(&floor)
	return floor, err
}

// CompanionSubscriptionRepository implements
// persistence.CompanionSubscriptionRepository.
type CompanionSubscriptionRepository struct{ db DBTX }

// NewCompanionSubscriptionRepository builds the repository over db.
func NewCompanionSubscriptionRepository(db DBTX) *CompanionSubscriptionRepository {
	return &CompanionSubscriptionRepository{db: db}
}

// token is never read or written: a bearer comes only from token_from
// (GitHub #1150 C1-F7).
const companionSubscriptionColumns = `id, api_key_id, url, COALESCE(token_from, ''), kinds, cursor, state,
	COALESCE(approval_request_id, ''), COALESCE(pending_url, ''), COALESCE(pending_approval_request_id, ''),
	created_at, last_delivered_at, failing_since`

func scanCompanionSubscription(sc interface{ Scan(...any) error }) (*persistence.CompanionSubscription, error) {
	var s persistence.CompanionSubscription
	var kinds string
	var created sqlTime
	var delivered, failing sqlNullTime
	if err := sc.Scan(&s.ID, &s.APIKeyID, &s.URL, &s.TokenFrom, &kinds, &s.Cursor, &s.State,
		&s.ApprovalRequestID, &s.PendingURL, &s.PendingApprovalRequestID, &created, &delivered, &failing); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(kinds), &s.Kinds); err != nil {
		return nil, fmt.Errorf("%w: subscription %d kinds: %w", persistence.ErrMalformedSubscription, s.ID, err)
	}
	s.CreatedAt = created.Time
	if delivered.Valid {
		t := delivered.Time
		s.LastDeliveredAt = &t
	}
	if failing.Valid {
		t := failing.Time
		s.FailingSince = &t
	}
	return &s, nil
}

// GetByKey implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) GetByKey(ctx context.Context, apiKeyID string) (*persistence.CompanionSubscription, error) {
	s, err := scanCompanionSubscription(r.db.QueryRowContext(ctx,
		`SELECT `+companionSubscriptionColumns+` FROM companion_subscriptions WHERE api_key_id = ?`, apiKeyID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	return s, err
}

// GetByRequest implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) GetByRequest(ctx context.Context, requestID string) (*persistence.CompanionSubscription, error) {
	if requestID == "" {
		return nil, persistence.ErrNotFound
	}
	s, err := scanCompanionSubscription(r.db.QueryRowContext(ctx,
		`SELECT `+companionSubscriptionColumns+` FROM companion_subscriptions WHERE approval_request_id = ? OR pending_approval_request_id = ?`, requestID, requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	return s, err
}

// Upsert implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) Upsert(ctx context.Context, s persistence.CompanionSubscription) error {
	if s.APIKeyID == "" || s.URL == "" {
		return fmt.Errorf("companion subscription: api_key_id and url required")
	}
	kinds, err := json.Marshal(nonNilStrings(s.Kinds))
	if err != nil {
		return err
	}
	created := s.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO companion_subscriptions (api_key_id, url, token_from, kinds, cursor, state,
			approval_request_id, pending_url, pending_approval_request_id, created_at, last_delivered_at, failing_since)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (api_key_id) DO UPDATE SET url = excluded.url, token = NULL,
			token_from = excluded.token_from, kinds = excluded.kinds, cursor = excluded.cursor,
			state = excluded.state, approval_request_id = excluded.approval_request_id,
			pending_url = excluded.pending_url, pending_approval_request_id = excluded.pending_approval_request_id,
			last_delivered_at = excluded.last_delivered_at, failing_since = excluded.failing_since`,
		s.APIKeyID, s.URL, nullableString(s.TokenFrom), string(kinds), s.Cursor, s.State,
		nullableString(s.ApprovalRequestID), nullableString(s.PendingURL), nullableString(s.PendingApprovalRequestID),
		sqliteTime(created), sqliteTimePtr(s.LastDeliveredAt), sqliteTimePtr(s.FailingSince))
	return err
}

// DeleteByKey implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) DeleteByKey(ctx context.Context, apiKeyID string) (bool, error) {
	hit, err := companionExecHit(r.db.ExecContext(ctx, `DELETE FROM companion_subscriptions WHERE api_key_id = ?`, apiKeyID))
	return hit, flushed(ctx, r.db, err)
}

// DeletePending implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) DeletePending(ctx context.Context, apiKeyID, requestID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `DELETE FROM companion_subscriptions
		WHERE api_key_id = ? AND state = 'pending_approval' AND approval_request_id = ?`, apiKeyID, requestID))
}

// ListByState implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) ListByState(ctx context.Context, state string) ([]persistence.CompanionSubscription, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+companionSubscriptionColumns+` FROM companion_subscriptions WHERE state = ? ORDER BY id`, state)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.CompanionSubscription
	var bad []error
	for rows.Next() {
		s, err := scanCompanionSubscription(rows)
		if errors.Is(err, persistence.ErrMalformedSubscription) {
			bad = append(bad, err) // skipped; the others are served (#1150 C3-D9)
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, errors.Join(bad...)
}

// AdvanceCursor implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) AdvanceCursor(ctx context.Context, apiKeyID string, from, to int64, at time.Time) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET cursor = ?, last_delivered_at = ?, failing_since = NULL
		WHERE api_key_id = ? AND cursor = ?`, to, sqliteTime(at), apiKeyID, from))
}

// MarkFailing implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) MarkFailing(ctx context.Context, apiKeyID string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_subscriptions SET failing_since = ?
		WHERE api_key_id = ? AND failing_since IS NULL`, sqliteTime(at), apiKeyID)
	return err
}

// SetState implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) SetState(ctx context.Context, apiKeyID, from, to string) (bool, error) {
	hit, err := companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions SET state = ?,
		failing_since = CASE WHEN ? = 'active' THEN NULL ELSE failing_since END
		WHERE api_key_id = ? AND state = ?`, to, to, apiKeyID, from))
	return hit, flushed(ctx, r.db, err)
}

// UpdateKinds implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) UpdateKinds(ctx context.Context, apiKeyID string, kinds []string) (bool, error) {
	kindsJSON, err := json.Marshal(nonNilStrings(kinds))
	if err != nil {
		return false, err
	}
	hit, err := companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions SET kinds = ?
		WHERE api_key_id = ?`, string(kindsJSON), apiKeyID))
	return hit, flushed(ctx, r.db, err)
}

// HoldPendingURL implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) HoldPendingURL(ctx context.Context, apiKeyID, url, requestID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET pending_url = ?, pending_approval_request_id = ?
		WHERE api_key_id = ? AND state IN ('active', 'disabled')`, url, requestID, apiKeyID))
}

// Activate implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) Activate(ctx context.Context, apiKeyID, requestID string, cursor int64) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET state = 'active', cursor = ?, approval_request_id = NULL
		WHERE api_key_id = ? AND state = 'pending_approval' AND approval_request_id = ?`, cursor, apiKeyID, requestID))
}

// PromotePendingURL implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) PromotePendingURL(ctx context.Context, apiKeyID, requestID, tokenFrom string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET url = pending_url, token_from = ?, pending_url = NULL, pending_approval_request_id = NULL,
			state = 'active', failing_since = NULL
		WHERE api_key_id = ? AND pending_url IS NOT NULL AND pending_approval_request_id = ?`,
		nullableString(tokenFrom), apiKeyID, requestID))
}

// ClearPendingURL implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) ClearPendingURL(ctx context.Context, apiKeyID, requestID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET pending_url = NULL, pending_approval_request_id = NULL
		WHERE api_key_id = ? AND pending_approval_request_id = ?`, apiKeyID, requestID))
}

// execHit reports whether a statement changed a row.
func companionExecHit(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
