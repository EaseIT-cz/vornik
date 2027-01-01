package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #673 slice 3b (LLD 25 F2.4, F2.5): the authorize step, through the
// router's mux over a real SQLite store. A flow is pinned in the browser that
// starts it; Community approves with a companion key, Enterprise with the
// member's console session and connector key.

const origin673 = base673

// browser673 carries cookies between requests, as a browser does.
type browser673 struct {
	e       *oauthEnv673
	cookies map[string]string
	addr    string
}

func (e *oauthEnv673) browser() *browser673 {
	return &browser673{e: e, cookies: map[string]string{}, addr: "203.0.113.9:5151"}
}

func (b *browser673) send(req *http.Request) *httptest.ResponseRecorder {
	for k, v := range b.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	req.RemoteAddr = b.addr
	rec := httptest.NewRecorder()
	b.e.mux.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c.Value
	}
	return rec
}

func (b *browser673) get(path string) *httptest.ResponseRecorder {
	return b.send(httptest.NewRequest(http.MethodGet, path, nil))
}

// post sends a same-origin form, the CSRF token first when the browser holds one.
func (b *browser673) post(v url.Values, origin string) *httptest.ResponseRecorder {
	body := v.Encode()
	if tok := b.cookies[authsession.CSRFCookieName]; tok != "" {
		body = authsession.CSRFCookieName + "=" + url.QueryEscape(tok) + "&" + body
	}
	req := httptest.NewRequest(http.MethodPost, oauthConsentPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Host = strings.TrimPrefix(origin673, "https://")
	return b.send(req)
}

func authorizeURL673(clientID, state string) string {
	return oauthAuthorizePath + "?" + url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {cb673},
		"code_challenge": {challenge673(verifier673)}, "code_challenge_method": {"S256"}, "state": {state},
		"resource": {resource673}}.Encode()
}

// start runs authorize and returns the flow id from the consent redirect.
func (b *browser673) start(clientID string) string {
	b.e.t.Helper()
	rec := b.get(authorizeURL673(clientID, "st-1"))
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusFound || !strings.HasPrefix(loc, oauthConsentPath+"?flow=") {
		b.e.t.Fatalf("authorize: %d %q %s", rec.Code, loc, rec.Body.String())
	}
	u, _ := url.Parse(loc)
	flow := u.Query().Get("flow")
	b.get(oauthConsentPath + "?flow=" + flow) // the page sets the CSRF cookie, as a browser loads it
	return flow
}

// companionKey stores a companion key and returns its secret.
func (e *oauthEnv673) companionKey(mut func(*persistence.APIKey)) (string, string) {
	e.t.Helper()
	secret, err := apikey.Generate("proj-c")
	if err != nil {
		e.t.Fatal(err)
	}
	k := &persistence.APIKey{ID: persistence.GenerateID("akey"), ProjectID: "proj-c", Name: "k", KeyHash: apikey.Hash(secret),
		KeyPrefix: apikey.DisplayPrefix(secret), ClientKind: "claude-code", CreatedAt: time.Now()}
	if mut != nil {
		mut(k)
	}
	if err := e.keys.Create(context.Background(), k); err != nil {
		e.t.Fatal(err)
	}
	return secret, k.ID
}

func codeFrom673(t *testing.T, rec *httptest.ResponseRecorder) url.Values {
	t.Helper()
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, cb673+"?") {
		t.Fatalf("want a redirect to the client, got %d %q %s", rec.Code, loc, rec.Body.String())
	}
	u, _ := url.Parse(loc)
	return u.Query()
}

func TestOAuthAuthorize673_CommunityApprovalIssuesACodeForTheKey(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	secret, keyID := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)

	page := b.get(oauthConsentPath + "?flow=" + flow)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `name="key"`) {
		t.Fatalf("consent page: %d %s", page.Code, page.Body.String())
	}
	h := page.Header()
	if h.Get("X-Frame-Options") != "DENY" || h.Get("Content-Security-Policy") != "frame-ancestors 'none'" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("consent headers %v", h)
	}
	if strings.Contains(page.Body.String(), secret) {
		t.Fatal("the page echoed a key")
	}

	rec := b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673)
	q := codeFrom673(t, rec)
	if q.Get("state") != "st-1" || q.Get("code") == "" {
		t.Fatalf("redirect query %v", q)
	}
	tok := e.exchange(client, q.Get("code"))
	if tok.Code != http.StatusOK {
		t.Fatalf("exchange: %d %s", tok.Code, tok.Body.String())
	}
	at, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(decode673(t, tok)["access_token"].(string)), time.Now())
	if err != nil || at.KeyID != keyID {
		t.Fatalf("the token does not stand for the approved key: %+v %v", at, err)
	}
	// The flow is spent: a second approval of it issues nothing. Since #1107
	// it says the sign-in finished (200, no redirect) instead of "expired".
	if again := b.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673); again.Code != http.StatusOK ||
		again.Header().Get("Location") != "" || !strings.Contains(again.Body.String(), "This sign-in is finished") {
		t.Fatalf("a spent flow approved again: %d %q %q", again.Code, again.Header().Get("Location"), again.Body.String())
	}
}

