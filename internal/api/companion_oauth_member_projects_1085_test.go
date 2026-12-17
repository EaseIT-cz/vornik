package api

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
)

// GitHub #1085 (LLD 25, amendment 2026-12-11): a member connects an app to a
// project of their own, listed in companion.oauth.member_projects.

func newMemberProjectsEnv1085(t *testing.T) *oauthEnv673 {
	e, _ := newEnterpriseEnv673(t)
	e.cfg.Companion.OAuth.MemberProjects = []config.CompanionOAuthMemberDefault{
		{Project: "proj-j", Workflows: []string{"companion-doc-review"}, BudgetUSD: 3, MemoryRead: true, MemoryWrite: true},
	}
	admin := member673("root", "proj-m")
	admin.Extra[auth.ExtraSessionRole] = auth.RoleAdmin
	WithServerSessionBackend(&sessions673{users: map[string]*auth.Identity{
		"tok-jane": member673("jane", "proj-m", "proj-j"), "tok-bob": member673("bob", "proj-other"),
		"tok-carl": member673("carl", "proj-m"),
		"tok-root": admin,
	}})(e.s)
	return e
}

var entryHashField = regexp.MustCompile(`name="entry_hash" value="([0-9a-f]+)"`)

// consent opens the consent page (for project, when set) and returns the
// flow, the page and the entry hash it carries.
func consent1085(t *testing.T, b *browser673, client, project string) (flow, body, hash string, code int) {
	t.Helper()
	flow = b.start(client)
	path := oauthConsentPath + "?flow=" + flow
	if project != "" {
		path += "&project=" + url.QueryEscape(project)
	}
	rec := b.get(path)
	if m := entryHashField.FindStringSubmatch(rec.Body.String()); m != nil {
		hash = m[1]
	}
	return flow, rec.Body.String(), hash, rec.Code
}

func signIn1085(b *browser673, token string) {
	b.cookies[authsession.SessionCookieName] = token
	b.cookies[authsession.CSRFCookieName] = "csrf-" + token + "-0123456789"
}

func TestOAuthMemberProjects1085_AMemberPicksTheirOwnProject(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")

	_, page, _, code := consent1085(t, b, client, "")
	if code != http.StatusOK || !strings.Contains(page, "proj-m") || !strings.Contains(page, "project=proj-j") {
		t.Fatalf("both projects must be offered, member_default first: %d\n%s", code, page)
	}
	flow, page, hash, code := consent1085(t, b, client, "proj-j")
	if code != http.StatusOK || !strings.Contains(page, "companion-doc-review") || hash == "" {
		t.Fatalf("the proj-j page must show its entry's rights and carry its hash: %d\n%s", code, page)
	}
	q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673))
	tok := e.exchange(client, q.Get("code"))
	at, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(decode673(t, tok)["access_token"].(string)), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	k, err := e.keys.GetByID(context.Background(), at.KeyID)
	if err != nil || k.ProjectID != "proj-j" || !k.MemoryWrite || k.BudgetCapUSD == nil || *k.BudgetCapUSD != 3 {
		t.Fatalf("the key must be minted in proj-j with its entry's rights: %+v %v", k, err)
	}
}

func TestOAuthMemberProjects1085_AProjectNotOfferedIsRefused(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	if _, _, _, code := consent1085(t, b, client, "proj-other"); code != http.StatusForbidden {
		t.Fatalf("a project not offered, on the page link: %d, want 403", code)
	}
	flow, _, hash, _ := consent1085(t, b, client, "")
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-other"}, "entry_hash": {hash}}, origin673); rec.Code != http.StatusForbidden {
		t.Fatalf("a forged project on approve: %d, want 403", rec.Code)
	}
	// An admin may use every project, but connects only where an entry exists.
	signIn1085(b, "tok-root")
	if _, _, _, code := consent1085(t, b, client, "proj-none"); code != http.StatusForbidden {
		t.Fatalf("an admin and a project with no entry: %d, want 403", code)
	}
}

func TestOAuthMemberProjects1085_AnEntryChangedOrRemovedBeforeApprovalMintsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*config.Config)
	}{
		{"changed", func(c *config.Config) { c.Companion.OAuth.MemberProjects[0].BudgetUSD = 50 }},
		{"removed", func(c *config.Config) { c.Companion.OAuth.MemberProjects = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newMemberProjectsEnv1085(t)
			client := e.register()
			b := e.browser()
			signIn1085(b, "tok-jane")
			flow, _, hash, _ := consent1085(t, b, client, "proj-j")
			tc.change(e.cfg)
			rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673)
			if rec.Code == http.StatusSeeOther || rec.Code == http.StatusFound {
				t.Fatalf("approval went through after the entry was %s", tc.name)
			}
			keys, _ := e.keys.ListByProject(context.Background(), "proj-j")
			mkeys, _ := e.keys.ListByProject(context.Background(), "proj-m")
			if len(keys)+len(mkeys) != 0 {
				t.Fatalf("a key was minted (proj-j %d, proj-m %d): never fall back to member_default", len(keys), len(mkeys))
			}
		})
	}
}

