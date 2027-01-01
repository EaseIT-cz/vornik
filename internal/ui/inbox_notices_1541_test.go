package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/brokergrants"
)

// Every code an inbox decision ends with has words, and every code in the
// toast table's callers exists there.
func TestInboxNotices1541_EveryCodeHasWords(t *testing.T) {
	codes := map[string]bool{"broker-actions-approved": true, "broker-actions-rejected": true}
	for verb := range brokergrants.Verbs {
		codes["standing-grant-"+verb] = true
	}
	call := regexp.MustCompile(`redirectInbox\(w, r, "([a-z-]+)"\)`)
	for _, f := range []string{"inbox_actions.go", "inbox_broker_actions.go", "inbox_broker_grants.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllStringSubmatch(string(b), -1) {
			codes[m[1]] = true
		}
	}
	if len(codes) < 12 {
		t.Fatalf("found only %d codes", len(codes))
	}
	for c := range codes {
		if inboxNotices[c].Text == "" {
			t.Errorf("%s: no page says what happened", c)
		}
	}
}

// GitHub #1541: an approval that was refused answered a card in the inbox with
// an empty 200, so the card went away as if the write had been approved.
func TestInbox1541_ARefusedDecisionIsTold(t *testing.T) {
	s := NewServer()
	r := httptest.NewRequest(http.MethodPost, "/ui/inbox/broker-action/a/approve", nil)
	r.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	s.redirectInbox(rec, r, "broker-action-not-approvable")
	if h := rec.Header().Get("HX-Trigger"); !strings.Contains(h, "Not approved: it changed") || !strings.Contains(h, `"bad":true`) {
		t.Errorf("in place: HX-Trigger = %q", h)
	}

	rec = httptest.NewRecorder()
	s.Inbox(rec, httptest.NewRequest(http.MethodGet, "/ui/inbox?notice=broker-action-not-approvable", nil))
	if b := rec.Body.String(); !strings.Contains(b, `id="action-notice" role="alert"`) || !strings.Contains(b, "Not approved: it changed") {
		t.Error("the inbox does not say that the approval was refused")
	}
	if n := inboxNotice(url.Values{"notice": {"broker-actions-approved"}, "n": {"3"}}); n.Text != "Approved: 3. They are carried out now." {
		t.Errorf("batch: %q", n.Text)
	}
	if n := inboxNotice(url.Values{"notice": {"your account is locked"}}); n.Text != "" {
		t.Errorf("a link put its own words on the page: %q", n.Text)
	}
}
