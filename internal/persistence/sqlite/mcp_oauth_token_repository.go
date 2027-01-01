package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/persistence"
)

// Step 4 of the MCP server authentication design §6 — the SQLite token store.
//
// A real implementation rather than a stub: without it, OAuth-authenticated MCP servers would
// be dark on every SQLite deployment, which is most single-host installs. TIMESTAMPTZ drops to
// RFC3339Nano TEXT (sqliteTime) and BOOLEAN to INTEGER; the shared repotest contract suite runs
// against both backends so a dialect divergence fails a test rather than a customer.

// MCPOAuthTokenRepository is the SQLite implementation of the MCP OAuth token store.
type MCPOAuthTokenRepository struct {
	db persistence.DBTX

	// refreshMu serialises WithRefreshLock in-process. SQLite is single-daemon by
	// construction, so a mutex is the whole of the mutual exclusion the Postgres side gets
	// from a transaction-scoped advisory lock.
	refreshMu chan struct{}
}

// NewMCPOAuthTokenRepository builds the repository.
func NewMCPOAuthTokenRepository(db persistence.DBTX) *MCPOAuthTokenRepository {
	return &MCPOAuthTokenRepository{db: db, refreshMu: make(chan struct{}, 1)}
}

var _ persistence.MCPOAuthTokenRepository = (*MCPOAuthTokenRepository)(nil)

const mcpOAuthColumns = `project_id, server_name, resource, client_id, access_token,
	refresh_token, expires_at, scopes, redirect_uri, connected_by, needs_reconnect, connected_at, updated_at, owner_user_id, token_endpoint`

// ownerArg is the owner_user_id value of an account: NULL for the shared one
// (""), so `owner_user_id IS ?` (SQLite's null-safe equality) matches it
// (GitHub #571 U3b, §15.3a C4).
func ownerArg(owner string) any {
	if owner == "" {
		return nil
	}
	return owner
}

// ownerConflict is the upsert's conflict target: the partial unique index
// the row belongs to.
func ownerConflict(owner string) string {
	if owner == "" {
		return `(project_id, server_name) WHERE owner_user_id IS NULL`
	}
	return `(project_id, server_name, owner_user_id) WHERE owner_user_id IS NOT NULL`
}

// Get returns the grant, or nil when there is none.
func (r *MCPOAuthTokenRepository) Get(ctx context.Context, projectID, serverName, owner string) (*persistence.MCPOAuthToken, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+mcpOAuthColumns+`
		   FROM mcp_oauth_tokens
		  WHERE project_id = ? AND server_name = ? AND owner_user_id IS ?`,
		projectID, serverName, ownerArg(owner))
	tok, err := scanMCPOAuthToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: mcp_oauth_tokens get: %w", err)
	}
	return tok, nil
}

