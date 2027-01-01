package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// encodeAllowedWorkflows mirrors the postgres helper of the same
// name. Kept duplicated rather than hoisted into the parent
// persistence package because both sql.NullString flavours
// (database/sql) are identical — the duplication is one-liners.
// rememberTTLArg stores a key's default remember expiry (GitHub #1109); 0, the
// class default, is stored as NULL so a key without one reads as before.
func rememberTTLArg(days int) sql.NullInt64 {
	return sql.NullInt64{Int64: int64(days), Valid: days != 0}
}

func encodeAllowedWorkflows(wfs []string) sql.NullString {
	if wfs == nil {
		return sql.NullString{}
	}
	b, err := json.Marshal(wfs)
	if err != nil {
		return sql.NullString{}
	}
	return sql.NullString{String: string(b), Valid: true}
}

func decodeAllowedWorkflows(raw sql.NullString) []string {
	if !raw.Valid {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw.String), &out); err != nil || out == nil {
		return []string{persistence.UnreadableKeyList} // see the postgres helper
	}
	return out
}

// APIKeyRepository is the SQLite persistence.APIKeyRepository.
type APIKeyRepository struct {
	db DBTX
}

func NewAPIKeyRepository(db DBTX) *APIKeyRepository { return &APIKeyRepository{db: db} }

// Create persists a new key row. Caller pre-hashes the key.
func (r *APIKeyRepository) Create(ctx context.Context, k *persistence.APIKey) error {
	return createAPIKey(ctx, r.db, k)
}

func createAPIKey(ctx context.Context, q persistence.DBTX, k *persistence.APIKey) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	var budget sql.NullFloat64
	if k.BudgetCapUSD != nil {
		budget = sql.NullFloat64{Float64: *k.BudgetCapUSD, Valid: true}
	}
	clientKind := sql.NullString{}
	if k.ClientKind != "" {
		clientKind = sql.NullString{String: k.ClientKind, Valid: true}
	}
	sessionLabel := sql.NullString{}
	if k.SessionLabel != "" {
		sessionLabel = sql.NullString{String: k.SessionLabel, Valid: true}
	}
	defaultRepoScope := sql.NullString{}
	if k.DefaultRepoScope != "" {
		defaultRepoScope = sql.NullString{String: k.DefaultRepoScope, Valid: true}
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO api_keys (
			id, project_id, name, key_hash, key_prefix,
			created_at, last_used_at, expires_at, revoked_at, created_by,
			rate_limit_rps, rate_limit_burst,
			allowed_workflows, budget_cap_usd, client_kind, session_label,
			memory_read, memory_write, allow_push, default_repo_scope,
			skill_read, skill_write, skill_admin, delegate_disabled, agent_admin, agent_namespace, allowed_tools, remember_default_ttl_days
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.ProjectID, k.Name, k.KeyHash, k.KeyPrefix,
		sqliteTime(k.CreatedAt), sqliteTimePtr(k.LastUsedAt), sqliteTimePtr(k.ExpiresAt),
		sqliteTimePtr(k.RevokedAt), k.CreatedBy, k.RateLimitRPS, k.RateLimitBurst,
		encodeAllowedWorkflows(k.AllowedWorkflows), budget, clientKind, sessionLabel,
		boolToInt(k.MemoryRead), boolToInt(k.MemoryWrite), boolToInt(k.AllowPush), defaultRepoScope,
		boolToInt(k.SkillRead), boolToInt(k.SkillWrite), boolToInt(k.SkillAdmin),
		boolToInt(k.DelegateDisabled), boolToInt(k.AgentAdmin), k.AgentNamespace,
		encodeAllowedWorkflows(k.AllowedTools),
		rememberTTLArg(k.RememberDefaultTTLDays),
	)
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		// e.g. a second live agent admin key for one namespace (migration 210)
		return persistence.ErrDuplicateKey
	}
	return err
}

