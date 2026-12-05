package api

// GitHub #673 slice 3b (LLD 25 F2.4, F2.5): the authorize step. GET
// /oauth/authorize checks the request and pins it in this browser as a flow;
// GET /oauth/consent shows who is approving what; POST /oauth/consent turns an
// approval into a 60-second, one-use code. Enterprise identifies the member by
// the console session and connects the member's own connector key; Community
// asks for a companion key. Nothing a client sends is shown as a right, and a
// failure before the redirect URI is known to be good is an error page, never
// a redirect.

import (
	"context"
	"crypto/subtle"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/approval"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/persistence"
)

const (
	oauthConsentPath = "/oauth/consent"
	oauthFlowCookie  = "vornik_oauth_flow"
	oauthFlowTTL     = 10 * time.Minute // a sign-in lives 10 minutes (b1e1 F2)
	oauthFlowMax     = 2000             // flows held at once; a full store refuses new ones
	oauthFlowsPerIP  = 20               // live flows per source address, so one address cannot fill the store (review fd1a F5)
	oauthLockMax     = 10000            // addresses the key lockout tracks; past it the failure counts are cleared (fd1a F2)
	oauthCodeTTL     = 60 * time.Second // a code: 60 seconds, one use
	oauthFormMax     = 8 << 10

	// The authorize and consent pages: per address 2/s burst 10, room for a
	// page load and a submit. Community key attempts (b1e1 F5) lock the
	// address out for 15 minutes after five failures in a row. This is per
	// address, not per key prefix as F2.4 first said: a key's display prefix
	// ("sk-vornik-" and two characters) is shared by every key of a project,
	// so a prefix lockout would let anyone block a project's approvals (as
	// shipped, slice 3b).
	oauthConsentRPS, oauthConsentBurst = 2, 10
	oauthKeyFailuresBeforeLockout      = 5
	oauthKeyLockout                    = 15 * time.Minute

	// ConnectorClientKind marks a member's connector key (F2.5).
	connectorClientKind = "claude-connector"
)

// oauthFlow is one authorize request, checked and pinned in the browser that
// started it (5e50 F1, F3). Every later step reads these, never the URL.
type oauthFlow struct {
	ID, ClientID, ClientName, RedirectURI, State, Challenge, Resource, Addr string
	Created                                                                 time.Time
}

type oauthFlowStore struct {
	mu sync.Mutex
	m  map[string]*oauthFlow
}

// put stores a flow, pruning expired ones; false when the store is full.
func (f *oauthFlowStore) put(fl *oauthFlow, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]*oauthFlow{}
	}
	for id, x := range f.m {
		if now.Sub(x.Created) >= oauthFlowTTL {
			delete(f.m, id)
		}
	}
	if len(f.m) >= oauthFlowMax {
		return false
	}
	perAddr := 0
	for _, x := range f.m {
		if x.Addr == fl.Addr {
			perAddr++
		}
	}
	if perAddr >= oauthFlowsPerIP {
		return false
	}
	f.m[fl.ID] = fl
	return true
}

// get returns a live flow; an expired one is deleted and reads as absent.
func (f *oauthFlowStore) get(id string, now time.Time) *oauthFlow {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl := f.m[id]
	if fl == nil {
		return nil
	}
	if now.Sub(fl.Created) >= oauthFlowTTL {
		delete(f.m, id)
		return nil
	}
	return fl
}

func (f *oauthFlowStore) drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, id)
}

// oauthKeyLockouts counts consecutive failed key attempts per source address.
type oauthKeyLockouts struct {
	mu   sync.Mutex
	fail map[string]int
	till map[string]time.Time
}

func (l *oauthKeyLockouts) locked(prefix string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return now.Before(l.till[prefix])
}

