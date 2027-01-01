package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #673 (LLD 25 F2.2, F2.3, F2.6, F2.8): the OAuth surface's
// non-browser endpoints, driven through the router's mux over a real SQLite
// store.

const (
	cb673       = "https://claude.ai/api/mcp/auth_callback"
	resource673 = base673 + companionMCPPath
	verifier673 = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk-plus-some-more-chars"
)

type oauthEnv673 struct {
	t    *testing.T
	s    *Server
	mux  *http.ServeMux
	repo *sqlite.CompanionOAuthRepository
	keys *sqlite.APIKeyRepository
	cfg  *config.Config
	db   *sql.DB // the store, for tests that count rows (#1107)
}

func newOAuthEnv673(t *testing.T) *oauthEnv673 {
	t.Helper()
	db := sqlitetest.File(t, "oauth673.db")
	e := &oauthEnv673{t: t, repo: sqlite.NewCompanionOAuthRepository(db.DB), keys: sqlite.NewAPIKeyRepository(db.DB), db: db.DB}
	e.cfg = &config.Config{}
	e.cfg.Companion.OAuth = config.CompanionOAuthConfig{Enabled: true, PublicURL: base673}
	e.s = NewServer(WithConfig(e.cfg), WithCompanionOAuth(e.repo), WithAPIKeyRepository(e.keys))
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	e.s.secretsDetector = det // knows the tokens by name (#1438); every sign-in here must still get them whole
	e.mux = http.NewServeMux()
	e.s.registerCompanionOAuth(e.mux)
	return e
}

func (e *oauthEnv673) do(method, path string, body string, ctype string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.RemoteAddr = "203.0.113.7:4242"
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *oauthEnv673) form(path string, v url.Values) *httptest.ResponseRecorder {
	return e.do(http.MethodPost, path, v.Encode(), "application/x-www-form-urlencoded")
}

func decode673(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return m
}

func challenge673(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// register returns a client id.
func (e *oauthEnv673) register() string {
	e.t.Helper()
	rec := e.do(http.MethodPost, oauthRegisterPath, `{"client_name":"Claude","redirect_uris":["`+cb673+`"]}`, "application/json")
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	return decode673(e.t, rec)["client_id"].(string)
}

// code seeds an authorization code (the authorize step, slice 3b) for a fresh
// companion key and returns the raw code and the key id.
func (e *oauthEnv673) code(clientID string, expires time.Time) (string, string) {
	e.t.Helper()
	keyID := persistence.GenerateID("akey")
	if err := e.keys.Create(context.Background(), &persistence.APIKey{ID: keyID, ProjectID: "proj-c", Name: "connector",
		KeyHash: persistence.GenerateID("h"), KeyPrefix: "sk-vornik-x", ClientKind: "claude-connector", CreatedAt: time.Now()}); err != nil {
		e.t.Fatal(err)
	}
	raw := persistence.GenerateID("rawcode")
	if err := e.repo.CreateOAuthCode(context.Background(), persistence.OAuthCode{ID: persistence.GenerateID("ocd"),
		CodeHash: auth.HashOAuthToken(raw), ClientID: clientID, KeyID: keyID, RedirectURI: cb673,
		CodeChallenge: challenge673(verifier673), Resource: resource673, FamilyID: persistence.GenerateID("fam"),
		ExpiresAt: expires, CreatedAt: time.Now()}); err != nil {
		e.t.Fatal(err)
	}
	return raw, keyID
}

func (e *oauthEnv673) exchange(clientID, raw string) *httptest.ResponseRecorder {
	return e.form(oauthTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {raw},
		"code_verifier": {verifier673}, "redirect_uri": {cb673}, "client_id": {clientID}, "resource": {resource673}})
}

func (e *oauthEnv673) live(access string) bool {
	_, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(access), time.Now())
	return err == nil
}

