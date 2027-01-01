package service

// GitHub #1437 (found at review, observed at production): the setup page's form
// for a missing secret saved for anybody who has the project. The value is one
// for the installation since #626, so a member of one project replaced what
// another project's tools use. Harness: fixit_authority_1440_test.go.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/persistence"
)

const whoEnters1437 = "An administrator, or the owner of a managed instance, enters the missing values."

func (w *world1440) get(who, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if who != "" {
		req.AddCookie(&http.Cookie{Name: "vornik_session", Value: who})
		req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken(who))
	}
	rec := httptest.NewRecorder()
	w.console.ServeHTTP(rec, req)
	return rec
}

func TestSetup1437_AMemberDoesNotReplaceASecretOtherProjectsUse(t *testing.T) {
	for _, tc := range []struct {
		who, want string
		code      int
	}{{"member", "good", http.StatusForbidden}, {"owner", "new", http.StatusOK}, {"admin", "new", http.StatusOK}} {
		t.Run(tc.who, func(t *testing.T) {
			w := newWorld1440(t, true)
			require.NoError(t, w.c.newOperatorCredentials().Put(context.Background(), sharedName1440, []byte("good"), persistence.AdminAuditEntry{Principal: "admin"}))
			rec := w.post(t, tc.who, "/ui/projects/proj-a/setup/secrets", url.Values{"name": {sharedName1440}, "value": {"new"}})
			got, _ := w.c.secretSource().Get(sharedName1440)
			require.Equal(t, tc.want, got, "the value proj-b resolves")
			require.Equal(t, tc.code, rec.Code, rec.Body.String())
		})
	}
}

// Each of the page's renderings: a member sees what is missing and who enters
// it; the others get the form.
func TestSetup1437_TheFormIsForWhoMayUseIt(t *testing.T) {
	for _, tc := range []struct {
		who  string
		auth bool
		form bool
	}{{"member", true, false}, {"owner", true, true}, {"admin", true, true}, {"", false, true}} {
		w := newWorld1440(t, tc.auth)
		for _, path := range []string{"/ui/projects/proj-a/setup", "/ui/projects/proj-a/setup/checks/secrets"} {
			rec := w.get(tc.who, path)
			body := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code, body)
			require.Contains(t, body, sharedName1440)
			require.Equal(t, tc.form, strings.Contains(body, "/setup/secrets"), "%q %s: the form", tc.who, path)
			require.Equal(t, !tc.form, strings.Contains(body, whoEnters1437), "%q %s: the sentence", tc.who, path)
			require.Equal(t, tc.form, strings.Contains(body, "Supply the missing secret values below."), "%q %s", tc.who, path)
		}
	}
}

// The integrations hub keeps its member's form: its names carry the project,
// and it takes no other project from the request.
func TestHub1437_AMemberDoesNotSaveForAnotherProject(t *testing.T) {
	w := newWorld1440(t, true)
	for _, action := range []string{"probe", "save", "recheck"} {
		rec := w.post(t, "member", "/ui/integrations/slack/"+action, url.Values{"project": {"proj-b"}, "team_id": {"T1"}, "bot_token_env": {"x"}, "signing_secret_env": {"y"}})
		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", action, rec.Body.String())
	}
}