// CreateRotated implements persistence.APIKeyRotationCreator (GitHub #1115
// stage 3); the SQLite mirror of the Postgres transaction.
func (r *APIKeyRepository) CreateRotated(ctx context.Context, fresh *persistence.APIKey, priorID string) error {
	return flushed(ctx, r.db, persistence.RunInTx(ctx, r.db, func(q persistence.DBTX) error {
		// See the Postgres repository: the old key ends in this transaction.
		if _, err := q.ExecContext(ctx, `UPDATE api_keys SET revoked_at = ?
			WHERE id = ? AND revoked_at IS NULL`, sqliteTime(time.Now().UTC()), priorID); err != nil {
			return err
		}
		if err := createAPIKey(ctx, q, fresh); err != nil {
			return err
		}
		return persistence.MoveKeyReferences(ctx, q, fresh.ID, priorID, func(int) string { return "?" },
			// A payload that is no JSON would fail the statement, and the rotation.
			`CASE WHEN json_valid(payload) THEN json_extract(payload, '$.companion.api_key_id') END`)
	}))
}

// boolToInt maps Go bools to SQLite's 0/1 storage. INTEGER 0/1 keeps
// the column compatible with BOOLEAN-style reads via standard
// database/sql Scan into *bool.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// LookupActiveByHash returns the active row matching the supplied
// hash, ErrAPIKeyNotFound otherwise. Expired-or-revoked rows are
// treated as non-existent — defensive behaviour for an auth layer.
func (r *APIKeyRepository) LookupActiveByHash(ctx context.Context, keyHash string) (*persistence.APIKey, error) {
	now := sqliteTime(time.Now().UTC())
	row := r.db.QueryRowContext(ctx, `
		SELECT id, project_id, name, key_hash, key_prefix,
		       created_at, last_used_at, expires_at, revoked_at, created_by,
		       rate_limit_rps, rate_limit_burst,
		       allowed_workflows, budget_cap_usd, client_kind, session_label,
		       memory_read, memory_write, allow_push, default_repo_scope,
		       skill_read, skill_write, skill_admin, delegate_disabled, agent_admin, agent_namespace, allowed_tools, remember_default_ttl_days
		FROM api_keys
		WHERE key_hash = ?
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)`,
		keyHash, now)
	k, err := scanAPIKey(row)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			return nil, persistence.ErrAPIKeyNotFound
		}
		return nil, err
	}
	return k, nil
}

// GetByID returns one key by id, INCLUDING revoked and expired rows.
//
// The contrast with LookupActiveByHash above is deliberate: that one hides a
// revoked key because an auth layer must not let a caller tell "revoked" from
// "never existed". This one is the §5.4 claim path, where a revoked key must
// stay claimable — its recorded history is what the claim attributes to a
// person, and hiding the row would strand it.
func (r *APIKeyRepository) GetByID(ctx context.Context, keyID string) (*persistence.APIKey, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, project_id, name, key_hash, key_prefix,
		       created_at, last_used_at, expires_at, revoked_at, created_by,
		       rate_limit_rps, rate_limit_burst,
		       allowed_workflows, budget_cap_usd, client_kind, session_label,
		       memory_read, memory_write, allow_push, default_repo_scope,
		       skill_read, skill_write, skill_admin, delegate_disabled, agent_admin, agent_namespace, allowed_tools, remember_default_ttl_days
		FROM api_keys
		WHERE id = ?`,
		keyID)
	k, err := scanAPIKey(row)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			return nil, persistence.ErrAPIKeyNotFound
		}
		return nil, err
	}
	return k, nil
}

// ListByProject returns every key for a project (including revoked),
// newest-first.
func (r *APIKeyRepository) ListByProject(ctx context.Context, projectID string) ([]*persistence.APIKey, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, project_id, name, key_hash, key_prefix,
		       created_at, last_used_at, expires_at, revoked_at, created_by,
		       rate_limit_rps, rate_limit_burst,
		       allowed_workflows, budget_cap_usd, client_kind, session_label,
		       memory_read, memory_write, allow_push, default_repo_scope,
		       skill_read, skill_write, skill_admin, delegate_disabled, agent_admin, agent_namespace, allowed_tools, remember_default_ttl_days
		FROM api_keys WHERE project_id = ?
		ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*persistence.APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// ListAttributable — mirrors the postgres method of the same name, including
// the prefix comparison rather than LIKE (TaskKeyNamePrefix ends in "_",
// which LIKE reads as a wildcard).
func (r *APIKeyRepository) ListAttributable(ctx context.Context) ([]*persistence.APIKey, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, project_id, name, key_hash, key_prefix,
		       created_at, last_used_at, expires_at, revoked_at, created_by,
		       rate_limit_rps, rate_limit_burst,
		       allowed_workflows, budget_cap_usd, client_kind, session_label,
		       memory_read, memory_write, allow_push, default_repo_scope,
		       skill_read, skill_write, skill_admin, delegate_disabled, agent_admin, agent_namespace, allowed_tools, remember_default_ttl_days
		FROM api_keys
		WHERE substr(name, 1, length(?)) <> ?
		ORDER BY created_at DESC`, persistence.TaskKeyNamePrefix, persistence.TaskKeyNamePrefix)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*persistence.APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// ListCompanionByProject returns only the companion-scoped keys
