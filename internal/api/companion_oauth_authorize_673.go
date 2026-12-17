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

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/approval"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

const (
	oauthConsentPath = "/oauth/consent"
	oauthFlowCookie  = "vornik_oauth_flow"
	// A sign-in lives 30 minutes: a first sign-in through an identity provider
	// can include a password reset or a two-factor enrolment (GitHub #1107,
	// LLD 25 amendment 2026-12-13; it was 10 minutes, b1e1 F2). Codes stay 60 s.
	oauthFlowTTL    = 30 * time.Minute
	oauthFlowMax    = 2000             // flows held at once; a full store refuses new ones
	oauthFlowsPerIP = 20               // live flows per source address, so one address cannot fill the store (review fd1a F5)
	oauthLockMax    = 10000            // addresses the key lockout tracks; past it the failure counts are cleared (fd1a F2)
	oauthCodeTTL    = 60 * time.Second // a code: 60 seconds, one use
	oauthFormMax    = 8 << 10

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
	// ClientHost is the host a metadata-document client's description came
	// from, shown at consent; empty for a registered client (LLD 25 F6).
	ClientHost string
	// LocalApp marks a loopback or private-use redirect (LLD 25 F7).
	LocalApp bool
	// DeviceID is set for a device sign-in (F4.1 A): the decision goes to
	// that device code instead of a redirect. DeviceUserCode is the code the
	// person typed, shown on the consent page; it lives only in this flow.
	DeviceID       string
	DeviceUserCode string
	Created        time.Time
}

type oauthFlowStore struct {
	mu sync.Mutex
	m  map[string]*oauthFlow
	// done holds a tombstone for each flow approved or declined in the last
	// oauthFlowTTL, so a repeat request says the sign-in finished instead of
	// "expired" (GitHub #1107). Its own map: tombstones never count against
	// the live caps. Bounded at oauthFlowMax; when full, none is recorded.
	done map[string]oauthTombstone
}

// oauthTombstone is a finished flow's outcome.
type oauthTombstone struct {
	approved, device bool
	created          time.Time
}

// pruneDone drops tombstones past the flow window. Callers hold mu.
func (f *oauthFlowStore) pruneDone(now time.Time) {
	for id, t := range f.done {
		if now.Sub(t.created) >= oauthFlowTTL {
			delete(f.done, id)
		}
	}
}

// remember records a finished flow's outcome for the rest of its window.
func (f *oauthFlowStore) remember(fl *oauthFlow, approved bool, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done == nil {
		f.done = map[string]oauthTombstone{}
	}
	f.pruneDone(now)
	if len(f.done) >= oauthFlowMax {
		return
	}
	f.done[fl.ID] = oauthTombstone{approved: approved, device: fl.DeviceID != "", created: fl.Created}
}

