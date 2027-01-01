package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/authsession"
)

// GitHub #1707: a script on a sibling subdomain can WRITE a vornik_csrf cookie
// for the daemon's domain. The check compared the request with the first
// cookie of that name, and skipped when its value was empty, so a planted
// cookie forged any action of a signed-in user.

const session1707 = "live-session"

// post1707 is a form POST from origin with the cookies in the order the
// browser sends them.
func post1707(t *testing.T, scheme, site, token string, cookies ...string) *http.Request {
	t.Helper()
	form := url.Values{"reason": {"x"}}.Encode()
	if token != "" {
		form = "vornik_csrf=" + url.QueryEscape(token) + "&" + form
	}
	r := httptest.NewRequest(http.MethodPost, scheme+"://vornik.example.com/ui/tasks/t1/pause", strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if site != "" {
		r.Header.Set("Sec-Fetch-Site", site)
	}
	r.Header.Set("Cookie", strings.Join(cookies, "; "))
	return r
}

// serve1707 runs one request through the real middleware and returns the
// status and the vornik_csrf cookies it set.
func serve1707(t *testing.T, r *http.Request) (int, []*http.Cookie) {
	t.Helper()
	sb := &stubSessionBackend{token: session1707, projects: []string{"proj-a"}, role: "admin", sessID: "s1", userID: "u1"}
	h := AuthMiddleware(sessionCfg(sb))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var set []*http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == authsession.CSRFCookieName {
			set = append(set, c)
		}
	}
	return rec.Code, set
}

func TestCSRF1707_APlantedCookieForgesNothing(t *testing.T) {
	sess := "vornik_session=" + session1707
	genuine := "vornik_csrf=" + authsession.CSRFToken(session1707)
	for name, r := range map[string]*http.Request{
		"planted first":           post1707(t, "https", "same-site", "X", "vornik_csrf=X", sess, genuine),
		"planted last":            post1707(t, "https", "same-site", "X", sess, genuine, "vornik_csrf=X"),
		"planted alone":           post1707(t, "https", "same-site", "X", "vornik_csrf=X", sess),
		"planted empty, no token": post1707(t, "https", "same-site", "", "vornik_csrf=", sess, genuine),
		"no cookie, no token":     post1707(t, "https", "same-site", "", sess),
		"another session's token": post1707(t, "https", "same-site", authsession.CSRFToken("attacker-session"), "vornik_csrf="+authsession.CSRFToken("attacker-session"), sess),
	} {
		if code, _ := serve1707(t, r); code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, code)
		}
	}

	// A planted session cookie, sent first, with its own right token: the
	// request must not run as the victim, whose session cookie comes second.
	attacker := authsession.CSRFToken("attacker-session")
	if code, _ := serve1707(t, post1707(t, "https", "same-site", attacker, "vornik_session=attacker-session", sess, genuine)); code != http.StatusUnauthorized {
		t.Errorf("planted session: status %d, want 401 (the planted session is dead)", code)
	}
}

// The console itself, over https and over plain http on a LAN address, where a
// browser sends no Sec-Fetch-Site and drops a Secure cookie.
func TestCSRF1707_TheConsoleStillPosts(t *testing.T) {
	tok := authsession.CSRFToken(session1707)
	sess := "vornik_session=" + session1707
	if code, _ := serve1707(t, post1707(t, "https", "same-origin", tok, sess, "vornik_csrf="+tok)); code != http.StatusOK {
		t.Errorf("https: %d", code)
	}
	lan := post1707(t, "http", "", tok, sess, "vornik_csrf="+tok)
	lan.Host = "192.0.2.10:8080"
	lan.Header.Set("Origin", "http://192.0.2.10:8080")
	if code, _ := serve1707(t, lan); code != http.StatusOK {
		t.Errorf("plain http: %d", code)
	}
}

