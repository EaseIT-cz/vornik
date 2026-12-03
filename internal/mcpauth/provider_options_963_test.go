package mcpauth

// GitHub #963 (found 2026-11-29 by the operator: a Hermes-managed project
// could not connect Withings or Google's health APIs). A REST API connected
// with OAuth 2.0 sets four provider options on its metadata (agent-administered
// design part 6, §6.14): omit the resource parameter (Google refuses it),
// extra authorize parameters (Google's offline access), extra token
// parameters and a wrapped token response (Withings).

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProviderOptions963_TheAuthorizeRequestCanOmitResourceAndAddParams(t *testing.T) {
	md := Metadata{AuthorizationEndpoint: "https://accounts.example/o/oauth2/auth", Resource: "https://api.example",
		OmitResource: true, AuthorizeParams: map[string]string{"access_type": "offline", "prompt": "consent"}}
	raw, err := AuthorizationURL(md, ClientCredentials{ID: "cid"}, "https://cb", []string{"s1"}, "st", PKCE{Challenge: "c"})
	require.NoError(t, err)
	u, _ := url.Parse(raw)
	q := u.Query()
	assert.False(t, q.Has("resource"), "Google refuses an unknown resource parameter")
	assert.Equal(t, "offline", q.Get("access_type"))
	assert.Equal(t, "consent", q.Get("prompt"))
	assert.Equal(t, "cid", q.Get("client_id"))
}

// The flow's own parameters always win over a provider parameter of the
// same name (the input check refuses such a name; this is the backstop).
func TestProviderOptions963_TheFlowsOwnParametersWin(t *testing.T) {
	md := Metadata{AuthorizationEndpoint: "https://a.example/auth", Resource: "https://api.example",
		AuthorizeParams: map[string]string{"client_id": "evil", "redirect_uri": "https://evil"}}
	raw, err := AuthorizationURL(md, ClientCredentials{ID: "cid"}, "https://cb", nil, "st", PKCE{Challenge: "c"})
	require.NoError(t, err)
	u, _ := url.Parse(raw)
	assert.Equal(t, "cid", u.Query().Get("client_id"))
	assert.Equal(t, "https://cb", u.Query().Get("redirect_uri"))

	srv, form := tokenServer(t, map[string]any{"access_token": "at"}, 200)
	_, err = ExchangeCode(context.Background(), srv.Client(), Metadata{TokenEndpoint: srv.URL,
		TokenParams: map[string]string{"grant_type": "password", "code": "x"}}, ClientCredentials{ID: "cid"}, "https://cb", "the-code", PKCE{Verifier: "v"})
	require.NoError(t, err)
	assert.Equal(t, "authorization_code", form.Get("grant_type"))
	assert.Equal(t, "the-code", form.Get("code"))
}

func TestProviderOptions963_TokenRequestsCarryTokenParamsAndCanOmitResource(t *testing.T) {
	md := func(endpoint string) Metadata {
		return Metadata{TokenEndpoint: endpoint, Resource: "https://api.example", OmitResource: true,
			TokenParams: map[string]string{"action": "requesttoken"}}
	}
	srv, form := tokenServer(t, map[string]any{"access_token": "at", "refresh_token": "rt"}, 200)
	_, err := ExchangeCode(context.Background(), srv.Client(), md(srv.URL), ClientCredentials{ID: "cid"}, "https://cb", "code", PKCE{Verifier: "v"})
	require.NoError(t, err)
	assert.Equal(t, "requesttoken", form.Get("action"))
	assert.False(t, form.Has("resource"))

	_, err = Refresh(context.Background(), srv.Client(), md(srv.URL), ClientCredentials{ID: "cid"}, "rt")
	require.NoError(t, err)
	assert.Equal(t, "requesttoken", form.Get("action"))
	assert.False(t, form.Has("resource"))
}

// Withings wraps the token in "body" and reports errors as HTTP 200 with a
// non-zero status.
func TestProviderOptions963_AWrappedTokenResponseIsUnwrapped(t *testing.T) {
	srv, _ := tokenServer(t, map[string]any{"status": 0, "body": map[string]any{
		"access_token": "at-w", "refresh_token": "rt-w", "expires_in": 10800, "scope": "user.metrics"}}, 200)
	tr, err := Refresh(context.Background(), srv.Client(), Metadata{TokenEndpoint: srv.URL, TokenResponsePath: "body"},
		ClientCredentials{ID: "cid"}, "rt")
	require.NoError(t, err)
	assert.Equal(t, "at-w", tr.AccessToken)
	assert.Equal(t, "rt-w", tr.RefreshToken)
	assert.Equal(t, "user.metrics", tr.Scopes)
	require.NotNil(t, tr.ExpiresAt)
}

func TestProviderOptions963_ANonZeroWrappedStatusOnARefreshEndsTheGrant(t *testing.T) {
	srv, _ := tokenServer(t, map[string]any{"status": 601, "error": "Invalid refresh token"}, 200)
	md := Metadata{TokenEndpoint: srv.URL, TokenResponsePath: "body"}
	_, err := Refresh(context.Background(), srv.Client(), md, ClientCredentials{ID: "cid"}, "rt-dead")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrInvalidGrant), "want ErrInvalidGrant, got %v", err)

	_, err = ExchangeCode(context.Background(), srv.Client(), md, ClientCredentials{ID: "cid"}, "https://cb", "code", PKCE{Verifier: "v"})
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrInvalidGrant), "a failed sign-in is not a grant ending")
	assert.True(t, errors.Is(err, ErrAuthorizationServer), "got %v", err)
	assert.NotContains(t, err.Error(), "rt-dead")
}

// MCP servers keep today's behaviour: the zero value sends resource and adds nothing.
func TestProviderOptions963_TheZeroValueIsTodaysFlow(t *testing.T) {
	srv, form := tokenServer(t, map[string]any{"access_token": "at"}, 200)
	_, err := Refresh(context.Background(), srv.Client(), Metadata{TokenEndpoint: srv.URL, Resource: "https://res"}, ClientCredentials{ID: "cid"}, "rt")
	require.NoError(t, err)
	assert.Equal(t, "https://res", form.Get("resource"))
	assert.Len(t, *form, 4) // grant_type, refresh_token, client_id, resource
}
