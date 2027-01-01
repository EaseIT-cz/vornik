package api

// GitHub #673 (LLD 25 F2): Vornik as an OAuth 2.1 authorization server for
// its companion endpoint. This file holds the non-browser endpoints:
// discovery (F2.2), client registration (F2.3), the token endpoint (F2.6) and
// revocation (F2.8). The authorize and consent pages are slice 3b. Every
// endpoint answers 404 while companion.oauth.enabled is off, is public (each
// applies its own per-address limit), and never echoes a client's scope.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/ratelimit"
)

const (
	oauthResourceMetadataPath = "/.well-known/oauth-protected-resource"
	oauthServerMetadataPath   = "/.well-known/oauth-authorization-server"
	wellKnownPrefix           = "/.well-known/"
	oauthAuthorizePath        = "/oauth/authorize"
	oauthTokenPath            = "/oauth/token"
	oauthRegisterPath         = "/oauth/register"
	oauthRevokePath           = "/oauth/revoke"

	oauthClientNameMax = 100                 // runes kept of a client's self-chosen name
	oauthFamilyMaxAge  = 90 * 24 * time.Hour // a refresh family ends 90 days after its first token (807b F1)
	oauthBodyMax       = 16 << 10

	// Per address: registration 1/s burst 5; the token and revoke endpoints
	// 5/s burst 20. The global cap bounds registrations from shared egress
	// addresses, where a per-address limit alone could be evaded (F2.3).
	oauthRegisterRPS, oauthRegisterBurst = 1, 5
	oauthTokenRPS, oauthTokenBurst       = 5, 20
	oauthRegisterGlobalPerHour           = 200
	// One address may take a quarter of it (GitHub #1744): enough for the
	// shared address a hosted assistant registers from, and one caller cannot
	// lock every new app out.
	oauthRegisterAddressPerHour = 50
)

// isOAuthPublicPath reports whether path is one of the OAuth surface's exact
// public paths (LLD 25 F2.2), the authorize and consent pages included: they
// authenticate the person themselves (slice 3b).
func isOAuthPublicPath(path string) bool {
	switch path {
	case oauthResourceMetadataPath, oauthResourceMetadataPath + companionMCPPath,
		oauthServerMetadataPath, oauthRegisterPath, oauthTokenPath, oauthRevokePath,
		oauthAuthorizePath, oauthConsentPath, oauthDeviceAuthorizationPath, oauthDevicePath:
		return true
	}
	return false
}

