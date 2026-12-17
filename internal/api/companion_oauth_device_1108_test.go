package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// GitHub #1108 item 6 (2026.12.3 audit, OAuth device grant): the device_code
// grant read the OAuth config again instead of taking the token endpoint's,
// so a reload that turned OAuth off between the two reads handed a nil
// config to oauthIssue (a panic, recovered per request). It now takes the
// caller's config. The test turns OAuth off after the token endpoint read
// its config and before the grant issues.
func TestDevice1108Item6_TheGrantUsesTheCallersConfig(t *testing.T) {
	e := newOAuthEnv673(t)
	pinned := time.Now().UTC()
	e.s.oauthDeviceNow = func() time.Time { return pinned }
	client := registerDevice(e)
	device, user := startDevice(e, client)
	raw, _ := e.companionKey(nil)
	b := e.browser()
	_, flow := enterCode(b, user)
	if done := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673); done.Code != http.StatusOK {
		t.Fatalf("approval: %d %q", done.Code, done.Body.String())
	}

	o, base := e.s.oauthState()
	if o == nil {
		t.Fatal("OAuth is not on in the fixture")
	}
	e.cfg.Companion.OAuth.Enabled = false // the reload lands here
	form := url.Values{"grant_type": {oauthDeviceGrantType}, "device_code": {device}, "client_id": {client}}
	req := httptest.NewRequest(http.MethodPost, oauthTokenPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := req.ParseForm(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.s.oauthDeviceToken(rec, req, o, base+companionMCPPath)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out["access_token"] == nil {
		t.Fatalf("token with the caller's config: %d %v", rec.Code, out)
	}
}