func (l *oauthKeyLockouts) failed(prefix string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail == nil {
		l.fail, l.till = map[string]int{}, map[string]time.Time{}
	}
	// Bounded (review fd1a F2): passed lockouts are pruned, and past the cap
	// the failure counts are cleared; live lockouts are kept.
	for a, t := range l.till {
		if !now.Before(t) {
			delete(l.till, a)
		}
	}
	if len(l.fail)+len(l.till) >= oauthLockMax {
		l.fail = map[string]int{}
	}
	l.fail[prefix]++
	if l.fail[prefix] >= oauthKeyFailuresBeforeLockout {
		l.till[prefix] = now.Add(oauthKeyLockout)
		delete(l.fail, prefix)
	}
}

func (l *oauthKeyLockouts) succeeded(prefix string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fail, prefix)
}

// WithCompanionOAuthMembers wires the identity core (Enterprise): the consent
// page then identifies the member by the console session and connects the
// member's own connector key (F2.5). Without it the page asks for a companion
// key (Community).
func WithCompanionOAuthMembers(identities persistence.IdentityRepository) ServerOption {
	return func(s *Server) { s.oauthMembers = identities }
}

// oauthAuthorize checks the request (F2.4) and pins it as a flow.
func (s *Server) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	_, base := s.oauthState()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		oauthPage(w, http.StatusMethodNotAllowed, "This address takes a GET.")
		return
	}
	if s.oauthLimit(w, r, "consent") {
		return
	}
	q := r.URL.Query()
	client, err := s.companionOAuth.GetOAuthClient(r.Context(), q.Get("client_id"))
	if errors.Is(err, persistence.ErrNotFound) {
		oauthPage(w, http.StatusBadRequest, "This app is not registered with Vornik. Start again from the app.")
		return
	}
	if err != nil {
		oauthPage(w, http.StatusInternalServerError, "Vornik could not read the app's registration. Try again.")
		return
	}
	redirect := q.Get("redirect_uri")
	if !containsString(client.RedirectURIs, redirect) {
		oauthPage(w, http.StatusBadRequest, "The app asked to return to an address it did not register. Start again from the app.")
		return
	}
	// From here the redirect URI is known to be good: refusals go back to the app.
	state, resource := q.Get("state"), base+companionMCPPath
	switch {
	case q.Get("response_type") != "code":
		oauthRedirectError(w, r, redirect, state, "unsupported_response_type", "only response_type=code")
		return
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		oauthRedirectError(w, r, redirect, state, "invalid_request", "a code_challenge with code_challenge_method=S256 is required")
		return
	case q.Get("resource") != "" && q.Get("resource") != resource:
		oauthRedirectError(w, r, redirect, state, "invalid_target", "the resource is not this server's")
		return
	}
	now := time.Now().UTC()
	fl := &oauthFlow{ID: randomToken(24), ClientID: client.ID, ClientName: client.Name, RedirectURI: redirect,
		State: state, Challenge: q.Get("code_challenge"), Resource: resource, Addr: clientIPFromRequest(r), Created: now}
	if !s.oauthFlows.put(fl, now) {
		oauthPage(w, http.StatusServiceUnavailable, "Too many sign-ins are in progress. Try again in a few minutes.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthFlowCookie, Value: fl.ID, Path: "/oauth/", MaxAge: int(oauthFlowTTL.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, oauthConsentPath+"?flow="+url.QueryEscape(fl.ID), http.StatusFound)
}

// oauthFlowFor returns the flow both the browser's cookie and the request
// name, or nil (the page then says the sign-in expired).
func (s *Server) oauthFlowFor(r *http.Request, id string) *oauthFlow {
	c, err := r.Cookie(oauthFlowCookie)
	if err != nil || id == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(id)) != 1 {
		return nil
	}
	return s.oauthFlows.get(id, time.Now().UTC())
}