// capRunes keeps at most n runes of s: a client's self-chosen name, from
// registration or from its metadata document (LLD 25 F2.3, F6).
func capRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// isOAuthDiscoveryProbe reports whether path is one a spec MCP client may
// probe for OAuth or OpenID discovery: the two OAuth documents with any
// path inserted after them, and openid-configuration (LLD 25 F5.6). Only
// the served documents answer; the rest reach the 404 catch-all. Every
// path under these prefixes skips authentication, so register nothing
// else under them; TestConnectorF5_NothingElseUnderDiscoveryProbes pins it.
func isOAuthDiscoveryProbe(path string) bool {
	for _, p := range []string{oauthResourceMetadataPath, oauthServerMetadataPath, "/.well-known/openid-configuration"} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// oauthState is the live companion.oauth block, nil when the surface is off
// or unusable.
func (s *Server) oauthState() (*config.CompanionOAuthConfig, string) {
	cfg, _ := s.effectiveConfig()
	if cfg == nil || !cfg.Companion.OAuth.Enabled || s.companionOAuth == nil {
		return nil, ""
	}
	o := cfg.Companion.OAuth.Resolved()
	base := strings.TrimRight(strings.TrimSpace(o.PublicURL), "/")
	if base == "" {
		return nil, ""
	}
	return &o, base
}

// CompanionOAuthOn reports whether the companion OAuth surface is live, by the
// same check every OAuth endpoint makes, against the live config. The console
// calls it on every request to show or hide its Connected apps sections
// (GitHub #673 slice 4b2).
func (s *Server) CompanionOAuthOn() bool {
	_, base := s.oauthState()
	return base != ""
}

// registerCompanionOAuth mounts the endpoints.
func (s *Server) registerCompanionOAuth(mux *http.ServeMux) {
	mux.HandleFunc(oauthResourceMetadataPath, s.oauthResourceMetadata)
	mux.HandleFunc(oauthResourceMetadataPath+companionMCPPath, s.oauthResourceMetadata)
	mux.HandleFunc(oauthServerMetadataPath, s.oauthServerMetadata)
	mux.HandleFunc(oauthRegisterPath, s.oauthRegister)
	mux.HandleFunc(oauthTokenPath, s.oauthToken)
	mux.HandleFunc(oauthRevokePath, s.oauthRevoke)
	mux.HandleFunc(oauthAuthorizePath, s.oauthAuthorize)
	mux.HandleFunc(oauthConsentPath, s.oauthConsent)
	mux.HandleFunc(oauthDeviceAuthorizationPath, s.oauthDeviceAuthorization)
	mux.HandleFunc(oauthDevicePath, s.oauthDevice)
	// Every other /.well-known/ path answers 404 before authentication:
	// a spec client probes openid-configuration and path-inserted metadata,
	// and a 401 there reads as "log in", not "not here" (LLD 25 F5.6).
	// More specific registrations (the documents above, the A2A card, the
	// AI-mark keys) still win.
	mux.HandleFunc(wellKnownPrefix, http.NotFound)
}

// oauthLimiters are the surface's own per-address limiters and the global
// registration window.
type oauthLimiters struct {
	once     sync.Once
	register *ratelimit.PerIPLimiter
	token    *ratelimit.PerIPLimiter
	revoke   *ratelimit.PerIPLimiter // its own, so revocations cannot starve exchanges (review 3ff0 F4)
	consent  *ratelimit.PerIPLimiter // the authorize and consent pages (slice 3b)

	mu          sync.Mutex
	windowStart time.Time
	windowCount int
	// windowByAddress is windowCount by caller. It holds only counted
	// registrations, so at most oauthRegisterGlobalPerHour entries.
	windowByAddress map[string]int
}

func (s *Server) oauthLimit(w http.ResponseWriter, r *http.Request, which string) bool {
	l := &s.oauthLimits
	l.once.Do(func() {
		l.register, l.token, l.revoke = ratelimit.NewPerIPLimiter(), ratelimit.NewPerIPLimiter(), ratelimit.NewPerIPLimiter()
		l.consent = ratelimit.NewPerIPLimiter()
	})
	switch which {
	case "consent":
		return enforcePerIPRateLimit(w, r, l.consent, nil, oauthConsentRPS, oauthConsentBurst)
	case "register":
		return enforcePerIPRateLimit(w, r, l.register, nil, oauthRegisterRPS, oauthRegisterBurst)
	case "revoke":
		return enforcePerIPRateLimit(w, r, l.revoke, nil, oauthTokenRPS, oauthTokenBurst)
	}
	return enforcePerIPRateLimit(w, r, l.token, nil, oauthTokenRPS, oauthTokenBurst)
}

// registrationAllowed counts a registration from address against that
// address's hourly limit and the global one. window is the hour it was counted
// in, for registrationReleased.
func (l *oauthLimiters) registrationAllowed(address string, now time.Time) (window time.Time, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windowByAddress == nil || now.Sub(l.windowStart) >= time.Hour {
		l.windowStart, l.windowCount, l.windowByAddress = now, 0, map[string]int{}
	}
	if l.windowCount >= oauthRegisterGlobalPerHour || l.windowByAddress[address] >= oauthRegisterAddressPerHour {
		return time.Time{}, false
	}
	l.windowCount++
	l.windowByAddress[address]++
	return l.windowStart, true
}

// registrationReleased gives back a slot reserved by registrationAllowed when
// the client could not be stored, so store failures do not use up the cap
// (GitHub #1021).
func (l *oauthLimiters) registrationReleased(address string, window time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.windowStart.Equal(window) {
		return // the hour turned since: this place is not in the count
	}
	l.windowCount--
	if l.windowByAddress[address]--; l.windowByAddress[address] == 0 {
		delete(l.windowByAddress, address)
	}
}

// registrationAddress is the caller a registration counts against: the address
// realip resolved, and for IPv6 its /64, which one host has to itself.
func registrationAddress(r *http.Request) string {
	raw := clientIPFromRequest(r)
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return raw
	}
	if ip = ip.Unmap(); ip.Is6() {
		return netip.PrefixFrom(ip.WithZone(""), 64).Masked().String()
	}
	return ip.String()
}

