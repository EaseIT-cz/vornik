package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// tokenFrom sends a token request from an address of its own, with a long User-Agent.
func (e *oauthEnv673) tokenFrom(addr string, v url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, oauthTokenPath, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", strings.Repeat("u", 4000))
	req.RemoteAddr = addr + ":4242"
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func countRows(rows []persistence.AdminAuditEntry, match func(persistence.AdminAuditEntry) bool) int {
	n := 0
	for _, r := range rows {
		if match(r) {
			n++
		}
	}
	return n
}

// GitHub #1725 (audit #1697): every refused token request wrote an admin-audit
// row, with the caller's own client id and User-Agent at full length, so anyone
// could fill a table that nothing sweeps. Found at: review.
func TestCompanionOAuth1725_AStrangerCannotFillTheAuditTable(t *testing.T) {
	e := newOAuthEnv673(t)
	audit := e.withAudit(e.repo)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Hour))

	const addrs, each = 60, 10
	for i := 0; i < addrs*each; i++ {
		v := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {fmt.Sprint("guess", i)}, "client_id": {strings.Repeat("x", 3000) + fmt.Sprint(i)}}
		if rec := e.tokenFrom(fmt.Sprintf("198.51.100.%d", i%addrs+1), v); rec.Code != http.StatusBadRequest {
			t.Fatalf("request %d: %d", i, rec.Code)
		}
	}
	// A real refusal in the middle of the flood: someone holds a code of this
	// server and not its verifier.
	bad := url.Values{"grant_type": {"authorization_code"}, "code": {raw}, "code_verifier": {verifier673 + "x"},
		"redirect_uri": {cb673}, "client_id": {client}, "resource": {resource673}}
	e.tokenFrom("203.0.113.9", bad)

	refused := func(a persistence.AdminAuditEntry) bool { return a.Action == "companion.oauth.refused" }
	proven := func(a persistence.AdminAuditEntry) bool { return refused(a) && a.Target == client }
	if n := countRows(audit.rows, proven); n != 1 {
		t.Errorf("the real refusal has %d rows, want 1: a flood must not hide it", n)
	}
	strangers := countRows(audit.rows, refused) - 1
	if strangers == 0 || strangers > oauthRefusalsPerAction {
		t.Errorf("SECURITY: %d requests with no credential wrote %d audit rows, want 1 to %d", addrs*each, strangers, oauthRefusalsPerAction)
	}
	for _, a := range audit.rows {
		if len(a.Target) > 128 || len(a.UserAgent) > 128 || len(a.Principal) > 160 {
			t.Fatalf("SECURITY: the caller chose the row's size: target %d, principal %d, User-Agent %d bytes", len(a.Target), len(a.Principal), len(a.UserAgent))
		}
	}

	// What has no row is counted, and nothing is lost between the two.
	e.s.writeCountedOAuthRefusals("companion.oauth.refused")
	last := audit.rows[len(audit.rows)-1]
	if want := fmt.Sprintf("%d more", addrs*each-strangers); last.Target != "companion.oauth.refused" || !strings.Contains(last.After, want) {
		t.Errorf("count row %+v, want one that says %q", last, want)
	}
	n := len(audit.rows)
	e.s.writeCountedOAuthRefusals("companion.oauth.refused")
	if len(audit.rows) != n {
		t.Error("a second count wrote a row about nothing")
	}
}

// One address cannot use up the rows of every other one.
func TestCompanionOAuth1725_OneAddressLeavesRoomForOthers(t *testing.T) {
	var l oauthRefusals
	now := time.Now()
	written := 0
	for i := 0; i < 1000; i++ {
		if row, _ := l.admit("a", fmt.Sprint(i), "one", false, now); row {
			written++
		}
	}
	if written != oauthRefusalsPerAddr {
		t.Errorf("one address wrote %d rows, want %d", written, oauthRefusalsPerAddr)
	}
	if row, _ := l.admit("a", "x", "two", false, now); !row {
		t.Error("a second address got no row")
	}
	if row, _ := l.admit("b", "x", "one", false, now); !row {
		t.Error("another action of the first address got no row")
	}
	if row, _ := l.admit("a", "x", "two", false, now.Add(oauthRefusalWindow)); !row {
		t.Error("a new window started without a row")
	}
}

// A code presented again and again is one row a window; the first use of it by
// someone else is another.
func TestCompanionOAuth1725_ARepeatIsCountedNotRepeated(t *testing.T) {
	e := newOAuthEnv673(t)
	audit := e.withAudit(e.repo)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Hour))
	bad := url.Values{"grant_type": {"authorization_code"}, "code": {raw}, "code_verifier": {verifier673 + "x"},
		"redirect_uri": {cb673}, "client_id": {client}, "resource": {resource673}}
	reuse := func(a persistence.AdminAuditEntry) bool { return a.Action == "companion.oauth.code_reuse" }
	for i := 0; i < 6; i++ {
		e.tokenFrom("203.0.113.9", bad)
	}
	e.tokenFrom("203.0.113.10", bad)
	if n := countRows(audit.rows, reuse); n != 2 {
		t.Errorf("%d rows for a code used again from two addresses, want 2", n)
	}
}
