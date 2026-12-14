//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1029 (LLD 25 F5.1). Found in production on 2026-12-05: after a
// real Claude web sign-in, admin_audit held the companion.oauth.register
// row and nothing else. On Postgres after_state is JSONB; the OAuth writer
// put plain text there ("key akey_…"), the insert failed, and the error was
// discarded. SQLite stores the text, so the unit tests passed. This test
// drives the token endpoint through the real router on Postgres and reads
// every row back.

const (
	oauth1029Base     = "https://vornik-1029.example"
	oauth1029Callback = "https://claude.ai/api/mcp/auth_callback"
	oauth1029Verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk-plus-some-more-chars"
)

func TestIntegration_CompanionOAuthAuditRowsReachPostgres_1029(t *testing.T) {
	db := connectDB(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	project := fmt.Sprintf("itest-1029-%d", time.Now().UnixNano())

	cfg := &config.Config{}
	cfg.Companion.OAuth = config.CompanionOAuthConfig{Enabled: true, PublicURL: oauth1029Base}
	oauthRepo := postgres.NewCompanionOAuthRepository(db)
	keys := postgres.NewAPIKeyRepository(db)
	srv := api.NewServer(api.WithConfig(cfg), api.WithCompanionOAuth(oauthRepo), api.WithAPIKeyRepository(keys),
		api.WithAdminAuditRepository(postgres.NewAdminAuditRepository(db)))
	http1029 := httptest.NewServer(api.NewRouter(srv, cfg).Handler())
	t.Cleanup(http1029.Close)

	// Register a client over HTTP (the register row has no detail and was
	// written before the fix too).
	resp, err := http.Post(http1029.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"Claude","redirect_uris":["`+oauth1029Callback+`"]}`))
	require.NoError(t, err)
	var reg map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&reg))
	_ = resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode, "register: %v", reg)
	clientID := reg["client_id"].(string)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM admin_audit WHERE target = $1`, clientID)
		_, _ = db.Exec(`DELETE FROM companion_oauth_clients WHERE id = $1`, clientID)
		_, _ = db.Exec(`DELETE FROM api_keys WHERE project_id = $1`, project)
	})

	// A code, seeded as the consent step would store it.
	keyID := persistence.GenerateID("akey-1029")
	require.NoError(t, keys.Create(ctx, &persistence.APIKey{ID: keyID, ProjectID: project, Name: "connector",
		KeyHash: persistence.GenerateID("h1029"), KeyPrefix: "sk-vornik-x", ClientKind: "claude-connector", CreatedAt: time.Now().UTC()}))
	sum := sha256.Sum256([]byte(oauth1029Verifier))
	rawCode := persistence.GenerateID("rawcode")
	require.NoError(t, oauthRepo.CreateOAuthCode(ctx, persistence.OAuthCode{ID: persistence.GenerateID("ocd"),
		CodeHash: auth.HashOAuthToken(rawCode), ClientID: clientID, KeyID: keyID, RedirectURI: oauth1029Callback,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), Resource: oauth1029Base + "/api/v1/mcp/companion",
		FamilyID: persistence.GenerateID("fam"), ExpiresAt: time.Now().Add(time.Minute), CreatedAt: time.Now().UTC()}))

	token := func(v url.Values) (int, map[string]any) {
		resp, err := http.PostForm(http1029.URL+"/oauth/token", v)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {rawCode}, "code_verifier": {oauth1029Verifier},
		"redirect_uri": {oauth1029Callback}, "client_id": {clientID}}

	// A refusal: the wrong verifier on a fresh code.
	badCode := persistence.GenerateID("rawcode")
	require.NoError(t, oauthRepo.CreateOAuthCode(ctx, persistence.OAuthCode{ID: persistence.GenerateID("ocd"),
		CodeHash: auth.HashOAuthToken(badCode), ClientID: clientID, KeyID: keyID, RedirectURI: oauth1029Callback,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), Resource: oauth1029Base + "/api/v1/mcp/companion",
		FamilyID: persistence.GenerateID("fam"), ExpiresAt: time.Now().Add(time.Minute), CreatedAt: time.Now().UTC()}))
	refused := url.Values{"grant_type": {"authorization_code"}, "code": {badCode}, "code_verifier": {strings.Repeat("x", 43)},
		"redirect_uri": {oauth1029Callback}, "client_id": {clientID}}
	code, _ := token(refused)
	require.Equal(t, http.StatusBadRequest, code)

	code, first := token(exchange)
	require.Equal(t, http.StatusOK, code, "exchange: %v", first)
	code, _ = token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first["refresh_token"].(string)}, "client_id": {clientID}})
	require.Equal(t, http.StatusOK, code)
	code, _ = token(exchange) // the code used again
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first["refresh_token"].(string)}, "client_id": {clientID}})
	require.Equal(t, http.StatusBadRequest, code) // the refresh token used again

	// The audit write runs after the answer; give it a moment.
	want := []string{"companion.oauth.refused", "companion.oauth.code_exchange", "companion.oauth.refresh",
		"companion.oauth.code_reuse", "companion.oauth.refresh_reuse"}
	deadline := time.Now().Add(10 * time.Second)
	for {
		missing := []string{}
		for _, action := range want {
			var n int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_audit
				WHERE target = $1 AND action = $2 AND after_state IS NOT NULL AND jsonb_typeof(after_state) = 'object'`,
				clientID, action).Scan(&n))
			if n == 0 {
				missing = append(missing, action)
			}
		}
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit rows missing on Postgres (or not a JSON object): %v", missing)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