// oauthCORS: the metadata, register, token and revoke endpoints take no
// cookies and no credential header, so any origin may call them (F2.2).
// Preflight answers here. Content-Type is the only header granted: a grant of
// Authorization or X-API-Key would open approval.CrossSiteWrite's
// header-credential exemption to cross-site pages (GitHub #494), and
// TestNoCORSAllowHeaderOutsideTests_Issue494 refuses one.
func oauthCORS(w http.ResponseWriter, r *http.Request) bool {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Headers", "Content-Type")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

// oauthRefuse answers invalid_grant and audits the refusal (F2.9) with the
// client and the reason, never the code, token or verifier. The caller held a
// code or token of clientID.
func (s *Server) oauthRefuse(w http.ResponseWriter, r *http.Request, clientID, desc string) {
	s.oauthAuditProven(r, "companion.oauth.refused", clientID, "invalid_grant: "+desc)
	oauthError(w, http.StatusBadRequest, "invalid_grant", desc)
}

// oauthRefuseStranger is oauthRefuse for a code or token this server does not
// know; the client is only the one the caller names.
func (s *Server) oauthRefuseStranger(w http.ResponseWriter, r *http.Request, desc string) {
	s.oauthAuditStranger(r, "companion.oauth.refused", r.PostForm.Get("client_id"), "invalid_grant: "+desc)
	oauthError(w, http.StatusBadRequest, "invalid_grant", desc)
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func (s *Server) oauthResourceMetadata(w http.ResponseWriter, r *http.Request) {
	if _, base := s.oauthState(); base == "" {
		http.NotFound(w, r)
		return
	} else if !oauthCORS(w, r) {
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusOK, map[string]any{
			"resource":                 base + companionMCPPath,
			"resource_name":            companionMCPServerTitle, // RFC 9728 §2 (LLD 25 F5.2)
			"authorization_servers":    []string{base},
			"bearer_methods_supported": []string{"header"},
		})
	}
}

func (s *Server) oauthServerMetadata(w http.ResponseWriter, r *http.Request) {
	if o, base := s.oauthState(); base == "" {
		http.NotFound(w, r)
		return
	} else if !oauthCORS(w, r) {
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusOK, map[string]any{
			"issuer":                                base,
			"authorization_endpoint":                base + oauthAuthorizePath,
			"token_endpoint":                        base + oauthTokenPath,
			"registration_endpoint":                 base + oauthRegisterPath,
			"revocation_endpoint":                   base + oauthRevokePath,
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token", oauthDeviceGrantType},
			"device_authorization_endpoint":         base + oauthDeviceAuthorizationPath,
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none"},
			// Client ID Metadata Documents (LLD 25 F6).
			"client_id_metadata_document_supported": o.ClientMetadataDocumentsOn(),
			// RFC 9207: every client redirect carries iss (LLD 25 F7).
			"authorization_response_iss_parameter_supported": true,
		})
	}
}

