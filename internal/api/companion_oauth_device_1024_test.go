package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/persistence"
)

// LLD 25 F4.1 A (GitHub #1024): the device authorization grant (RFC 8628)
// for vornikctl companion login.

func registerDevice(e *oauthEnv673) string {
	e.t.Helper()
	rec := e.do(http.MethodPost, oauthRegisterPath, `{"client_name":"vornikctl on laptop","grant_types":["`+oauthDeviceGrantType+`","refresh_token"]}`, "application/json")
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("device client registration: %d %s", rec.Code, rec.Body.String())
	}
	return out["client_id"].(string)
}

func startDevice(e *oauthEnv673, client string) (device, user string) {
	e.t.Helper()
	rec := e.form(oauthDeviceAuthorizationPath, url.Values{"client_id": {client}})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out["verification_uri"] != base673+oauthDevicePath || out["interval"].(float64) != 5 ||
		out["expires_in"].(float64) != 600 || out["verification_uri_complete"] != nil {
		e.t.Fatalf("device authorization: %d %v", rec.Code, out)
	}
	return out["device_code"].(string), out["user_code"].(string)
}

func pollDevice(e *oauthEnv673, client, device string) (int, map[string]any) {
	rec := e.form(oauthTokenPath, url.Values{"grant_type": {oauthDeviceGrantType}, "device_code": {device}, "client_id": {client}})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// enterCode types the user code on /oauth/device and returns the flow id
// the consent page then shows.
func enterCode(b *browser673, code string) (*httptest.ResponseRecorder, string) {
	b.get(oauthDevicePath) // sets the CSRF cookie, as a browser loading the page does
	// The double-submit token must be the form's first field.
	body := authsession.CSRFCookieName + "=" + url.QueryEscape(b.cookies[authsession.CSRFCookieName]) + "&" +
		url.Values{"user_code": {code}}.Encode()
	req := httptest.NewRequest(http.MethodPost, oauthDevicePath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin673)
	req.Host = strings.TrimPrefix(origin673, "https://")
	rec := b.send(req)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if loc == nil {
		return rec, ""
	}
	return rec, loc.Query().Get("flow")
}

func TestDevice1024_DiscoveryAndRegistration(t *testing.T) {
	e := newOAuthEnv673(t)
	var doc map[string]any
	_ = json.Unmarshal(e.do(http.MethodGet, oauthServerMetadataPath, "", "").Body.Bytes(), &doc)
	if doc["device_authorization_endpoint"] != base673+oauthDeviceAuthorizationPath || !strings.Contains(strings.Join(func() []string {
		var g []string
		for _, x := range doc["grant_types_supported"].([]any) {
			g = append(g, x.(string))
		}
		return g
	}(), " "), oauthDeviceGrantType) {
		t.Fatalf("discovery %v", doc)
	}
	registerDevice(e)
	for name, body := range map[string]string{
		"no redirects, no grant types":   `{"client_name":"x"}`,
		"no redirects, other grants":     `{"client_name":"x","grant_types":["authorization_code"]}`,
		"no redirects, device plus code": `{"client_name":"x","grant_types":["` + oauthDeviceGrantType + `","refresh_token","authorization_code"]}`,
	} {
		if code := registerWithBody(e, body); code == http.StatusCreated {
			t.Errorf("%s registered", name)
		}
	}
}

func registerWithBody(e *oauthEnv673, body string) int {
	registerAddr++
	req := httptest.NewRequest(http.MethodPost, oauthRegisterPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1", registerAddr%250+1)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code
}

func TestDevice1024_ACommunitySignInEndToEnd(t *testing.T) {
	e := newOAuthEnv673(t)
	// The poll-interval rule is time-based; a pinned clock keeps the
	// "immediate second poll" immediate on a loaded host (it failed once at
	// 13 s under the batch gate, 2026-12-09).
	pinned := time.Now().UTC()
	e.s.oauthDeviceNow = func() time.Time { return pinned }
	client := registerDevice(e)
	device, user := startDevice(e, client)
	if code, out := pollDevice(e, client, device); code != http.StatusBadRequest || out["error"] != "authorization_pending" {
		t.Fatalf("first poll: %d %v", code, out)
	}
	if code, out := pollDevice(e, client, device); out["error"] != "slow_down" {
		t.Fatalf("an immediate second poll: %d %v", code, out)
	}
	raw, keyID := e.companionKey(nil)
	b := e.browser()
	rec, flow := enterCode(b, strings.ToLower(user)) // typed in lower case, with the dash
	if rec.Code != http.StatusSeeOther || flow == "" {
		t.Fatalf("entering the code: %d %s", rec.Code, rec.Body.String())
	}
	if page := b.get(oauthConsentPath + "?flow=" + flow); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "vornikctl on laptop") {
		t.Fatalf("consent page: %d", page.Code)
	}
	done := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673)
	if done.Code != http.StatusOK || done.Header().Get("Location") != "" || !strings.Contains(done.Body.String(), "return to your terminal") {
		t.Fatalf("approval: %d %q", done.Code, done.Body.String())
	}
	code, out := pollDevice(e, client, device)
	if code != http.StatusOK || out["access_token"] == nil || out["refresh_token"] == nil {
		t.Fatalf("token after approval: %d %v", code, out)
	}
	at, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(out["access_token"].(string)), time.Now())
	if err != nil || at.KeyID != keyID {
		t.Fatalf("the access token does not stand for the approving key: %+v %v", at, err)
	}
	// The device code used again revokes the family.
	if code, again := pollDevice(e, client, device); code != http.StatusBadRequest || again["error"] != "invalid_grant" {
		t.Fatalf("a reused device code: %d %v", code, again)
	}
	if e.live(out["access_token"].(string)) {
		t.Fatal("a reused device code left the family's token live")
	}
}