// A session signed in before the upgrade holds a random token, an older one
// none. A page load gives the browser the right one; a page that was open
// during the upgrade gets it with its one refusal.
func TestCSRF1707_AnOlderSessionIsHealed(t *testing.T) {
	want := authsession.CSRFToken(session1707)
	sess := "vornik_session=" + session1707
	page := func(scheme, path string, cookies ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, scheme+"://vornik.example.com"+path, nil)
		r.Header.Set("Accept", "text/html,*/*")
		r.Header.Set("Cookie", strings.Join(cookies, "; "))
		return r
	}
	for name, tc := range map[string]struct {
		r      *http.Request
		status int
		healed bool
	}{
		"page, old token":                  {page("https", "/ui/tasks", sess, "vornik_csrf=old"), 200, true},
		"page over http":                   {page("http", "/ui/tasks", sess, "vornik_csrf=old"), 200, true},
		"page, no token":                   {page("https", "/ui/tasks", sess), 200, true},
		"sign-in page, dead login":         {page("https", "/ui/login", sess, "vornik_csrf=old"), 200, true},
		"open page's first click":          {post1707(t, "https", "same-origin", "old", sess, "vornik_csrf=old"), 403, true},
		"page, right token":                {page("https", "/ui/tasks", sess, "vornik_csrf="+want), 200, false},
		"right token behind a planted one": {page("https", "/ui/tasks", "vornik_csrf=X", sess, "vornik_csrf="+want), 200, false},
		"no session":                       {page("https", "/ui/login", "vornik_csrf=old"), 200, false},
		"static file":                      {page("https", "/ui/static/x.js", sess, "vornik_csrf=old"), 200, false},
	} {
		code, set := serve1707(t, tc.r)
		if code != tc.status {
			t.Errorf("%s: status %d, want %d", name, code, tc.status)
		}
		if !tc.healed {
			if len(set) != 0 {
				t.Errorf("%s: set %v, want no cookie", name, set)
			}
			continue
		}
		if len(set) != 1 || set[0].Value != want || set[0].HttpOnly || set[0].Path != "/" || set[0].Domain != "" {
			t.Errorf("%s: set %v, want the session's token, readable, host-only", name, set)
			continue
		}
		if set[0].Secure != (tc.r.URL.Scheme == "https") {
			t.Errorf("%s: Secure = %v; a Secure cookie is dropped over plain http", name, set[0].Secure)
		}
	}
}

// The connect-an-app approval has the same attack: with the member's session
// attached and a planted cookie, a sibling page could approve its own app.
func TestCSRF1707_ASiblingPageCannotApproveAnApp(t *testing.T) {
	sitePost := func(b *browser673, site string, v url.Values, token string) int {
		r := httptest.NewRequest(http.MethodPost, oauthConsentPath, strings.NewReader("vornik_csrf="+token+"&"+v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", site)
		return b.send(r).Code
	}
	e, _ := newEnterpriseEnv673(t)
	member := e.browser()
	member.cookies[authsession.SessionCookieName] = "tok-alice"
	flow := member.start(e.register())
	member.cookies[authsession.CSRFCookieName] = "planted"
	for _, site := range []string{"same-site", "same-origin"} {
		if code := sitePost(member, site, url.Values{"flow": {flow}, "decision": {"approve"}}, "planted"); code != http.StatusForbidden {
			t.Errorf("member, %s, planted token: %d, want 403", site, code)
		}
	}

	c := newOAuthEnv673(t)
	secret, _ := c.companionKey(nil)
	visitor := c.browser()
	flow = visitor.start(c.register())
	visitor.cookies[authsession.CSRFCookieName] = "planted"
	form := url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}
	if code := sitePost(visitor, "same-site", form, "planted"); code != http.StatusForbidden {
		t.Errorf("visitor without a session, same-site: %d, want 403", code)
	}
	if code := sitePost(visitor, "same-origin", form, "planted"); code >= 400 {
		t.Errorf("visitor's own page: %d, want the redirect to the app", code)
	}
}
