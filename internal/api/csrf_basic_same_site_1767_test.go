package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/authsession"
)

// GitHub #1767 (found at: review): a page on a sibling subdomain or another
// port posted with the browser's saved Basic credentials, and no form token was
// asked, because the token belongs to a session. A session cookie the page
// planted, with the token made from it, must not help either.
func TestAuthMiddleware_CSRF_BasicSameSiteRefused_1767(t *testing.T) {
	var reached bool
	h := AuthMiddleware(AuthConfig{Enabled: true, StaticAPIKeys: map[string][]string{"key-real": nil}})(authMiddlewareTestHandler(&reached))
	for _, planted := range []string{"", "planted"} {
		req := newAuthRequest(t, "/api/v1/projects/proj-a/tasks")
		req.Method = http.MethodPost
		req.SetBasicAuth("api", "key-real")
		req.Header.Set("Sec-Fetch-Site", "same-site")
		req.Header.Set("Origin", "http://evil.example.com")
		if planted != "" {
			req.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: planted})
			req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken(planted))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || reached {
			t.Errorf("planted session %q: %d, handler reached %t; want 403", planted, rec.Code, reached)
		}
	}
}
