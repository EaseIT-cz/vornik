package api

// GitHub #1112 (LLD 25, amendment 2026-12-15): an OAuth member entry with no
// workflows mints a memory-only key, an entry's tools list is stored on the
// key, and an entry that grants nothing mints nothing.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

func newHouseholdEnv1112(t *testing.T, entry config.CompanionOAuthMemberDefault) *oauthEnv673 {
	e := newMemberProjectsEnv1085(t)
	e.cfg.Companion.OAuth.MemberProjects = []config.CompanionOAuthMemberDefault{entry}
	return e
}

// approve1112 approves the household entry for jane and returns the stored
// key, read back from the repository.
func approve1112(t *testing.T, e *oauthEnv673) (*persistence.APIKey, string) {
	t.Helper()
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	flow, page, hash, code := consent1085(t, b, client, "proj-j")
	if code != http.StatusOK {
		t.Fatalf("consent page: %d\n%s", code, page)
	}
	q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673))
	tok := e.exchange(client, q.Get("code"))
	at, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(decode673(t, tok)["access_token"].(string)), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	k, err := e.keys.GetByID(context.Background(), at.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	return k, page
}

func TestOAuthMemberTools1112_NoWorkflowsMintsAMemoryOnlyKey(t *testing.T) {
	e := newHouseholdEnv1112(t, config.CompanionOAuthMemberDefault{Project: "proj-j", MemoryRead: true, MemoryWrite: true})
	k, page := approve1112(t, e)
	if !k.DelegateDisabled || k.AllowedTools != nil {
		t.Fatalf("an entry with no workflows mints a memory-only key with no tool list: %+v", k)
	}
	if !strings.Contains(page, "start no tasks") {
		t.Fatalf("the consent page must say the app starts no tasks:\n%s", page)
	}
}

func TestOAuthMemberTools1112_TheEntrysToolsAreStoredOnTheKey(t *testing.T) {
	e := newHouseholdEnv1112(t, config.CompanionOAuthMemberDefault{Project: "proj-j", MemoryRead: true, MemoryWrite: true,
		Tools: []string{"recall", "remember"}})
	k, page := approve1112(t, e)
	if strings.Join(k.AllowedTools, ",") != "recall,remember" || !k.DelegateDisabled {
		t.Fatalf("the key carries the entry's tools: %+v", k)
	}
	if !strings.Contains(page, "recall, remember") {
		t.Fatalf("the consent page must list the tools:\n%s", page)
	}
}

func TestOAuthMemberTools1112_AnEntryGrantingNothingMintsNothing(t *testing.T) {
	e := newHouseholdEnv1112(t, config.CompanionOAuthMemberDefault{Project: "proj-j"})
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	_, page, _, code := consent1085(t, b, client, "proj-j")
	if code != http.StatusForbidden || !strings.Contains(page, "grant nothing") {
		t.Fatalf("an entry that grants nothing: %d, want 403 naming it\n%s", code, page)
	}
}

// Changing tools alone between page and approve refuses: the entry hash is
// the JSON of the whole entry, so a new field is in it.
func TestOAuthMemberTools1112_ChangingToolsAloneBeforeApprovalMintsNothing(t *testing.T) {
	e := newHouseholdEnv1112(t, config.CompanionOAuthMemberDefault{Project: "proj-j", MemoryRead: true, Tools: []string{"recall"}})
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	flow, _, hash, _ := consent1085(t, b, client, "proj-j")
	e.cfg.Companion.OAuth.MemberProjects[0].Tools = []string{"recall", "memory_list"}
	rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673)
	if rec.Code == http.StatusSeeOther || rec.Code == http.StatusFound {
		t.Fatal("approval went through after the entry's tools changed")
	}
	if keys, _ := e.keys.ListByProject(context.Background(), "proj-j"); len(keys) != 0 {
		t.Fatalf("a key was minted: %d", len(keys))
	}
}

// An existing key minted before the change (no workflows, delegation on)
// shows that it may run any workflow, not nothing.
func TestOAuthMemberTools1112_AnOldUnrestrictedKeyShowsItRunsAnyWorkflow(t *testing.T) {
	got := memberDefaultRights(nil, false, nil, 0, true, false, false)
	if !strings.Contains(strings.Join(got, "|"), "run any workflow") {
		t.Fatalf("rights = %v", got)
	}
	got = memberDefaultRights(nil, true, []string{"recall"}, 0, true, false, false)
	joined := strings.Join(got, "|")
	if !strings.Contains(joined, "start no tasks") || !strings.Contains(joined, "use only these tools: recall") {
		t.Fatalf("rights = %v", got)
	}
}