// oauthConsent shows the consent page (GET) or takes the decision (POST).
func (s *Server) oauthConsent(w http.ResponseWriter, r *http.Request) {
	if _, base := s.oauthState(); base == "" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	if s.oauthLimit(w, r, "consent") {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.oauthConsentPage(w, r)
	case http.MethodPost:
		s.oauthConsentDecide(w, r)
	default:
		oauthPage(w, http.StatusMethodNotAllowed, "This address takes a GET or a POST.")
	}
}

const oauthExpired = "This sign-in expired. Start again from the app."

func (s *Server) oauthConsentPage(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("flow")
	fl := s.oauthFlowFor(r, id)
	if fl == nil {
		// Not dropped: a browser without the flow's cookie must not be able
		// to cancel someone else's sign-in. An expired flow is deleted on read.
		clearFlowCookie(w)
		oauthPage(w, http.StatusBadRequest, oauthExpired)
		return
	}
	o, _ := s.oauthState()
	// The approve POST must carry the double-submit token (review fd1a F1):
	// a visitor with no console cookie gets one here, so the check is never
	// skipped on this surface.
	token := csrfCookieValue(r)
	if token == "" {
		t, err := newCSRFToken()
		if err != nil {
			oauthPage(w, http.StatusInternalServerError, "Vornik could not start the approval. Try again.")
			return
		}
		token = t
		http.SetCookie(w, &http.Cookie{Name: authsession.CSRFCookieName, Value: token, Path: "/", MaxAge: int(oauthFlowTTL.Seconds()),
			HttpOnly: false, Secure: true, SameSite: http.SameSiteLaxMode})
	}
	page := oauthConsentView{Flow: fl.ID, App: fl.ClientName, CSRF: token, CSRFName: authsession.CSRFCookieName}
	if s.oauthMembers == nil {
		page.Community = true
		renderOAuthConsent(w, page)
		return
	}
	who := s.oauthSessionUser(r)
	if who == nil {
		http.Redirect(w, r, "/ui/login?next="+url.QueryEscape(oauthConsentPath+"?flow="+fl.ID), http.StatusFound)
		return
	}
	md := o.MemberDefault
	if md == nil || !who.mayUse(md.Project) {
		oauthPage(w, http.StatusForbidden, "You are not a member of this project, so you cannot connect an app to it.")
		return
	}
	page.User, page.Project, page.Rights = who.display, md.Project, memberDefaultRights(md.Workflows, md.BudgetUSD, md.MemoryRead, md.MemoryWrite, md.SkillRead)
	renderOAuthConsent(w, page)
}

func (s *Server) oauthConsentDecide(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, oauthFormMax)
	// The token is checked from the form's first field before ParseForm reads
	// the rest, as the console's gate does.
	// Same-origin, and the double-submit token required: the console's gate
	// skips the token when no cookie is present, but every consent page sets
	// one, so a POST without it did not come from that page (fd1a F1).
	if !approval.SameOrigin(r) || csrfCookieValue(r) == "" || !csrfDoubleSubmitOK(r) {
		oauthPage(w, http.StatusForbidden, "This approval did not come from Vornik's own page. Start again from the app.")
		return
	}
	if err := r.ParseForm(); err != nil {
		oauthPage(w, http.StatusBadRequest, "The form could not be read.")
		return
	}
	id := r.PostForm.Get("flow")
	fl := s.oauthFlowFor(r, id)
	if fl == nil {
		// Not dropped: a browser without the flow's cookie must not be able
		// to cancel someone else's sign-in. An expired flow is deleted on read.
		oauthPage(w, http.StatusBadRequest, oauthExpired)
		return
	}
	if r.PostForm.Get("decision") != "approve" {
		s.oauthFlows.drop(fl.ID)
		clearFlowCookie(w)
		s.oauthAudit(r, "companion.oauth.denied", fl.ClientID, "the person declined")
		oauthRedirectError(w, r, fl.RedirectURI, fl.State, "access_denied", "the person declined")
		return
	}
	var keyID, userID, who string
	if s.oauthMembers != nil {
		k, u, ok := s.oauthMemberKey(w, r)
		if !ok {
			return
		}
		keyID, userID, who = k, u, "user:"+u
	} else {
		k, ok := s.oauthCommunityKey(w, r, fl)
		if !ok {
			return
		}
		keyID, who = k.ID, "key:"+k.KeyPrefix
	}
	now := time.Now().UTC()
	raw := "vo_ac_" + randomToken(32)
	if err := s.companionOAuth.CreateOAuthCode(r.Context(), persistence.OAuthCode{
		ID: "oac_code_" + randomToken(12), CodeHash: auth.HashOAuthToken(raw), ClientID: fl.ClientID, KeyID: keyID, UserID: userID,
		RedirectURI: fl.RedirectURI, CodeChallenge: fl.Challenge, Resource: fl.Resource, FamilyID: "oaf_" + randomToken(12),
		ExpiresAt: now.Add(oauthCodeTTL), CreatedAt: now,
	}); err != nil {
		oauthPage(w, http.StatusInternalServerError, "Vornik could not complete the approval. Start again from the app.")
		return
	}
	s.oauthFlows.drop(fl.ID)
	clearFlowCookie(w)
	s.oauthAudit(r, "companion.oauth.approved", fl.ClientID, who+" key "+keyID)
	v := url.Values{"code": {raw}}
	if fl.State != "" {
		v.Set("state", fl.State)
	}
	http.Redirect(w, r, appendQuery(fl.RedirectURI, v), http.StatusSeeOther)
}

