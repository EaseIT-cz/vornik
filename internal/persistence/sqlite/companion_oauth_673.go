package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// CompanionOAuthRepository is the SQLite driver of
// persistence.CompanionOAuthRepository (GitHub #673, LLD 25 F2). SQLite runs
// with foreign_keys off, so the access-token read joins api_keys (a token
// whose key row is gone never matches) and deleting a client deletes its
// codes and tokens itself.
type CompanionOAuthRepository struct{ db *sql.DB }

// NewCompanionOAuthRepository wires the repository.
func NewCompanionOAuthRepository(db *sql.DB) *CompanionOAuthRepository {
	return &CompanionOAuthRepository{db: db}
}

// CreateOAuthClient implements the interface.
func (r *CompanionOAuthRepository) CreateOAuthClient(ctx context.Context, c persistence.OAuthClient) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO companion_oauth_clients (id, client_name, redirect_uris, created_at)
		VALUES (?, ?, ?, ?)`, c.ID, c.Name, string(uris), sqliteTime(c.CreatedAt))
	return err
}

// GetOAuthClient implements the interface.
func (r *CompanionOAuthRepository) GetOAuthClient(ctx context.Context, id string) (*persistence.OAuthClient, error) {
	var c persistence.OAuthClient
	var uris, created string
	var used, fetched sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT id, client_name, redirect_uris, created_at, last_used_at, fetched_at
		FROM companion_oauth_clients WHERE id = ?`, id).Scan(&c.ID, &c.Name, &uris, &created, &used, &fetched)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return nil, err
	}
	c.CreatedAt = oauthTime(created)
	c.LastUsedAt = oauthNullTime(used)
	c.FetchedAt = oauthNullTime(fetched)
	return &c, nil
}

// UpsertOAuthDocumentClient implements the interface (CIMD, LLD 25 F6).
func (r *CompanionOAuthRepository) UpsertOAuthDocumentClient(ctx context.Context, c persistence.OAuthClient) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	var fetched any
	if c.FetchedAt != nil {
		fetched = sqliteTime(*c.FetchedAt)
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO companion_oauth_clients (id, client_name, redirect_uris, created_at, fetched_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET client_name = excluded.client_name, redirect_uris = excluded.redirect_uris, fetched_at = excluded.fetched_at`,
		c.ID, c.Name, string(uris), sqliteTime(c.CreatedAt), fetched)
	return err
}

// TouchOAuthClient implements the interface.
func (r *CompanionOAuthRepository) TouchOAuthClient(ctx context.Context, id string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_clients SET last_used_at = ? WHERE id = ?`, sqliteTime(at), id)
	return err
}