func TestOAuthAuthorize673_RefusedBeforeTheRedirectIsKnownIsAPage(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	for name, path := range map[string]string{
		"unknown client":        strings.Replace(authorizeURL673(client, "s"), "client_id="+client, "client_id=oac_nope", 1),
		"unregistered redirect": strings.Replace(authorizeURL673(client, "s"), url.QueryEscape(cb673), url.QueryEscape("https://evil.example/cb"), 1),
	} {
		rec := e.browser().get(path)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
			t.Errorf("%s: %d location %q; want an error page, never a redirect", name, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestOAuthAuthorize673_RefusedAfterTheRedirectIsKnownGoesBack(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	base := authorizeURL673(client, "s9")
	for want, path := range map[string]string{
		"unsupported_response_type": strings.Replace(base, "response_type=code", "response_type=token", 1),
		"invalid_request":           strings.Replace(base, "code_challenge_method=S256", "code_challenge_method=plain", 1),
		"invalid_target":            strings.Replace(base, url.QueryEscape(resource673), url.QueryEscape("https://other.example/mcp"), 1),
	} {
		q := codeFrom673(t, e.browser().get(path))
		if q.Get("error") != want || q.Get("state") != "s9" || q.Get("code") != "" {
			t.Errorf("%s: %v", want, q)
		}
	}
}

func TestOAuthAuthorize673_TheFlowIsPinnedInItsBrowser(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	secret, _ := e.companionKey(nil)
	victim := e.browser()
	flow := victim.start(client)

	other := e.browser() // no flow cookie
	if rec := other.get(oauthConsentPath + "?flow=" + flow); rec.Code != http.StatusBadRequest {
		t.Fatalf("another browser saw the flow: %d", rec.Code)
	}
	if rec := other.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673); rec.Code < 400 || rec.Header().Get("Location") != "" {
		t.Fatalf("another browser approved the flow: %d", rec.Code)
	}
	// Even holding a CSRF cookie of its own, it cannot approve without the flow cookie.
	other.cookies[authsession.CSRFCookieName] = "csrf-other-0123456789"
	if rec := other.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, origin673); rec.Code != http.StatusBadRequest {
		t.Fatalf("another browser with a CSRF cookie approved the flow: %d", rec.Code)
	}
	// Naming the flow from another browser did not cancel it.
	if rec := victim.get(oauthConsentPath + "?flow=" + flow); rec.Code != http.StatusOK {
		t.Fatalf("another browser cancelled the victim's flow: %d", rec.Code)
	}
	// A cross-origin POST from the victim's browser is refused.
	if rec := victim.post(url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("a cross-origin approval: %d", rec.Code)
	}
	// An expired flow reads as expired.
	e.s.oauthFlows.mu.Lock()
	e.s.oauthFlows.m[flow].Created = time.Now().Add(-oauthFlowTTL - time.Second)
	e.s.oauthFlows.mu.Unlock()
	if rec := victim.get(oauthConsentPath + "?flow=" + flow); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expired") {
		t.Fatalf("an expired flow: %d %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthAuthorize673_DenyGoesBackWithAccessDenied(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	b := e.browser()
	flow := b.start(client)
	q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"deny"}}, origin673))
	if q.Get("error") != "access_denied" || q.Get("code") != "" {
		t.Fatalf("deny: %v", q)
	}
}

