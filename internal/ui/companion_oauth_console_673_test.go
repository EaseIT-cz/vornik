package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #673 slice 4b2 (LLD 25): the console lists a project's companion
// OAuth grants and revokes one, on the project keys page.

type oauthConsole673 struct {
	t     *testing.T
	srv   *Server
	keys  *sqlite.APIKeyRepository
	oauth *sqlite.CompanionOAuthRepository
	audit *recordingAudit623
	on    bool
}

func newOAuthConsole673(t *testing.T) *oauthConsole673 {
	t.Helper()
	db := sqlitetest.File(t, "console673.db")
	c := &oauthConsole673{t: t, keys: sqlite.NewAPIKeyRepository(db.DB), oauth: sqlite.NewCompanionOAuthRepository(db.DB),
		audit: &recordingAudit623{}, on: true}
	c.srv = NewServer(WithAPIKeyRepository(c.keys), WithAdminAuditRepository(c.audit),
		WithCompanionOAuth(c.oauth, func() bool { return c.on }))
	return c
}

func (c *oauthConsole673) key(project, prefix, kind string) *persistence.APIKey {
	c.t.Helper()
	k := &persistence.APIKey{ID: persistence.GenerateID("akey"), ProjectID: project, Name: "k-" + prefix, KeyHash: persistence.GenerateID("h"),
		KeyPrefix: prefix, ClientKind: kind, SessionLabel: "label-" + prefix, CreatedAt: time.Now()}
	if err := c.keys.Create(context.Background(), k); err != nil {
		c.t.Fatal(err)
	}
	return k
}

// grant gives a new client named name a live refresh token for k.
func (c *oauthConsole673) grant(k *persistence.APIKey, name string) string {
	c.t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	id := "oac_" + persistence.GenerateID("c")
	if err := c.oauth.CreateOAuthClient(ctx, persistence.OAuthClient{ID: id, Name: name, RedirectURIs: []string{"https://claude.ai/cb"}, CreatedAt: now}); err != nil {
		c.t.Fatal(err)
	}
	if err := c.oauth.CreateOAuthToken(ctx, persistence.OAuthToken{ID: persistence.GenerateID("oat"), Kind: persistence.OAuthTokenRefresh,
		TokenHash: auth.HashOAuthToken(persistence.GenerateID("raw")), ClientID: id, KeyID: k.ID, Resource: "https://v.example/api/v1/mcp/companion",
		FamilyID: persistence.GenerateID("fam"), FamilyStartedAt: now, ExpiresAt: now.Add(24 * time.Hour), CreatedAt: now}); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *oauthConsole673) live(k *persistence.APIKey) []string {
	c.t.Helper()
	gs, err := c.oauth.OAuthGrantsForKey(context.Background(), k.ID, time.Now().UTC())
	if err != nil {
		c.t.Fatal(err)
	}
	var ids []string
	for _, g := range gs {
		ids = append(ids, g.ClientID)
	}
	return ids
}

func (c *oauthConsole673) keysPage(method string, form url.Values, asAdmin bool) *httptest.ResponseRecorder {
	const project = "p1"
	c.t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, "/projects/"+project+"/keys", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, "/projects/"+project+"/keys", nil)
	}
	if asAdmin {
		req = withAdminUI(req)
	}
	rec := httptest.NewRecorder()
	c.srv.ProjectKeys(rec, req, project)
	return rec
}

func TestProjectKeys673_ListsTheProjectsGrantsOnly(t *testing.T) {
	c := newOAuthConsole673(t)
	c.grant(c.key("p1", "sk-vornik-p1a", "claude-connector"), "Claude for Team")
	c.grant(c.key("p2", "sk-vornik-p2a", "claude-connector"), "Other Project App")

	body := c.keysPage(http.MethodGet, nil, true).Body.String()
	if !strings.Contains(body, "Claude for Team") {
		t.Fatal("the project's grant is not listed")
	}
	if strings.Contains(body, "Other Project App") {
		t.Fatal("another project's grant is listed")
	}
}

func TestProjectKeys673_RevokeOneClientAudited(t *testing.T) {
	c := newOAuthConsole673(t)
	k := c.key("p1", "sk-vornik-p1b", "claude-connector")
	keep, gone := c.grant(k, "Keep"), c.grant(k, "Gone")

	rec := c.keysPage(http.MethodPost, url.Values{"action": {"oauth-revoke"}, "key_id": {k.ID}, "client_id": {gone}}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body.String())
	}
	if got := c.live(k); len(got) != 1 || got[0] != keep {
		t.Fatalf("live clients after revoke = %v, want only %s", got, keep)
	}
	var row *persistence.AdminAuditEntry
	for i := range c.audit.rows {
		if c.audit.rows[i].Action == "companion.oauth.revoked" {
			row = &c.audit.rows[i]
		}
	}
	if row == nil || row.Target != gone || row.Source != "ui" || row.Principal != adminPrincipal(withAdminUI(httptest.NewRequest("GET", "/", nil))) {
		t.Fatalf("audit row = %+v", row)
	}
}

