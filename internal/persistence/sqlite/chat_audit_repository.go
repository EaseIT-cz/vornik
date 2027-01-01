package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// maxChatAuditPrealloc caps the pre-allocated capacity of a chat-audit
// result slice. filter.PageSize is caller-supplied (reaching here via
// an HTTP query parameter), so the capacity hint is clamped to bound
// the pre-allocation (CodeQL go/uncontrolled-allocation-size). The SQL
// LIMIT still uses the true PageSize and append grows the slice past
// this hint, so no rows are dropped for legitimate page sizes.
const maxChatAuditPrealloc = 1000

// ChatAuditRepository is the SQLite parity for the postgres
// ChatAuditRepository. Same shape; DOUBLE PRECISION drops to REAL,
// TIMESTAMPTZ drops to TEXT (RFC3339-stamped via sqliteTime).
type ChatAuditRepository struct {
	db DBTX
}

func NewChatAuditRepository(db DBTX) *ChatAuditRepository {
	return &ChatAuditRepository{db: db}
}

func (r *ChatAuditRepository) Insert(ctx context.Context, entry *persistence.ChatAuditEntry) error {
	if entry == nil {
		return fmt.Errorf("chat_audit: nil entry")
	}
	if entry.ID == "" {
		entry.ID = persistence.GenerateID("chat")
	}
	ts := entry.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	toolCallsJSON := entry.ToolCallsJSON
	if toolCallsJSON == "" {
		toolCallsJSON = "[]"
	}
	// The turn and its links for a restricted writer are one transaction
	// (GitHub #1484). Inside a caller's transaction, that one owns commit.
	tx, ok, err := persistence.BeginTx(ctx, r.db, nil)
	if err != nil {
		return err
	}
	exec := r.db
	if ok {
		defer func() { _ = tx.Rollback() }()
		exec = tx
	}
	var restricted bool // any person, see subjectstore.LinkWritten
	err = exec.QueryRowContext(ctx, `
		INSERT INTO chat_audit_log (
			id, ts, chat_id, user_id, project_id, role_used, model,
			system_prompt_hash, user_message, tool_calls_json,
			response, iterations, duration_ms, cost_usd,
			hallucination_signals_json, recipient
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING `+subjectstore.AnyRestrictionSQL,
		entry.ID, sqliteTime(ts), entry.ChatID, entry.UserID, entry.ProjectID,
		entry.RoleUsed, entry.Model, entry.SystemPromptHash,
		entry.UserMessage, toolCallsJSON, entry.Response,
		entry.Iterations, entry.DurationMs, entry.CostUSD,
		entry.HallucinationSignalsJSON, entry.Recipient,
	).Scan(&restricted)
	// The interface promises ErrDuplicateKey on an ID collision and the
	// Postgres implementation delivers it through mapDBError; until
	// 2026-09-05 this returned the raw driver error, so a caller testing
	// errors.Is saw a duplicate as an unknown failure on SQLite only
	// (RunChatAuditSuite, "Insert_defaults_duplicate_and_GetByID").
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return persistence.ErrDuplicateKey
	}
	if err != nil {
		return err
	}
	if restricted {
		if err := subjectstore.LinkWritten(ctx, exec, SubjectStoreDialect(), datasubject.TableChatAuditLog, entry.ID); err != nil {
			return err
		}
	}
	if !ok {
		return nil
	}
	return tx.Commit()
}

// GetByID fetches one row by PK. Returns persistence.ErrNotFound when absent.
func (r *ChatAuditRepository) GetByID(ctx context.Context, id string) (*persistence.ChatAuditEntry, error) {
	if id == "" {
		return nil, persistence.ErrNotFound
	}
	e := &persistence.ChatAuditEntry{}
	err := r.db.QueryRowContext(ctx, `
		SELECT id, chat_id, user_id, project_id, role_used, model
		FROM chat_audit_log WHERE id = ?`, id,
	).Scan(&e.ID, &e.ChatID, &e.UserID, &e.ProjectID, &e.RoleUsed, &e.Model)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return e, nil
}