func TestCompanionOAuth673_Discovery(t *testing.T) {
	e := newOAuthEnv673(t)
	for _, p := range []string{oauthResourceMetadataPath + companionMCPPath, oauthResourceMetadataPath} {
		rec := e.do(http.MethodGet, p, "", "")
		m := decode673(t, rec)
		if rec.Code != http.StatusOK || m["resource"] != resource673 || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s: %d %v", p, rec.Code, m)
		}
		if as, _ := m["authorization_servers"].([]any); len(as) != 1 || as[0] != base673 {
			t.Fatalf("%s: authorization_servers %v", p, m["authorization_servers"])
		}
	}
	rec := e.do(http.MethodGet, oauthServerMetadataPath, "", "")
	m := decode673(t, rec)
	for k, want := range map[string]string{"issuer": base673, "authorization_endpoint": base673 + oauthAuthorizePath,
		"token_endpoint": base673 + oauthTokenPath, "registration_endpoint": base673 + oauthRegisterPath,
		"revocation_endpoint": base673 + oauthRevokePath} {
		if m[k] != want {
			t.Errorf("%s = %v, want %s", k, m[k], want)
		}
	}
	if js, _ := json.Marshal(m["code_challenge_methods_supported"]); string(js) != `["S256"]` {
		t.Errorf("code_challenge_methods_supported %s", js)
	}
	if _, ok := m["scopes_supported"]; ok {
		t.Error("the metadata must advertise no scopes (review 5e50 F5)")
	}
	e.cfg.Companion.OAuth.Enabled = false
	for _, p := range []string{oauthServerMetadataPath, oauthResourceMetadataPath, oauthRegisterPath, oauthTokenPath, oauthRevokePath} {
		if rec := e.do(http.MethodGet, p, "", ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s with the surface off: %d, want 404", p, rec.Code)
		}
	}
}

func TestCompanionOAuth673_Registration(t *testing.T) {
	e := newOAuthEnv673(t)
	rec := e.do(http.MethodPost, oauthRegisterPath,
		`{"client_name":"`+strings.Repeat("x", 500)+`","redirect_uris":["`+cb673+`"],"scope":"admin"}`, "application/json")
	m := decode673(t, rec)
	if rec.Code != http.StatusCreated || m["client_id"] == "" || m["token_endpoint_auth_method"] != "none" {
		t.Fatalf("register: %d %v", rec.Code, m)
	}
	if _, ok := m["client_secret"]; ok {
		t.Fatal("a public client must get no secret")
	}
	if _, ok := m["scope"]; ok {
		t.Fatal("a client's scope must not be echoed (review 5e50 F5)")
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("headers %v", rec.Header())
	}
	// The grant names Content-Type only, never a credential header (#494).
	if h := rec.Header().Get("Access-Control-Allow-Headers"); h != "Content-Type" {
		t.Fatalf("Access-Control-Allow-Headers %q, want Content-Type only", h)
	}
	c, err := e.repo.GetOAuthClient(context.Background(), m["client_id"].(string))
	if err != nil || len([]rune(c.Name)) > oauthClientNameMax {
		t.Fatalf("stored client %+v, %v", c, err)
	}
	for name, body := range map[string]string{
		"a redirect outside the allowlist": `{"redirect_uris":["https://evil.example/cb"]}`,
		"no redirect":                      `{"client_name":"x"}`,
		"one good, one bad":                `{"redirect_uris":["` + cb673 + `","https://evil.example/cb"]}`,
		"not JSON":                         `nope`,
	} {
		if rec := e.do(http.MethodPost, oauthRegisterPath, body, "application/json"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, rec.Code)
		}
	}
}

func TestCompanionOAuth673_RegistrationIsRateLimited(t *testing.T) {
	e := newOAuthEnv673(t)
	got429 := false
	for i := 0; i < 40 && !got429; i++ {
		rec := e.do(http.MethodPost, oauthRegisterPath, `{"redirect_uris":["`+cb673+`"]}`, "application/json")
		got429 = rec.Code == http.StatusTooManyRequests
	}
	if !got429 {
		t.Fatal("40 registrations from one address were all accepted")
	}
}

func TestCompanionOAuth673_CodeExchange(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	rec := e.exchange(client, raw)
	m := decode673(t, rec)
	access, _ := m["access_token"].(string)
	refresh, _ := m["refresh_token"].(string)
	if rec.Code != http.StatusOK || m["token_type"] != "Bearer" || !strings.HasPrefix(access, auth.CompanionAccessTokenPrefix) ||
		!strings.HasPrefix(refresh, auth.CompanionRefreshTokenPrefix) || m["expires_in"] != float64(3600) {
		t.Fatalf("exchange: %d %v", rec.Code, m)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("a token response must be no-store (review 5e50 F6)")
	}
	if !e.live(access) {
		t.Fatal("the issued access token is not live")
	}
	// Stored hashed: the raw value finds nothing as a hash.
	if _, err := e.repo.OAuthTokenByHash(context.Background(), access); err == nil {
		t.Fatal("the raw access token is stored as its own hash")
	}
	// A second use of the code revokes what the first issued (F2.6).
	if rec := e.exchange(client, raw); rec.Code != http.StatusBadRequest || decode673(t, rec)["error"] != "invalid_grant" {
		t.Fatalf("code reuse: %d %s", rec.Code, rec.Body.String())
	}
	if e.live(access) {
		t.Fatal("a reused code left its tokens live")
	}
}

