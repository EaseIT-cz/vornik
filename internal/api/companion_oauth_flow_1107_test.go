package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/authsession"
)

// GitHub #1107 (LLD 25, "Amendment 2026-12-13 (#1107)"): a real member's
// first connection (2026-12-13) ended on "This sign-in expired" although it
// had succeeded. A finished sign-in now says it finished, an expired one says
// why, a flow lives 30 minutes, and each step logs its age. Found at:
// production; tested here at the level found, the HTTP handlers.

// ageFlow moves a pending flow's start back by d.
func ageFlow1107(e *oauthEnv673, id string, d time.Duration) {
	e.s.oauthFlows.mu.Lock()
	defer e.s.oauthFlows.mu.Unlock()
	if fl := e.s.oauthFlows.m[id]; fl != nil {
		fl.Created = fl.Created.Add(-d)
	}
}

func countCodes1107(t *testing.T, e *oauthEnv673) int {
	t.Helper()
	var n int
	if err := e.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM companion_oauth_codes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// recordAudits1107 gives the server an audit store the test can read.
func recordAudits1107(e *oauthEnv673) *stubAdminAuditRepo {
	a := &stubAdminAuditRepo{}
	e.s.adminAuditRepo = a
	return a
}

func countAudit1107(a *stubAdminAuditRepo, action string) int {
	n := 0
	for _, r := range a.rows {
		if r.Action == action {
			n++
		}
	}
	return n
}

func readBody1107(t *testing.T, res *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func httptestRequest1107(method, target string) *http.Request {
	return httptest.NewRequest(method, target, nil)
}

// A finished sign-in asked again says it finished: the app is connected.
func TestOAuthFlow1107_ApprovedThenAskedAgainSaysConnected(t *testing.T) {
	e := newOAuthEnv673(t)
	audits := recordAudits1107(e)
	client := e.register()
	secret, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673))
	if n := countCodes1107(t, e); n != 1 {
		t.Fatalf("codes after approval = %d, want 1", n)
	}
	if countAudit1107(audits, "companion.oauth.approved") != 1 {
		t.Fatalf("approval audit rows = %d, want 1", countAudit1107(audits, "companion.oauth.approved"))
	}
	rowsBefore := len(audits.rows)

	for name, rec := range map[string]func() *http.Response{
		"GET": func() *http.Response { return b.get(oauthConsentPath + "?flow=" + flow).Result() },
		"POST": func() *http.Response {
			return b.post(url.Values{"flow": {flow}, "decision": {"approve"}}, origin673).Result()
		},
	} {
		res := rec()
		body := readBody1107(t, res)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, "This sign-in is finished: the app is connected.") {
			t.Errorf("%s after approval: %d %q, want 200 and the finished wording", name, res.StatusCode, body)
		}
		if res.Header.Get("Location") != "" {
			t.Errorf("%s after approval redirected to %q; a repeat issues nothing", name, res.Header.Get("Location"))
		}
	}
	if n := countCodes1107(t, e); n != 1 {
		t.Errorf("codes after the repeats = %d, want still 1", n)
	}
	if got := len(audits.rows); got != rowsBefore {
		t.Errorf("the repeats wrote audit rows (%d -> %d)", rowsBefore, got)
	}
}

func TestOAuthFlow1107_DeclinedThenAskedAgainSaysDeclined(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	b := e.browser()
	flow := b.start(client)
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"deny"}}, origin673))
	rec := b.post(url.Values{"flow": {flow}, "decision": {"deny"}}, origin673)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "You declined this sign-in.") {
		t.Fatalf("decline then repeat: %d %q", rec.Code, rec.Body.String())
	}
	if n := countCodes1107(t, e); n != 0 {
		t.Errorf("codes = %d, want 0", n)
	}
}

// A flow lives 30 minutes: one 29 minutes old still approves.
func TestOAuthFlow1107_AFlowLivesThirtyMinutes(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	secret, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)
	ageFlow1107(e, flow, 29*time.Minute)
	if q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673)); q.Get("code") == "" {
		t.Fatalf("a 29-minute-old flow did not approve: %v", q)
	}
}

// Past 30 minutes: Community (and a visitor with no session) gets the plain
// wording; an Enterprise member with a session is told to connect again.
func TestOAuthFlow1107_AnExpiredFlowSaysWhy(t *testing.T) {
	e := newOAuthEnv673(t)
	b := e.browser()
	flow := b.start(e.register())
	ageFlow1107(e, flow, 31*time.Minute)
	rec := b.get(oauthConsentPath + "?flow=" + flow)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "This sign-in expired after 30 minutes. Start again from the app.") {
		t.Fatalf("community expired: %d %q", rec.Code, rec.Body.String())
	}

	ee, _ := newEnterpriseEnv673(t)
	mb := ee.browser()
	mb.cookies[authsession.SessionCookieName] = "tok-alice"
	mflow := mb.start(ee.register())
	ageFlow1107(ee, mflow, 31*time.Minute)
	rec = mb.get(oauthConsentPath + "?flow=" + mflow)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "You are signed in to Vornik now: go back to the app and connect again.") {
		t.Fatalf("enterprise member expired: %d %q", rec.Code, rec.Body.String())
	}
}

