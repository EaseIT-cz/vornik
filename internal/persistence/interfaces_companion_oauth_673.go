package persistence

import (
	"context"
	"errors"
	"time"
)

// GitHub #673 (LLD 25 F2): Vornik as an OAuth 2.1 authorization server for
// its companion endpoint. Three tables: registered clients, authorization
// codes and tokens. Codes and tokens are stored only as SHA-256 hashes; each
// stands for one companion key (api_keys), so deleting or revoking the key
// ends them.

// OAuthClient is one registered public client (RFC 7591, F2.3).
type OAuthClient struct {
	ID           string // oac_<hex>
	Name         string // as the client names itself, length-capped
	RedirectURIs []string
	CreatedAt    time.Time
	LastUsedAt   *time.Time
}

// OAuthCode is one authorization code (F2.4): 60 seconds, one use.
type OAuthCode struct {
	ID            string
	CodeHash      string
	ClientID      string
	KeyID         string
	UserID        string // Enterprise: the approving user; empty in Community
	RedirectURI   string
	CodeChallenge string // S256
	Resource      string
	FamilyID      string // every token issued from this code joins this family
	ExpiresAt     time.Time
	CreatedAt     time.Time
	ConsumedAt    *time.Time
}

// OAuth token kinds.
const (
	OAuthTokenAccess  = "access"
	OAuthTokenRefresh = "refresh"
)

// OAuthToken is one access or refresh token (F2.6).
type OAuthToken struct {
	ID              string
	TokenHash       string
	Kind            string // OAuthTokenAccess or OAuthTokenRefresh
	ClientID        string
	KeyID           string
	UserID          string
	Resource        string
	FamilyID        string
	FamilyStartedAt time.Time // a family ends 90 days after this, however often it rotates
	ExpiresAt       time.Time
	CreatedAt       time.Time
	ConsumedAt      *time.Time // refresh tokens: set by the rotation that used it
	RevokedAt       *time.Time
}

// OAuthGrant is one client holding live tokens for a key (F2.8).
type OAuthGrant struct {
	ClientID   string
	ClientName string
	KeyID      string
	LastUsedAt *time.Time
}

// A miss returns ErrNotFound.
var (
	// ErrOAuthConsumed: a code or refresh token was already used. The row is
	// returned with it, so the caller can revoke its family (F2.6).
	ErrOAuthConsumed = errors.New("oauth: already used")
)

// CompanionOAuthRepository persists the OAuth surface.
type CompanionOAuthRepository interface {
	CreateOAuthClient(ctx context.Context, c OAuthClient) error
	// GetOAuthClient returns ErrNotFound when the client does not exist.
	GetOAuthClient(ctx context.Context, id string) (*OAuthClient, error)
	TouchOAuthClient(ctx context.Context, id string, at time.Time) error
	// DeleteIdleOAuthClients deletes clients with no live token whose last
	// use (or registration) is before idleBefore, with their codes and
	// tokens. Returns how many clients went.
	DeleteIdleOAuthClients(ctx context.Context, idleBefore, now time.Time) (int, error)

	CreateOAuthCode(ctx context.Context, c OAuthCode) error
	// ConsumeOAuthCode claims a code by hash with one conditional update, so
	// of two concurrent claims exactly one wins. ErrNotFound when no
	// code has the hash; the code and ErrOAuthConsumed when it was used.
	// Expiry is the caller's check.
	ConsumeOAuthCode(ctx context.Context, codeHash string, now time.Time) (*OAuthCode, error)

	CreateOAuthToken(ctx context.Context, t OAuthToken) error
	// ConsumeOAuthRefreshToken claims a refresh token as ConsumeOAuthCode
	// claims a code. Revocation and expiry are the caller's checks.
	ConsumeOAuthRefreshToken(ctx context.Context, tokenHash string, now time.Time) (*OAuthToken, error)
	// ActiveOAuthAccessToken returns an access token that is unexpired and
	// unrevoked and whose key is neither revoked nor expired; otherwise
	// ErrNotFound.
	ActiveOAuthAccessToken(ctx context.Context, tokenHash string, now time.Time) (*OAuthToken, error)
	// OAuthTokenByHash returns any token by hash, live or not (revocation
	// looks up a token's family this way); ErrNotFound when none.
	OAuthTokenByHash(ctx context.Context, tokenHash string) (*OAuthToken, error)

	RevokeOAuthFamily(ctx context.Context, familyID string, now time.Time) error
	RevokeOAuthForKey(ctx context.Context, keyID string, now time.Time) error
	// RevokeOAuthClientForKey revokes one client's tokens for one key; false
	// when it held none live.
	RevokeOAuthClientForKey(ctx context.Context, keyID, clientID string, now time.Time) (bool, error)
	// OAuthGrantsForKey lists the clients holding live tokens for a key.
	OAuthGrantsForKey(ctx context.Context, keyID string, now time.Time) ([]OAuthGrant, error)
}