// DeleteIdleOAuthClients implements the interface.
func (r *CompanionOAuthRepository) DeleteIdleOAuthClients(ctx context.Context, idleBefore, now time.Time) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	const idle = `SELECT c.id FROM companion_oauth_clients c
		WHERE COALESCE(c.last_used_at, c.created_at) < ?
		  AND NOT EXISTS (SELECT 1 FROM companion_oauth_tokens t
		                  WHERE t.client_id = c.id AND t.revoked_at IS NULL AND t.expires_at > ?)`
	before, at := sqliteTime(idleBefore), sqliteTime(now)
	for _, q := range []string{
		`DELETE FROM companion_oauth_tokens WHERE client_id IN (` + idle + `)`,
		`DELETE FROM companion_oauth_codes WHERE client_id IN (` + idle + `)`,
	} {
		if _, err := tx.ExecContext(ctx, q, before, at); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM companion_oauth_clients WHERE id IN (`+idle+`)`, before, at)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// CreateOAuthCode implements the interface.
func (r *CompanionOAuthRepository) CreateOAuthCode(ctx context.Context, c persistence.OAuthCode) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_codes
		(id, code_hash, client_id, key_id, user_id, redirect_uri, code_challenge, resource, family_id, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.CodeHash, c.ClientID, c.KeyID, c.UserID, c.RedirectURI, c.CodeChallenge, c.Resource, c.FamilyID,
		sqliteTime(c.ExpiresAt), sqliteTime(c.CreatedAt))
	return err
}

// ConsumeOAuthCode implements the interface.
func (r *CompanionOAuthRepository) ConsumeOAuthCode(ctx context.Context, codeHash string, now time.Time) (*persistence.OAuthCode, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_codes SET consumed_at = ?
		WHERE code_hash = ? AND consumed_at IS NULL`, sqliteTime(now), codeHash)
	if err != nil {
		return nil, err
	}
	won, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	var c persistence.OAuthCode
	var expires, created string
	var consumed sql.NullString
	err = r.db.QueryRowContext(ctx, `SELECT id, code_hash, client_id, key_id, user_id, redirect_uri, code_challenge,
		resource, family_id, expires_at, created_at, consumed_at FROM companion_oauth_codes WHERE code_hash = ?`, codeHash).
		Scan(&c.ID, &c.CodeHash, &c.ClientID, &c.KeyID, &c.UserID, &c.RedirectURI, &c.CodeChallenge,
			&c.Resource, &c.FamilyID, &expires, &created, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.ExpiresAt, c.CreatedAt, c.ConsumedAt = oauthTime(expires), oauthTime(created), oauthNullTime(consumed)
	if won != 1 {
		return &c, persistence.ErrOAuthConsumed
	}
	return &c, flushCommits(ctx, r.db)
}

const oauthTokenCols = `t.id, t.token_hash, t.kind, t.client_id, t.key_id, t.user_id, t.resource, t.family_id,
	t.family_started_at, t.expires_at, t.created_at, t.consumed_at, t.revoked_at`

// CreateOAuthToken implements the interface.
func (r *CompanionOAuthRepository) CreateOAuthToken(ctx context.Context, t persistence.OAuthToken) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_tokens
		(id, token_hash, kind, client_id, key_id, user_id, resource, family_id, family_started_at, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.TokenHash, t.Kind, t.ClientID, t.KeyID, t.UserID, t.Resource, t.FamilyID,
		sqliteTime(t.FamilyStartedAt), sqliteTime(t.ExpiresAt), sqliteTime(t.CreatedAt))
	return err
}

// ConsumeOAuthRefreshToken implements the interface.
func (r *CompanionOAuthRepository) ConsumeOAuthRefreshToken(ctx context.Context, tokenHash string, now time.Time) (*persistence.OAuthToken, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET consumed_at = ?
		WHERE token_hash = ? AND kind = 'refresh' AND consumed_at IS NULL`, sqliteTime(now), tokenHash)
	if err != nil {
		return nil, err
	}
	won, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	t, err := r.one(ctx, `SELECT `+oauthTokenCols+` FROM companion_oauth_tokens t WHERE t.token_hash = ? AND t.kind = 'refresh'`, tokenHash)
	if err != nil {
		return nil, err
	}
	if won != 1 {
		return t, persistence.ErrOAuthConsumed
	}
	return t, flushCommits(ctx, r.db)
}

// ActiveOAuthAccessToken implements the interface.
func (r *CompanionOAuthRepository) ActiveOAuthAccessToken(ctx context.Context, tokenHash string, now time.Time) (*persistence.OAuthToken, error) {
	at := sqliteTime(now)
	return r.one(ctx, `SELECT `+oauthTokenCols+` FROM companion_oauth_tokens t JOIN api_keys k ON k.id = t.key_id
		WHERE t.token_hash = ? AND t.kind = 'access' AND t.revoked_at IS NULL AND t.expires_at > ?
		  AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > ?)`, tokenHash, at, at)
}

// OAuthTokenByHash implements the interface.
func (r *CompanionOAuthRepository) OAuthTokenByHash(ctx context.Context, tokenHash string) (*persistence.OAuthToken, error) {
	return r.one(ctx, `SELECT `+oauthTokenCols+` FROM companion_oauth_tokens t WHERE t.token_hash = ?`, tokenHash)
}

// RevokeOAuthFamily implements the interface.
func (r *CompanionOAuthRepository) RevokeOAuthFamily(ctx context.Context, familyID string, now time.Time) error {
	// The mark first, then the UPDATE (GitHub #1026, LLD 25).
	if _, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_revoked_families (family_id, revoked_at)
		VALUES (?, ?) ON CONFLICT (family_id) DO NOTHING`, familyID, sqliteTime(now)); err != nil {
		return err
	}
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET revoked_at = ?
		WHERE family_id = ? AND revoked_at IS NULL`, sqliteTime(now), familyID)
	return flushed(ctx, r.db, err)
}

// OAuthFamilyRevoked implements the interface.
func (r *CompanionOAuthRepository) OAuthFamilyRevoked(ctx context.Context, familyID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM companion_oauth_revoked_families WHERE family_id = ?`, familyID).Scan(&n)
	return n > 0, err
}