// (client_kind IS NOT NULL) for a project, newest-first. Mirrors
// the postgres method of the same name.
func (r *APIKeyRepository) ListCompanionByProject(ctx context.Context, projectID string) ([]*persistence.APIKey, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, project_id, name, key_hash, key_prefix,
		       created_at, last_used_at, expires_at, revoked_at, created_by,
		       rate_limit_rps, rate_limit_burst,
		       allowed_workflows, budget_cap_usd, client_kind, session_label,
		       memory_read, memory_write, allow_push, default_repo_scope,
		       skill_read, skill_write, skill_admin, delegate_disabled, agent_admin, agent_namespace, allowed_tools, remember_default_ttl_days
		FROM api_keys
		WHERE project_id = ?
		  AND client_kind IS NOT NULL
		ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*persistence.APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// TouchLastUsed updates last_used_at to NOW. Best-effort.
func (r *APIKeyRepository) TouchLastUsed(ctx context.Context, keyID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE api_keys SET last_used_at = ? WHERE id = ?`,
		sqliteTime(time.Now().UTC()), keyID)
	return err
}

// Revoke sets revoked_at to NOW. Idempotent. The key's event subscription
// (a target URL and a bearer) is deleted in the same transaction (GitHub
// #1115, design section D): a revoked key's webhook must not outlive it.
func (r *APIKeyRepository) Revoke(ctx context.Context, keyID string) error {
	return flushed(ctx, r.db, persistence.RunInTx(ctx, r.db, func(q persistence.DBTX) error {
		if _, err := q.ExecContext(ctx,
			`UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
			sqliteTime(time.Now().UTC()), keyID); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `DELETE FROM companion_subscriptions WHERE api_key_id = ?`, keyID)
		return err
	}))
}

// DeleteRetired implements persistence.APIKeyRepository (GitHub #489). The
// delete applies persistence.SQLiteCascadeGraph's api_keys edges, as
// Postgres's ON DELETE CASCADE does: SQLite runs with foreign_keys(OFF), and
// a plain DELETE left the key's OAuth rows and event subscription (GitHub
// #1115) behind.
func (r *APIKeyRepository) DeleteRetired(ctx context.Context, projectID, keyID string, now time.Time) error {
	n, err := persistence.SQLiteDeleteCascadingTx(ctx, r.db, "api_keys",
		`id = ? AND project_id = ?
		   AND (revoked_at IS NOT NULL OR (expires_at IS NOT NULL AND expires_at <= ?))`,
		keyID, projectID, sqliteTime(now.UTC()))
	if err != nil || n == 1 {
		return flushed(ctx, r.db, err)
	}
	var one int
	err = r.db.QueryRowContext(ctx, `SELECT 1 FROM api_keys WHERE id = ? AND project_id = ?`, keyID, projectID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return persistence.ErrAPIKeyNotFound
	}
	if err != nil {
		return err
	}
	return persistence.ErrAPIKeyLive
}