// oauthSessionUser is the console session's member, or nil.
type oauthMember struct {
	userID, display string
	admin           bool
	projects        []string
}

func (m *oauthMember) mayUse(project string) bool {
	return project != "" && (m.admin || containsString(m.projects, project))
}

func (s *Server) oauthSessionUser(r *http.Request) *oauthMember {
	c, err := r.Cookie(authsession.SessionCookieName)
	if err != nil || s.sessionBackend == nil {
		return nil
	}
	id, err := auth.Chain(r.Context(), []auth.Backend{s.sessionBackend}, auth.Credential{SessionToken: c.Value, Path: r.URL.Path})
	if err != nil {
		return nil
	}
	uid, _ := id.Extra[auth.ExtraSessionUserID].(string)
	if uid == "" {
		return nil
	}
	role, _ := id.Extra[auth.ExtraSessionRole].(string)
	name := id.DisplayName
	if name == "" {
		name = uid
	}
	return &oauthMember{userID: uid, display: name, admin: role == auth.RoleAdmin, projects: id.Projects}
}

// oauthMemberKey re-checks the session and membership at approval and
// returns the member's connector key, minting it on first use (F2.5).
func (s *Server) oauthMemberKey(w http.ResponseWriter, r *http.Request) (keyID, userID string, ok bool) {
	who := s.oauthSessionUser(r)
	if who == nil {
		oauthPage(w, http.StatusUnauthorized, "Your Vornik session ended. Start again from the app.")
		return "", "", false
	}
	o, _ := s.oauthState()
	md := o.MemberDefault
	if md == nil || !who.mayUse(md.Project) {
		oauthPage(w, http.StatusForbidden, "You are not a member of this project, so you cannot connect an app to it.")
		return "", "", false
	}
	key, err := s.connectorKeyFor(r.Context(), who, md.Project)
	if err != nil {
		oauthPage(w, http.StatusInternalServerError, "Vornik could not prepare your connector key. Try again.")
		return "", "", false
	}
	return key, who.userID, true
}

