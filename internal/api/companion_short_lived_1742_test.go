package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1742 (security audit #1697, lane 09 F8): a call ticket, an app's
// access token and a CI job's token reached every path of the key they stand
// for, while the security page says "only at the companion endpoint".
// Everything here goes through the real AuthMiddleware.

// companionPaths1742 is every path isCompanionAllowedPath opens to a key.
var companionPaths1742 = []string{
	companionMCPPath, "/api/v1/capabilities",
	"/api/v1/companion/hints", "/api/v1/companion/hints/outcomes",
	companionOAuthGrantsPath, companionOAuthRevokePath,
	"/api/v1/executions/exec_1/live",
}

func send1742(h http.Handler, path, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	req.RemoteAddr = "198.51.100.7:5000"
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestShortLivedCredential1742_EachReachesOnlyItsOwnAddresses(t *testing.T) {
	reached := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	tickets := newRig1227(t, nil)
	tickets.h = AuthMiddleware(AuthConfig{Enabled: true, APIKeyLookup: tickets.keys, APIKeyByID: tickets.keys,
		CompanionCallTickets: tickets.tickets})(reached)
	ticket := func() string {
		raw := "vo_tk_" + persistence.GenerateID("t")
		require.NoError(t, tickets.tickets.CreateCallTicket(context.Background(), persistence.CompanionCallTicket{
			TicketHash: hashTicket(raw), KeyID: "akey-co-alpha", Tool: "delegate", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute)}))
		return raw
	}
	oauth, ci := newMW673(), newOIDC792(t)
	ciHandler := AuthMiddleware(ci.cfg)(reached)

	mcpOnly := map[string]bool{companionMCPPath: true}
	all := map[string]bool{}
	for _, p := range companionPaths1742 {
		require.True(t, isCompanionAllowedPath(p), p)
		all[p] = true
	}
	for name, c := range map[string]struct {
		h      http.Handler
		bearer func() string
		opens  map[string]bool
	}{
		"a call ticket":    {tickets.h, ticket, mcpOnly},
		"a CI job's token": {ciHandler, func() string { return ci.sign(t, ci.claims()) }, mcpOnly},
		// The plugins' hints hook sends this token in sign-in mode (#1024).
		"an app's access token": {oauth.h, func() string { return "vo_at_live" }, map[string]bool{companionMCPPath: true,
			"/api/v1/companion/hints": true, "/api/v1/companion/hints/outcomes": true, companionOAuthRevokePath: true}},
		"the companion key itself": {tickets.h, func() string { return tickets.raw }, all},
		"the CI key's own secret":  {ciHandler, func() string { return ci.f.plainRaw }, all},
	} {
		t.Run(name, func(t *testing.T) {
			for _, p := range companionPaths1742 {
				want := http.StatusForbidden
				if c.opens[p] {
					want = http.StatusOK
				}
				rec := send1742(c.h, p, c.bearer())
				require.Equal(t, want, rec.Code, "%s: %s", p, rec.Body.String())
			}
		})
	}
}

// One app on a key must not disconnect another app on the same key. It may end
// its own access, and the key may end either.
func TestShortLivedCredential1742_AnAppRevokesOnlyItself(t *testing.T) {
	e := newGrantsEnv673(t)
	k := e.key("proj-a", "sk-vornik-ap1")
	one, two := e.grant(k, "One"), e.grant(k, "Two")
	h := AuthMiddleware(AuthConfig{Enabled: true, APIKeyLookup: e.keys, APIKeyByID: e.keys,
		CompanionOAuthTokens: oauthTokens673{auth.HashOAuthToken("vo_at_one"): {ID: "oat_one", KeyID: k.ID, ClientID: one,
			Kind: persistence.OAuthTokenAccess, Resource: resource673}},
		CompanionOAuthState: func() (bool, string) { return true, base673 },
	})(http.HandlerFunc(e.s.CompanionOAuthRevokeClient))
	revoke := func(client string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, companionOAuthRevokePath,
			strings.NewReader(`{"project":"proj-a","key_id":"`+k.ID+`","client_id":"`+client+`"}`))
		req.Header.Set("Authorization", "Bearer vo_at_one")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	live := func() map[string]bool { _, b := e.list(nil, "project=proj-a"); return clientIDs673(b) }

	rec := revoke(two)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.True(t, live()[two], "one app disconnected another")

	rec = revoke(one)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"revoked":true`)
	require.False(t, live()[one])

	require.Equal(t, http.StatusOK, e.revoke(k, `{"project":"proj-a","key_id":"`+k.ID+`","client_id":"`+two+`"}`).Code, "the key itself")
	require.False(t, live()[two])
}
