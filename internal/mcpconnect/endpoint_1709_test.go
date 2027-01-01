package mcpconnect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/mcpauth"
)

// GitHub #1709 (audit of 2027.1.0): a refresh read the MCP server's discovery
// documents again and posted the refresh token and the client's secret to
// whatever token endpoint they named.

// movableServer is an MCP server whose discovery documents name the
// authorization server auth, with the token endpoint token.
func movableServer(t *testing.T, auth, token *string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"):
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{srv.URL}})
		case r.URL.Path == "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": *auth, "authorization_endpoint": *auth + "/authorize", "token_endpoint": *token})
		default:
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type tokenService struct {
	*httptest.Server
	forms []string // path and refresh token of each request
	fail  bool
}

func newTokenService(t *testing.T) *tokenService {
	t.Helper()
	s := &tokenService{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.forms = append(s.forms, r.URL.Path+" "+r.PostForm.Get("refresh_token"))
		if s.fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-new", "refresh_token": "rt-new", "expires_in": 3600})
	}))
	t.Cleanup(s.Close)
	return s
}

func TestRefresh1709_StaysWithTheSignInService(t *testing.T) {
	ctx := context.Background()
	signedIn, other := newTokenService(t), newTokenService(t)
	auth, token := signedIn.URL, signedIn.URL+"/token"
	srv := movableServer(t, &auth, &token)
	setup := func(endpoint string) (*fakeTokens, *Connector) {
		signedIn.forms, other.forms, signedIn.fail = nil, nil, false
		auth, token = signedIn.URL, signedIn.URL+"/token"
		tokens := newFakeTokens()
		grant := storedGrant(srv.URL, -time.Minute, "rt-1")
		grant.TokenEndpoint = endpoint
		require.NoError(t, tokens.Upsert(ctx, grant))
		return tokens, newConnector(t, tokens, &fakeAudit{}, "https://x.example.com")
	}
	ref := injectRef(srv.URL)

	t.Run("another origin gets nothing, and the person is told", func(t *testing.T) {
		tokens, c := setup(signedIn.URL + "/token")
		token = other.URL + "/token"
		_, err := c.AccessToken(ctx, ref)
		require.ErrorIs(t, err, ErrNeedsReconnect)
		require.ErrorContains(t, err, "sign in again")
		require.ErrorContains(t, err, other.URL)
		assert.Empty(t, other.forms, "the refresh token was sent to the new service")
		assert.Empty(t, signedIn.forms)
		row, _ := tokens.Get(ctx, "p1", "linear", "")
		assert.True(t, row.NeedsReconnect)
		assert.Equal(t, "rt-1", row.RefreshToken)
		assert.Equal(t, signedIn.URL+"/token", row.TokenEndpoint)
	})

	t.Run("the same holds for a configured endpoint", func(t *testing.T) {
		_, c := setup(signedIn.URL + "/token")
		configured := ref
		configured.Auth.AuthorizationEndpoint, configured.Auth.TokenEndpoint = other.URL+"/authorize", other.URL+"/token"
		_, err := c.AccessToken(ctx, configured)
		require.ErrorIs(t, err, ErrNeedsReconnect)
		assert.Empty(t, other.forms)
	})

	t.Run("a new path on the same origin is followed", func(t *testing.T) {
		tokens, c := setup(signedIn.URL + "/token")
		token = signedIn.URL + "/v2/token"
		got, err := c.AccessToken(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, "at-new", got)
		assert.Equal(t, []string{"/v2/token rt-1"}, signedIn.forms)
		row, _ := tokens.Get(ctx, "p1", "linear", "")
		assert.Equal(t, signedIn.URL+"/v2/token", row.TokenEndpoint)
	})

	t.Run("a grant from before the fix records it at its first good refresh", func(t *testing.T) {
		tokens, c := setup("")
		signedIn.fail = true
		_, err := c.AccessToken(ctx, ref)
		require.Error(t, err)
		row, _ := tokens.Get(ctx, "p1", "linear", "")
		assert.Empty(t, row.TokenEndpoint, "recorded without a good answer")
		assert.False(t, row.NeedsReconnect)

		signedIn.fail = false
		got, err := c.AccessToken(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, "at-new", got)
		row, _ = tokens.Get(ctx, "p1", "linear", "")
		assert.Equal(t, signedIn.URL+"/token", row.TokenEndpoint)
	})

	t.Run("its first refresh keeps the checks of a sign-in", func(t *testing.T) {
		tokens, c := setup("")
		token = "http://plain.example/token"
		_, err := c.AccessToken(ctx, ref)
		require.Error(t, err, "discovery refuses a plain http endpoint")
		configured := ref
		configured.Auth.AuthorizationEndpoint, configured.Auth.TokenEndpoint = "https://plain.example/authorize", token
		_, err = c.AccessToken(ctx, configured)
		require.ErrorContains(t, err, "https")
		row, _ := tokens.Get(ctx, "p1", "linear", "")
		assert.Empty(t, row.TokenEndpoint)

		// A managed instance refuses metadata of another issuer.
		_, c = setup("")
		auth = other.URL
		c.Router = func() (string, string) { return "https://router.example/oauth/callback", "inst" }
		_, err = c.AccessToken(ctx, ref)
		require.ErrorIs(t, err, mcpauth.ErrIssuerMismatch)
		assert.Empty(t, signedIn.forms)
	})
}