func TestOAuthMemberProjects1085_AnExistingKeyShowsItsOwnRights(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	flow, _, hash, _ := consent1085(t, b, client, "proj-j")
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673))
	// An admin narrows the entry; Jane's existing key keeps what it was minted with.
	e.cfg.Companion.OAuth.MemberProjects[0].Workflows = []string{"companion-research-gather"}
	_, page, _, code := consent1085(t, b, client, "proj-j")
	if code != http.StatusOK || !strings.Contains(page, "companion-doc-review") || strings.Contains(page, "companion-research-gather") {
		t.Fatalf("the page must show the existing key's rights, not the entry's:\n%s", page)
	}
}

func TestOAuthMemberProjects1085_MemberDefaultStaysRequired(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	e.cfg.Companion.OAuth.MemberDefault = nil
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	if _, _, _, code := consent1085(t, b, client, "proj-j"); code != http.StatusForbidden {
		t.Fatalf("member_default unset: %d, want 403 even with member_projects", code)
	}
}

// Membership decides what is offered: a member of proj-m only is not offered
// proj-j, neither as a link nor on approve.
func TestOAuthMemberProjects1085_OnlyTheMembersOwnProjectsAreOffered(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-carl")
	_, page, _, code := consent1085(t, b, client, "")
	if code != http.StatusOK || strings.Contains(page, "proj-j") {
		t.Fatalf("carl (proj-m only) must see proj-m alone: %d\n%s", code, page)
	}
	if _, _, _, code := consent1085(t, b, client, "proj-j"); code != http.StatusForbidden {
		t.Fatalf("carl picking proj-j: %d, want 403", code)
	}
	flow, _, _, _ := consent1085(t, b, client, "")
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}}, origin673); rec.Code != http.StatusForbidden {
		t.Fatalf("carl approving into proj-j: %d, want 403", rec.Code)
	}
}

// The device sign-in (vornikctl companion login) uses the same consent page:
// it offers the same projects, and a forged project on approve is refused.
func TestOAuthMemberProjects1085_ADeviceSignsInToTheMembersOwnProject(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := registerDevice(e)
	b := e.browser()
	signIn1085(b, "tok-jane")

	_, user := startDevice(e, client)
	_, flow := enterCode(b, user)
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-other"}}, origin673); rec.Code != http.StatusForbidden {
		t.Fatalf("a forged project on a device approval: %d, want 403", rec.Code)
	}

	device, user := startDevice(e, client)
	_, flow = enterCode(b, user)
	rec := b.get(oauthConsentPath + "?flow=" + flow + "&project=proj-j")
	m := entryHashField.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil || !strings.Contains(rec.Body.String(), "project=proj-m") {
		t.Fatalf("the device consent page must offer both projects and carry the hash: %d\n%s", rec.Code, rec.Body.String())
	}
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {m[1]}}, origin673); rec.Code != http.StatusOK {
		t.Fatalf("device approve: %d %s", rec.Code, rec.Body.String())
	}
	code, out := pollDevice(e, client, device)
	if code != http.StatusOK {
		t.Fatalf("token: %d %v", code, out)
	}
	at, _ := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(out["access_token"].(string)), time.Now())
	k, err := e.keys.GetByID(context.Background(), at.KeyID)
	if err != nil || k.ProjectID != "proj-j" {
		t.Fatalf("the device's key must be in proj-j: %+v %v", k, err)
	}
}

// Code review 90f9 let a form without entry_hash (the page shape before
// #1085) mint with the live entry's rights. GitHub #1108 item 7 (2026.12.3
// audit) reverses it: a mint needs the hash of the entry the page showed,
// so a form without one is refused and mints nothing. Every page since
// #1085 carries the hash, and a consent flow lives minutes, so no page from
// before an upgrade is still open.
func TestOAuthMemberProjects1108Item7_AFormWithoutAHashMintsNothing(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	flow, _, _, _ := consent1085(t, b, client, "proj-j")
	rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}}, origin673)
	if rec.Code != http.StatusConflict {
		t.Fatalf("a form without a hash: %d %s", rec.Code, rec.Body.String())
	}
	keys, err := e.keys.ListByProject(context.Background(), "proj-j")
	if err != nil || len(keys) != 0 {
		t.Fatalf("a form without a hash minted %d keys (%v)", len(keys), err)
	}
}

// Code review 90f9: removing a member from the project refuses even when
// they already hold a key there.
func TestOAuthMemberProjects1085_AnExistingKeyIsNotReusedOnceTheProjectIsGone(t *testing.T) {
	e := newMemberProjectsEnv1085(t)
	client := e.register()
	b := e.browser()
	signIn1085(b, "tok-jane")
	flow, _, hash, _ := consent1085(t, b, client, "proj-j")
	codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673))
	flow, _, hash, _ = consent1085(t, b, client, "proj-j")
	e.cfg.Companion.OAuth.MemberProjects = nil // the entry goes before approve
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "project": {"proj-j"}, "entry_hash": {hash}}, origin673); rec.Code == http.StatusSeeOther || rec.Code == http.StatusFound {
		t.Fatalf("an existing key was reused after its project's entry was removed")
	}
}