func TestDevice1024_DenyExpiryAndAnotherClient(t *testing.T) {
	e := newOAuthEnv673(t)
	client := registerDevice(e)
	device, user := startDevice(e, client)
	b := e.browser()
	_, flow := enterCode(b, user)
	b.get(oauthConsentPath + "?flow=" + flow)
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"deny"}}, origin673); rec.Header().Get("Location") != "" || !strings.Contains(rec.Body.String(), "Declined") {
		t.Fatalf("deny: %d %q", rec.Code, rec.Body.String())
	}
	if _, out := pollDevice(e, client, device); out["error"] != "access_denied" {
		t.Fatalf("after deny: %v", out)
	}
	// Another client's device code is refused.
	other := registerDevice(e)
	device2, _ := startDevice(e, client)
	if _, out := pollDevice(e, other, device2); out["error"] != "invalid_grant" {
		t.Fatalf("another client's device code: %v", out)
	}
	// An expired device code.
	device3, _ := startDevice(e, client)
	d, _ := e.repo.PollOAuthDeviceCode(context.Background(), auth.HashOAuthToken(device3), time.Now())
	expired := persistence.OAuthDeviceCode{ID: "odc_exp", DeviceCodeHash: auth.HashOAuthToken("vo_dc_expired"), UserCodeHash: auth.HashOAuthToken("EXPIRED1"),
		ClientID: client, Resource: d.Resource, FamilyID: "oaf_x", Status: persistence.OAuthDevicePending, IntervalSeconds: 5,
		ExpiresAt: time.Now().Add(-time.Minute), CreatedAt: time.Now().Add(-11 * time.Minute)}
	if err := e.repo.CreateOAuthDeviceCode(context.Background(), expired); err != nil {
		t.Fatal(err)
	}
	if _, out := pollDevice(e, client, "vo_dc_expired"); out["error"] != "expired_token" {
		t.Fatalf("an expired device code: %v", out)
	}
}