func TestOAuthAuthorize673_CommunityRefusesKeysItMustNotGrant(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	admin, _ := e.companionKey(func(k *persistence.APIKey) { k.SkillAdmin = true })
	plain, _ := e.companionKey(func(k *persistence.APIKey) { k.ClientKind = "" })
	revoked, _ := e.companionKey(func(k *persistence.APIKey) { now := time.Now(); k.RevokedAt = &now })
	for name, key := range map[string]string{"skill_admin": admin, "not a companion key": plain, "revoked": revoked, "unknown": "sk-vornik-zz-nope"} {
		b := e.browser()
		b.addr = "198.51.100." + map[string]string{"skill_admin": "1", "not a companion key": "2", "revoked": "3", "unknown": "4"}[name] + ":1"
		flow := b.start(client)
		rec := b.post(url.Values{"flow": {flow}, "key": {key}, "decision": {"approve"}}, origin673)
		if rec.Code != http.StatusForbidden || rec.Header().Get("Location") != "" {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestOAuthAuthorize673_RepeatedKeyFailuresLockTheAddressOut(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	good, _ := e.companionKey(nil)
	b := e.browser()
	addr := strings.Split(b.addr, ":")[0]
	for i := 0; i < oauthKeyFailuresBeforeLockout-1; i++ {
		e.s.oauthKeyLocks.failed(addr, time.Now().UTC())
	}
	// The fifth failure arrives through the page and locks the address.
	flow := b.start(client)
	if rec := b.post(url.Values{"flow": {flow}, "key": {"sk-vornik-zz-wrong"}, "decision": {"approve"}}, origin673); rec.Code != http.StatusForbidden {
		t.Fatalf("a wrong key: %d", rec.Code)
	}
	flow = b.start(client)
	if rec := b.post(url.Values{"flow": {flow}, "key": {good}, "decision": {"approve"}}, origin673); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures the right key was tried: %d", oauthKeyFailuresBeforeLockout, rec.Code)
	}
	// Another address is not locked out.
	other := e.browser()
	other.addr = "192.0.2.44:1"
	flow = other.start(client)
	codeFrom673(t, other.post(url.Values{"flow": {flow}, "key": {good}, "decision": {"approve"}}, origin673))
}

func TestOAuthAuthorize673_TheAppsNameIsEscaped(t *testing.T) {
	e := newOAuthEnv673(t)
	rec := e.do(http.MethodPost, oauthRegisterPath, `{"client_name":"<script>x</script>","redirect_uris":["`+cb673+`"]}`, "application/json")
	client := decode673(t, rec)["client_id"].(string)
	b := e.browser()
	page := b.get(oauthConsentPath + "?flow=" + b.start(client))
	if strings.Contains(page.Body.String(), "<script>x") {
		t.Fatal("the client's name reached the page unescaped")
	}
}

func TestOAuthAuthorize673_OffIs404(t *testing.T) {
	e := newOAuthEnv673(t)
	e.cfg.Companion.OAuth.Enabled = false
	for _, p := range []string{oauthAuthorizePath, oauthConsentPath} {
		if rec := e.browser().get(p); rec.Code != http.StatusNotFound {
			t.Errorf("%s while off: %d", p, rec.Code)
		}
	}
}

// ---- Enterprise ----------------------------------------------------------

// sessions673 authenticates a session token to a fixed member.
type sessions673 struct{ users map[string]*auth.Identity }

func (s *sessions673) Name() string { return "session" }
func (s *sessions673) Authenticate(_ context.Context, c auth.Credential) (*auth.Identity, error) {
	if id := s.users[c.SessionToken]; id != nil {
		return id, nil
	}
	return nil, auth.ErrNoCredential
}

// identities673 is the identity core's api_key bindings.
type identities673 struct {
	persistence.IdentityRepository
	mu    sync.Mutex
	bound map[string]string // key id → user id
}

func (r *identities673) BindIdentity(_ context.Context, id *persistence.UserIdentity) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bound[id.ExternalID] = id.UserID
	return true, nil
}

func (r *identities673) ResolvePrincipalRows(_ context.Context, channel, ext string) ([]persistence.PrincipalRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if u, ok := r.bound[ext]; ok && channel == "api_key" {
		return []persistence.PrincipalRow{{UserID: u}}, nil
	}
	return nil, nil
}

func member673(uid string, projects ...string) *auth.Identity {
	return &auth.Identity{Subject: "user:" + uid, DisplayName: "Member " + uid, Projects: projects,
		Extra: map[string]any{auth.ExtraSessionUserID: uid, auth.ExtraSessionRole: "user"}}
}

func newEnterpriseEnv673(t *testing.T) (*oauthEnv673, *identities673) {
	e := newOAuthEnv673(t)
	e.cfg.Companion.OAuth.MemberDefault = &config.CompanionOAuthMemberDefault{Project: "proj-m", Workflows: []string{"companion-research-gather"},
		BudgetUSD: 5, MemoryRead: true}
	ids := &identities673{bound: map[string]string{}}
	WithCompanionOAuthMembers(ids)(e.s)
	WithServerSessionBackend(&sessions673{users: map[string]*auth.Identity{
		"tok-alice": member673("alice", "proj-m"), "tok-bob": member673("bob", "proj-other"),
	}})(e.s)
	return e, ids
}

func TestOAuthAuthorize673_EnterpriseSendsASignedOutMemberToLogin(t *testing.T) {
	e, _ := newEnterpriseEnv673(t)
	b := e.browser()
	flow := b.start(e.register())
	rec := b.get(oauthConsentPath + "?flow=" + flow)
	want := "/ui/login?next=" + url.QueryEscape(oauthConsentPath+"?flow="+flow)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != want {
		t.Fatalf("signed out: %d %q, want %q", rec.Code, rec.Header().Get("Location"), want)
	}
}

func TestOAuthAuthorize673_EnterpriseRefusesANonMember(t *testing.T) {
	e, _ := newEnterpriseEnv673(t)
	b := e.browser()
	b.cookies[authsession.SessionCookieName] = "tok-bob"
	flow := b.start(e.register())
	if rec := b.get(oauthConsentPath + "?flow=" + flow); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not a member") {
		t.Fatalf("non-member page: %d %s", rec.Code, rec.Body.String())
	}
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}}, origin673); rec.Code != http.StatusForbidden {
		t.Fatalf("non-member approval: %d", rec.Code)
	}
}

