package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #673 (LLD 25 F2.2 the challenge, F2.7 using a token): driven through
// AuthMiddleware with auth on.

const base673 = "https://vornik.example"

type oauthTokens673 map[string]*persistence.OAuthToken

func (m oauthTokens673) ActiveOAuthAccessToken(_ context.Context, hash string, _ time.Time) (*persistence.OAuthToken, error) {
	if t, ok := m[hash]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, persistence.ErrNotFound
}

type keysByID673 map[string]*persistence.APIKey

func (m keysByID673) GetByID(_ context.Context, id string) (*persistence.APIKey, error) {
	if k, ok := m[id]; ok {
		cp := *k
		return &cp, nil
	}
	return nil, persistence.ErrAPIKeyNotFound
}

type mw673 struct {
	enabled bool
	h       http.Handler
	reached int
	project string
}

func newMW673() *mw673 {
	m := &mw673{enabled: true}
	cfg := AuthConfig{
		Enabled:       true,
		StaticAPIKeys: map[string][]string{"key-static": nil},
		CompanionOAuthTokens: oauthTokens673{auth.HashOAuthToken("vo_at_live"): {
			ID: "oat1", KeyID: "akey-conn", ClientID: "oac1", Kind: persistence.OAuthTokenAccess,
			Resource: base673 + companionMCPPath}},
		APIKeyByID: keysByID673{"akey-conn": {ID: "akey-conn", ProjectID: "proj-c", Name: "connector",
			ClientKind: "claude-connector", CreatedAt: time.Now()}},
		CompanionOAuthState: func() (bool, string) { return m.enabled, base673 },
	}
	m.h = AuthMiddleware(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.reached++
		if id := IdentityFromContext(r.Context()); id != nil {
			m.project = id.BoundProjectID
		}
		w.WriteHeader(http.StatusOK)
	}))
	return m
}

func (m *mw673) do(path, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, req)
	return rec
}

const wantBearer673 = `Bearer resource_metadata="https://vornik.example/.well-known/oauth-protected-resource/api/v1/mcp/companion"`

func TestCompanionOAuth673_ChallengeOnTheMCPPath(t *testing.T) {
	for name, bearer := range map[string]string{"no credential": "", "a bad access token": "vo_at_wrong"} {
		t.Run(name, func(t *testing.T) {
			rec := newMW673().do(companionMCPPath, bearer)
			if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != wantBearer673 {
				t.Fatalf("got %d %q, want 401 %q", rec.Code, rec.Header().Get("WWW-Authenticate"), wantBearer673)
			}
		})
	}
}

// Review 5e50 F7, 807b F3: existing bridges see no change.
func TestCompanionOAuth673_BasicEverywhereElse(t *testing.T) {
	off := newMW673()
	off.enabled = false
	cases := map[string]func() *httptest.ResponseRecorder{
		"a failed key on the MCP path":       func() *httptest.ResponseRecorder { return newMW673().do(companionMCPPath, "sk-vornik-wrong") },
		"no credential on another path":      func() *httptest.ResponseRecorder { return newMW673().do("/api/v1/projects/p/tasks", "") },
		"an access token on another path":    func() *httptest.ResponseRecorder { return newMW673().do("/api/v1/projects/p/tasks", "vo_at_wrong") },
		"no credential with the feature off": func() *httptest.ResponseRecorder { return off.do(companionMCPPath, "") },
	}
	for name, do := range cases {
		t.Run(name, func(t *testing.T) {
			rec := do()
			if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != `Basic realm="vornik"` {
				t.Fatalf("got %d %q, want 401 Basic", rec.Code, rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

func TestCompanionOAuth673_ALiveTokenReachesTheMCPPathAsItsKey(t *testing.T) {
	m := newMW673()
	if rec := m.do(companionMCPPath, "vo_at_live"); rec.Code != http.StatusOK || m.reached != 1 || m.project != "proj-c" {
		t.Fatalf("got %d, reached %d, project %q", rec.Code, m.reached, m.project)
	}
	// A token is never accepted on a path a companion key cannot use (F2.7).
	if rec := m.do("/api/v1/projects/proj-c/tasks", "vo_at_live"); rec.Code == http.StatusOK || m.reached != 1 {
		t.Fatalf("a token reached a non-companion path: %d", rec.Code)
	}
	// Turning the feature off stops the token at once (F2.8).
	m.enabled = false
	if rec := m.do(companionMCPPath, "vo_at_live"); rec.Code != http.StatusUnauthorized || m.reached != 1 {
		t.Fatalf("a token was served with the feature off: %d", rec.Code)
	}
	// A static key still works on the MCP path beside the backend.
	if rec := m.do(companionMCPPath, "key-static"); rec.Code != http.StatusOK {
		t.Fatalf("a static key was refused on the MCP path: %d", rec.Code)
	}
}

// The double keeps the registered miss contract (misscontract.go).
func TestOAuthTokensDouble673_MissContract(t *testing.T) {
	repotest.AssertMiss(t, "CompanionOAuthRepository.ActiveOAuthAccessToken", func() (*persistence.OAuthToken, error) {
		return oauthTokens673{}.ActiveOAuthAccessToken(context.Background(), "absent", time.Now())
	})
}