// RevokeByName sets revoked_at to NOW for the key row whose name
// matches. Idempotent — zero rows affected is not an error. SQLite
// mirror of the postgres impl.
// The keys' event subscriptions are deleted in the same transaction (GitHub
// #1115), as Revoke does.
func (r *APIKeyRepository) RevokeByName(ctx context.Context, name string) error {
	return flushed(ctx, r.db, persistence.RunInTx(ctx, r.db, func(q persistence.DBTX) error {
		if _, err := q.ExecContext(ctx,
			`UPDATE api_keys SET revoked_at = ? WHERE name = ? AND revoked_at IS NULL`,
			sqliteTime(time.Now().UTC()), name); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx,
			`DELETE FROM companion_subscriptions WHERE api_key_id IN (SELECT id FROM api_keys WHERE name = ?)`, name)
		return err
	}))
}

// UpdateAllowedWorkflows replaces the allowed_workflows JSON-encoded
// list on one key row. SQLite mirror of the postgres impl.
func (r *APIKeyRepository) UpdateAllowedWorkflows(ctx context.Context, keyID string, allowed []string) error {
	if keyID == "" {
		return fmt.Errorf("UpdateAllowedWorkflows: keyID is required")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE api_keys SET allowed_workflows = ? WHERE id = ?`,
		encodeAllowedWorkflows(allowed), keyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return persistence.ErrAPIKeyNotFound
	}
	return flushCommits(ctx, r.db)
}

func scanAPIKey(scanner interface{ Scan(dest ...any) error }) (*persistence.APIKey, error) {
	var (
		k                persistence.APIKey
		createdAt        sqlTime
		lastUsed         sqlNullTime
		expiresAt        sqlNullTime
		revokedAt        sqlNullTime
		createdBy        sql.NullString
		rps, burst       sql.NullInt64
		allowedWF        sql.NullString
		budget           sql.NullFloat64
		clientKind       sql.NullString
		sessionLabel     sql.NullString
		defaultRepoScope sql.NullString
	)
	var memRead, memWrite, allowPush sql.NullInt64
	var skillRead, skillWrite, skillAdmin, delegateDisabled, agentAdmin sql.NullInt64
	var agentNamespace, allowedTools sql.NullString
	var rememberTTL sql.NullInt64
	err := scanner.Scan(
		&k.ID, &k.ProjectID, &k.Name, &k.KeyHash, &k.KeyPrefix,
		&createdAt, &lastUsed, &expiresAt, &revokedAt, &createdBy,
		&rps, &burst,
		&allowedWF, &budget, &clientKind, &sessionLabel,
		&memRead, &memWrite, &allowPush, &defaultRepoScope,
		&skillRead, &skillWrite, &skillAdmin, &delegateDisabled, &agentAdmin, &agentNamespace,
		&allowedTools, &rememberTTL,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, persistence.ErrNotFound
		}
		return nil, err
	}
	k.CreatedAt = createdAt.Time
	if lastUsed.Valid {
		t := lastUsed.Time
		k.LastUsedAt = &t
	}
	if expiresAt.Valid {
		t := expiresAt.Time
		k.ExpiresAt = &t
	}
	if revokedAt.Valid {
		t := revokedAt.Time
		k.RevokedAt = &t
	}
	if createdBy.Valid {
		k.CreatedBy = createdBy.String
	}
	if rps.Valid {
		v := int(rps.Int64)
		k.RateLimitRPS = &v
	}
	if burst.Valid {
		v := int(burst.Int64)
		k.RateLimitBurst = &v
	}
	k.AllowedWorkflows = decodeAllowedWorkflows(allowedWF)
	k.AllowedTools = decodeAllowedWorkflows(allowedTools) // same JSON list codec (#1112)
	k.RememberDefaultTTLDays = int(rememberTTL.Int64)     // NULL reads as 0, the class default (#1109)
	if budget.Valid {
		v := budget.Float64
		k.BudgetCapUSD = &v
	}
	if clientKind.Valid {
		k.ClientKind = clientKind.String
	}
	if sessionLabel.Valid {
		k.SessionLabel = sessionLabel.String
	}
	if defaultRepoScope.Valid {
		k.DefaultRepoScope = defaultRepoScope.String
	}
	k.MemoryRead = memRead.Valid && memRead.Int64 != 0
	k.MemoryWrite = memWrite.Valid && memWrite.Int64 != 0
	k.AllowPush = allowPush.Valid && allowPush.Int64 != 0
	k.SkillRead = skillRead.Valid && skillRead.Int64 != 0
	k.SkillWrite = skillWrite.Valid && skillWrite.Int64 != 0
	k.SkillAdmin = skillAdmin.Valid && skillAdmin.Int64 != 0
	k.DelegateDisabled = delegateDisabled.Valid && delegateDisabled.Int64 != 0
	k.AgentAdmin = agentAdmin.Valid && agentAdmin.Int64 != 0
	k.AgentNamespace = agentNamespace.String
	return &k, nil
}

// UpdateAllowPush sets the allow_push flag on one key row. SQLite mirror of
// the postgres impl. Uses boolToInt to convert bool → 0/1 for SQLite's
// INTEGER column. Returns ErrAPIKeyNotFound when no row matches.
func (r *APIKeyRepository) UpdateAllowPush(ctx context.Context, keyID string, allowed bool) error {
	if keyID == "" {
		return fmt.Errorf("UpdateAllowPush: keyID is required")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE api_keys SET allow_push = ? WHERE id = ?`,
		boolToInt(allowed), keyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return persistence.ErrAPIKeyNotFound
	}
	return flushCommits(ctx, r.db)
}

