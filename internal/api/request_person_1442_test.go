package api

// GitHub #1442: ten audit writers recorded a signed-in administrator as
// "anonymous-admin", and `journal resolve` wrote the name in the request body
// into the row. Design: 18-security-and-tenancy.md, #1442.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
)

func signedIn1442(r *http.Request, uid string) *http.Request {
	ctx := context.WithValue(r.Context(), authEnabledKey, true)
	return r.WithContext(context.WithValue(ctx, identityKey, &auth.Identity{Subject: "user:" + uid, Projects: []string{"*"},
		Extra: map[string]any{auth.ExtraSessionRole: "admin", auth.ExtraSessionID: "s-" + uid, auth.ExtraSessionUserID: uid}}))
}

func TestPerson1442_EveryHelperNamesTheSignedInPerson(t *testing.T) {
	r := signedIn1442(httptest.NewRequest(http.MethodPost, "/x", nil), "ada")
	for name, got := range map[string]string{
		"RequestPrincipal":                RequestPrincipal(r.Context()),
		"RequestOperatorID":               RequestOperatorID(r),
		"RequestOperatorIDOrSingleTenant": RequestOperatorIDOrSingleTenant(r, "op"),
		"adminRecordName":                 adminRecordName(r.Context()),
		"mcpOAuthActor":                   mcpOAuthActor(r),
	} {
		require.Equal(t, "console:ada", got, name)
	}
}

func TestPerson1442_AJournalRowNamesWhoResolvedIt(t *testing.T) {
	fa, audit := &fakeJournalApplier{}, &stubAdminAuditRepo{}
	s := journalServer(fa, audit)
	rec := httptest.NewRecorder()
	s.OperatorJournal(rec, signedIn1442(httptest.NewRequest(http.MethodPost, "/api/v1/operator/journal/caj_1/resolve",
		strings.NewReader(`{"mode":"keep","actor":"somebody else"}`)), "ada"))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []string{"caj_1 keep console:ada"}, fa.resolved)
	require.Equal(t, "console:ada", audit.rows[0].Principal)
	require.Contains(t, audit.rows[0].After, `"actor":"console:ada"`)
	require.Contains(t, audit.rows[0].After, `"client_actor":"somebody else"`)
}

// The names people had without sign-in, and a key's, do not change.
func TestPerson1442_WithoutSignInNamesStay(t *testing.T) {
	off := httptest.NewRequest(http.MethodPost, "/x", nil)
	off = off.WithContext(context.WithValue(off.Context(), authEnabledKey, false))
	require.Equal(t, "local:dev", RequestOperatorIDOrSingleTenant(off, ""))
	require.Equal(t, "vera", RequestOperatorIDOrSingleTenant(off, "vera"))
	require.Equal(t, "anonymous-admin", adminRecordName(off.Context()))
	key := httptest.NewRequest(http.MethodPost, "/x", nil)
	key = key.WithContext(context.WithValue(context.WithValue(key.Context(), authEnabledKey, true), apiKeyIDKey, "k1"))
	require.Equal(t, "api_key_id:k1", RequestOperatorIDOrSingleTenant(key, "vera"))
}

// A record of who acted never uses the name a shared fallback gives: a new
// audit writer asks adminRecordName, not for the key alone.
func TestPerson1442_NoWriterNamesTheKeyAlone(t *testing.T) {
	for file, text := range packageSources1442(t) {
		n := strings.Count(text, "apiKeyPrincipalFromContext(")
		if want := map[string]int{"middleware.go": 1, "request_principal.go": 1, "reminders_handlers.go": 1,
			"config_assist_handlers.go": 1, "doctor_ack_handler.go": 1}[file]; n != want {
			t.Errorf("%s calls apiKeyPrincipalFromContext %d times, want %d: a signed-in person has no key; use RequestPrincipal", file, n, want)
		}
		// #1463: the assistant's credential is the login session; an acknowledgement
		// falls back to the subject of a login without an account id.
		n = strings.Count(text, `"session:" +`)
		if want := map[string]int{"config_assist_handlers.go": 1, "doctor_ack_handler.go": 1}[file]; n != want {
			t.Errorf("%s builds a \"session:\" name %d times, want %d: a person is ConsolePrincipal", file, n, want)
		}
	}
}

func packageSources1442(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	out := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		out[f] = regexp.MustCompile(`(?m)//.*$`).ReplaceAllString(string(b), "")
	}
	require.Greater(t, len(out), 100)
	return out
}
