package auth

// GitHub #673 (LLD 25 F2.7): an OAuth access token on the companion endpoint.
// A bearer with the vo_at_ prefix is looked up by its SHA-256; it must be
// live, issued for the companion resource, and stand for a companion key the
// DB-keys backend still admits. The identity is that key's own, so every
// check a companion key meets (its path set, workflows, budget, memory and
// skill flags, rate limit, owner door) applies unchanged.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"vornik.io/vornik/internal/persistence"
)

// Token prefixes (F2.6). Only the access prefix is a credential here; a
// refresh token is redeemed at the token endpoint, never presented.
const (
	CompanionAccessTokenPrefix  = "vo_at_"
	CompanionRefreshTokenPrefix = "vo_rt_"
)

// HashOAuthToken is the stored form of a code or token: lowercase SHA-256 hex.
func HashOAuthToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ExtraCompanionOAuthClient names, on an identity an access token
// authenticated, the app the token was issued to (GitHub #1742).
const ExtraCompanionOAuthClient = "companion_oauth_client"

// CompanionOAuthTokens finds a live access token by hash.
type CompanionOAuthTokens interface {
	ActiveOAuthAccessToken(ctx context.Context, tokenHash string, now time.Time) (*persistence.OAuthToken, error)
}

// CompanionOAuthBackendConfig wires the backend. Enabled and Resource are
// read on every request, so turning the feature off stops every token at
// once (F2.8).
type CompanionOAuthBackendConfig struct {
	Tokens   CompanionOAuthTokens
	Keys     APIKeyByID
	Admit    *DBKeysBackend
	Enabled  func() bool
	Resource func() string // <public_url>/api/v1/mcp/companion
	Now      func() time.Time
}

// CompanionOAuthBackend authenticates vo_at_ bearers.
type CompanionOAuthBackend struct{ cfg CompanionOAuthBackendConfig }

// NewCompanionOAuthBackend builds the backend.
func NewCompanionOAuthBackend(cfg CompanionOAuthBackendConfig) *CompanionOAuthBackend {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &CompanionOAuthBackend{cfg: cfg}
}

// Name implements Backend.
func (b *CompanionOAuthBackend) Name() string { return "companion-oauth" }

// Authenticate implements Backend. A bearer without the access prefix is not
// this backend's (ErrNoCredential); a prefixed one is either its key or a
// 401, never a fall-through.
func (b *CompanionOAuthBackend) Authenticate(ctx context.Context, cred Credential) (*Identity, error) {
	if b == nil || !strings.HasPrefix(cred.BearerToken, CompanionAccessTokenPrefix) {
		return nil, ErrNoCredential
	}
	if b.cfg.Tokens == nil || b.cfg.Keys == nil || b.cfg.Admit == nil || b.cfg.Enabled == nil || !b.cfg.Enabled() {
		return nil, b.refuse("disabled", errors.New("the companion OAuth surface is off"))
	}
	tok, err := b.cfg.Tokens.ActiveOAuthAccessToken(ctx, HashOAuthToken(cred.BearerToken), b.cfg.Now())
	if err != nil {
		return nil, b.refuse("token_not_live", err)
	}
	if b.cfg.Resource == nil || tok.Resource != b.cfg.Resource() {
		return nil, b.refuse("wrong_resource", fmt.Errorf("token %s was issued for another resource", tok.ID))
	}
	row, err := b.cfg.Keys.GetByID(ctx, tok.KeyID)
	if err != nil {
		return nil, b.refuse("key_refused", err)
	}
	if row.ClientKind == "" {
		return nil, b.refuse("key_refused", errors.New("the token's key is not a companion key"))
	}
	id, err := b.cfg.Admit.admitRow(ctx, row)
	if err != nil {
		return nil, b.refuse("key_refused", err)
	}
	id.Extra[ExtraCompanionOAuthClient] = tok.ClientID
	return id, nil
}

func (b *CompanionOAuthBackend) refuse(class string, cause error) error {
	log.Warn().Str("component", "auth-companion-oauth").Str("class", class).Err(cause).
		Msg("companion OAuth token refused")
	return fmt.Errorf("%w: companion oauth %s: %v", ErrUnauthorized, class, cause)
}