// GetChatAuditsByTurnIDs resolves many chat-audit rows by PK in one
// round-trip, keyed by ID. Mirrors GetByID's column set. Empty input
// returns an empty map without querying.
func (r *ChatAuditRepository) GetChatAuditsByTurnIDs(ctx context.Context, turnIDs []string) (map[string]persistence.ChatAuditEntry, error) {
	out := make(map[string]persistence.ChatAuditEntry)
	if len(turnIDs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(turnIDs))
	args := make([]any, len(turnIDs))
	for i, id := range turnIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, chat_id, user_id, project_id, role_used, model
		FROM chat_audit_log WHERE id IN (`+strings.Join(placeholders, ", ")+`)`, args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e persistence.ChatAuditEntry
		if err := rows.Scan(&e.ID, &e.ChatID, &e.UserID, &e.ProjectID, &e.RoleUsed, &e.Model); err != nil {
			return nil, fmt.Errorf("chat_audit: scan: %w", err)
		}
		out[e.ID] = e
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chat_audit: rows: %w", err)
	}
	return out, nil
}

func (r *ChatAuditRepository) List(ctx context.Context, filter persistence.ChatAuditFilter) ([]*persistence.ChatAuditEntry, error) {
	if filter.PageSize <= 0 {
		return nil, fmt.Errorf("chat_audit: PageSize must be > 0")
	}
	var b strings.Builder
	b.WriteString(`
		SELECT id, ts, chat_id, user_id, project_id, role_used, model,
		       system_prompt_hash, user_message, tool_calls_json,
		       response, iterations, duration_ms, cost_usd,
		       COALESCE(hallucination_signals_json, '')
		FROM chat_audit_log WHERE 1=1`)
	args := make([]any, 0, 6)
	if filter.ChatID != "" {
		b.WriteString(" AND chat_id = ?")
		args = append(args, filter.ChatID)
	}
	if filter.ProjectID != "" {
		b.WriteString(" AND project_id = ?")
		args = append(args, filter.ProjectID)
	}
	if !filter.Since.IsZero() {
		b.WriteString(" AND ts >= ?")
		args = append(args, sqliteTime(filter.Since))
	}
	if !filter.Until.IsZero() {
		b.WriteString(" AND ts <= ?")
		args = append(args, sqliteTime(filter.Until))
	}
	b.WriteString(" ORDER BY ts DESC, id DESC LIMIT ? OFFSET ?")
	args = append(args, filter.PageSize, filter.Offset)

	rows, err := r.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]*persistence.ChatAuditEntry, 0, min(filter.PageSize, maxChatAuditPrealloc))
	for rows.Next() {
		var e persistence.ChatAuditEntry
		var tsText string
		if err := rows.Scan(
			&e.ID, &tsText, &e.ChatID, &e.UserID, &e.ProjectID,
			&e.RoleUsed, &e.Model, &e.SystemPromptHash,
			&e.UserMessage, &e.ToolCallsJSON, &e.Response,
			&e.Iterations, &e.DurationMs, &e.CostUSD,
			&e.HallucinationSignalsJSON,
		); err != nil {
			return nil, fmt.Errorf("chat_audit: scan: %w", err)
		}
		if t, perr := time.Parse(time.RFC3339Nano, tsText); perr == nil {
			e.Timestamp = t
		} else if t, perr := time.Parse(time.RFC3339, tsText); perr == nil {
			e.Timestamp = t
		}
		out = append(out, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chat_audit: rows: %w", err)
	}
	return out, nil
}

// SavePrompt stores a system prompt body under the digest of the bytes it is
// storing, and returns that digest. A second save of the same bytes renews an old
// created_at (persistence.StepPromptGrace) and changes nothing else. The repository hashes rather than the
// caller so a redaction decorator cannot leave the stored hash naming bytes
// the store does not hold (chat-audit design §3.1).
func (r *ChatAuditRepository) SavePrompt(ctx context.Context, body string) (string, error) {
	if body == "" {
		return "", fmt.Errorf("chat_audit: empty prompt body")
	}
	hash := persistence.HashChatSystemPrompt(body)
	now := time.Now()
	_, err := r.db.ExecContext(ctx, persistence.SaveTextSQL("chat_system_prompts", "body"),
		hash, body, sqliteTime(now), sqliteTime(now.Add(-persistence.StepPromptRenewAfter)))
	if err != nil {
		// The hash goes back WITH the error — see the postgres twin.
		return hash, err
	}
	return hash, nil
}

func (r *ChatAuditRepository) GetPrompt(ctx context.Context, hash string) (string, error) {
	var body string
	err := r.db.QueryRowContext(ctx, `SELECT body FROM chat_system_prompts WHERE hash = ?`, hash).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", persistence.ErrNotFound
	}
	return body, err
}

// CountSince counts chat turns at or after since, in projectID or, when it is
// empty, in every project (persistence.ActivityCounter, GitHub #261).
func (r *ChatAuditRepository) CountSince(ctx context.Context, projectID string, since time.Time) (int64, error) {
	q := `SELECT COUNT(*) FROM chat_audit_log WHERE ts >= ?`
	args := []any{sqliteTime(since)}
	if projectID != "" {
		q += ` AND project_id = ?`
		args = append(args, projectID)
	}
	var n int64
	if err := r.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("chat audit: count since: %w", err)
	}
	return n, nil
}
