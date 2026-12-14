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
	ID           string // oac_<hex>, or the https URL of its metadata document (CIMD, LLD 25 F6)
	Name         string // as the client names itself, length-capped
	RedirectURIs []string
	CreatedAt    time.Time
	LastUsedAt   *time.Time
	// FetchedAt is when a metadata-document client's document was last
	// fetched; nil for a dynamically registered client (GitHub #1033).
	FetchedAt *time.Time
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

// Device code statuses (GitHub #1024, LLD 25 F4.1 A).
const (
	OAuthDevicePending  = "pending"
	OAuthDeviceApproved = "approved"
	OAuthDeviceDenied   = "denied"
)

// OAuthDeviceCode is one device authorization (RFC 8628): the device code
// and the user code are stored as SHA-256 hashes only. KeyID and UserID are
// set when the person approves.
type OAuthDeviceCode struct {
	ID              string
	DeviceCodeHash  string
	UserCodeHash    string
	ClientID        string
	Resource        string
	FamilyID        string // every token issued from this device code joins this family
	Status          string // OAuthDevicePending, OAuthDeviceApproved or OAuthDeviceDenied
	KeyID           string
	UserID          string
	IntervalSeconds int // the polling interval the client must keep; slow_down raises it
	LastPolledAt    *time.Time
	ExpiresAt       time.Time
	CreatedAt       time.Time
	DecidedAt       *time.Time
	ConsumedAt      *time.Time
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
	// UpsertOAuthDocumentClient stores a metadata-document client (CIMD,
	// LLD 25 F6): it creates the row, or replaces its name, redirect URIs
	// and fetched time, keeping created_at and last_used_at.
	UpsertOAuthDocumentClient(ctx context.Context, c OAuthClient) error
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

	CreateOAuthDeviceCode(ctx context.Context, d OAuthDeviceCode) error
	// OAuthDeviceCodeByUserCode returns the device code with that user-code
	// hash, whatever its status; ErrNotFound when none. Expiry is the
	// caller's check.
	OAuthDeviceCodeByUserCode(ctx context.Context, userCodeHash string) (*OAuthDeviceCode, error)
	// DecideOAuthDeviceCode approves (with the key and user the tokens will
	// stand for) or denies a pending device code with one conditional
	// update, so a code is decided once; false when it was not pending.
	DecideOAuthDeviceCode(ctx context.Context, id string, approve bool, keyID, userID string, now time.Time) (bool, error)
	// PollOAuthDeviceCode records a poll by device-code hash and returns the
	// row as it was before (its LastPolledAt is the previous poll);
	// ErrNotFound when no device code has the hash.
	PollOAuthDeviceCode(ctx context.Context, deviceCodeHash string, now time.Time) (*OAuthDeviceCode, error)
	// SlowDownOAuthDeviceCode raises a device code's polling interval by
	// seconds (RFC 8628 §3.5).
	SlowDownOAuthDeviceCode(ctx context.Context, id string, seconds int) error
	// ConsumeOAuthDeviceCode claims an approved device code by hash with one
	// conditional update, as ConsumeOAuthCode claims a code: ErrNotFound when
	// no approved device code has the hash, the row and ErrOAuthConsumed when
	// it was already claimed.
	ConsumeOAuthDeviceCode(ctx context.Context, deviceCodeHash string, now time.Time) (*OAuthDeviceCode, error)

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
	// OAuthFamilyRevoked reports whether the family carries a revocation
	// mark. RevokeOAuthFamily and RevokeOAuthClientForKey write the mark
	// before their token UPDATE, so a mint that stores its tokens and then
	// reads false cannot have been missed by a revocation (GitHub #1026).
	OAuthFamilyRevoked(ctx context.Context, familyID string) (bool, error)
	RevokeOAuthForKey(ctx context.Context, keyID string, now time.Time) error
	// RevokeOAuthClientForKey revokes one client's tokens for one key; false
	// when it held none live.
	RevokeOAuthClientForKey(ctx context.Context, keyID, clientID string, now time.Time) (bool, error)
	// OAuthGrantsForKey lists the clients holding live tokens for a key.
	OAuthGrantsForKey(ctx context.Context, keyID string, now time.Time) ([]OAuthGrant, error)
}