func TestCompanionOAuth673_CodeExchangeRefusals(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	other := e.register()
	cases := map[string]func(v url.Values){
		"wrong verifier":     func(v url.Values) { v.Set("code_verifier", verifier673+"x") },
		"wrong redirect_uri": func(v url.Values) { v.Set("redirect_uri", "https://claude.com/api/mcp/auth_callback") },
		"another client":     func(v url.Values) { v.Set("client_id", other) },
		"another resource":   func(v url.Values) { v.Set("resource", "https://elsewhere.example/api/v1/mcp/companion") },
		"unknown code":       func(v url.Values) { v.Set("code", "nope") },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			raw, _ := e.code(client, time.Now().Add(time.Minute))
			v := url.Values{"grant_type": {"authorization_code"}, "code": {raw}, "code_verifier": {verifier673},
				"redirect_uri": {cb673}, "client_id": {client}, "resource": {resource673}}
			mut(v)
			if rec := e.form(oauthTokenPath, v); rec.Code != http.StatusBadRequest || decode673(t, rec)["error"] != "invalid_grant" {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("expired code", func(t *testing.T) {
		raw, _ := e.code(client, time.Now().Add(-time.Second))
		if rec := e.exchange(client, raw); rec.Code != http.StatusBadRequest {
			t.Fatalf("%d", rec.Code)
		}
	})
	t.Run("unsupported grant", func(t *testing.T) {
		rec := e.form(oauthTokenPath, url.Values{"grant_type": {"client_credentials"}})
		if rec.Code != http.StatusBadRequest || decode673(t, rec)["error"] != "unsupported_grant_type" {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
	})
}

func TestCompanionOAuth673_RefreshRotatesAndReuseRevokesTheFamily(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	first := decode673(t, e.exchange(client, raw))
	refresh := func(rt string) *httptest.ResponseRecorder {
		return e.form(oauthTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {client}})
	}
	rec := refresh(first["refresh_token"].(string))
	second := decode673(t, rec)
	if rec.Code != http.StatusOK || second["refresh_token"] == first["refresh_token"] || !e.live(second["access_token"].(string)) {
		t.Fatalf("rotate: %d %v", rec.Code, second)
	}
	// The old refresh token used again means it leaked: the whole family ends,
	// the new tokens included.
	if rec := refresh(first["refresh_token"].(string)); rec.Code != http.StatusBadRequest {
		t.Fatalf("reuse: %d", rec.Code)
	}
	if e.live(second["access_token"].(string)) {
		t.Fatal("refresh reuse left the family's newest access token live")
	}
	if rec := refresh(second["refresh_token"].(string)); rec.Code != http.StatusBadRequest {
		t.Fatalf("a revoked family's refresh token was honoured: %d", rec.Code)
	}
}

func TestCompanionOAuth673_FamilyEndsAfter90Days(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, keyID := e.code(client, time.Now().Add(time.Minute))
	_ = raw
	old := time.Now().Add(-91 * 24 * time.Hour)
	rt := auth.CompanionRefreshTokenPrefix + "old"
	if err := e.repo.CreateOAuthToken(context.Background(), persistence.OAuthToken{ID: persistence.GenerateID("oat"),
		TokenHash: auth.HashOAuthToken(rt), Kind: persistence.OAuthTokenRefresh, ClientID: client, KeyID: keyID,
		Resource: resource673, FamilyID: persistence.GenerateID("fam"), FamilyStartedAt: old,
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rec := e.form(oauthTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {client}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a 91-day-old family was refreshed: %d", rec.Code)
	}
}

func TestCompanionOAuth673_Revoke(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	tok := decode673(t, e.exchange(client, raw))
	rec := e.form(oauthRevokePath, url.Values{"token": {tok["refresh_token"].(string)}})
	if rec.Code != http.StatusOK || e.live(tok["access_token"].(string)) {
		t.Fatalf("revoke: %d, access still live %v", rec.Code, e.live(tok["access_token"].(string)))
	}
	// RFC 7009: an unknown token is also 200.
	if rec := e.form(oauthRevokePath, url.Values{"token": {"vo_at_unknown"}}); rec.Code != http.StatusOK {
		t.Fatalf("unknown token: %d", rec.Code)
	}
}

func TestCompanionOAuth673_PublicPathsSkipAuth(t *testing.T) {
	for _, p := range []string{oauthServerMetadataPath, oauthResourceMetadataPath, oauthResourceMetadataPath + companionMCPPath,
		oauthRegisterPath, oauthTokenPath, oauthRevokePath, oauthAuthorizePath, oauthConsentPath} {
		if !isPublicEndpoint(p) {
			t.Errorf("%s must be public (each handler applies its own limit)", p)
		}
	}
	// Since LLD 25 F5.6 a path under either OAuth document is a discovery
	// probe, public, and answers 404 when unserved
	// (TestConnectorF5_UnservedWellKnownIs404); the /oauth/ siblings stay
	// behind authentication.
	for _, p := range []string{"/oauth/", "/oauth/tokenx", "/oauth/consentx", "/oauth/authorize/x"} {
		if isPublicEndpoint(p) {
			t.Errorf("%s must not be public", p)
		}
	}
}

// Review 3ff0 F1: concurrent exchanges of one code, at most one gets
// tokens, and the family ends revoked, the winner's tokens included (F2.6,
// b1e1 F6; GitHub #1026).
func TestCompanionOAuth673_ConcurrentExchangeRevokesTheFamily(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	const n = 6
	recs := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); recs[i] = e.exchange(client, raw) }(i)
	}
	wg.Wait()
	ok := 0
	var access string
	for _, rec := range recs {
		if rec.Code == http.StatusOK {
			ok++
			access = decode673(t, rec)["access_token"].(string)
		}
	}
	// At most one exchange gets tokens. Since GitHub #1026 the winner may
	// see a loser's revocation mark after storing its tokens and refuse too,
	// so zero is a correct outcome; a returned token must be revoked.
	if ok > 1 {
		t.Fatalf("%d exchanges succeeded, want at most 1", ok)
	}
	if ok == 1 && e.live(access) {
		t.Fatal("the winner's token stayed live although the code was used concurrently")
	}
}

// Review 3ff0 F6: RFC 7636 verifiers use unreserved characters only.
func TestPKCEVerifierCharset673(t *testing.T) {
	bad := strings.Repeat("a", 42) + "!"
	if pkceS256Matches(bad+"aaaa", challenge673(bad+"aaaa")) {
		t.Fatal("a verifier outside the unreserved set was accepted")
	}
	if !pkceS256Matches(verifier673, challenge673(verifier673)) {
		t.Fatal("a valid verifier was refused")
	}
}

// Review 3ff0 F3 (LLD 25 F2.9): a refusal writes an audit row naming the
// client, never the code or the verifier.
func TestCompanionOAuth673_RefusalsAreAudited(t *testing.T) {
	e := newOAuthEnv673(t)
	audit := &memAdminAudit673{}
	e.s.adminAuditRepo = audit
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	v := url.Values{"grant_type": {"authorization_code"}, "code": {raw}, "code_verifier": {verifier673 + "x"},
		"redirect_uri": {cb673}, "client_id": {client}, "resource": {resource673}}
	if rec := e.form(oauthTokenPath, v); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
	found := false
	for _, a := range audit.rows {
		if a.Action == "companion.oauth.refused" && a.Target == client {
			found = true
		}
		if strings.Contains(a.After, raw) || strings.Contains(a.After, verifier673) {
			t.Fatalf("an audit row holds a code or a verifier: %+v", a)
		}
	}
	if !found {
		t.Fatalf("no refusal row among %+v", audit.rows)
	}
}

func TestCompanionOAuth673_DiscoveryIsNoStore(t *testing.T) {
	e := newOAuthEnv673(t)
	for _, p := range []string{oauthServerMetadataPath, oauthResourceMetadataPath} {
		if rec := e.do(http.MethodGet, p, "", ""); rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q", p, rec.Header().Get("Cache-Control"))
		}
	}
}

type memAdminAudit673 struct {
	persistence.AdminAuditRepository
	mu   sync.Mutex
	rows []persistence.AdminAuditEntry
}

func (m *memAdminAudit673) Insert(_ context.Context, e *persistence.AdminAuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, *e)
	return nil
}
