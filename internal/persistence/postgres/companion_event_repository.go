package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Companion event subscriptions on Postgres (GitHub #1115, design
// 2026-12-16-companion-event-subscriptions-design.md, amendment sections B
// and D).

// CompanionEventRepository implements persistence.CompanionEventRepository.
type CompanionEventRepository struct{ db DBTX }

// NewCompanionEventRepository builds the repository over db.
func NewCompanionEventRepository(db DBTX) *CompanionEventRepository {
	return &CompanionEventRepository{db: db}
}

// Record implements persistence.CompanionEventRepository. It takes the
// transaction-scoped advisory lock BEFORE the INSERT draws the id from the
// sequence, so a second writer draws its id only after the first commits or
// rolls back, and ids commit in id order (design section B, "Read order").
// On the pool it opens its own transaction: a lock taken outside one would be
// released at the end of its own statement, before the INSERT. created_at is
// clock_timestamp(), the time after the lock, so created_at follows id order.
func (r *CompanionEventRepository) Record(ctx context.Context, q DBTX, ev persistence.CompanionEvent) (int64, bool, error) {
	if q == nil {
		q = r.db
	}
	var at any
	if !ev.CreatedAt.IsZero() {
		at = ev.CreatedAt.UTC()
	}
	var id int64
	inserted := true
	err := persistence.RunInTx(ctx, q, func(x persistence.DBTX) error {
		if _, err := x.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, persistence.CompanionEventsLockKey); err != nil {
			return fmt.Errorf("companion events lock: %w", err)
		}
		err := x.QueryRowContext(ctx, `
			INSERT INTO companion_events (kind, subject_id, state, project_id, namespace, created_at, dedupe_key)
			VALUES ($1, $2, $3, $4, $5, COALESCE($6::timestamptz, clock_timestamp()), $7)
			ON CONFLICT (dedupe_key) DO NOTHING
			RETURNING id`,
			ev.Kind, ev.SubjectID, ev.State, nullableStringIfEmpty(ev.ProjectID), nullableStringIfEmpty(ev.Namespace),
			at, nullableStringIfEmpty(ev.DedupeKey)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			inserted = false // the dedupe_key already has its event
			return nil
		}
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("record companion event: %w", mapDBError(err))
	}
	return id, inserted, nil
}

// ReadAfter implements persistence.CompanionEventRepository.
func (r *CompanionEventRepository) ReadAfter(ctx context.Context, cursor int64, limit int) ([]persistence.CompanionEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, kind, subject_id, state, COALESCE(project_id, ''), COALESCE(namespace, ''), created_at, COALESCE(dedupe_key, '')
		FROM companion_events WHERE id > $1 ORDER BY id LIMIT $2`, cursor, limit)
	if err != nil {
		return nil, mapDBError(err)
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.CompanionEvent
	for rows.Next() {
		var ev persistence.CompanionEvent
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.SubjectID, &ev.State, &ev.ProjectID, &ev.Namespace, &ev.CreatedAt, &ev.DedupeKey); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// NewestID implements persistence.CompanionEventRepository.
func (r *CompanionEventRepository) NewestID(ctx context.Context) (int64, error) {
	var id int64
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM companion_events`).Scan(&id)
	return id, mapDBError(err)
}

// RetentionFloor implements persistence.CompanionEventRepository.
func (r *CompanionEventRepository) RetentionFloor(ctx context.Context) (int64, error) {
	var floor int64
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT retention_floor FROM companion_events_floor WHERE id = 1), 0)`).Scan(&floor)
	return floor, mapDBError(err)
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
	var delivered, failing sql.NullTime
	if err := sc.Scan(&s.ID, &s.APIKeyID, &s.URL, &s.TokenFrom, &kinds, &s.Cursor, &s.State,
		&s.ApprovalRequestID, &s.PendingURL, &s.PendingApprovalRequestID, &s.CreatedAt, &delivered, &failing); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(kinds), &s.Kinds); err != nil {
		return nil, fmt.Errorf("%w: subscription %d kinds: %v", persistence.ErrMalformedSubscription, s.ID, err)
	}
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
		`SELECT `+companionSubscriptionColumns+` FROM companion_subscriptions WHERE api_key_id = $1`, apiKeyID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	return s, mapDBError(err)
}

// GetByRequest implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) GetByRequest(ctx context.Context, requestID string) (*persistence.CompanionSubscription, error) {
	if requestID == "" {
		return nil, persistence.ErrNotFound
	}
	s, err := scanCompanionSubscription(r.db.QueryRowContext(ctx,
		`SELECT `+companionSubscriptionColumns+` FROM companion_subscriptions WHERE approval_request_id = $1 OR pending_approval_request_id = $1`, requestID))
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
	kinds := s.Kinds
	if kinds == nil {
		kinds = []string{}
	}
	kindsJSON, err := json.Marshal(kinds)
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
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (api_key_id) DO UPDATE SET url = EXCLUDED.url, token = NULL,
			token_from = EXCLUDED.token_from, kinds = EXCLUDED.kinds, cursor = EXCLUDED.cursor,
			state = EXCLUDED.state, approval_request_id = EXCLUDED.approval_request_id,
			pending_url = EXCLUDED.pending_url, pending_approval_request_id = EXCLUDED.pending_approval_request_id,
			last_delivered_at = EXCLUDED.last_delivered_at, failing_since = EXCLUDED.failing_since`,
		s.APIKeyID, s.URL, nullableStringIfEmpty(s.TokenFrom), string(kindsJSON), s.Cursor, s.State,
		nullableStringIfEmpty(s.ApprovalRequestID), nullableStringIfEmpty(s.PendingURL), nullableStringIfEmpty(s.PendingApprovalRequestID),
		created.UTC(), utcTimePtr(s.LastDeliveredAt), utcTimePtr(s.FailingSince))
	return mapDBError(err)
}

