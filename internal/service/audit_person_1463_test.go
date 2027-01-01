package service

// GitHub #1463 (found at review, observed at production): the account routes, the
// configuration assistant and the account page still wrote "session:<id>" into
// the audit record after #1442 named a signed-in person "console:<id>", so a
// search for one person missed what they did there. Older rows keep the old name.
// The proof drives api.AuthMiddleware, the routes, the console and SQLite.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/ui"
)

func TestAudit1463_ASearchForOnePersonFindsAllTheirActs(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	audit := sqlite.NewAdminAuditRepository(db.DB)
	identities := sqlite.NewIdentityRepository(db.DB)
	accounts := authz.NewAccounts(identities, audit)
	ada, err := accounts.Create(ctx, authz.CreateRequest{DisplayName: "Ada", Role: "admin"}, authz.Actor{Principal: "seed", Source: "test"})
	require.NoError(t, err)
	bob, err := accounts.Create(ctx, authz.CreateRequest{DisplayName: "Bob", Role: "admin"}, authz.Actor{Principal: "seed", Source: "test"})
	require.NoError(t, err)
	for _, p := range []string{"session:" + ada.ID, "session:" + bob.ID} {
		require.NoError(t, audit.Insert(ctx, &persistence.AdminAuditEntry{Principal: p, Source: "ui", Action: "an.old.act"}))
	}

	adminCfg := config.AdminConfig{Enabled: true}
	admin := session1440{auth.RoleAdmin, []string{"*"}}
	signIn := api.AuthMiddleware(api.AuthConfig{Enabled: true, StaticAPIKeys: map[string][]string{"admin-key": nil}, SessionBackend: sessions1440{ada.ID: admin, bob.ID: admin}})
	rest := api.NewServer(api.WithAccountsService(accounts), api.WithAdminAuditRepository(audit), api.WithAdminConfig(adminCfg), api.WithAdminClassKeys(adminCfg))
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/account/", rest.AccountSelf)
	mux.HandleFunc("/api/v1/operator/accounts/", rest.OperatorAccountItem)
	mux.HandleFunc("/api/v1/admin/audit", rest.AdminAuditList)
	console := ui.NewServer(ui.WithAccountsService(accounts), ui.WithAdminAuditRepository(audit),
		ui.WithSessionUserResolver(func(r *http.Request) string { return api.SessionUserID(r.Context()) }))
	mux.Handle("/ui/", http.StripPrefix("/ui", console.Handler()))
	h := signIn(mux)

	call := func(method, path, contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(&http.Cookie{Name: "vornik_session", Value: ada.ID})
		req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken(ada.ID))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, ch := range []string{"telegram", "slack"} {
		bound, err := identities.BindIdentity(ctx, &persistence.UserIdentity{ID: "ident-" + ch, UserID: ada.ID, Channel: ch, ExternalID: "4242"})
		require.NoError(t, err)
		require.True(t, bound)
	}
	rec := call(http.MethodDelete, "/api/v1/account/identities/telegram/4242", "application/json", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = call(http.MethodPost, "/ui/account/unlink", "application/x-www-form-urlencoded", url.Values{"channel": {"slack"}, "externalId": {"4242"}}.Encode())
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	rec = call(http.MethodPost, "/api/v1/operator/accounts/"+bob.ID+"/disable", "application/json", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	for _, name := range []string{"console:" + ada.ID, "session:" + ada.ID} {
		rec = call(http.MethodGet, "/api/v1/admin/audit?principal="+url.QueryEscape(name), "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var out api.AdminAuditListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		acts := map[string]string{}
		for _, e := range out.Entries {
			acts[e.Source+" "+e.Action+" "+e.Target] = e.Principal
		}
		require.Len(t, out.Entries, 4, "%v", acts)
		for act, by := range acts {
			want := "console:" + ada.ID
			if strings.Contains(act, "an.old.act") {
				want = "session:" + ada.ID
			}
			require.Equal(t, want, by, act)
		}
	}
}