func TestOAuthAuthorize673_EnterpriseConnectsTheMembersOwnKey(t *testing.T) {
	e, ids := newEnterpriseEnv673(t)
	client := e.register()
	b := e.browser()
	b.cookies[authsession.SessionCookieName] = "tok-alice"
	b.cookies[authsession.CSRFCookieName] = authsession.CSRFToken("tok-alice")
	approve := func() string {
		flow := b.start(client)
		page := b.get(oauthConsentPath + "?flow=" + flow)
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Signed in as <strong>Member alice</strong>") ||
			!strings.Contains(page.Body.String(), "proj-m") || !strings.Contains(page.Body.String(), "companion-research-gather") {
			t.Fatalf("consent page: %d %s", page.Code, page.Body.String())
		}
		hash := entryHashField.FindStringSubmatch(page.Body.String())[1] // #1108 item 7: the mint needs it
		q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "entry_hash": {hash}}, origin673))
		tok := e.exchange(client, q.Get("code"))
		at, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(decode673(t, tok)["access_token"].(string)), time.Now())
		if err != nil || at.UserID != "alice" {
			t.Fatalf("token %+v %v", at, err)
		}
		return at.KeyID
	}
	first := approve()
	k, err := e.keys.GetByID(context.Background(), first)
	if err != nil || k.ClientKind != connectorClientKind || k.ProjectID != "proj-m" || ids.bound[first] != "alice" ||
		k.BudgetCapUSD == nil || *k.BudgetCapUSD != 5 || !k.MemoryRead || k.MemoryWrite || k.SkillAdmin {
		t.Fatalf("connector key %+v %v bound to %q", k, err, ids.bound[first])
	}
	if second := approve(); second != first {
		t.Fatalf("a second approval minted another key: %s, want %s", second, first)
	}
	// Without the CSRF token the approval is refused (from a fresh address:
	// the page limit is not under test here).
	b.addr = "192.0.2.99:1"
	flow := b.start(client)
	delete(b.cookies, authsession.CSRFCookieName)
	req := httptest.NewRequest(http.MethodPost, oauthConsentPath, strings.NewReader(url.Values{"flow": {flow}, "decision": {"approve"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin673)
	req.Host = strings.TrimPrefix(origin673, "https://")
	req.AddCookie(&http.Cookie{Name: authsession.CSRFCookieName, Value: authsession.CSRFToken("tok-alice")})
	if rec := b.send(req); rec.Code != http.StatusForbidden {
		t.Fatalf("an approval without the CSRF field: %d", rec.Code)
	}
}

// Concurrent approvals by one member mint one connector key.
func TestOAuthAuthorize673_ConcurrentApprovalsMintOneKey(t *testing.T) {
	e, ids := newEnterpriseEnv673(t)
	who := &oauthMember{userID: "alice", display: "Member alice", projects: []string{"proj-m"}}
	o, _ := e.s.oauthState()
	hash := memberEntryHash(findMemberEntry(offeredMemberEntries(o, who), "proj-m"))
	var wg sync.WaitGroup
	got := make([]string, 6)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k, err := e.s.connectorKeyFor(context.Background(), who, "proj-m", "", hash)
			if err != nil {
				t.Error(err)
			}
			got[i] = k
		}(i)
	}
	wg.Wait()
	for _, k := range got[1:] {
		if k != got[0] {
			t.Fatalf("concurrent approvals minted different keys: %v", got)
		}
	}
	if len(ids.bound) != 1 {
		t.Fatalf("%d keys bound, want 1", len(ids.bound))
	}
}

