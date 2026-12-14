package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// CompanionOAuthRepository is the Postgres driver of
// persistence.CompanionOAuthRepository (GitHub #673, LLD 25 F2). The tables
// cascade from api_keys and from the client, so deleting a client deletes
// its codes and tokens; otherwise the queries are the SQLite driver's.
type CompanionOAuthRepository struct{ db persistence.DBTX }

// NewCompanionOAuthRepository wires the repository.
func NewCompanionOAuthRepository(db persistence.DBTX) *CompanionOAuthRepository {
	return &CompanionOAuthRepository{db: db}
}

// CreateOAuthClient implements the interface.
func (r *CompanionOAuthRepository) CreateOAuthClient(ctx context.Context, c persistence.OAuthClient) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO companion_oauth_clients (id, client_name, redirect_uris, created_at)
		VALUES ($1, $2, $3, $4)`, c.ID, c.Name, string(uris), c.CreatedAt.UTC())
	return err
}

// GetOAuthClient implements the interface.
func (r *CompanionOAuthRepository) GetOAuthClient(ctx context.Context, id string) (*persistence.OAuthClient, error) {
	var c persistence.OAuthClient
	var uris string
	var created time.Time
	var used, fetched sql.NullTime
	err := r.db.QueryRowContext(ctx, `SELECT id, client_name, redirect_uris, created_at, last_used_at, fetched_at
		FROM companion_oauth_clients WHERE id = $1`, id).Scan(&c.ID, &c.Name, &uris, &created, &used, &fetched)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return nil, err
	}
	c.CreatedAt = created
	c.LastUsedAt = nullTime(used)
	c.FetchedAt = nullTime(fetched)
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
		fetched = c.FetchedAt.UTC()
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO companion_oauth_clients (id, client_name, redirect_uris, created_at, fetched_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (id) DO UPDATE SET client_name = EXCLUDED.client_name, redirect_uris = EXCLUDED.redirect_uris, fetched_at = EXCLUDED.fetched_at`,
		c.ID, c.Name, string(uris), c.CreatedAt.UTC(), fetched)
	return err
}

// TouchOAuthClient implements the interface.
func (r *CompanionOAuthRepository) TouchOAuthClient(ctx context.Context, id string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_clients SET last_used_at = $1 WHERE id = $2`, at.UTC(), id)
	return err
}

// DeleteIdleOAuthClients implements the interface. The codes and tokens go
// by ON DELETE CASCADE.
func (r *CompanionOAuthRepository) DeleteIdleOAuthClients(ctx context.Context, idleBefore, now time.Time) (int, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM companion_oauth_clients c
		WHERE COALESCE(c.last_used_at, c.created_at) < $1
		  AND NOT EXISTS (SELECT 1 FROM companion_oauth_tokens t
		                  WHERE t.client_id = c.id AND t.revoked_at IS NULL AND t.expires_at > $2)`,
		idleBefore.UTC(), now.UTC())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CreateOAuthCode implements the interface.
func (r *CompanionOAuthRepository) CreateOAuthCode(ctx context.Context, c persistence.OAuthCode) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_codes
		(id, code_hash, client_id, key_id, user_id, redirect_uri, code_challenge, resource, family_id, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		c.ID, c.CodeHash, c.ClientID, c.KeyID, c.UserID, c.RedirectURI, c.CodeChallenge, c.Resource, c.FamilyID,
		c.ExpiresAt.UTC(), c.CreatedAt.UTC())
	return err
}

// ConsumeOAuthCode implements the interface.
func (r *CompanionOAuthRepository) ConsumeOAuthCode(ctx context.Context, codeHash string, now time.Time) (*persistence.OAuthCode, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_codes SET consumed_at = $1
		WHERE code_hash = $2 AND consumed_at IS NULL`, now.UTC(), codeHash)
	if err != nil {
		return nil, err
	}
	won, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	var c persistence.OAuthCode
	var consumed sql.NullTime
	err = r.db.QueryRowContext(ctx, `SELECT id, code_hash, client_id, key_id, user_id, redirect_uri, code_challenge,
		resource, family_id, expires_at, created_at, consumed_at FROM companion_oauth_codes WHERE code_hash = $1`, codeHash).
		Scan(&c.ID, &c.CodeHash, &c.ClientID, &c.KeyID, &c.UserID, &c.RedirectURI, &c.CodeChallenge,
			&c.Resource, &c.FamilyID, &c.ExpiresAt, &c.CreatedAt, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.ConsumedAt = nullTime(consumed)
	if won != 1 {
		return &c, persistence.ErrOAuthConsumed
	}
	return &c, nil
}

const oauthTokenCols = `t.id, t.token_hash, t.kind, t.client_id, t.key_id, t.user_id, t.resource, t.family_id,
	t.family_started_at, t.expires_at, t.created_at, t.consumed_at, t.revoked_at`

// CreateOAuthToken implements the interface.
func (r *CompanionOAuthRepository) CreateOAuthToken(ctx context.Context, t persistence.OAuthToken) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_tokens
		(id, token_hash, kind, client_id, key_id, user_id, resource, family_id, family_started_at, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		t.ID, t.TokenHash, t.Kind, t.ClientID, t.KeyID, t.UserID, t.Resource, t.FamilyID,
		t.FamilyStartedAt.UTC(), t.ExpiresAt.UTC(), t.CreatedAt.UTC())
	return err
}

// ConsumeOAuthRefreshToken implements the interface.
func (r *CompanionOAuthRepository) ConsumeOAuthRefreshToken(ctx context.Context, tokenHash string, now time.Time) (*persistence.OAuthToken, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET consumed_at = $1
		WHERE token_hash = $2 AND kind = 'refresh' AND consumed_at IS NULL`, now.UTC(), tokenHash)
	if err != nil {
		return nil, err
	}
	won, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	t, err := r.one(ctx, `SELECT `+oauthTokenCols+` FROM companion_oauth_tokens t WHERE t.token_hash = $1 AND t.kind = 'refresh'`, tokenHash)
	if err != nil {
		return nil, err
	}
	if won != 1 {
		return t, persistence.ErrOAuthConsumed
	}
	return t, nil
}

