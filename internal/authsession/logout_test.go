package authsession_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/authsession"
)

func TestLogout_EndsTheSessionAndClearsEveryCookie(t *testing.T) {
	revoked := ""
	l := authsession.Logout{
		SessionID: func(context.Context) string { return "sess-1" },
		Revoke: func(_ context.Context, id string) error {
			revoked = id
			return errors.New("already dead") // must not keep the person signed in
		},
		Secure: func(*http.Request) bool { return true },
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ui/logout", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/ui/login" || revoked != "sess-1" {
		t.Errorf("got %d to %q, revoked %q", rec.Code, rec.Header().Get("Location"), revoked)
	}
	cleared := map[string]bool{}
	for _, c := range rec.Result().Cookies() {
		cleared[c.Name] = c.MaxAge < 0 && c.Value == "" && c.Path == "/" && c.Secure
	}
	for _, name := range []string{authsession.SessionCookieName, authsession.CSRFCookieName, authsession.UIMarkerCookieName, authsession.CapsCookieName, authsession.ChatCookieName} {
		if !cleared[name] {
			t.Errorf("cookie %s is not cleared", name)
		}
	}

	revoked = ""
	rec = httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/logout", nil))
	if rec.Code != http.StatusMethodNotAllowed || revoked != "" {
		t.Errorf("a GET answered %d and revoked %q; a link must not sign anybody out", rec.Code, revoked)
	}
}