// RevokeOAuthForKey implements the interface.
func (r *CompanionOAuthRepository) RevokeOAuthForKey(ctx context.Context, keyID string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET revoked_at = ?
		WHERE key_id = ? AND revoked_at IS NULL`, sqliteTime(now), keyID)
	return flushed(ctx, r.db, err)
}

// RevokeOAuthClientForKey implements the interface.
func (r *CompanionOAuthRepository) RevokeOAuthClientForKey(ctx context.Context, keyID, clientID string, now time.Time) (bool, error) {
	at := sqliteTime(now)
	// Mark the families first, so a refresh in flight is not missed (GitHub #1026).
	if _, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_revoked_families (family_id, revoked_at)
		SELECT DISTINCT family_id, ? FROM companion_oauth_tokens
		WHERE key_id = ? AND client_id = ? AND revoked_at IS NULL AND expires_at > ?
		ON CONFLICT (family_id) DO NOTHING`, at, keyID, clientID, at); err != nil {
		return false, err
	}
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET revoked_at = ?
		WHERE key_id = ? AND client_id = ? AND revoked_at IS NULL AND expires_at > ?`, at, keyID, clientID, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, flushed(ctx, r.db, err)
}

// OAuthGrantsForKey implements the interface.
func (r *CompanionOAuthRepository) OAuthGrantsForKey(ctx context.Context, keyID string, now time.Time) ([]persistence.OAuthGrant, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT c.id, c.client_name, c.last_used_at FROM companion_oauth_clients c
		WHERE EXISTS (SELECT 1 FROM companion_oauth_tokens t WHERE t.client_id = c.id AND t.key_id = ?
		              AND t.revoked_at IS NULL AND t.expires_at > ?)
		ORDER BY c.created_at, c.id`, keyID, sqliteTime(now))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.OAuthGrant
	for rows.Next() {
		g := persistence.OAuthGrant{KeyID: keyID}
		var used sql.NullString
		if err := rows.Scan(&g.ClientID, &g.ClientName, &used); err != nil {
			return nil, err
		}
		g.LastUsedAt = oauthNullTime(used)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (r *CompanionOAuthRepository) one(ctx context.Context, q string, args ...any) (*persistence.OAuthToken, error) {
	var t persistence.OAuthToken
	var started, expires, created string
	var consumed, revoked sql.NullString
	err := r.db.QueryRowContext(ctx, q, args...).Scan(&t.ID, &t.TokenHash, &t.Kind, &t.ClientID, &t.KeyID, &t.UserID,
		&t.Resource, &t.FamilyID, &started, &expires, &created, &consumed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.FamilyStartedAt, t.ExpiresAt, t.CreatedAt = oauthTime(started), oauthTime(expires), oauthTime(created)
	t.ConsumedAt, t.RevokedAt = oauthNullTime(consumed), oauthNullTime(revoked)
	return &t, nil
}

// oauthTime parses a stored time; an unparseable one reads as the zero time,
// which every expiry check treats as expired.
func oauthTime(s string) time.Time {
	t, _ := parseSQLiteTime(s)
	return t
}

func oauthNullTime(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t := oauthTime(s.String)
	return &t
}