// tombstone returns a finished flow's outcome, if it is still within its window.
func (f *oauthFlowStore) tombstone(id string, now time.Time) (oauthTombstone, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.done[id]
	if !ok || now.Sub(t.created) >= oauthFlowTTL {
		return oauthTombstone{}, false
	}
	return t, true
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
	f.pruneDone(now)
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
	o, base := s.oauthState()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		s.oauthPage(w, http.StatusMethodNotAllowed, "This address takes a GET.")
		return
	}
	if s.oauthLimit(w, r, "consent") {
		return
	}
	q := r.URL.Query()
	clientID := q.Get("client_id")
	// A client_id that is an https URL is a metadata-document client
	// (CIMD, LLD 25 F6): its description is fetched, checked and kept as a
	// client row. A refusal is a page naming the host, never a redirect:
	// the redirect URI is not trusted yet.
	cimd := o.ClientMetadataDocumentsOn() && isCIMDClientID(clientID)
	// With metadata documents off, a URL client_id is refused outright, not
	// looked up: a row stored while they were on must not keep working
	// (security review 2026-12-06).
	if isCIMDClientID(clientID) && !cimd {
		s.oauthPage(w, http.StatusBadRequest, "This app is not registered with Vornik. Start again from the app.")
		return
	}
	var client *persistence.OAuthClient
	var err error
	if cimd {
		client, err = s.cimdClientRow(r.Context(), clientID, o, time.Now().UTC())
		var refusal errCIMD
		if errors.As(err, &refusal) {
			s.oauthPage(w, http.StatusBadRequest, "Vornik could not use this app's description at "+cimdHost(clientID)+": "+refusal.msg+". Start again from the app.")
			return
		}
	} else {
		client, err = s.companionOAuth.GetOAuthClient(r.Context(), clientID)
	}
	if errors.Is(err, persistence.ErrNotFound) {
		s.oauthPage(w, http.StatusBadRequest, "This app is not registered with Vornik. Start again from the app.")
		return
	}
	if err != nil {
		s.oauthPage(w, http.StatusInternalServerError, "Vornik could not read the app's registration. Try again.")
		return
	}
	redirect := q.Get("redirect_uri")
	// A metadata-document client's redirect must also be on the operator's
	// live allowlist, checked on every authorize, cached row or not (F6).
	// One rule for every client, checked at every authorize: the redirect
	// must match the client's registration (only a loopback port may
	// differ) and still be allowed by the live config (LLD 25 F6, F7).
	if !redirectMatches(client.RedirectURIs, redirect, o) {
		s.oauthPage(w, http.StatusBadRequest, "The app asked to return to an address it did not register. Start again from the app.")
		return
	}
	// From here the redirect URI is known to be good: refusals go back to the app.
	state, resource := q.Get("state"), base+companionMCPPath
	switch {
	case q.Get("response_type") != "code":
		s.oauthRedirectError(w, r, redirect, state, "unsupported_response_type", "only response_type=code")
		return
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		s.oauthRedirectError(w, r, redirect, state, "invalid_request", "a code_challenge with code_challenge_method=S256 is required")
		return
	case q.Get("resource") != "" && q.Get("resource") != resource:
		s.oauthRedirectError(w, r, redirect, state, "invalid_target", "the resource is not this server's")
		return
	}
	now := time.Now().UTC()
	host := ""
	if cimd {
		host = cimdHost(client.ID)
	}
	fl := &oauthFlow{ID: randomToken(24), ClientID: client.ID, ClientName: client.Name, ClientHost: host, LocalApp: isLocalRedirect(redirect), RedirectURI: redirect,
		State: state, Challenge: q.Get("code_challenge"), Resource: resource, Addr: clientIPFromRequest(r), Created: now}
	if !s.oauthFlows.put(fl, now) {
		s.oauthPage(w, http.StatusServiceUnavailable, "Too many sign-ins are in progress. Try again in a few minutes.")
		return
	}
	s.logFlow("flow_started", fl.ID, fl.Created, now)
	http.SetCookie(w, &http.Cookie{Name: oauthFlowCookie, Value: fl.ID, Path: "/oauth/", MaxAge: int(oauthFlowTTL.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, oauthConsentPath+"?flow="+url.QueryEscape(fl.ID), http.StatusFound)
}

// flowLogID is the first 8 hex characters of a flow id's SHA-256: enough to
// follow one sign-in through the log, never the id itself (GitHub #1107).
func flowLogID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:8]
}

// logFlow writes one sign-in step with its age (GitHub #1107). created is
// zero when the flow is unknown.
func (s *Server) logFlow(event, id string, created, now time.Time) {
	ev := s.logger.Info().Str("component", "companion_oauth").Str("event", event).Str("flow", flowLogID(id))
	if !created.IsZero() {
		ev = ev.Int("age_s", int(now.Sub(created).Seconds()))
	}
	ev.Msg("companion OAuth sign-in")
}