// Upsert writes the grant, replacing any existing one for the pair. It is on
// disk before the call returns: the provider will not issue it again.
func (r *MCPOAuthTokenRepository) Upsert(ctx context.Context, tok *persistence.MCPOAuthToken) error {
	if tok == nil {
		return errors.New("sqlite: mcp_oauth_tokens upsert: nil token")
	}
	now := time.Now().UTC()
	connectedAt := tok.ConnectedAt
	if connectedAt.IsZero() {
		connectedAt = now
	}
	err := persistence.RunInTx(ctx, r.db, func(x persistence.DBTX) error {
		var prior bool
		err := x.QueryRowContext(ctx, `SELECT needs_reconnect FROM mcp_oauth_tokens
			WHERE project_id = ? AND server_name = ? AND owner_user_id IS ?`,
			tok.ProjectID, tok.ServerName, ownerArg(tok.OwnerUserID)).Scan(&prior)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := x.ExecContext(ctx,
			`INSERT INTO mcp_oauth_tokens (`+mcpOAuthColumns+`)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT `+ownerConflict(tok.OwnerUserID)+` DO UPDATE SET
		     resource        = excluded.resource,
		     client_id       = excluded.client_id,
		     access_token    = excluded.access_token,
		     refresh_token   = excluded.refresh_token,
		     expires_at      = excluded.expires_at,
		     scopes          = excluded.scopes,
		     redirect_uri    = excluded.redirect_uri,
		     connected_by    = excluded.connected_by,
		     needs_reconnect = excluded.needs_reconnect,
		     updated_at      = excluded.updated_at,
		     token_endpoint  = excluded.token_endpoint`,
			tok.ProjectID, tok.ServerName, tok.Resource, tok.ClientID, tok.AccessToken,
			tok.RefreshToken, sqliteTimePtr(tok.ExpiresAt), tok.Scopes, tok.RedirectURI, tok.ConnectedBy,
			boolToInt(tok.NeedsReconnect), sqliteTime(connectedAt), sqliteTime(now), ownerArg(tok.OwnerUserID), tok.TokenEndpoint,
		); err != nil {
			return err
		}
		// A grant stored over one flagged needs_reconnect is a reconnect: a
		// connection ok event (GitHub #1115, design section C.6).
		if prior && !tok.NeedsReconnect {
			return recordConnectionEvent(ctx, x, tok.ProjectID, tok.ServerName, "ok")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sqlite: mcp_oauth_tokens upsert: %w", err)
	}
	return flushCommits(ctx, r.db)
}

// recordConnectionEvent writes one connection event on x, the transaction
// of the change (GitHub #1115, event-subscriptions design section C.6).
func recordConnectionEvent(ctx context.Context, x persistence.DBTX, projectID, server, state string) error {
	_, _, err := companionevents.Record(ctx, NewCompanionEventRepository(x), x,
		companionevents.Event{Kind: companionevents.KindConnection, SubjectID: server, State: state, ProjectID: projectID})
	return err
}

// SwapRefreshToken replaces the grant only if the stored refresh token is still the one the
// caller used. connected_at / connected_by are untouched — a refresh is not a new consent.
// The new token is on disk before the call returns: the provider no longer takes the old one.
func (r *MCPOAuthTokenRepository) SwapRefreshToken(ctx context.Context, usedRefreshToken string, next *persistence.MCPOAuthToken) (bool, error) {
	if next == nil {
		return false, errors.New("sqlite: mcp_oauth_tokens swap: nil token")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE mcp_oauth_tokens
		    SET access_token    = ?,
		        refresh_token   = ?,
		        expires_at      = ?,
		        scopes          = ?,
		        needs_reconnect = 0,
		        updated_at      = ?,
		        token_endpoint  = ?
		  WHERE project_id = ? AND server_name = ? AND owner_user_id IS ? AND refresh_token = ?`,
		next.AccessToken, next.RefreshToken, sqliteTimePtr(next.ExpiresAt), next.Scopes,
		sqliteTime(time.Now().UTC()), next.TokenEndpoint, next.ProjectID, next.ServerName, ownerArg(next.OwnerUserID), usedRefreshToken,
	)
	if err != nil {
		return false, fmt.Errorf("sqlite: mcp_oauth_tokens swap: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sqlite: mcp_oauth_tokens swap rows: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	return true, flushCommits(ctx, r.db)
}

// MarkNeedsReconnect flags the grant as requiring human re-consent. The flag
// going up writes a connection needs_reconnect event in the same transaction
// (GitHub #1115, design section C.6); a grant already flagged is left as it
// is and writes none.
func (r *MCPOAuthTokenRepository) MarkNeedsReconnect(ctx context.Context, projectID, serverName, owner string) error {
	err := persistence.RunInTx(ctx, r.db, func(x persistence.DBTX) error {
		res, err := x.ExecContext(ctx,
			`UPDATE mcp_oauth_tokens
			    SET needs_reconnect = 1, updated_at = ?
			  WHERE project_id = ? AND server_name = ? AND owner_user_id IS ? AND needs_reconnect = 0`,
			sqliteTime(time.Now().UTC()), projectID, serverName, ownerArg(owner))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return recordConnectionEvent(ctx, x, projectID, serverName, "needs_reconnect")
	})
	if err != nil {
		return fmt.Errorf("sqlite: mcp_oauth_tokens mark needs_reconnect: %w", err)
	}
	return nil
}

// InvalidateStaleRedirectURIs implements §7.2a — see the postgres copy for the reasoning.
func (r *MCPOAuthTokenRepository) InvalidateStaleRedirectURIs(ctx context.Context, current string) (int, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE mcp_oauth_tokens
		    SET client_id = '', redirect_uri = '', needs_reconnect = 1, updated_at = ?
		  WHERE redirect_uri <> '' AND redirect_uri <> ?`,
		sqliteTime(time.Now().UTC()), current)
	if err != nil {
		return 0, fmt.Errorf("sqlite: mcp_oauth_tokens invalidate stale redirect URIs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlite: mcp_oauth_tokens invalidate stale redirect URIs: rows: %w", err)
	}
	return int(n), nil
}

// Delete removes the grant (Disconnect).
func (r *MCPOAuthTokenRepository) Delete(ctx context.Context, projectID, serverName, owner string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM mcp_oauth_tokens WHERE project_id = ? AND server_name = ? AND owner_user_id IS ?`,
		projectID, serverName, ownerArg(owner))
	if err != nil {
		return fmt.Errorf("sqlite: mcp_oauth_tokens delete: %w", err)
	}
	return flushCommits(ctx, r.db)
}

// ListForProject returns every grant for a project, ordered by server name.
func (r *MCPOAuthTokenRepository) ListForProject(ctx context.Context, projectID string) ([]*persistence.MCPOAuthToken, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+mcpOAuthColumns+`
		   FROM mcp_oauth_tokens
		  WHERE project_id = ?
		  ORDER BY server_name, owner_user_id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: mcp_oauth_tokens list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*persistence.MCPOAuthToken
	for rows.Next() {
		tok, err := scanMCPOAuthToken(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: mcp_oauth_tokens list scan: %w", err)
		}
		out = append(out, tok)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: mcp_oauth_tokens list rows: %w", err)
	}
	return out, nil
}

// WithRefreshLock serialises refreshes in-process. Honours ctx cancellation while waiting so a
// shutdown does not block behind a slow token endpoint.
func (r *MCPOAuthTokenRepository) WithRefreshLock(ctx context.Context, _, _, _ string, fn func(context.Context) error) error {
	select {
	case r.refreshMu <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.refreshMu }()
	return fn(ctx)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMCPOAuthToken(row rowScanner) (*persistence.MCPOAuthToken, error) {
	var (
		tok         persistence.MCPOAuthToken
		expiresAt   sqlNullTime
		connectedAt sqlTime
		updatedAt   sqlTime
		needs       int
		owner       sql.NullString
	)
	if err := row.Scan(
		&tok.ProjectID, &tok.ServerName, &tok.Resource, &tok.ClientID, &tok.AccessToken,
		&tok.RefreshToken, &expiresAt, &tok.Scopes, &tok.RedirectURI, &tok.ConnectedBy,
		&needs, &connectedAt, &updatedAt, &owner, &tok.TokenEndpoint,
	); err != nil {
		return nil, err
	}
	tok.OwnerUserID = owner.String
	if expiresAt.Valid {
		t := expiresAt.Time.UTC()
		tok.ExpiresAt = &t
	}
	tok.NeedsReconnect = needs != 0
	tok.ConnectedAt = connectedAt.Time.UTC()
	tok.UpdatedAt = updatedAt.Time.UTC()
	return &tok, nil
}

// ListAll returns every grant, for the one-time seal pass (GitHub #571 A3).
func (r *MCPOAuthTokenRepository) ListAll(ctx context.Context) ([]*persistence.MCPOAuthToken, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+mcpOAuthColumns+`
		   FROM mcp_oauth_tokens
		  ORDER BY project_id, server_name, owner_user_id`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: mcp_oauth_tokens list all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*persistence.MCPOAuthToken
	for rows.Next() {
		tok, err := scanMCPOAuthToken(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: mcp_oauth_tokens list all scan: %w", err)
		}
		out = append(out, tok)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: mcp_oauth_tokens list all rows: %w", err)
	}
	return out, nil
}

// ReplaceTokens sets both tokens only while both still hold what the caller
// read (GitHub #571 A3): a concurrent writer is never overwritten.
func (r *MCPOAuthTokenRepository) ReplaceTokens(ctx context.Context, projectID, serverName, owner, oldAccess, oldRefresh, newAccess, newRefresh string, needsReconnect bool) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE mcp_oauth_tokens
		    SET access_token = ?, refresh_token = ?, needs_reconnect = (needs_reconnect OR ?)
		  WHERE project_id = ? AND server_name = ? AND owner_user_id IS ? AND access_token = ? AND refresh_token = ?`,
		newAccess, newRefresh, needsReconnect, projectID, serverName, ownerArg(owner), oldAccess, oldRefresh) // positional: the order of the ? above
	if err != nil {
		return false, fmt.Errorf("sqlite: mcp_oauth_tokens replace tokens: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sqlite: mcp_oauth_tokens replace tokens rows: %w", err)
	}
	return n > 0, nil
}