// UpdateDefaultRepoScope implements the interface (GitHub #1032). An empty
// scope is stored as NULL, as Create stores it.
func (r *APIKeyRepository) UpdateDefaultRepoScope(ctx context.Context, keyID, scope string) error {
	if keyID == "" {
		return fmt.Errorf("UpdateDefaultRepoScope: keyID is required")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE api_keys SET default_repo_scope = NULLIF(?, '') WHERE id = ?`, scope, keyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return persistence.ErrAPIKeyNotFound
	}
	return nil
}

// UpdateCapabilities sets the memory + skill capability flags on a key.
func (r *APIKeyRepository) UpdateCapabilities(ctx context.Context, keyID string, caps persistence.APIKeyCapabilities) error {
	if keyID == "" {
		return fmt.Errorf("UpdateCapabilities: keyID is required")
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE api_keys SET memory_read = ?, memory_write = ?,
			skill_read = ?, skill_write = ?, skill_admin = ?
		WHERE id = ?`,
		boolToInt(caps.MemoryRead), boolToInt(caps.MemoryWrite),
		boolToInt(caps.SkillRead), boolToInt(caps.SkillWrite), boolToInt(caps.SkillAdmin),
		keyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return persistence.ErrAPIKeyNotFound
	}
	return flushCommits(ctx, r.db)
}

// UpdateBudgetCap implements the interface (GitHub #1222). A nil cap is
// stored as NULL, as Create stores an uncapped key.
func (r *APIKeyRepository) UpdateBudgetCap(ctx context.Context, keyID string, capUSD *float64) error {
	if keyID == "" {
		return fmt.Errorf("UpdateBudgetCap: keyID is required")
	}
	var capArg any
	if capUSD != nil {
		capArg = *capUSD
	}
	res, err := r.db.ExecContext(ctx, `UPDATE api_keys SET budget_cap_usd = ? WHERE id = ?`, capArg, keyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return persistence.ErrAPIKeyNotFound
	}
	return flushCommits(ctx, r.db)
}