// Review fd1a F1: the consent page sets the double-submit cookie for a visitor
// with none, and an approval without the cookie, or with a token that does
// not match it, is refused.
func TestOAuthAuthorize673_TheConsentPageRequiresItsCSRFToken(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	secret, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(client)
	tok := b.cookies[authsession.CSRFCookieName]
	if tok == "" {
		t.Fatal("the consent page set no CSRF cookie")
	}
	for name, mut := range map[string]func(){
		"no cookie":     func() { delete(b.cookies, authsession.CSRFCookieName) },
		"another token": func() { b.cookies[authsession.CSRFCookieName] = "csrf-wrong-0123456789" },
	} {
		mut()
		req := httptest.NewRequest(http.MethodPost, oauthConsentPath, strings.NewReader(
			authsession.CSRFCookieName+"="+url.QueryEscape(tok)+"&"+url.Values{"flow": {flow}, "key": {secret}, "decision": {"approve"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin673)
		req.Host = strings.TrimPrefix(origin673, "https://")
		if rec := b.send(req); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, rec.Code)
		}
		b.cookies[authsession.CSRFCookieName] = tok
	}
}

// Review fd1a F5: one address holds at most oauthFlowsPerIP live flows.
func TestOAuthAuthorize673_OneAddressCannotFillTheFlowStore(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	now := time.Now().UTC()
	for i := 0; i < oauthFlowsPerIP; i++ {
		if !e.s.oauthFlows.put(&oauthFlow{ID: randomToken(8), Addr: "198.51.100.200", Created: now}, now) {
			t.Fatalf("flow %d refused below the per-address cap", i)
		}
	}
	b := e.browser()
	b.addr = "198.51.100.200:9"
	if rec := b.get(authorizeURL673(client, "s")); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a flow past the per-address cap: %d", rec.Code)
	}
	other := e.browser()
	other.addr = "192.0.2.77:1"
	other.start(client) // another address is unaffected (start fails the test otherwise)
}

// Review fd1a F2: passed lockouts are pruned.
func TestOAuthKeyLockouts673_PassedLockoutsArePruned(t *testing.T) {
	var l oauthKeyLockouts
	t0 := time.Now()
	for i := 0; i < oauthKeyFailuresBeforeLockout; i++ {
		l.failed("192.0.2.1", t0)
	}
	if !l.locked("192.0.2.1", t0) {
		t.Fatal("not locked after five failures")
	}
	l.failed("192.0.2.2", t0.Add(oauthKeyLockout+time.Second))
	l.mu.Lock()
	_, kept := l.till["192.0.2.1"]
	l.mu.Unlock()
	if kept {
		t.Fatal("a passed lockout was kept")
	}
}

// GitHub #1039: connectorKeyFor re-reads the configuration; a reload that
// removed member_default between the decision handler's check and the mint
// dereferenced nil. It now refuses with an error instead.
func TestOAuthAuthorize673_MemberDefaultRemovedBeforeMint_1039(t *testing.T) {
	e, _ := newEnterpriseEnv673(t)
	e.cfg.Companion.OAuth.MemberDefault = nil // the reload landed
	who := &oauthMember{userID: "alice", display: "Member alice", projects: []string{"proj-m"}}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("connectorKeyFor panicked: %v", r)
		}
	}()
	if _, err := e.s.connectorKeyFor(context.Background(), who, "proj-m", "", ""); err == nil {
		t.Fatal("connectorKeyFor minted a key with no member_default")
	}
}

// GitHub #1039: with member_default unset the consent page names the setup
// gap, not a membership problem.
func TestOAuthAuthorize673_UnsetMemberDefaultSaysSetup_1039(t *testing.T) {
	e, _ := newEnterpriseEnv673(t)
	e.cfg.Companion.OAuth.MemberDefault = nil
	b := e.browser()
	b.cookies[authsession.SessionCookieName] = "tok-alice"
	flow := b.start(e.register())
	rec := b.get(oauthConsentPath + "?flow=" + flow)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not set up on this Vornik") || strings.Contains(rec.Body.String(), "not a member") {
		t.Fatalf("unset member_default: %d %q", rec.Code, rec.Body.String())
	}
}
