package ui

// GitHub #1496 (2026-12-26): a stored sign-in the daemon could not read (its
// key was gone, or the database failed) was shown as "not connected" with a
// Connect button, and nothing was logged. Found at: integration (the test of
// #1493). Test at: integration, the page handlers over the
// real connector and agenttokens.Repo.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agenttokens"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/mcpconnect"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/secretstore"
)

const token1496 = "tok-1496-never-shown"

// tokens1496 holds one grant, or fails to read as the database would.
type tokens1496 struct {
	persistence.MCPOAuthTokenRepository
	stored string
	fail   error
}

func (f tokens1496) Get(_ context.Context, project, server, _ string) (*persistence.MCPOAuthToken, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	if f.stored == "" {
		return nil, persistence.ErrNotFound
	}
	return &persistence.MCPOAuthToken{ProjectID: project, ServerName: server, AccessToken: f.stored, ConnectedAt: time.Now()}, nil
}

// oauth1496 reads through the real connector and token repository. Without a
// store the host's key is gone.
type oauth1496 struct {
	cpMCPRenderOAuth
	tokens tokens1496
	store  *secretstore.Store
}

func (f oauth1496) ResolveServer(_, name string) (mcpconnect.ServerRef, bool) {
	return mcpconnect.ServerRef{ServerName: name, Auth: mcpauth.Auth{Mode: mcpauth.ModeOAuth}}, true
}

func (f oauth1496) Grant(ctx context.Context, project, server string) (*persistence.MCPOAuthToken, error) {
	c := &mcpconnect.Connector{Tokens: &agenttokens.Repo{
		MCPOAuthTokenRepository: f.tokens,
		ForRead: func() (agenttokens.Sealer, error) {
			if f.store == nil {
				return nil, errors.New("store.key is gone")
			}
			return f.store, nil
		},
	}}
	return c.Grant(ctx, project, server)
}

func store1496(t *testing.T, key byte) *secretstore.Store {
	t.Helper()
	s, err := secretstore.New(nil, bytes.Repeat([]byte{key}, 32))
	require.NoError(t, err)
	return s
}

func TestMCPGrant1496_AnUnreadableSignInIsNotCalledNotConnected(t *testing.T) {
	sealed, err := store1496(t, 1).SealOperator("OAUTH//calendar/access", []byte(token1496))
	require.NoError(t, err)
	const keyReason = "A sign-in is stored, but it cannot be opened."
	const dbReason = "The stored sign-in could not be read from the database."
	for name, tc := range map[string]struct {
		oauth        oauth1496
		reason, logs string
	}{
		"the key is gone":         {oauth1496{tokens: tokens1496{stored: sealed}}, keyReason, "store.key is gone"},
		"the key is another one":  {oauth1496{tokens: tokens1496{stored: sealed}, store: store1496(t, 2)}, keyReason, "does not open"},
		"the token is not sealed": {oauth1496{tokens: tokens1496{stored: token1496}, store: store1496(t, 1)}, keyReason, "not sealed"},
		"the database fails":      {oauth1496{tokens: tokens1496{fail: errors.New("disk I/O error")}}, dbReason, "disk I/O error"},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			reg := WithMCPRegistry(cpMCPRenderRegistry{servers: []mcp.ServerSnapshot{{Name: "calendar", Transport: "streamable-http", Reachable: true}}})
			html := renderCPMCP(t, reg, WithLogger(zerolog.New(&log)), WithMCPOAuthAdmin(tc.oauth))

			assert.Contains(t, html, ">sign-in cannot be read<")
			assert.NotContains(t, html, ">not connected<")
			assert.Contains(t, html, `disabled title="`+tc.reason, "Connect is disabled and says why")
			// GitHub #1507: what does not open can be removed; a database that fails cannot tell.
			assert.Equal(t, tc.reason == keyReason, strings.Contains(html, ">Disconnect</button>"), "Disconnect is offered")
			assert.Contains(t, log.String(), tc.logs)
			assert.NotContains(t, html+log.String(), token1496)
		})
	}
	t.Run("no grant is still called not connected", func(t *testing.T) {
		repotest.AssertMiss(t, "MCPOAuthTokenRepository.Get", func() (*persistence.MCPOAuthToken, error) {
			return tokens1496{}.Get(t.Context(), "", "calendar", "")
		})
		reg := WithMCPRegistry(cpMCPRenderRegistry{servers: []mcp.ServerSnapshot{{Name: "calendar", Transport: "streamable-http", Reachable: true}}})
		html := renderCPMCP(t, reg, WithMCPOAuthAdmin(oauth1496{}))
		assert.Contains(t, html, ">not connected<")
		assert.NotContains(t, html, "sign-in cannot be read")
	})
	t.Run("the right key opens it", func(t *testing.T) {
		tok, err := oauth1496{tokens: tokens1496{stored: sealed}, store: store1496(t, 1)}.Grant(t.Context(), "", "calendar")
		require.NoError(t, err)
		assert.Equal(t, token1496, tok.AccessToken)
	})
}

func TestMCPGrant1496_TheProjectPageSaysItToo(t *testing.T) {
	r := newToolsRig780(t, false)
	WithMCPOAuthAdmin(oauth1496{tokens: tokens1496{stored: token1496}})(r.srv)
	res := r.keys.do(t, http.MethodGet, "/projects/alpha/mcp-tools?server=scraper", owner754, nil)
	require.Equal(t, http.StatusOK, res.Code)
	body := res.Body.String()
	assert.Contains(t, body, "store.key")
	assert.NotContains(t, body, "Not connected.")
	assert.Contains(t, body, `value="disconnect"`, "a sign-in that does not open can be removed (#1507)")
	assert.NotContains(t, body, token1496)
}