// oauthRegister is RFC 7591 for public clients only (F2.3).
func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) {
	o, base := s.oauthState()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	if oauthCORS(w, r) || s.oauthLimit(w, r, "register") {
		return
	}
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST only")
		return
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		// GrantTypes is read at registration only and never stored: an empty
		// redirect list is accepted only from a device client (F4.1 A).
		GrantTypes []string `json:"grant_types"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, oauthBodyMax)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "the body is not a JSON client registration")
		return
	}
	// Exactly the device grant and refresh_token, in either order.
	deviceOnly := len(req.GrantTypes) == 2 && containsString(req.GrantTypes, oauthDeviceGrantType) && containsString(req.GrantTypes, "refresh_token")
	allowed := len(req.RedirectURIs) > 0 || deviceOnly
	if len(req.RedirectURIs) == 0 && len(req.GrantTypes) > 0 && !deviceOnly {
		s.oauthAuditStranger(r, "companion.oauth.refused", "", "grant_types without redirect_uris other than the device grant")
	}
	for _, u := range req.RedirectURIs {
		allowed = allowed && redirectAllowed(u, o)
	}
	if !allowed {
		s.oauthAuditStranger(r, "companion.oauth.refused", "", "invalid_redirect_uri at registration")
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "every redirect_uri must be one this server allows")
		return
	}
	address := registrationAddress(r)
	window, ok := s.oauthLimits.registrationAllowed(address, time.Now())
	if !ok {
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many registrations; try again later")
		return
	}
	name := capRunes(strings.TrimSpace(req.ClientName), oauthClientNameMax)
	c := persistence.OAuthClient{ID: "oac_" + randomToken(16), Name: name, RedirectURIs: req.RedirectURIs, CreatedAt: time.Now().UTC()}
	if err := s.companionOAuth.CreateOAuthClient(r.Context(), c); err != nil {
		s.oauthLimits.registrationReleased(address, window)
		oauthError(w, http.StatusInternalServerError, "server_error", "the client could not be stored")
		return
	}
	s.oauthAudit(r, "companion.oauth.register", c.ID, "")
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  c.ID,
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

// oauthToken is the token endpoint (F2.6): authorization_code and
// refresh_token, both claimed with one conditional update.
func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) {
	o, base := s.oauthState()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	if oauthCORS(w, r) || s.oauthLimit(w, r, "token") {
		return
	}
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST only")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthBodyMax)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body is not a form")
		return
	}
	resource := base + companionMCPPath
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.oauthExchangeCode(w, r, o, resource)
	case "refresh_token":
		s.oauthRefresh(w, r, o, resource)
	case oauthDeviceGrantType:
		s.oauthDeviceToken(w, r, o, resource)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "authorization_code, refresh_token or device_code")
	}
}

func (s *Server) oauthExchangeCode(w http.ResponseWriter, r *http.Request, o *config.CompanionOAuthConfig, resource string) {
	f := r.PostForm
	now := time.Now().UTC()
	code, err := s.companionOAuth.ConsumeOAuthCode(r.Context(), auth.HashOAuthToken(f.Get("code")), now)
	if errors.Is(err, persistence.ErrOAuthConsumed) {
		// A second use of a code revokes every token issued from it (F2.6).
		s.oauthAuditProven(r, "companion.oauth.code_reuse", code.ClientID, revokedText(code.FamilyID, s.endOAuthFamily(r, code.FamilyID, now)))
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code was already used")
		return
	}
	if errors.Is(err, persistence.ErrNotFound) {
		s.oauthRefuseStranger(w, r, "unknown code")
		return
	}
	if err != nil {
		// A store failure is not a bad code: say so, so an outage does not
		// read as guessing (review 3ff0 F5).
		oauthError(w, http.StatusInternalServerError, "server_error", "the code could not be checked")
		return
	}
	switch {
	case !now.Before(code.ExpiresAt):
		s.oauthRefuse(w, r, code.ClientID, "the code expired")
	case code.ClientID != f.Get("client_id"), code.RedirectURI != f.Get("redirect_uri"):
		s.oauthRefuse(w, r, code.ClientID, "the code was issued to another client or redirect_uri")
	case code.Resource != resource || (f.Get("resource") != "" && f.Get("resource") != resource):
		s.oauthRefuse(w, r, code.ClientID, "the code was issued for another resource")
	case !pkceS256Matches(f.Get("code_verifier"), code.CodeChallenge):
		s.oauthRefuse(w, r, code.ClientID, "the code_verifier does not match")
	default:
		if s.oauthAfterClaim != nil {
			s.oauthAfterClaim()
		}
		s.oauthIssue(w, r, o, code.ClientID, code.KeyID, code.UserID, resource, code.FamilyID, now, now, "companion.oauth.code_exchange")
	}
}

func (s *Server) oauthRefresh(w http.ResponseWriter, r *http.Request, o *config.CompanionOAuthConfig, resource string) {
	f := r.PostForm
	now := time.Now().UTC()
	old, err := s.companionOAuth.ConsumeOAuthRefreshToken(r.Context(), auth.HashOAuthToken(f.Get("refresh_token")), now)
	if errors.Is(err, persistence.ErrOAuthConsumed) {
		// Used twice: it leaked. The whole family ends, the newest tokens
		// included (LLD 25 F2.6, single use is atomic).
		s.oauthAuditProven(r, "companion.oauth.refresh_reuse", old.ClientID, revokedText(old.FamilyID, s.endOAuthFamily(r, old.FamilyID, now)))
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token was already used")
		return
	}
	if errors.Is(err, persistence.ErrNotFound) {
		s.oauthRefuseStranger(w, r, "unknown refresh token")
		return
	}
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "the refresh token could not be checked")
		return
	}
	switch {
	case old.RevokedAt != nil, !now.Before(old.ExpiresAt):
		s.oauthRefuse(w, r, old.ClientID, "the refresh token is no longer valid")
	case now.Sub(old.FamilyStartedAt) > oauthFamilyMaxAge:
		_ = s.endOAuthFamily(r, old.FamilyID, now)
		s.oauthRefuse(w, r, old.ClientID, "this sign-in is older than 90 days; sign in again")
	case old.ClientID != f.Get("client_id"):
		s.oauthRefuse(w, r, old.ClientID, "the refresh token was issued to another client")
	case old.Resource != resource || (f.Get("resource") != "" && f.Get("resource") != resource):
		s.oauthRefuse(w, r, old.ClientID, "the refresh token was issued for another resource")
	default:
		if s.oauthAfterClaim != nil {
			s.oauthAfterClaim()
		}
		s.oauthIssue(w, r, o, old.ClientID, old.KeyID, old.UserID, resource, old.FamilyID, old.FamilyStartedAt, now, "companion.oauth.refresh")
	}
}

// oauthIssue mints an access and a refresh token in family and answers them.
// Both the code exchange and the refresh mint here, so the key is checked
// here: a missing, revoked or expired key revokes the family and mints
// nothing (F2.8, GitHub #1021). A failed second insert revokes the family too,
// so no stored token outlives an answer the client never got. After storing,
// it reads the family's revocation mark, so a reuse that revoked before the
// inserts still ends the sign-in (GitHub #1026).
func (s *Server) oauthIssue(w http.ResponseWriter, r *http.Request, o *config.CompanionOAuthConfig,
	clientID, keyID, userID, resource, family string, familyStarted, now time.Time, action string) {
	if !s.oauthKeyLive(r.Context(), keyID, now) {
		_ = s.endOAuthFamily(r, family, now)
		s.oauthRefuse(w, r, clientID, "the key behind this sign-in is no longer valid")
		return
	}
	access := auth.CompanionAccessTokenPrefix + randomToken(32)
	refresh := auth.CompanionRefreshTokenPrefix + randomToken(32)
	for _, t := range []persistence.OAuthToken{
		{Kind: persistence.OAuthTokenAccess, TokenHash: auth.HashOAuthToken(access), ExpiresAt: now.Add(o.AccessTokenTTL)},
		{Kind: persistence.OAuthTokenRefresh, TokenHash: auth.HashOAuthToken(refresh), ExpiresAt: now.Add(o.RefreshTokenTTL)},
	} {
		t.ID, t.ClientID, t.KeyID, t.UserID, t.Resource, t.FamilyID = "oat_"+randomToken(12), clientID, keyID, userID, resource, family
		t.FamilyStartedAt, t.CreatedAt = familyStarted, now
		if err := s.companionOAuth.CreateOAuthToken(r.Context(), t); err != nil {
			_ = s.endOAuthFamily(r, family, now)
			oauthError(w, http.StatusInternalServerError, "server_error", "the token could not be stored")
			return
		}
	}
	// A revocation that ran between this request's claim and its inserts
	// matched none of the new rows; its mark, written before its UPDATE, is
	// visible now. Revoking again catches the new rows (GitHub #1026).
	revoked, err := s.companionOAuth.OAuthFamilyRevoked(r.Context(), family)
	if err != nil {
		_ = s.endOAuthFamily(r, family, now)
		oauthError(w, http.StatusInternalServerError, "server_error", "the token could not be checked")
		return
	}
	if revoked {
		_ = s.endOAuthFamily(r, family, now)
		s.oauthRefuse(w, r, clientID, "this sign-in was revoked while it was renewed")
		return
	}
	_ = s.companionOAuth.TouchOAuthClient(r.Context(), clientID, now)
	s.oauthAudit(r, action, clientID, "key "+keyID)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	respondJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(o.AccessTokenTTL.Seconds()),
		"refresh_token": refresh,
	})
}

// oauthRevoke is RFC 7009: it revokes the presented token's family and always
// answers 200, so it reveals nothing about which tokens exist.
func (s *Server) oauthRevoke(w http.ResponseWriter, r *http.Request) {
	if _, base := s.oauthState(); base == "" {
		http.NotFound(w, r)
		return
	}
	if oauthCORS(w, r) || s.oauthLimit(w, r, "revoke") {
		return
	}
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST only")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthBodyMax)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body is not a form")
		return
	}
	tok, err := s.companionOAuth.OAuthTokenByHash(r.Context(), auth.HashOAuthToken(r.PostForm.Get("token")))
	if err == nil {
		err = s.endOAuthFamily(r, tok.FamilyID, time.Now().UTC())
		s.oauthAuditProven(r, "companion.oauth.revoke", tok.ClientID, revokedText(tok.FamilyID, err))
	}
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		// RFC 7009 2.2.1: the token may still be live, so the client asks again.
		w.Header().Set("Retry-After", "5")
		oauthError(w, http.StatusServiceUnavailable, "server_error", "the token could not be revoked; try again")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// endOAuthFamily revokes every token of a sign-in. It outlives the request and
// tries three times: a caller that hung up, or a busy database, left a leaked
// token working while the audit row said "revoked" (GitHub #1542).
func (s *Server) endOAuthFamily(r *http.Request, family string, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
	defer cancel()
	var err error
	for range 3 {
		if err = s.companionOAuth.RevokeOAuthFamily(ctx, family, now); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.logger.Error().Err(err).Str("family", family).
		Msg("companion OAuth: a sign-in could not be revoked; its tokens work until they expire. Revoke its key or the client's grant")
	return err
}

// revokedText is the audit row's account of endOAuthFamily.
func revokedText(family string, err error) string {
	if err != nil {
		return "family " + family + " NOT revoked: " + err.Error()
	}
	return "family " + family + " revoked"
}

// pkceS256Matches checks an RFC 7636 verifier against an S256 challenge.
func pkceS256Matches(verifier, challenge string) bool {
	if l := len(verifier); l < 43 || l > 128 || challenge == "" {
		return false
	}
	// RFC 7636 4.1: unreserved characters only (review 3ff0 F6).
	for _, c := range verifier {
		if !isPKCEUnreserved(c) {
			return false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

// isPKCEUnreserved reports whether c is an RFC 3986 unreserved character.
func isPKCEUnreserved(c rune) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	}
	return c == '-' || c == '.' || c == '_' || c == '~'
}

// randomToken is n random bytes, base64url without padding.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// oauthAudit writes one admin-audit row (F2.9): never a token, a code or a
// verifier. The detail goes in as a JSON object, which Postgres JSONB
// accepts. What a caller can cause without an approval goes through
// oauthAuditStranger or oauthAuditProven, which bound the rows.
func (s *Server) oauthAudit(r *http.Request, action, target, detail string) {
	if s.adminAuditRepo == nil {
		return
	}
	s.writeOAuthAudit(&persistence.AdminAuditEntry{
		Principal: "oauth-client:" + target,
		Source:    "api",
		Action:    action,
		Target:    target,
		After:     persistence.AuditDetail(detail),
		IP:        clientIPFromRequest(r),
		UserAgent: auditredact.BoundIdentity(r.UserAgent()),
	})
}

// oauthKeyLive reports whether the companion key a token would stand for
// exists, is unrevoked and is unexpired.
func (s *Server) oauthKeyLive(ctx context.Context, keyID string, now time.Time) bool {
	if s.apiKeyRepo == nil || keyID == "" {
		return false
	}
	k, err := s.apiKeyRepo.GetByID(ctx, keyID)
	return err == nil && k != nil && k.RevokedAt == nil && (k.ExpiresAt == nil || now.Before(*k.ExpiresAt))
}