// The answers to a flow that is not live (GitHub #1107): a finished one says
// it finished; an expired or unknown one says why and what to do next.
const (
	oauthExpired          = "This sign-in expired after 30 minutes. Start again from the app."
	oauthExpiredSignedIn  = "This sign-in took longer than 30 minutes, so Vornik stopped it. You are signed in to Vornik now: go back to the app and connect again."
	oauthFinishedApproved = "This sign-in is finished: the app is connected. You can close this window."
	oauthFinishedDeclined = "You declined this sign-in. You can close this window."
	oauthFinishedDevice   = "This sign-in is finished. Return to your terminal."
	oauthFinishedDeviceNo = "Declined. Nothing was signed in."
)

// oauthNotLive answers a request naming a flow that is not live. A tombstone
// is looked up by id alone (the approval cleared the cookie): it changes no
// state and reveals only the outcome of a flow whose 192-bit id the
// requester holds. It issues nothing: no code, no redirect, no audit row.
func (s *Server) oauthNotLive(w http.ResponseWriter, r *http.Request, id string) {
	now := time.Now().UTC()
	if t, ok := s.oauthFlows.tombstone(id, now); ok {
		s.logFlow("flow_repeat", id, t.created, now)
		msg := oauthFinishedApproved
		switch {
		case t.device && t.approved:
			msg = oauthFinishedDevice
		case t.device:
			msg = oauthFinishedDeviceNo
		case !t.approved:
			msg = oauthFinishedDeclined
		}
		s.oauthPage(w, http.StatusOK, msg)
		return
	}
	s.logFlow("flow_expired", id, time.Time{}, now)
	if s.oauthMembers != nil && s.oauthSessionUser(r) != nil {
		s.oauthPage(w, http.StatusBadRequest, oauthExpiredSignedIn)
		return
	}
	s.oauthPage(w, http.StatusBadRequest, oauthExpired)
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
		s.oauthPage(w, http.StatusMethodNotAllowed, "This address takes a GET or a POST.")
	}
}

func (s *Server) oauthConsentPage(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("flow")
	fl := s.oauthFlowFor(r, id)
	if fl == nil {
		// Not dropped: a browser without the flow's cookie must not be able
		// to cancel someone else's sign-in. An expired flow is deleted on read.
		clearFlowCookie(w)
		s.oauthNotLive(w, r, id)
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
			s.oauthPage(w, http.StatusInternalServerError, "Vornik could not start the approval. Try again.")
			return
		}
		token = t
		http.SetCookie(w, &http.Cookie{Name: authsession.CSRFCookieName, Value: token, Path: "/", MaxAge: int(oauthFlowTTL.Seconds()),
			HttpOnly: false, Secure: true, SameSite: http.SameSiteLaxMode})
	}
	page := OAuthConsentPage{Title: oauthConsentTitle, Flow: fl.ID, App: fl.ClientName, AppHost: fl.ClientHost, LocalApp: fl.LocalApp,
		DeviceCode: fl.DeviceUserCode, CSRF: token, CSRFName: authsession.CSRFCookieName}
	if s.oauthMembers == nil {
		page.Community = true
		s.renderOAuthConsent(w, page)
		return
	}
	who := s.oauthSessionUser(r)
	if who == nil {
		http.Redirect(w, r, "/ui/login?next="+url.QueryEscape(oauthConsentPath+"?flow="+fl.ID), http.StatusFound)
		return
	}
	if o.MemberDefault == nil {
		// Unset is a setup gap, not a membership one (GitHub #1039).
		s.oauthPage(w, http.StatusForbidden, "Connecting apps is not set up on this Vornik yet: an administrator sets companion.oauth.member_default.")
		return
	}
	// The projects offered: member_default first, then each member_projects
	// entry the user is allowed (GitHub #1085). An admin is allowed every
	// project, but only one with an entry is offered.
	offered := offeredMemberEntries(o, who)
	if len(offered) == 0 {
		s.oauthPage(w, http.StatusForbidden, "You are not a member of this project, so you cannot connect an app to it.")
		return
	}
	entry := offered[0]
	if p := r.URL.Query().Get("project"); p != "" {
		if entry = findMemberEntry(offered, p); entry == nil {
			s.oauthPage(w, http.StatusForbidden, "This project is not offered to you, so you cannot connect an app to it.")
			return
		}
	}
	page.User, page.Project = who.display, entry.Project
	if entry.GrantsNothing() {
		// GitHub #1112: an entry with no workflows and no memory or skill
		// right would mint a key that can do nothing.
		s.oauthPage(w, http.StatusForbidden, "This project's connect settings grant nothing; ask the administrator.")
		return
	}
	page.Rights = memberDefaultRights(entry.Workflows, len(entry.Workflows) == 0, entry.Tools, entry.BudgetUSD, entry.MemoryRead, entry.MemoryWrite, entry.SkillRead)
	page.RepoScope, page.RepoScopeEditable = entry.DefaultRepoScope, true
	page.EntryHash = memberEntryHash(entry)
	if k, err := s.existingConnectorKey(r.Context(), who, entry.Project); err == nil && k != nil {
		// An existing key keeps the rights it was minted with; the page shows
		// those, not the entry's (LLD 25 F2.4: rights come from the key).
		budget := 0.0
		if k.BudgetCapUSD != nil {
			budget = *k.BudgetCapUSD
		}
		page.Rights = memberDefaultRights(k.AllowedWorkflows, k.DelegateDisabled, k.AllowedTools, budget, k.MemoryRead, k.MemoryWrite, k.SkillRead)
		page.RepoScope, page.RepoScopeEditable = k.DefaultRepoScope, false
	}
	if len(offered) > 1 {
		for _, e := range offered {
			link := oauthConsentPath + "?" + url.Values{"flow": {fl.ID}, "project": {e.Project}}.Encode()
			page.Projects = append(page.Projects, OAuthProjectChoice{Project: e.Project, Link: link, Current: e.Project == entry.Project})
		}
	}
	s.renderOAuthConsent(w, page)
}