// Mutation-checked: dropping the project check in the oauth-revoke action
// makes this revoke another project's client.
func TestProjectKeys673_AnotherProjectsKeyIsRefused(t *testing.T) {
	c := newOAuthConsole673(t)
	foreign := c.key("p2", "sk-vornik-p2b", "claude-connector")
	cid := c.grant(foreign, "Foreign")

	body := c.keysPage(http.MethodPost, url.Values{"action": {"oauth-revoke"}, "key_id": {foreign.ID}, "client_id": {cid}}, true).Body.String()
	if got := c.live(foreign); len(got) != 1 {
		t.Fatalf("another project's client was revoked through p1's page")
	}
	if !strings.Contains(body, "key not found in this project") {
		t.Fatal("the refusal is not said on the page")
	}
}

func TestProjectKeys673_ACallerWhoMayNotMutateIsRefused(t *testing.T) {
	c := newOAuthConsole673(t)
	k := c.key("p1", "sk-vornik-p1c", "claude-connector")
	cid := c.grant(k, "Kept")

	rec := c.keysPage(http.MethodPost, url.Values{"action": {"oauth-revoke"}, "key_id": {k.ID}, "client_id": {cid}}, false)
	if rec.Code != http.StatusForbidden || len(c.live(k)) != 1 {
		t.Fatalf("a non-admin revoke: %d, live %v; want 403 and the client kept", rec.Code, c.live(k))
	}
}

func TestProjectKeys673_OffHidesTheSectionAndRefusesTheRevoke(t *testing.T) {
	c := newOAuthConsole673(t)
	k := c.key("p1", "sk-vornik-p1d", "claude-connector")
	cid := c.grant(k, "Hidden App")
	c.on = false

	if body := c.keysPage(http.MethodGet, nil, true).Body.String(); strings.Contains(body, "Hidden App") || strings.Contains(body, "Connected apps") {
		t.Fatal("the Connected apps section shows while the feature is off")
	}
	rec := c.keysPage(http.MethodPost, url.Values{"action": {"oauth-revoke"}, "key_id": {k.ID}, "client_id": {cid}}, true)
	if rec.Code != http.StatusNotFound || len(c.live(k)) != 1 {
		t.Fatalf("revoke while off: %d, live %v; want 404 and the client kept", rec.Code, c.live(k))
	}
}

// The account page (Enterprise): a signed-in user's Connected apps.

type accountRig673 struct {
	*oauthConsole673
	ids  *sqlite.IdentityRepository
	user string
}

