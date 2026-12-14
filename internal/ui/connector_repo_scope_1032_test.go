package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// GitHub #1032 (LLD 25 F5.4): a member changes the default repo scope of
// their own connector key on the account page; any other key is 404, and
// the editor is gone while companion.oauth is off.

func (a *accountRig673) setScope(keyID, scope string) *httptest.ResponseRecorder {
	a.t.Helper()
	form := url.Values{"key_id": {keyID}, "repo_scope": {scope}}
	req := httptest.NewRequest(http.MethodPost, "/account/connector-repo-scope", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	a.srv.MyAccountAction(rec, req)
	return rec
}

func TestAccount1032_AMemberChangesTheirConnectorKeysScope(t *testing.T) {
	a := newAccountRig673(t)
	k := a.key("p1", "sk-vornik-al7", "claude-connector")
	a.bind(k, "user_alice")
	if body := a.page(); !strings.Contains(body, `action="/ui/account/connector-repo-scope"`) || !strings.Contains(body, `value="`+k.ID+`"`) {
		t.Fatal("the account page shows no repo-scope editor for the member's connector key")
	}
	if rec := a.setScope(k.ID, "  github.com/acme/widgets  "); rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	got, _ := a.keys.GetByID(context.Background(), k.ID)
	if got.DefaultRepoScope != "github.com/acme/widgets" {
		t.Fatalf("stored scope %q", got.DefaultRepoScope)
	}
	var row bool
	for _, e := range a.audit.rows {
		if e.Action == "companion.key.repo_scope" && e.Target == k.ID && e.Principal == "session:user_alice" &&
			strings.Contains(e.After, "github.com/acme/widgets") && strings.HasPrefix(e.Before, "{") {
			row = true
		}
	}
	if !row {
		t.Fatalf("no companion.key.repo_scope audit row: %+v", a.audit.rows)
	}
	// Too long is refused and changes nothing.
	if rec := a.setScope(k.ID, strings.Repeat("x", 513)); !strings.Contains(rec.Header().Get("Location"), "Could+not+save") {
		t.Fatalf("an over-long scope was accepted: %q", rec.Header().Get("Location"))
	}
	if got, _ := a.keys.GetByID(context.Background(), k.ID); got.DefaultRepoScope != "github.com/acme/widgets" {
		t.Fatalf("a refused save changed the scope to %q", got.DefaultRepoScope)
	}
}

func TestAccount1032_AnotherMembersKeyAndANonConnectorKeyAre404(t *testing.T) {
	a := newAccountRig673(t)
	bobs := a.key("p1", "sk-vornik-bo3", "claude-connector")
	a.bind(bobs, "user_bob")
	plain := a.key("p1", "sk-vornik-al8", "claude-code")
	a.bind(plain, "user_alice")
	for _, k := range []string{bobs.ID, plain.ID, "akey_missing"} {
		if rec := a.setScope(k, "github.com/evil/x"); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", k, rec.Code)
		}
	}
	if got, _ := a.keys.GetByID(context.Background(), bobs.ID); got.DefaultRepoScope != "" {
		t.Fatalf("another member's key was changed to %q", got.DefaultRepoScope)
	}
}

func TestAccount1032_OffHidesTheEditorAndRefusesTheSave(t *testing.T) {
	a := newAccountRig673(t)
	k := a.key("p1", "sk-vornik-al9", "claude-connector")
	a.bind(k, "user_alice")
	a.on = false
	if strings.Contains(a.page(), "connector-repo-scope") {
		t.Fatal("the editor shows while companion.oauth is off")
	}
	if rec := a.setScope(k.ID, "github.com/acme/x"); rec.Code != http.StatusNotFound {
		t.Fatalf("save while off: %d", rec.Code)
	}
}

// The keys page: an admin sets a companion key's repo scope in this project;
// another project's key, a non-companion key and a non-admin are refused.
func TestProjectKeys1032_AnAdminSetsACompanionKeysScope(t *testing.T) {
	c := newOAuthConsole673(t)
	k := c.key("p1", "sk-vornik-rs1", "claude-code")
	if body := c.keysPage(http.MethodGet, nil, true).Body.String(); !strings.Contains(body, `name="action" value="repo-scope"`) {
		t.Fatal("the keys page shows no repo-scope editor for a companion key")
	}
	body := c.keysPage(http.MethodPost, url.Values{"action": {"repo-scope"}, "key_id": {k.ID}, "repo_scope": {"github.com/acme/api"}}, true).Body.String()
	if !strings.Contains(body, "now uses the repo scope github.com/acme/api") {
		t.Fatalf("no success notice: %s", body)
	}
	if got, _ := c.keys.GetByID(context.Background(), k.ID); got.DefaultRepoScope != "github.com/acme/api" {
		t.Fatalf("stored %q", got.DefaultRepoScope)
	}
	var audited bool
	for _, e := range c.audit.rows {
		audited = audited || (e.Action == "companion.key.repo_scope" && e.Target == k.ID)
	}
	if !audited {
		t.Fatal("no companion.key.repo_scope row")
	}
}

func TestProjectKeys1032_RefusesOtherProjectsPlainKeysAndNonAdmins(t *testing.T) {
	c := newOAuthConsole673(t)
	foreign := c.key("p2", "sk-vornik-rs2", "claude-code")
	plain := c.key("p1", "sk-vornik-rs3", "")
	own := c.key("p1", "sk-vornik-rs4", "claude-code")
	for _, k := range []string{foreign.ID, plain.ID} {
		body := c.keysPage(http.MethodPost, url.Values{"action": {"repo-scope"}, "key_id": {k}, "repo_scope": {"github.com/evil/x"}}, true).Body.String()
		if !strings.Contains(body, "companion key not found in this project") {
			t.Fatalf("%s was not refused: %s", k, body)
		}
	}
	if rec := c.keysPage(http.MethodPost, url.Values{"action": {"repo-scope"}, "key_id": {own.ID}, "repo_scope": {"github.com/evil/x"}}, false); rec.Code != http.StatusForbidden {
		t.Fatalf("a non-admin save: %d, want 403", rec.Code)
	}
	for _, k := range []string{foreign.ID, plain.ID, own.ID} {
		if got, _ := c.keys.GetByID(context.Background(), k); got.DefaultRepoScope != "" {
			t.Fatalf("%s changed to %q", k, got.DefaultRepoScope)
		}
	}
}
