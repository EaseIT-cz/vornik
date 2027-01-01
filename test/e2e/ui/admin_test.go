//go:build e2e_ui

package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/test/e2e/testbed"
)

// A key works from the moment it is shown until it is revoked.
func TestAdminKeys(t *testing.T) {
	b := journey(t, testbed.Administrator, desktop)
	keys := "/ui/projects/" + testbed.Shop + "/keys"
	b.visit(keys)
	b.fill("#keyName", "label printer")
	b.click(`//form[input[@name="action" and @value="create"]]//button`)
	b.sees("copy it now")
	secret := js[string](b, `[...document.querySelectorAll('main code')].map(c => c.innerText.trim()).find(s => s.startsWith('sk-vornik-')) || ''`)
	works := func() int {
		status, _ := b.w.CallAs(t, secret, "GET", "/api/v1/projects/"+testbed.Shop+"/tasks", nil, nil)
		return status
	}
	if s := works(); s != 200 {
		t.Fatalf("the key the page showed: HTTP %d", s)
	}
	b.visit(keys)
	if strings.Contains(js[string](b, `document.documentElement.outerHTML`), secret) {
		t.Error("the key is shown a second time")
	}
	b.click(`//tr[contains(., "label printer")]//form[input[@name="action" and @value="revoke"]]//button`)
	testbed.Until(t, "the revoked key to be refused", 30*time.Second, func() string {
		if s := works(); s != 401 {
			return fmt.Sprint("HTTP ", s)
		}
		return ""
	})
}

// The health page is an administrator's, and only an administrator's.
func TestAdminHealth(t *testing.T) {
	b := journey(t, testbed.Administrator, desktop)
	b.visit("/ui/admin/health")
	b.sees("watchdog")
	other := journey(t, testbed.Viewer, desktop)
	other.expect(`^HTTP 40[134]: /ui/admin/health`)
	other.visit("/ui/admin/health")
	if text := js[string](other, `document.body.innerText`); strings.Contains(strings.ToLower(text), "watchdog") {
		t.Error("a person with viewing rights reads the administrator's health page")
	}
}

// TestAdminMCPServersThatNeedASignIn: found by the operator on the live console,
// 2026-12-26 (GitHub #1493). Reconnect and Disconnect lay on the name and the
// status of a server with a sign-in. No server of the example data has one, so
// the page sweep never saw a row with four buttons.
func TestAdminMCPServersThatNeedASignIn(t *testing.T) {
	w := testbed.Start(t, testbed.Options{Config: func(yaml string) string {
		// Nothing listens there: the row then also holds the longest status and an error.
		return strings.Replace(yaml, "mcp:\n  servers: []", `mcp:
  servers:
    - {name: signed-in-tracker, transport: streamable-http, url: "http://127.0.0.1:1/v1/mcp", auth: {mode: oauth}}
    - {name: not-signed-in-calendar, transport: streamable-http, url: "http://127.0.0.1:1/v1/mcp", auth: {mode: oauth}}
    - {name: open-library, transport: streamable-http, url: "http://127.0.0.1:1/v1/mcp"}`, 1)
	}})
	err := sqlite.NewMCPOAuthTokenRepository(w.DB(t)).Upsert(context.Background(), &persistence.MCPOAuthToken{
		ServerName: "signed-in-tracker", Resource: "http://127.0.0.1:1/v1/mcp", ClientID: "example", AccessToken: "example",
		ConnectedBy: "someone@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Stop()
	w.StartAgain(t) // the start seals a grant that was stored in the open; the page shows no other
	const page = "/ui/admin/control-plane?section=mcp"
	b := open(t, w, w.SignIn(t, testbed.Administrator, testbed.Shop), phone)
	b.visit(page)
	for _, s := range []string{"signed-in-tracker", "not-signed-in-calendar", "open-library", "Reconnect", "Disconnect", "Use in a project"} {
		b.sees(s)
	}
	for _, f := range b.phoneFaults(page) {
		t.Error(f)
	}
	// Between a phone and a full window the menu takes its part of the width.
	for _, width := range []int64{768, 1024, 1280} {
		b.hold(held{width: width, height: 800, text: 100})
		for _, f := range js[[]string](b, fmt.Sprintf("(%s)(false)", phoneCheck)) {
			t.Errorf("%d wide: %s", width, f)
		}
	}
}