// connectorKeyFor finds the member's active connector key in project, owned
// through user_identities (channel api_key), or mints one from member_default.
func (s *Server) connectorKeyFor(ctx context.Context, who *oauthMember, project string) (string, error) {
	s.oauthMintMu.Lock()
	defer s.oauthMintMu.Unlock()
	keys, err := s.apiKeyRepo.ListByProject(ctx, project)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	sort.Slice(keys, func(i, j int) bool { return keys[i].CreatedAt.Before(keys[j].CreatedAt) })
	for _, k := range keys {
		if k.ClientKind != connectorClientKind || k.RevokedAt != nil || (k.ExpiresAt != nil && !now.Before(*k.ExpiresAt)) {
			continue
		}
		rows, rerr := s.oauthMembers.ResolvePrincipalRows(ctx, "api_key", k.ID)
		if rerr == nil && len(rows) > 0 && rows[0].UserID == who.userID {
			return k.ID, nil
		}
	}
	o, _ := s.oauthState()
	md := o.MemberDefault
	secret, err := apikey.Generate(project)
	if err != nil {
		return "", err
	}
	var budget *float64
	if md.BudgetUSD > 0 {
		b := md.BudgetUSD
		budget = &b
	}
	row := &persistence.APIKey{
		ID: persistence.GenerateID("akey"), ProjectID: project, Name: "connector: " + who.display,
		KeyHash: apikey.Hash(secret), KeyPrefix: apikey.DisplayPrefix(secret), CreatedAt: now,
		CreatedBy: "oauth-connector:user:" + who.userID, AllowedWorkflows: md.Workflows, BudgetCapUSD: budget,
		ClientKind: connectorClientKind, SessionLabel: "connector: " + who.display, DefaultRepoScope: md.DefaultRepoScope,
		MemoryRead: md.MemoryRead || md.MemoryWrite, MemoryWrite: md.MemoryWrite, SkillRead: md.SkillRead,
	}
	if err := s.apiKeyRepo.Create(ctx, row); err != nil {
		return "", err
	}
	if _, err := s.oauthMembers.BindIdentity(ctx, &persistence.UserIdentity{
		ID: persistence.GenerateID("uid"), UserID: who.userID, Channel: "api_key", ExternalID: row.ID,
		Display: row.Name, CreatedAt: now,
	}); err != nil {
		return "", err
	}
	return row.ID, nil
}

// oauthCommunityKey checks the companion key the Community page asked for:
// rate-limited per address (the consent limiter) and locked out per key
// address after repeated failures; each attempt audited with the key's
// prefix only.
func (s *Server) oauthCommunityKey(w http.ResponseWriter, r *http.Request, fl *oauthFlow) (*persistence.APIKey, bool) {
	secret := strings.TrimSpace(r.PostForm.Get("key"))
	prefix := apikey.DisplayPrefix(secret)
	addr := clientIPFromRequest(r)
	now := time.Now().UTC()
	refuse := func(reason, shown string) (*persistence.APIKey, bool) {
		s.oauthKeyLocks.failed(addr, now)
		s.oauthAudit(r, "companion.oauth.key_refused", fl.ClientID, "key "+prefix+": "+reason)
		oauthPage(w, http.StatusForbidden, shown)
		return nil, false
	}
	if s.oauthKeyLocks.locked(addr, now) {
		s.oauthAudit(r, "companion.oauth.key_refused", fl.ClientID, "key "+prefix+": locked out")
		oauthPage(w, http.StatusTooManyRequests, "Too many failed attempts with this key. Wait 15 minutes, then start again from the app.")
		return nil, false
	}
	const notUsable = "This key cannot be used to connect an app. Use an active companion key."
	if secret == "" || s.apiKeyRepo == nil {
		return refuse("no key", notUsable)
	}
	k, err := s.apiKeyRepo.LookupActiveByHash(r.Context(), apikey.Hash(secret))
	if err != nil || k == nil {
		return refuse("unknown or inactive", notUsable)
	}
	if _, agent := agentns.FromID(k.ProjectID); agent || k.ClientKind == "" {
		return refuse("not a companion key", notUsable)
	}
	if k.SkillAdmin {
		return refuse("carries skill_admin", "A key that can approve knowledge skills cannot be connected this way. Use a key without skill_admin.")
	}
	s.oauthKeyLocks.succeeded(addr)
	s.oauthAudit(r, "companion.oauth.key_accepted", fl.ClientID, "key "+prefix)
	return k, true
}