func TestDevice1024_WrongCodesLockTheAddressOut(t *testing.T) {
	e := newOAuthEnv673(t)
	b := e.browser()
	for i := 0; i < 5; i++ {
		rec, flow := enterCode(b, "WRONG-CODE")
		if flow != "" || !strings.Contains(rec.Body.String(), "wrong or has expired") {
			t.Fatalf("wrong code %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}
	if rec, _ := enterCode(b, "WRONG-CODE"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth wrong code: %d, want 429", rec.Code)
	}
}

// A device client registers no redirect, so /oauth/authorize can never
// complete for it: the empty redirect list confines it (F4.1 A).
func TestDevice1024_ADeviceClientCannotUseTheCodeFlow(t *testing.T) {
	e := newOAuthEnv673(t)
	client := registerDevice(e)
	if rec := e.browser().get(authorizeURL673(client, "s")); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Fatalf("authorize for a device client: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// The Enterprise path: the console session signs the device in to the
// member's connector key, and the consent page shows the typed code (review
// 8f2d F3, F10).
func TestDevice1024_AnEnterpriseMemberSignsADeviceIn(t *testing.T) {
	e, ids := newEnterpriseEnv673(t)
	client := registerDevice(e)
	device, user := startDevice(e, client)
	b := e.browser()
	b.cookies[authsession.SessionCookieName] = "tok-alice"
	b.cookies[authsession.CSRFCookieName] = authsession.CSRFToken("tok-alice")
	_, flow := enterCode(b, user)
	page := b.get(oauthConsentPath + "?flow=" + flow).Body.String()
	if !strings.Contains(page, user) || !strings.Contains(page, "Member alice") {
		t.Fatalf("the consent page does not show the typed code and the member: %s", page)
	}
	hash := entryHashField.FindStringSubmatch(page)[1] // #1108 item 7: the mint needs it
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "entry_hash": {hash}}, origin673); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	code, out := pollDevice(e, client, device)
	if code != http.StatusOK {
		t.Fatalf("token: %d %v", code, out)
	}
	at, _ := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(out["access_token"].(string)), time.Now())
	if at == nil || at.UserID != "alice" || ids.bound[at.KeyID] != "alice" {
		t.Fatalf("the token does not stand for alice's connector key: %+v", at)
	}
}

// A token request naming another resource is refused (review 8f2d F1); the
// device grant list is accepted in either order (F2).
func TestDevice1024_ResourceAndGrantOrder(t *testing.T) {
	e := newOAuthEnv673(t)
	client := registerDevice(e)
	device, _ := startDevice(e, client)
	rec := e.form(oauthTokenPath, url.Values{"grant_type": {oauthDeviceGrantType}, "device_code": {device}, "client_id": {client},
		"resource": {"https://other.example/mcp"}})
	if !strings.Contains(rec.Body.String(), "invalid_target") {
		t.Fatalf("another resource: %d %s", rec.Code, rec.Body.String())
	}
	if code := registerWithBody(e, `{"client_name":"x","grant_types":["refresh_token","`+oauthDeviceGrantType+`"]}`); code != http.StatusCreated {
		t.Fatalf("the device grant list in the other order: %d", code)
	}
}

// The poll interval decides slow_down, measured on the device grant's clock:
// a second poll within the interval slows the client down, one after it is
// still pending (2026-12-09: the end-to-end test failed once when a loaded
// host spread its two polls more than 5 s apart).
func TestDevice1024_PollIntervalUsesTheGrantClock(t *testing.T) {
	e := newOAuthEnv673(t)
	at := time.Now().UTC()
	e.s.oauthDeviceNow = func() time.Time { return at }
	client := registerDevice(e)
	device, _ := startDevice(e, client)
	if code, out := pollDevice(e, client, device); code != http.StatusBadRequest || out["error"] != "authorization_pending" {
		t.Fatalf("first poll: %d %v", code, out)
	}
	if _, out := pollDevice(e, client, device); out["error"] != "slow_down" {
		t.Fatalf("a poll at the same instant: %v, want slow_down", out)
	}
	at = at.Add(time.Duration(2*oauthDeviceInterval+1) * time.Second) // past the slowed-down interval
	if _, out := pollDevice(e, client, device); out["error"] != "authorization_pending" {
		t.Fatalf("a poll after the interval: %v, want authorization_pending", out)
	}
}