// Both cookies a flow sets live as long as the flow.
func TestOAuthFlow1107_CookiesLiveAsLongAsTheFlow(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	b := e.browser()
	req := httptestRequest1107(http.MethodGet, authorizeURL673(client, "st-1"))
	res := b.send(req).Result()
	got := map[string]int{}
	for _, c := range res.Cookies() {
		got[c.Name] = c.MaxAge
	}
	if got[oauthFlowCookie] != 1800 {
		t.Errorf("flow cookie MaxAge = %d, want 1800", got[oauthFlowCookie])
	}
	flow := b.cookies[oauthFlowCookie]
	page := b.get(oauthConsentPath + "?flow=" + flow).Result()
	for _, c := range page.Cookies() {
		if c.Name == authsession.CSRFCookieName && c.MaxAge != 1800 {
			t.Errorf("consent CSRF cookie MaxAge = %d, want 1800", c.MaxAge)
		}
	}
}

// Each step logs its age and a hash prefix, never the flow id.
func TestOAuthFlow1107_StepsLogTheirAgeNotTheID(t *testing.T) {
	e := newOAuthEnv673(t)
	var logs bytes.Buffer
	e.s.logger = zerolog.New(&logs)
	client := e.register()
	secret, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673))
	b.post(url.Values{"flow": {flow}, "decision": {"approve"}}, origin673)
	out := logs.String()
	for _, ev := range []string{`"event":"flow_started"`, `"event":"flow_approved"`, `"event":"flow_repeat"`} {
		if !strings.Contains(out, ev) {
			t.Errorf("no %s line in %s", ev, out)
		}
	}
	if !strings.Contains(out, `"age_s":`) || !strings.Contains(out, `"flow":"`+flowLogID(flow)+`"`) {
		t.Errorf("log lines lack age_s or the hash prefix: %s", out)
	}
	if strings.Contains(out, flow) {
		t.Errorf("a log line carries the flow id: %s", out)
	}
}

// A device sign-in approved, then its consent posted again, points back to
// the terminal and records one decision (the device code moves to approved
// once; the token endpoint then issues once).
func TestOAuthFlow1107_ADeviceRepeatPointsToTheTerminal(t *testing.T) {
	e := newOAuthEnv673(t)
	pinned := time.Now().UTC()
	e.s.oauthDeviceNow = func() time.Time { return pinned }
	audits := recordAudits1107(e)
	client := registerDevice(e)
	device, user := startDevice(e, client)
	raw, _ := e.companionKey(nil)
	b := e.browser()
	_, flow := enterCode(b, user)
	b.get(oauthConsentPath + "?flow=" + flow)
	if done := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673); done.Code != http.StatusOK {
		t.Fatalf("approval: %d %q", done.Code, done.Body.String())
	}
	again := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673)
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), "This sign-in is finished. Return to your terminal.") {
		t.Fatalf("device repeat: %d %q", again.Code, again.Body.String())
	}
	if n := countAudit1107(audits, "companion.oauth.device_approved"); n != 1 {
		t.Errorf("device approvals recorded = %d, want 1", n)
	}
	if code, out := pollDevice(e, client, device); code != http.StatusOK || out["access_token"] == nil {
		t.Fatalf("token after approval: %d %v", code, out)
	}
}

// On POST, a tombstoned id is answered only after the same-origin and CSRF
// checks: without the token the request is refused, never told the outcome
// (code review 4cab F1).
func TestOAuthFlow1107_ATombstoneNeedsTheCSRFToken(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	secret, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673))
	delete(b.cookies, authsession.CSRFCookieName)
	rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}}, origin673)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "finished") {
		t.Fatalf("a token-less repeat: %d %q, want 403 and no outcome", rec.Code, rec.Body.String())
	}
	cross := e.browser()
	cross.cookies[authsession.CSRFCookieName] = b.cookies[authsession.CSRFCookieName]
	if rec := cross.post(url.Values{"flow": {flow}, "decision": {"approve"}}, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("a cross-site repeat: %d %q, want 403", rec.Code, rec.Body.String())
	}
}

// When the tombstone map is full, a finished flow's repeat reads as expired,
// the behaviour before #1107 (code review 4cab F2).
func TestOAuthFlow1107_AFullTombstoneMapFallsBackToExpired(t *testing.T) {
	e := newOAuthEnv673(t)
	now := time.Now().UTC()
	e.s.oauthFlows.mu.Lock()
	e.s.oauthFlows.done = map[string]oauthTombstone{}
	for i := 0; i < oauthFlowMax; i++ {
		e.s.oauthFlows.done[fmt.Sprintf("full-%d", i)] = oauthTombstone{approved: true, created: now}
	}
	e.s.oauthFlows.mu.Unlock()
	client := e.register()
	secret, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673))
	if _, ok := e.s.oauthFlows.tombstone(flow, time.Now().UTC()); ok {
		t.Fatal("a tombstone was recorded into a full map")
	}
	rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}}, origin673)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expired") {
		t.Fatalf("repeat with a full map: %d %q, want the expired answer", rec.Code, rec.Body.String())
	}
}