// memberDefaultRights lists what a connector key may do, in the page's words,
// from the configuration, never from the client.
func memberDefaultRights(workflows []string, budget float64, memRead, memWrite, skillRead bool) []string {
	var out []string
	if len(workflows) > 0 {
		out = append(out, "run these workflows: "+strings.Join(workflows, ", "))
	}
	if budget > 0 {
		out = append(out, "spend up to $"+strconv.FormatFloat(budget, 'f', -1, 64))
	}
	if memRead || memWrite {
		out = append(out, "recall the project's memory")
	}
	if memWrite {
		out = append(out, "add to the project's memory")
	}
	if skillRead {
		out = append(out, "read the project's knowledge skills")
	}
	return out
}

func clearFlowCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: oauthFlowCookie, Value: "", Path: "/oauth/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func csrfCookieValue(r *http.Request) string {
	if c, err := r.Cookie(authsession.CSRFCookieName); err == nil {
		return c.Value
	}
	return ""
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func appendQuery(base string, v url.Values) string {
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + v.Encode()
}

// oauthRedirectError sends an RFC 6749 §4.1.2.1 error back to a redirect URI
// already checked against the client's registration.
func oauthRedirectError(w http.ResponseWriter, r *http.Request, redirect, state, code, desc string) {
	v := url.Values{"error": {code}, "error_description": {desc}}
	if state != "" {
		v.Set("state", state)
	}
	http.Redirect(w, r, appendQuery(redirect, v), http.StatusFound)
}

type oauthConsentView struct {
	Flow, App, CSRF, CSRFName, User, Project string
	Rights                                   []string
	Community                                bool
}

var oauthConsentTmpl = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Connect an app to Vornik</title>
<style>body{font-family:system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem;line-height:1.5}
button{padding:.5rem 1rem;margin-right:.5rem}input{width:100%;padding:.4rem;box-sizing:border-box}.warn{color:#8a4b00}</style></head>
<body><main>
{{if .Community}}
<h1>Connect {{.App}} to Vornik</h1>
<p>{{.App}} (as it names itself) asks to use Vornik with a companion key.</p>
<p class="warn">Approving lets this app act with this key until the key is revoked.</p>
<form method="post" action="/oauth/consent">
<input type="hidden" name="{{.CSRFName}}" value="{{.CSRF}}">
<input type="hidden" name="flow" value="{{.Flow}}">
<label>Companion key <input type="password" name="key" autocomplete="off" required></label>
<p><button type="submit" name="decision" value="approve">Approve</button>
<button type="submit" name="decision" value="deny" formnovalidate>Cancel</button></p>
</form>
{{else}}
<p>Signed in as <strong>{{.User}}</strong></p>
<h1>Connect {{.App}} to Vornik</h1>
<p>Approving connects {{.App}} (as it names itself) to your Vornik access in the project <strong>{{.Project}}</strong>. It will be able to:</p>
<ul>{{range .Rights}}<li>{{.}}</li>{{else}}<li>use the project's companion tools</li>{{end}}</ul>
<form method="post" action="/oauth/consent">
<input type="hidden" name="{{.CSRFName}}" value="{{.CSRF}}">
<input type="hidden" name="flow" value="{{.Flow}}">
<p><button type="submit" name="decision" value="approve">Approve</button>
<button type="submit" name="decision" value="deny">Cancel</button></p>
</form>
{{end}}
</main></body></html>`))

func renderOAuthConsent(w http.ResponseWriter, v oauthConsentView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = oauthConsentTmpl.Execute(w, v)
}

var oauthPageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Vornik</title><style>body{font-family:system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem}</style></head>
<body><main><p>{{.}}</p></main></body></html>`))

// oauthPage is the error page: a fixed, daemon-built message.
func oauthPage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = oauthPageTmpl.Execute(w, msg)
}