// DeleteByKey implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) DeleteByKey(ctx context.Context, apiKeyID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `DELETE FROM companion_subscriptions WHERE api_key_id = $1`, apiKeyID))
}

// DeletePending implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) DeletePending(ctx context.Context, apiKeyID, requestID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `DELETE FROM companion_subscriptions
		WHERE api_key_id = $1 AND state = 'pending_approval' AND approval_request_id = $2`, apiKeyID, requestID))
}

// ListByState implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) ListByState(ctx context.Context, state string) ([]persistence.CompanionSubscription, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+companionSubscriptionColumns+` FROM companion_subscriptions WHERE state = $1 ORDER BY id`, state)
	if err != nil {
		return nil, mapDBError(err)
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
		SET cursor = $1, last_delivered_at = $2, failing_since = NULL
		WHERE api_key_id = $3 AND cursor = $4`, to, at.UTC(), apiKeyID, from))
}

// MarkFailing implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) MarkFailing(ctx context.Context, apiKeyID string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_subscriptions SET failing_since = $1
		WHERE api_key_id = $2 AND failing_since IS NULL`, at.UTC(), apiKeyID)
	return mapDBError(err)
}

// SetState implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) SetState(ctx context.Context, apiKeyID, from, to string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions SET state = $1,
		failing_since = CASE WHEN $1 = 'active' THEN NULL ELSE failing_since END
		WHERE api_key_id = $2 AND state = $3`, to, apiKeyID, from))
}

// UpdateKinds implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) UpdateKinds(ctx context.Context, apiKeyID string, kinds []string) (bool, error) {
	if kinds == nil {
		kinds = []string{}
	}
	kindsJSON, err := json.Marshal(kinds)
	if err != nil {
		return false, err
	}
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions SET kinds = $1
		WHERE api_key_id = $2`, string(kindsJSON), apiKeyID))
}

// HoldPendingURL implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) HoldPendingURL(ctx context.Context, apiKeyID, url, requestID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET pending_url = $1, pending_approval_request_id = $2
		WHERE api_key_id = $3 AND state IN ('active', 'disabled')`, url, requestID, apiKeyID))
}

// Activate implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) Activate(ctx context.Context, apiKeyID, requestID string, cursor int64) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET state = 'active', cursor = $1, approval_request_id = NULL
		WHERE api_key_id = $2 AND state = 'pending_approval' AND approval_request_id = $3`, cursor, apiKeyID, requestID))
}

// PromotePendingURL implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) PromotePendingURL(ctx context.Context, apiKeyID, requestID, tokenFrom string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET url = pending_url, token_from = $3, pending_url = NULL, pending_approval_request_id = NULL,
			state = 'active', failing_since = NULL
		WHERE api_key_id = $1 AND pending_url IS NOT NULL AND pending_approval_request_id = $2`,
		apiKeyID, requestID, nullableStringIfEmpty(tokenFrom)))
}

// ClearPendingURL implements persistence.CompanionSubscriptionRepository.
func (r *CompanionSubscriptionRepository) ClearPendingURL(ctx context.Context, apiKeyID, requestID string) (bool, error) {
	return companionExecHit(r.db.ExecContext(ctx, `UPDATE companion_subscriptions
		SET pending_url = NULL, pending_approval_request_id = NULL
		WHERE api_key_id = $1 AND pending_approval_request_id = $2`, apiKeyID, requestID))
}

// companionExecHit reports whether a statement changed a row.
func companionExecHit(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, mapDBError(err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// utcTimePtr binds a nullable time: NULL for nil.
func utcTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}
