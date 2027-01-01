package api

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"vornik.io/vornik/internal/approval"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// The device authorization grant (RFC 8628) for vornikctl companion login
// (LLD 25 F4.1 A, GitHub #1024). The client asks for a device code and a
// short user code; the person types the user code at /oauth/device in any
// browser, which opens an ordinary consent flow (so every consent check
// applies); the client polls the token endpoint until the person approves
// or denies.

const (
	oauthDeviceAuthorizationPath = "/oauth/device_authorization"
	oauthDevicePath              = "/oauth/device"
	oauthDeviceGrantType         = "urn:ietf:params:oauth:grant-type:device_code"
	oauthDeviceCodeTTL           = 10 * time.Minute
	oauthDeviceInterval          = 5                                  // seconds; slow_down adds this much again
	userCodeAlphabet             = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford base32: no I, L, O, U; shown as XXXX-XXXX
)

// newUserCode returns 8 Crockford base32 characters (40 bits).
func newUserCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 8)
	for i, c := range b {
		out[i] = userCodeAlphabet[int(c)%len(userCodeAlphabet)]
	}
	return string(out), nil
}

// normalizeUserCode uppercases and drops separators, so "abcd-efgh" and
// "ABCD EFGH" are the same code.
func normalizeUserCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if strings.ContainsRune(userCodeAlphabet, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// oauthDeviceAuthorization starts a device sign-in (RFC 8628 §3.1).
func (s *Server) oauthDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	_, base := s.oauthState()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "use POST")
		return
	}
	if s.oauthLimit(w, r, "register") {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthFormMax)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body is not a form")
		return
	}
	clientID := r.PostForm.Get("client_id")
	client, err := s.companionOAuth.GetOAuthClient(r.Context(), clientID)
	if errors.Is(err, persistence.ErrNotFound) {
		s.oauthAuditStranger(r, "companion.oauth.refused", clientID, "device authorization for an unknown client")
		oauthError(w, http.StatusUnauthorized, "invalid_client", "unknown client_id")
		return
	}
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "the client could not be read")
		return
	}
	device := "vo_dc_" + randomToken(32)
	now := s.deviceNow()
	// user_code_hash is unique; a collision among live codes (40 bits) is
	// rare, and a fresh code is drawn for it (review 8f2d F9).
	var userCode string
	var err2 error
	for attempt := 0; attempt < 3; attempt++ {
		if userCode, err2 = newUserCode(); err2 != nil {
			break
		}
		err2 = s.companionOAuth.CreateOAuthDeviceCode(r.Context(), persistence.OAuthDeviceCode{
			ID: "odc_" + randomToken(12), DeviceCodeHash: auth.HashOAuthToken(device), UserCodeHash: auth.HashOAuthToken(userCode),
			ClientID: client.ID, Resource: base + companionMCPPath, FamilyID: "oaf_" + randomToken(12),
			Status: persistence.OAuthDevicePending, IntervalSeconds: oauthDeviceInterval,
			ExpiresAt: now.Add(oauthDeviceCodeTTL), CreatedAt: now,
		})
		if err2 == nil {
			break
		}
	}
	if err2 != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "the device code could not be stored")
		return
	}
	s.oauthAuditStranger(r, "companion.oauth.device_authorization", client.ID, "device sign-in started")
	w.Header().Set("Cache-Control", "no-store")
	// No verification_uri_complete: a user code in a URL lands in browser
	// history and access logs (RFC 8628 §5.6); the person types it.
	respondJSON(w, http.StatusOK, map[string]any{
		"device_code":      device,
		"user_code":        userCode[:4] + "-" + userCode[4:],
		"verification_uri": base + oauthDevicePath,
		"expires_in":       int(oauthDeviceCodeTTL.Seconds()),
		"interval":         oauthDeviceInterval,
	})
}

// oauthDevice is the page where a person types the user code. A correct
// code opens an ordinary consent flow for the device code, so the approval
// passes every consent check (F4.1 A).
func (s *Server) oauthDevice(w http.ResponseWriter, r *http.Request) {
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
		s.renderDeviceEntry(w, r, "")
	case http.MethodPost:
		s.oauthDeviceEnter(w, r)
	default:
		s.oauthPage(w, http.StatusMethodNotAllowed, "This address takes a GET or a POST.")
	}
}