// offeredMemberEntries is what a member may connect an app to (GitHub #1085):
// member_default, then each member_projects entry, each kept only when the
// user is allowed its project. A project with no entry is never offered,
// whatever the user's role.
func offeredMemberEntries(o *config.CompanionOAuthConfig, who *oauthMember) []*config.CompanionOAuthMemberDefault {
	if o == nil || o.MemberDefault == nil {
		return nil
	}
	all := append([]config.CompanionOAuthMemberDefault{*o.MemberDefault}, o.MemberProjects...)
	var out []*config.CompanionOAuthMemberDefault
	for i := range all {
		if who.mayUse(all[i].Project) {
			out = append(out, &all[i])
		}
	}
	return out
}

func findMemberEntry(entries []*config.CompanionOAuthMemberDefault, project string) *config.CompanionOAuthMemberDefault {
	for _, e := range entries {
		if e.Project == project {
			return e
		}
	}
	return nil
}

// memberEntryHash identifies an entry by every field, so minting can refuse
// an entry a reload changed after the consent page showed it.
func memberEntryHash(e *config.CompanionOAuthMemberDefault) string {
	b, _ := json.Marshal(e)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// errMemberEntryChanged: the entry the page showed was removed or changed,
// or the user is no longer allowed it, before the key was minted.
var errMemberEntryChanged = errors.New("the project's connect settings changed before approval")

func (s *Server) oauthConsentDecide(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, oauthFormMax)
	// The token is checked from the form's first field before ParseForm reads
	// the rest, as the console's gate does.
	// Same-origin, and the double-submit token required: the console's gate
	// skips the token when no cookie is present, but every consent page sets
	// one, so a POST without it did not come from that page (fd1a F1).
	if !approval.SameOrigin(r) || csrfCookieValue(r) == "" || !csrfDoubleSubmitOK(r) {
		s.oauthPage(w, http.StatusForbidden, "This approval did not come from Vornik's own page. Start again from the app.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.oauthPage(w, http.StatusBadRequest, "The form could not be read.")
		return
	}
	id := r.PostForm.Get("flow")
	fl := s.oauthFlowFor(r, id)
	if fl == nil {
		// Not dropped: a browser without the flow's cookie must not be able
		// to cancel someone else's sign-in. An expired flow is deleted on read.
		// approval.SameOrigin and the CSRF double-submit check run before any
		// flow lookup, so a tombstoned id is answered only to a same-origin
		// POST carrying the token (#1107, TestOAuthFlow1107_ATombstoneNeedsTheCSRFToken).
		s.oauthNotLive(w, r, id)
		return
	}
	if fl.DeviceID != "" && r.PostForm.Get("decision") != "approve" {
		s.oauthDeviceDecide(w, r, fl, false, "", "", "")
		return
	}
	if r.PostForm.Get("decision") != "approve" {
		s.oauthFlows.drop(fl.ID)
		s.oauthFlows.remember(fl, false, time.Now().UTC())
		s.logFlow("flow_declined", fl.ID, fl.Created, time.Now().UTC())
		clearFlowCookie(w)
		s.oauthAudit(r, "companion.oauth.denied", fl.ClientID, "the person declined")
		s.oauthRedirectError(w, r, fl.RedirectURI, fl.State, "access_denied", "the person declined")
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
	if fl.DeviceID != "" {
		s.oauthDeviceDecide(w, r, fl, true, keyID, userID, who)
		return
	}
	now := time.Now().UTC()
	raw := "vo_ac_" + randomToken(32)
	if err := s.companionOAuth.CreateOAuthCode(r.Context(), persistence.OAuthCode{
		ID: "oac_code_" + randomToken(12), CodeHash: auth.HashOAuthToken(raw), ClientID: fl.ClientID, KeyID: keyID, UserID: userID,
		RedirectURI: fl.RedirectURI, CodeChallenge: fl.Challenge, Resource: fl.Resource, FamilyID: "oaf_" + randomToken(12),
		ExpiresAt: now.Add(oauthCodeTTL), CreatedAt: now,
	}); err != nil {
		s.oauthPage(w, http.StatusInternalServerError, "Vornik could not complete the approval. Start again from the app.")
		return
	}
	s.oauthFlows.drop(fl.ID)
	s.oauthFlows.remember(fl, true, now)
	s.logFlow("flow_approved", fl.ID, fl.Created, now)
	clearFlowCookie(w)
	s.oauthAudit(r, "companion.oauth.approved", fl.ClientID, who+" key "+keyID)
	v := url.Values{"code": {raw}}
	if fl.State != "" {
		v.Set("state", fl.State)
	}
	s.clientRedirect(w, r, fl.RedirectURI, v, http.StatusSeeOther)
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
		s.oauthPage(w, http.StatusUnauthorized, "Your Vornik session ended. Start again from the app.")
		return "", "", false
	}
	o, _ := s.oauthState()
	if o == nil || o.MemberDefault == nil {
		// Unset is a setup gap, not a membership one (GitHub #1039).
		s.oauthPage(w, http.StatusForbidden, "Connecting apps is not set up on this Vornik yet: an administrator sets companion.oauth.member_default.")
		return "", "", false
	}
	// The project comes from the form and is checked again against what the
	// user is offered (GitHub #1085). A form with none is member_default's.
	project := r.PostFormValue("project")
	if project == "" {
		project = o.MemberDefault.Project
	}
	entry := findMemberEntry(offeredMemberEntries(o, who), project)
	if entry == nil {
		s.oauthAudit(r, "companion.oauth.refused", "", "user:"+who.userID+" project "+project+" not offered")
		s.oauthPage(w, http.StatusForbidden, "You are not a member of this project, so you cannot connect an app to it.")
		return "", "", false
	}
	// The repo scope typed at consent applies only to a key this approval
	// creates; an existing key keeps its own (GitHub #1032).
	scope, err := CheckRepoScope(r.PostFormValue("repo_scope"))
	if err != nil {
		s.oauthPage(w, http.StatusBadRequest, "The repo scope is too long. Go back and shorten it.")
		return "", "", false
	}
	key, err := s.connectorKeyFor(r.Context(), who, entry.Project, scope, r.PostFormValue("entry_hash"))
	if errors.Is(err, errMemberEntryChanged) {
		s.oauthAudit(r, "companion.oauth.refused", "", "user:"+who.userID+" project "+entry.Project+" changed before approval")
		s.oauthPage(w, http.StatusConflict, "The project's connect settings changed while you were approving. Start again from the app.")
		return "", "", false
	}
	if err != nil {
		s.oauthPage(w, http.StatusInternalServerError, "Vornik could not prepare your connector key. Try again.")
		return "", "", false
	}
	return key, who.userID, true
}

// existingConnectorKey returns the member's oldest active connector key in
// project, owned through user_identities (channel api_key), or nil.
func (s *Server) existingConnectorKey(ctx context.Context, who *oauthMember, project string) (*persistence.APIKey, error) {
	keys, err := s.apiKeyRepo.ListByProject(ctx, project)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	sort.Slice(keys, func(i, j int) bool { return keys[i].CreatedAt.Before(keys[j].CreatedAt) })
	for _, k := range keys {
		if k.ClientKind != connectorClientKind || k.RevokedAt != nil || (k.ExpiresAt != nil && !now.Before(*k.ExpiresAt)) {
			continue
		}
		rows, rerr := s.oauthMembers.ResolvePrincipalRows(ctx, "api_key", k.ID)
		if rerr == nil && len(rows) > 0 && rows[0].UserID == who.userID {
			return k, nil
		}
	}
	return nil, nil
}

// connectorKeyFor finds the member's active connector key in project, or
// mints one from that project's entry (member_default or a member_projects
// entry, GitHub #1085) with the repo scope chosen at consent. Under the mint
// lock it re-reads the live entry: one removed, changed since the page showed
// it (shownHash; a form without one is refused, GitHub #1108 item 7), or no
// longer allowed to the user is refused, never replaced by member_default.
func (s *Server) connectorKeyFor(ctx context.Context, who *oauthMember, project, scope, shownHash string) (string, error) {
	s.oauthMintMu.Lock()
	defer s.oauthMintMu.Unlock()
	o, _ := s.oauthState()
	if o == nil || o.MemberDefault == nil {
		// A reload removed member_default (or turned the surface off) after
		// the decision handler checked it (GitHub #1039): refuse, never mint.
		return "", errors.New("companion.oauth.member_default is not set")
	}
	// The project must still be offered to the user, for an existing key as
	// for a new one (code review 90f9: the existing-key return came first).
	md := findMemberEntry(offeredMemberEntries(o, who), project)
	if md == nil {
		return "", errMemberEntryChanged
	}
	existing, err := s.existingConnectorKey(ctx, who, project)
	if err != nil {
		return "", err
	}
	if existing != nil {
		return existing.ID, nil // its own rights, as the page showed
	}
	if memberEntryHash(md) != shownHash {
		return "", errMemberEntryChanged
	}
	if md.GrantsNothing() {
		return "", errMemberEntryChanged // the page refuses it too (#1112)
	}
	now := time.Now().UTC()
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
		ClientKind: connectorClientKind, SessionLabel: "connector: " + who.display, DefaultRepoScope: scope,
		MemoryRead: md.MemoryRead || md.MemoryWrite, MemoryWrite: md.MemoryWrite, SkillRead: md.SkillRead,
		// GitHub #1112: no workflows means no delegation (nil AllowedWorkflows
		// alone would mean every workflow), and the entry's tools are the
		// key's tool list.
		DelegateDisabled: len(md.Workflows) == 0, AllowedTools: md.Tools,
		// GitHub #1109: the entry's default remember expiry.
		RememberDefaultTTLDays: md.RememberDefaultTTLDays,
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
		s.oauthPage(w, http.StatusForbidden, shown)
		return nil, false
	}
	if s.oauthKeyLocks.locked(addr, now) {
		s.oauthAudit(r, "companion.oauth.key_refused", fl.ClientID, "key "+prefix+": locked out")
		s.oauthPage(w, http.StatusTooManyRequests, "Too many failed attempts with this key. Wait 15 minutes, then start again from the app.")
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
func memberDefaultRights(workflows []string, delegateDisabled bool, tools []string, budget float64, memRead, memWrite, skillRead bool) []string {
	var out []string
	switch {
	case delegateDisabled:
		out = append(out, "start no tasks")
	case len(workflows) > 0:
		out = append(out, "run these workflows: "+strings.Join(workflows, ", "))
	default:
		// A key minted before #1112 from an entry with no workflows: nil
		// AllowedWorkflows means every workflow, so the page says so.
		out = append(out, "run any workflow")
	}
	if tools != nil {
		out = append(out, "use only these tools: "+strings.Join(tools, ", "))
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

// OAuthConsentPage is what the consent page shows (LLD 25 F2.4). The api
// handler builds it after every check; a renderer only draws it (F5.3).
// OAuthProjectChoice is one project a member may connect to, linked so a
// pick reloads the consent page for it (GitHub #1085).
type OAuthProjectChoice struct {
	Project, Link string
	Current       bool
}

type OAuthConsentPage struct {
	Title, Flow, App, CSRF, CSRFName, User, Project string
	Rights                                          []string
	Community                                       bool
	// AppHost is the host a metadata-document client's description came
	// from (LLD 25 F6); empty for a registered client.
	AppHost string
	// LocalApp: the redirect goes to a program on the person's own machine
	// (loopback or a private-use scheme); the page says so (LLD 25 F7).
	LocalApp bool
	// DeviceEntry renders the user-code form of /oauth/device instead of a
	// consent (F4.1 A); Problem is a message shown above it.
	DeviceEntry bool
	Problem     string
	// DeviceCode is the user code of a device sign-in, shown so the person
	// can check it against their terminal (F4.1 A, review 8f2d F3).
	DeviceCode string
	// RepoScope is the repo scope the member's connector key falls back to
	// (GitHub #1032, LLD 25 F5.4). RepoScopeEditable is true when this
	// approval creates the key; an existing key shows its scope read-only,
	// changed on the account page.
	RepoScope         string
	RepoScopeEditable bool
	// Projects lists the member's choices when more than one is offered;
	// EntryHash identifies the entry shown, so minting can refuse one a reload
	// changed meanwhile (GitHub #1085).
	Projects  []OAuthProjectChoice
	EntryHash string
}

// OAuthMessagePage is the OAuth error or notice page: a fixed,
// daemon-built message.
type OAuthMessagePage struct {
	Title, Message string
}

// OAuthPageRenderer draws an OAuth page with the console's templates
// (oauth_consent.html with an OAuthConsentPage, oauth_message.html with an
// OAuthMessagePage) and writes it with status. It returns an error only
// when it has written nothing, so the caller may serve the plain page
// instead; after writing it must return nil (LLD 25 F5.3, review bb09 F2).
type OAuthPageRenderer func(w http.ResponseWriter, status int, name string, data any) error

// oauthConsentTitle is the consent page's title and heading (LLD 25 F5.2).
const oauthConsentTitle = "Connect an app to Vornik MCP"

// SetOAuthPageRenderer installs the console renderer for the OAuth pages.
// The daemon wiring calls it once the console exists; until then, and in
// any build without the console, the pages fall back to the plain inline
// templates below.
func (s *Server) SetOAuthPageRenderer(f OAuthPageRenderer) {
	s.oauthRenderer.Store(&f)
}

// drawOAuthPage tries the console renderer and reports whether it wrote.
func (s *Server) drawOAuthPage(w http.ResponseWriter, status int, name string, data any) bool {
	f := s.oauthRenderer.Load()
	if f == nil || *f == nil {
		return false
	}
	if err := (*f)(w, status, name, data); err != nil {
		s.logger.Warn().Err(err).Str("page", name).Msg("companion OAuth: console page failed; plain page served")
		return false
	}
	return true
}

var oauthConsentTmpl = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>body{font-family:system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem;line-height:1.5}
button{padding:.5rem 1rem;margin-right:.5rem}input{width:100%;padding:.4rem;box-sizing:border-box}.warn{color:#8a4b00}</style></head>
<body><main>
{{if .DeviceEntry}}
<h1>Sign in a device to Vornik MCP</h1>
{{if .Problem}}<p class="warn">{{.Problem}}</p>{{end}}
<p>Type the code your terminal shows.</p>
<form method="post" action="/oauth/device">
<input type="hidden" name="{{.CSRFName}}" value="{{.CSRF}}">
<label>Code <input type="text" name="user_code" autocomplete="off" autocapitalize="characters" required></label>
<p><button type="submit">Continue</button></p>
</form>
{{else if .Community}}
<h1>Connect {{.App}} to Vornik MCP</h1>
{{if .AppHost}}<p>Described at <strong>{{.AppHost}}</strong></p>{{end}}
{{if .LocalApp}}<p>This connects an app on the computer you are using.</p>{{end}}
{{if .DeviceCode}}<p>Check that your terminal shows the code <strong>{{.DeviceCode}}</strong>.</p>{{end}}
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
<h1>Connect {{.App}} to Vornik MCP</h1>
{{if .AppHost}}<p>Described at <strong>{{.AppHost}}</strong></p>{{end}}
{{if .LocalApp}}<p>This connects an app on the computer you are using.</p>{{end}}
{{if .DeviceCode}}<p>Check that your terminal shows the code <strong>{{.DeviceCode}}</strong>.</p>{{end}}
{{if .Projects}}<p>Connect to: {{range .Projects}}{{if .Current}}<strong>{{.Project}}</strong>{{else}}<a href="{{.Link}}">{{.Project}}</a>{{end}} {{end}}</p>{{end}}
<p>Approving connects {{.App}} (as it names itself) to your Vornik access in the project <strong>{{.Project}}</strong>. It will be able to:</p>
<ul>{{range .Rights}}<li>{{.}}</li>{{else}}<li>use the project's companion tools</li>{{end}}</ul>
<form method="post" action="/oauth/consent">
<input type="hidden" name="{{.CSRFName}}" value="{{.CSRF}}">
<input type="hidden" name="flow" value="{{.Flow}}">
<input type="hidden" name="project" value="{{.Project}}">
<input type="hidden" name="entry_hash" value="{{.EntryHash}}">
{{if .RepoScopeEditable}}<label>Repo scope (optional) <input type="text" name="repo_scope" value="{{.RepoScope}}" maxlength="512"></label>
{{else}}<p>Repo scope: <strong>{{if .RepoScope}}{{.RepoScope}}{{else}}none{{end}}</strong> (change it on your account page)</p>{{end}}
<p><button type="submit" name="decision" value="approve">Approve</button>
<button type="submit" name="decision" value="deny">Cancel</button></p>
</form>
{{end}}
</main></body></html>`))

func (s *Server) renderOAuthConsent(w http.ResponseWriter, v OAuthConsentPage) {
	if s.drawOAuthPage(w, http.StatusOK, "oauth_consent.html", v) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = oauthConsentTmpl.Execute(w, v)
}

var oauthPageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Vornik</title><style>body{font-family:system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem}</style></head>
<body><main><p>{{.}}</p></main></body></html>`))

// oauthPage is the error page: a fixed, daemon-built message.
func (s *Server) oauthPage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	if s.drawOAuthPage(w, status, "oauth_message.html", OAuthMessagePage{Title: "Vornik MCP", Message: msg}) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = oauthPageTmpl.Execute(w, msg)
}