func newAccountRig673(t *testing.T) *accountRig673 {
	t.Helper()
	db := sqlitetest.File(t, "account673.db")
	c := &oauthConsole673{t: t, keys: sqlite.NewAPIKeyRepository(db.DB), oauth: sqlite.NewCompanionOAuthRepository(db.DB),
		audit: &recordingAudit623{}, on: true}
	a := &accountRig673{oauthConsole673: c, ids: sqlite.NewIdentityRepository(db.DB), user: "user_alice"}
	for _, u := range []string{"user_alice", "user_bob"} {
		if err := a.ids.CreateUser(context.Background(), &persistence.User{ID: u, DisplayName: u, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	c.srv = NewServer(WithAPIKeyRepository(c.keys), WithAdminAuditRepository(c.audit),
		WithCompanionOAuth(c.oauth, func() bool { return c.on }),
		WithSessionUserResolver(func(*http.Request) string { return a.user }),
		WithAccountsService(authz.NewAccounts(a.ids, c.audit).WithAPIKeys(c.keys)))
	return a
}

// bind makes userID the owner of k, as slice 3b's approval does.
func (a *accountRig673) bind(k *persistence.APIKey, userID string) {
	a.t.Helper()
	if ok, err := a.ids.BindIdentity(context.Background(), &persistence.UserIdentity{ID: persistence.GenerateID("uid"), UserID: userID,
		Channel: "api_key", ExternalID: k.ID, Display: k.KeyPrefix, CreatedAt: time.Now()}); err != nil || !ok {
		a.t.Fatalf("bind: %v %v", ok, err)
	}
}

func (a *accountRig673) page() string {
	a.t.Helper()
	rec := httptest.NewRecorder()
	a.srv.MyAccount(rec, httptest.NewRequest(http.MethodGet, "/account", nil))
	return rec.Body.String()
}

func (a *accountRig673) revoke(k *persistence.APIKey, client string) *httptest.ResponseRecorder {
	a.t.Helper()
	form := url.Values{"key_id": {k.ID}, "client_id": {client}}
	req := httptest.NewRequest(http.MethodPost, "/account/oauth-revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "198.51.100.50:4444"
	rec := httptest.NewRecorder()
	a.srv.MyAccountAction(rec, req)
	return rec
}

func (a *accountRig673) refusals() []persistence.AdminAuditEntry {
	var out []persistence.AdminAuditEntry
	for _, e := range a.audit.rows {
		if e.Action == "companion.oauth.revoke_refused" {
			out = append(out, e)
		}
	}
	return out
}

func TestAccount673_ListsOnlyTheUsersLiveConnectorGrants(t *testing.T) {
	a := newAccountRig673(t)
	mine := a.key("p1", "sk-vornik-al1", "claude-connector")
	a.bind(mine, "user_alice")
	a.grant(mine, "Alice Claude")
	bobs := a.key("p1", "sk-vornik-bo1", "claude-connector")
	a.bind(bobs, "user_bob")
	a.grant(bobs, "Bob Claude")
	plain := a.key("p1", "sk-vornik-al2", "claude-code")
	a.bind(plain, "user_alice")
	a.grant(plain, "Plain Key App")
	gone := a.key("p1", "sk-vornik-al3", "claude-connector")
	a.bind(gone, "user_alice")
	a.grant(gone, "Revoked Key App")
	if err := a.keys.Revoke(context.Background(), gone.ID); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	expired := &persistence.APIKey{ID: persistence.GenerateID("akey"), ProjectID: "p1", Name: "exp", KeyHash: persistence.GenerateID("h"),
		KeyPrefix: "sk-vornik-al4", ClientKind: "claude-connector", CreatedAt: time.Now().Add(-2 * time.Hour), ExpiresAt: &past}
	if err := a.keys.Create(context.Background(), expired); err != nil {
		t.Fatal(err)
	}
	a.bind(expired, "user_alice")
	a.grant(expired, "Expired Key App")

	body := a.page()
	if !strings.Contains(body, "Alice Claude") {
		t.Fatal("the user's connected app is not listed")
	}
	for _, not := range []string{"Bob Claude", "Plain Key App", "Revoked Key App", "Expired Key App"} {
		if strings.Contains(body, not) {
			t.Fatalf("%q is listed on Alice's Connected apps", not)
		}
	}
}

func TestAccount673_RevokesTheUsersOwnClient(t *testing.T) {
	a := newAccountRig673(t)
	k := a.key("p1", "sk-vornik-al5", "claude-connector")
	a.bind(k, "user_alice")
	keep, gone := a.grant(k, "Keep"), a.grant(k, "Gone")

	if rec := a.revoke(k, gone); rec.Code != http.StatusSeeOther {
		t.Fatalf("own revoke: %d %s", rec.Code, rec.Body.String())
	}
	if got := a.live(k); len(got) != 1 || got[0] != keep {
		t.Fatalf("live after revoke = %v", got)
	}
	var row *persistence.AdminAuditEntry
	for i := range a.audit.rows {
		if a.audit.rows[i].Action == "companion.oauth.revoked" {
			row = &a.audit.rows[i]
		}
	}
	if row == nil || row.Principal != "console:user_alice" || row.Source != "ui" || row.Target != gone {
		t.Fatalf("audit row = %+v", row)
	}
	if rec := a.revoke(k, "oac_made_up"); rec.Code != http.StatusSeeOther || len(a.refusals()) != 0 {
		t.Fatalf("a made-up client on her own key: %d, refusals %d; want a no-op", rec.Code, len(a.refusals()))
	}
}

// Mutation-checked: dropping the ownership check lets Alice revoke Bob's app.
func TestAccount673_AnotherUsersKeyAndANonConnectorKeyAre404(t *testing.T) {
	a := newAccountRig673(t)
	bobs := a.key("p1", "sk-vornik-bo2", "claude-connector")
	a.bind(bobs, "user_bob")
	bc := a.grant(bobs, "Bob Claude")
	plain := a.key("p1", "sk-vornik-al6", "claude-code")
	a.bind(plain, "user_alice")
	pc := a.grant(plain, "Plain")

	for _, tc := range []struct {
		k *persistence.APIKey
		c string
	}{{bobs, bc}, {plain, pc}} {
		if rec := a.revoke(tc.k, tc.c); rec.Code != http.StatusNotFound {
			t.Fatalf("revoke of %s: %d, want 404", tc.k.KeyPrefix, rec.Code)
		}
		if len(a.live(tc.k)) != 1 {
			t.Fatalf("%s's client was revoked", tc.k.KeyPrefix)
		}
	}
	refused := a.refusals()
	if len(refused) != 2 || refused[0].Principal != "console:user_alice" || refused[0].Target != bc || refused[0].IP != "198.51.100.50" ||
		strings.Contains(strings.ToLower(refused[0].After), "token") {
		t.Fatalf("refusal rows = %+v", refused)
	}
}

func TestAccount673_OffHidesThePanelAndRefusesTheRevoke(t *testing.T) {
	a := newAccountRig673(t)
	k := a.key("p1", "sk-vornik-al7", "claude-connector")
	a.bind(k, "user_alice")
	cid := a.grant(k, "Hidden Claude")
	a.on = false

	if body := a.page(); strings.Contains(body, "Hidden Claude") || strings.Contains(body, "Connected apps") {
		t.Fatal("the panel shows while the feature is off")
	}
	if rec := a.revoke(k, cid); rec.Code != http.StatusNotFound || len(a.live(k)) != 1 {
		t.Fatalf("revoke while off: %d, live %v", rec.Code, a.live(k))
	}
}

// The admin key inventory: every grant, read-only.

// failingOAuth673 fails the grant query for one key.
type failingOAuth673 struct {
	persistence.CompanionOAuthRepository
	failKey string
}

func (f failingOAuth673) OAuthGrantsForKey(ctx context.Context, keyID string, now time.Time) ([]persistence.OAuthGrant, error) {
	if keyID == f.failKey {
		return nil, errors.New("boom")
	}
	return f.CompanionOAuthRepository.OAuthGrantsForKey(ctx, keyID, now)
}

func (c *oauthConsole673) adminPage(projects ...string) string {
	c.t.Helper()
	reg := registry.New()
	ps := map[string]*registry.Project{}
	for _, p := range projects {
		ps[p] = &registry.Project{ID: p}
	}
	registry.SeedForTest(reg, ps)
	WithProjectRegistry(reg)(c.srv)
	rec := httptest.NewRecorder()
	c.srv.adminRouter(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/admin/keys", nil)))
	if rec.Code != http.StatusOK {
		c.t.Fatalf("admin keys: %d", rec.Code)
	}
	return rec.Body.String()
}

func TestAdminKeys673_EveryProjectsGrantsReadOnly(t *testing.T) {
	c := newOAuthConsole673(t)
	c.grant(c.key("alpha", "sk-vornik-a01", "claude-connector"), "Alpha Claude")
	c.grant(c.key("beta", "sk-vornik-b01", "claude-code"), "Beta Claude")

	body := c.adminPage("alpha", "beta")
	for _, want := range []string{"Connected apps", "Alpha Claude", "Beta Claude", `href="/ui/projects/alpha/keys"`, "2 companion keys examined"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin page lacks %q", want)
		}
	}
	if strings.Contains(body, "oauth-revoke") {
		t.Fatal("the admin page carries a revoke form; it is read-only")
	}
}

func TestAdminKeys673_TheCapAndAFailingKeyAreSaid(t *testing.T) {
	c := newOAuthConsole673(t)
	bad := c.key("alpha", "sk-vornik-a02", "claude-connector")
	c.grant(bad, "Unreadable")
	c.grant(c.key("alpha", "sk-vornik-a03", "claude-connector"), "Readable")
	c.srv.companionOAuth = failingOAuth673{CompanionOAuthRepository: c.oauth, failKey: bad.ID}

	body := c.adminPage("alpha")
	if !strings.Contains(body, "incomplete") || !strings.Contains(body, "1 key could not be read") {
		t.Fatal("a failing key's query is not reported")
	}

	old := adminOAuthKeyCap
	adminOAuthKeyCap = 1
	t.Cleanup(func() { adminOAuthKeyCap = old })
	if body := c.adminPage("alpha"); !strings.Contains(body, "stopped at 1 key") {
		t.Fatal("the cap is not reported")
	}
}

func TestAdminKeys673_OffHidesTheSection(t *testing.T) {
	c := newOAuthConsole673(t)
	c.grant(c.key("alpha", "sk-vornik-a04", "claude-connector"), "Hidden")
	c.on = false
	if body := c.adminPage("alpha"); strings.Contains(body, "Connected apps") || strings.Contains(body, "Hidden") {
		t.Fatal("the section shows while the feature is off")
	}
}