func (s *Server) renderDeviceEntry(w http.ResponseWriter, r *http.Request, problem string) {
	token := csrfExpectedToken(r)
	if token == "" {
		t, err := newCSRFToken()
		if err != nil {
			s.oauthPage(w, http.StatusInternalServerError, "Vornik could not start the sign-in. Try again.")
			return
		}
		token = t
		http.SetCookie(w, &http.Cookie{Name: authsession.CSRFCookieName, Value: token, Path: "/", MaxAge: int(oauthFlowTTL.Seconds()),
			HttpOnly: false, Secure: true, SameSite: http.SameSiteLaxMode})
	}
	s.renderOAuthConsent(w, OAuthConsentPage{Title: "Sign in a device to Vornik MCP", DeviceEntry: true, Problem: problem,
		CSRF: token, CSRFName: authsession.CSRFCookieName})
}

func (s *Server) oauthDeviceEnter(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, oauthFormMax)
	if !approval.SameOriginStrict(r) || !csrfDoubleSubmitOK(r) {
		s.oauthPage(w, http.StatusForbidden, "This form did not come from Vornik's own page. Start again from your terminal.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.oauthPage(w, http.StatusBadRequest, "The form could not be read.")
		return
	}
	addr, now := clientIPFromRequest(r), s.deviceNow()
	if s.oauthKeyLocks.locked("device:"+addr, now) {
		s.oauthAuditStranger(r, "companion.oauth.device_refused", "", "user code: locked out")
		s.oauthPage(w, http.StatusTooManyRequests, "Too many wrong codes. Wait 15 minutes, then start again from your terminal.")
		return
	}
	code := normalizeUserCode(r.PostForm.Get("user_code"))
	d, err := s.companionOAuth.OAuthDeviceCodeByUserCode(r.Context(), auth.HashOAuthToken(code))
	if err != nil || d.Status != persistence.OAuthDevicePending || !now.Before(d.ExpiresAt) {
		s.oauthKeyLocks.failed("device:"+addr, now)
		s.oauthAuditStranger(r, "companion.oauth.device_wrong_code", "", "a user code that is wrong, used or expired")
		s.renderDeviceEntry(w, r, "That code is wrong or has expired. Check it in your terminal, or start again there.")
		return
	}
	s.oauthKeyLocks.succeeded("device:" + addr)
	client, err := s.companionOAuth.GetOAuthClient(r.Context(), d.ClientID)
	if err != nil {
		s.oauthPage(w, http.StatusInternalServerError, "Vornik could not read the app. Start again from your terminal.")
		return
	}
	fl := &oauthFlow{ID: randomToken(24), ClientID: client.ID, ClientName: client.Name, DeviceID: d.ID, Resource: d.Resource,
		DeviceUserCode: code[:4] + "-" + code[4:], Addr: addr, Created: now}
	if !s.oauthFlows.put(fl, now) {
		s.oauthPage(w, http.StatusServiceUnavailable, "Too many sign-ins are in progress. Try again in a few minutes.")
		return
	}
	s.logFlow("flow_started", fl.ID, fl.Created, now)
	http.SetCookie(w, &http.Cookie{Name: oauthFlowCookie, Value: fl.ID, Path: "/oauth/", MaxAge: int(oauthFlowTTL.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, oauthConsentPath+"?flow="+url.QueryEscape(fl.ID), http.StatusSeeOther)
}

// oauthDeviceDecide records a consent decision on a device flow: no
// redirect, a page telling the person to return to their terminal.
func (s *Server) oauthDeviceDecide(w http.ResponseWriter, r *http.Request, fl *oauthFlow, approve bool, keyID, userID, who string) {
	ok, err := s.companionOAuth.DecideOAuthDeviceCode(r.Context(), fl.DeviceID, approve, keyID, userID, s.deviceNow())
	s.oauthFlows.drop(fl.ID)
	clearFlowCookie(w)
	if err == nil && ok {
		// Only a recorded decision leaves a tombstone (GitHub #1107).
		now := time.Now().UTC()
		s.oauthFlows.remember(fl, approve, now)
		event := "flow_declined"
		if approve {
			event = "flow_approved"
		}
		s.logFlow(event, fl.ID, fl.Created, now)
	}
	switch {
	case err != nil:
		s.oauthPage(w, http.StatusInternalServerError, "Vornik could not record the decision. Start again from your terminal.")
	case !ok:
		s.oauthPage(w, http.StatusConflict, "This sign-in was already decided. Start again from your terminal if you need to.")
	case approve:
		s.oauthAudit(r, "companion.oauth.device_approved", fl.ClientID, who+" key "+keyID)
		s.oauthPage(w, http.StatusOK, "Signed in. You can close this page and return to your terminal.")
	default:
		s.oauthAuditStranger(r, "companion.oauth.denied", fl.ClientID, "the person declined a device sign-in")
		s.oauthPage(w, http.StatusOK, "Declined. Nothing was signed in.")
	}
}

// oauthDeviceToken is the device_code grant at the token endpoint (RFC 8628
// §3.4, §3.5). It uses the config the token endpoint read, as the other
// grants do, so a reload between two reads cannot hand oauthIssue a nil
// config (GitHub #1108 item 6).
func (s *Server) oauthDeviceToken(w http.ResponseWriter, r *http.Request, o *config.CompanionOAuthConfig, resource string) {
	f, now := r.PostForm, s.deviceNow()
	// The server has one resource; a request naming another is refused, as
	// the code exchange refuses it (review 8f2d F1).
	if f.Get("resource") != "" && f.Get("resource") != resource {
		oauthError(w, http.StatusBadRequest, "invalid_target", "the resource is not this server's")
		return
	}
	hash := auth.HashOAuthToken(f.Get("device_code"))
	d, err := s.companionOAuth.PollOAuthDeviceCode(r.Context(), hash, now)
	if errors.Is(err, persistence.ErrNotFound) {
		s.oauthRefuseStranger(w, r, "unknown device code")
		return
	}
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "the device code could not be checked")
		return
	}
	switch {
	case d.ClientID != f.Get("client_id"):
		// Anyone can be issued a device code, so holding one proves nothing.
		s.oauthAuditStranger(r, "companion.oauth.refused", d.ClientID, "invalid_grant: the device code was issued to another client")
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the device code was issued to another client")
		return
	case !now.Before(d.ExpiresAt):
		oauthError(w, http.StatusBadRequest, "expired_token", "the device code expired; start again")
		return
	case d.Status == persistence.OAuthDeviceDenied:
		oauthError(w, http.StatusBadRequest, "access_denied", "the person declined")
		return
	case d.Status == persistence.OAuthDevicePending:
		pollInterval := time.Duration(d.IntervalSeconds) * time.Second
		if polledTooSoon := d.LastPolledAt != nil && now.Sub(*d.LastPolledAt) < pollInterval; polledTooSoon {
			_ = s.companionOAuth.SlowDownOAuthDeviceCode(r.Context(), d.ID, oauthDeviceInterval)
			oauthError(w, http.StatusBadRequest, "slow_down", "poll less often")
			return
		}
		oauthError(w, http.StatusBadRequest, "authorization_pending", "the person has not decided yet")
		return
	}
	won, err := s.companionOAuth.ConsumeOAuthDeviceCode(r.Context(), hash, now)
	if errors.Is(err, persistence.ErrOAuthConsumed) {
		s.oauthAuditProven(r, "companion.oauth.code_reuse", won.ClientID, "device code used twice; "+revokedText(won.FamilyID, s.endOAuthFamily(r, won.FamilyID, now)))
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the device code was already used")
		return
	}
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "the device code could not be claimed")
		return
	}
	s.oauthIssue(w, r, o, won.ClientID, won.KeyID, won.UserID, resource, won.FamilyID, now, now, "companion.oauth.device_exchange")
}

// deviceNow is the device grant's current time: oauthDeviceNow when a test
// pinned it, else the wall clock, in UTC.
func (s *Server) deviceNow() time.Time {
	if s.oauthDeviceNow != nil {
		return s.oauthDeviceNow().UTC()
	}
	return time.Now().UTC()
}
