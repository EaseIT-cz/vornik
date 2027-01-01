package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
)

// GitHub #1032 (LLD 25 F5.4): the repo scope is chosen at consent. The
// first approval creates the connector key with the scope typed there
// (prefilled from member_default, which may be empty); a later approval
// shows the existing key's scope read-only and does not change it.
func TestOAuthConsent1032_TheScopeIsChosenWhenTheKeyIsCreated(t *testing.T) {
	e, _ := newEnterpriseEnv673(t)
	e.cfg.Companion.OAuth.MemberDefault.DefaultRepoScope = "github.com/acme/default"
	client := e.register()
	b := e.browser()
	b.cookies[authsession.SessionCookieName] = "tok-alice"
	b.cookies[authsession.CSRFCookieName] = authsession.CSRFToken("tok-alice")
	approve := func(scope string, wantEditable bool) string {
		flow := b.start(client)
		page := b.get(oauthConsentPath + "?flow=" + flow).Body.String()
		if editable := strings.Contains(page, `name="repo_scope"`); editable != wantEditable {
			t.Fatalf("repo scope editable = %v, want %v: %s", editable, wantEditable, page)
		}
		hash := entryHashField.FindStringSubmatch(page)[1] // #1108 item 7: the mint needs it
		q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "repo_scope": {scope}, "entry_hash": {hash}}, origin673))
		at, err := e.repo.ActiveOAuthAccessToken(context.Background(),
			auth.HashOAuthToken(decode673(t, e.exchange(client, q.Get("code")))["access_token"].(string)), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return at.KeyID
	}
	first := approve("  github.com/acme/chosen ", true)
	if k, _ := e.keys.GetByID(context.Background(), first); k.DefaultRepoScope != "github.com/acme/chosen" {
		t.Fatalf("new key's scope %q, want the one typed at consent", k.DefaultRepoScope)
	}
	// A second approval keeps the key and its scope, whatever is posted.
	flow := b.start(client)
	if page := b.get(oauthConsentPath + "?flow=" + flow).Body.String(); !strings.Contains(page, "github.com/acme/chosen") {
		t.Fatalf("the existing key's scope is not shown: %s", page)
	}
	b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "repo_scope": {"github.com/evil/x"}}, origin673)
	if k, _ := e.keys.GetByID(context.Background(), first); k.DefaultRepoScope != "github.com/acme/chosen" {
		t.Fatalf("a second consent changed the scope to %q", k.DefaultRepoScope)
	}
}

func TestOAuthConsent1032_ATooLongScopeIsRefused(t *testing.T) {
	e, ids := newEnterpriseEnv673(t)
	client := e.register()
	b := e.browser()
	b.cookies[authsession.SessionCookieName] = "tok-alice"
	b.cookies[authsession.CSRFCookieName] = authsession.CSRFToken("tok-alice")
	flow := b.start(client)
	rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "repo_scope": {strings.Repeat("x", 513)}}, origin673)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Fatalf("an over-long scope: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if len(ids.bound) != 0 {
		t.Fatalf("a key was created for a refused approval: %v", ids.bound)
	}
}