// ActiveOAuthAccessToken implements the interface.
func (r *CompanionOAuthRepository) ActiveOAuthAccessToken(ctx context.Context, tokenHash string, now time.Time) (*persistence.OAuthToken, error) {
	at := now.UTC()
	return r.one(ctx, `SELECT `+oauthTokenCols+` FROM companion_oauth_tokens t JOIN api_keys k ON k.id = t.key_id
		WHERE t.token_hash = $1 AND t.kind = 'access' AND t.revoked_at IS NULL AND t.expires_at > $2
		  AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > $3)`, tokenHash, at, at)
}

// OAuthTokenByHash implements the interface.
func (r *CompanionOAuthRepository) OAuthTokenByHash(ctx context.Context, tokenHash string) (*persistence.OAuthToken, error) {
	return r.one(ctx, `SELECT `+oauthTokenCols+` FROM companion_oauth_tokens t WHERE t.token_hash = $1`, tokenHash)
}

// RevokeOAuthFamily implements the interface.
func (r *CompanionOAuthRepository) RevokeOAuthFamily(ctx context.Context, familyID string, now time.Time) error {
	// The mark first, then the UPDATE (GitHub #1026, LLD 25).
	if _, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_revoked_families (family_id, revoked_at)
		VALUES ($1, $2) ON CONFLICT (family_id) DO NOTHING`, familyID, now.UTC()); err != nil {
		return err
	}
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET revoked_at = $1
		WHERE family_id = $2 AND revoked_at IS NULL`, now.UTC(), familyID)
	return err
}

// OAuthFamilyRevoked implements the interface.
func (r *CompanionOAuthRepository) OAuthFamilyRevoked(ctx context.Context, familyID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM companion_oauth_revoked_families WHERE family_id = $1`, familyID).Scan(&n)
	return n > 0, err
}

// RevokeOAuthForKey implements the interface.
func (r *CompanionOAuthRepository) RevokeOAuthForKey(ctx context.Context, keyID string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET revoked_at = $1
		WHERE key_id = $2 AND revoked_at IS NULL`, now.UTC(), keyID)
	return err
}

// RevokeOAuthClientForKey implements the interface.
func (r *CompanionOAuthRepository) RevokeOAuthClientForKey(ctx context.Context, keyID, clientID string, now time.Time) (bool, error) {
	at := now.UTC()
	// Mark the families first, so a refresh in flight is not missed (GitHub #1026).
	if _, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_revoked_families (family_id, revoked_at)
		SELECT DISTINCT family_id, $1::timestamptz FROM companion_oauth_tokens
		WHERE key_id = $2 AND client_id = $3 AND revoked_at IS NULL AND expires_at > $1
		ON CONFLICT (family_id) DO NOTHING`, at, keyID, clientID); err != nil {
		return false, err
	}
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_tokens SET revoked_at = $1
		WHERE key_id = $2 AND client_id = $3 AND revoked_at IS NULL AND expires_at > $4`, at, keyID, clientID, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// OAuthGrantsForKey implements the interface.
func (r *CompanionOAuthRepository) OAuthGrantsForKey(ctx context.Context, keyID string, now time.Time) ([]persistence.OAuthGrant, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT c.id, c.client_name, c.last_used_at FROM companion_oauth_clients c
		WHERE EXISTS (SELECT 1 FROM companion_oauth_tokens t WHERE t.client_id = c.id AND t.key_id = $1
		              AND t.revoked_at IS NULL AND t.expires_at > $2)
		ORDER BY c.created_at, c.id`, keyID, now.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.OAuthGrant
	for rows.Next() {
		g := persistence.OAuthGrant{KeyID: keyID}
		var used sql.NullTime
		if err := rows.Scan(&g.ClientID, &g.ClientName, &used); err != nil {
			return nil, err
		}
		g.LastUsedAt = nullTime(used)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (r *CompanionOAuthRepository) one(ctx context.Context, q string, args ...any) (*persistence.OAuthToken, error) {
	var t persistence.OAuthToken
	var consumed, revoked sql.NullTime
	err := r.db.QueryRowContext(ctx, q, args...).Scan(&t.ID, &t.TokenHash, &t.Kind, &t.ClientID, &t.KeyID, &t.UserID,
		&t.Resource, &t.FamilyID, &t.FamilyStartedAt, &t.ExpiresAt, &t.CreatedAt, &consumed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.ConsumedAt, t.RevokedAt = nullTime(consumed), nullTime(revoked)
	return &t, nil
}

func nullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}
