package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// LLD 25 F7 (GitHub #1033 item 5): RFC 9207 iss on every client redirect,
// ChatGPT's stable callback by default, loopback redirects behind
// allow_loopback_redirects, and no fragments.

// registerWith registers a client from a fresh address each time, so a
// test's many registrations stay under the per-address limit (1/s, burst 5).
var registerAddr = 0

func registerWith(e *oauthEnv673, redirects ...string) (int, string) {
	b, _ := json.Marshal(map[string]any{"client_name": "CLI", "redirect_uris": redirects})
	registerAddr++
	req := httptest.NewRequest(http.MethodPost, oauthRegisterPath, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = fmt.Sprintf("203.0.113.%d:1", registerAddr%250+1)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	id, _ := out["client_id"].(string)
	return rec.Code, id
}

func authorizeTo(clientID, redirect, state string) string {
	return oauthAuthorizePath + "?" + url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect},
		"code_challenge": {challenge673(verifier673)}, "code_challenge_method": {"S256"}, "state": {state},
		"resource": {resource673}}.Encode()
}

func TestF7_DiscoveryAdvertisesIss(t *testing.T) {
	e := newOAuthEnv673(t)
	var doc map[string]any
	_ = json.Unmarshal(e.do(http.MethodGet, oauthServerMetadataPath, "", "").Body.Bytes(), &doc)
	if doc["authorization_response_iss_parameter_supported"] != true || doc["issuer"] != base673 {
		t.Fatalf("metadata %v", doc)
	}
}

func TestF7_EveryClientRedirectCarriesIss(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	b := e.browser()
	issOf := func(rec interface{ Header() http.Header }) string {
		u, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			return ""
		}
		return u.Query().Get("iss")
	}
	// Three authorize errors, with and without state.
	for name, q := range map[string]string{
		"unsupported_response_type": strings.Replace(authorizeURL673(client, "s"), "response_type=code", "response_type=token", 1),
		"invalid_request":           strings.Replace(authorizeURL673(client, ""), "code_challenge_method=S256", "code_challenge_method=plain", 1),
		"invalid_target":            strings.Replace(authorizeURL673(client, "s"), url.QueryEscape(resource673), url.QueryEscape("https://other.example/mcp"), 1),
	} {
		rec := b.get(q)
		if rec.Code != http.StatusFound || issOf(rec) != base673 {
			t.Errorf("%s: %d iss %q (location %q)", name, rec.Code, issOf(rec), rec.Header().Get("Location"))
		}
	}
	// access_denied and the code.
	raw, _ := e.companionKey(nil)
	flow := b.start(client)
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"deny"}}, origin673); issOf(rec) != base673 {
		t.Errorf("access_denied: iss %q", issOf(rec))
	}
	flow = b.start(client)
	if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673); issOf(rec) != base673 {
		t.Errorf("code: iss %q", issOf(rec))
	}
	// A refusal before the redirect is trusted is a page, without iss.
	if rec := b.get(strings.Replace(authorizeURL673(client, "s"), url.QueryEscape(cb673), url.QueryEscape("https://evil.example/cb"), 1)); rec.Header().Get("Location") != "" {
		t.Errorf("an untrusted redirect got a Location: %q", rec.Header().Get("Location"))
	}
}

func TestF7_ChatGPTsCallbackIsAllowedByDefault(t *testing.T) {
	e := newOAuthEnv673(t)
	if code, _ := registerWith(e, "https://chatgpt.com/connector_platform_oauth_redirect"); code != http.StatusCreated {
		t.Fatalf("ChatGPT's callback on the default list: %d", code)
	}
	e.cfg.Companion.OAuth.AllowedRedirectURIs = []string{cb673}
	if code, _ := registerWith(e, "https://chatgpt.com/connector_platform_oauth_redirect"); code == http.StatusCreated {
		t.Fatal("an operator list without ChatGPT's callback accepted it")
	}
}

func TestF7_LoopbackRedirectsBehindTheSwitch(t *testing.T) {
	e := newOAuthEnv673(t)
	codex := "http://127.0.0.1:1455/callback"
	if code, _ := registerWith(e, codex); code == http.StatusCreated {
		t.Fatal("a loopback redirect registered with the switch off")
	}
	e.cfg.Companion.OAuth.AllowLoopbackRedirects = true
	for _, ok := range []string{codex, "http://[::1]:8765/cb", "http://localhost:9000/oauth/callback"} {
		if code, _ := registerWith(e, ok); code != http.StatusCreated {
			t.Errorf("%s: %d, want 201", ok, code)
		}
	}
	for _, bad := range []string{"http://Localhost:9000/cb", "http://[::1%25en0]:8765/cb", "http://127.0.0.1:1455/cb#x", "http://example.com:80/cb"} {
		if code, _ := registerWith(e, bad); code == http.StatusCreated {
			t.Errorf("%s registered", bad)
		}
	}
	// An https redirect on the default list still passes with the switch on.
	if code, _ := registerWith(e, cb673); code != http.StatusCreated {
		t.Fatal("the default https redirect broke with the switch on")
	}
	// At authorize only the port may differ.
	_, id := registerWith(e, codex)
	b := e.browser()
	for asked, want := range map[string]int{
		"http://127.0.0.1:5555/callback":  http.StatusFound,      // another port
		"http://127.0.0.1:1455/other":     http.StatusBadRequest, // another path
		"http://localhost:1455/callback":  http.StatusBadRequest, // another host form
		"https://127.0.0.1:1455/callback": http.StatusBadRequest,
	} {
		if rec := b.get(authorizeTo(id, asked, "s")); rec.Code != want {
			t.Errorf("%s: %d, want %d", asked, rec.Code, want)
		}
	}
	// Turning the switch off refuses the registered loopback client at once.
	e.cfg.Companion.OAuth.AllowLoopbackRedirects = false
	if rec := b.get(authorizeTo(id, codex, "s")); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Fatalf("after the switch went off: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestF7_PrivateUseSchemesListedOneByOne(t *testing.T) {
	e := newOAuthEnv673(t)
	cursor := "cursor://anysphere.cursor-mcp/oauth/callback"
	if code, _ := registerWith(e, cursor); code == http.StatusCreated {
		t.Fatal("an unlisted private-use scheme registered")
	}
	e.cfg.Companion.OAuth.AllowedRedirectURIs = append(e.cfg.Companion.OAuth.AllowedRedirectURIs, cursor)
	if code, _ := registerWith(e, cursor); code != http.StatusCreated {
		t.Fatal("a listed private-use scheme was refused")
	}
}

func TestF7_ConsentMarksALocalApp(t *testing.T) {
	e := newOAuthEnv673(t)
	e.cfg.Companion.OAuth.AllowLoopbackRedirects = true
	_, id := registerWith(e, "http://127.0.0.1:1455/callback")
	r := &recordingRenderer{}
	e.s.SetOAuthPageRenderer(r.render)
	b := e.browser()
	rec := b.get(authorizeTo(id, "http://127.0.0.1:1455/callback", "s"))
	u, _ := url.Parse(rec.Header().Get("Location"))
	b.get(oauthConsentPath + "?flow=" + u.Query().Get("flow"))
	page, ok := r.data[len(r.data)-1].(OAuthConsentPage)
	if !ok || !page.LocalApp {
		t.Fatalf("consent data does not mark a local app: %+v", r.data[len(r.data)-1])
	}
}

func TestF7_ARedirectThatAlreadyHasAQueryKeepsIt(t *testing.T) {
	got := appendQuery("https://app.example/cb?x=1", url.Values{"code": {"c"}, "iss": {base673}})
	u, _ := url.Parse(got)
	if u.Query().Get("x") != "1" || u.Query().Get("iss") != base673 || u.Query().Get("code") != "c" {
		t.Fatalf("appendQuery = %q", got)
	}
}

// Review 2ea2 F3: a fragment is refused for an https redirect too, at
// registration and at authorize.
func TestF7_AFragmentIsRefused(t *testing.T) {
	e := newOAuthEnv673(t)
	e.cfg.Companion.OAuth.AllowedRedirectURIs = []string{cb673, cb673 + "#x"}
	if code, _ := registerWith(e, cb673+"#x"); code == http.StatusCreated {
		t.Fatal("an https redirect with a fragment registered")
	}
	client := e.register()
	if rec := e.browser().get(authorizeTo(client, cb673+"#x", "s")); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Fatalf("authorize with a fragment: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// Review 2ea2 F4: through clientRedirect, a redirect that already has a
// query keeps it and gains iss.
func TestF7_ClientRedirectKeepsAQuery(t *testing.T) {
	e := newOAuthEnv673(t)
	withQuery := "https://app.example/cb?tenant=7"
	e.cfg.Companion.OAuth.AllowedRedirectURIs = []string{withQuery}
	_, id := registerWith(e, withQuery)
	rec := e.browser().get(strings.Replace(authorizeTo(id, withQuery, "s"), "response_type=code", "response_type=token", 1))
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || u.Query().Get("tenant") != "7" || u.Query().Get("iss") != base673 || u.Query().Get("error") != "unsupported_response_type" {
		t.Fatalf("location %q", rec.Header().Get("Location"))
	}
}

// Review 2ea2 F2: a metadata document with a loopback redirect is accepted
// with the switch on and refused with it off (the F6 path).
func TestF7_AMetadataDocumentWithALoopbackRedirect(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	loop := "http://127.0.0.1:1455/callback"
	c.doc.Store(func(id string) (int, string) {
		b, _ := json.Marshal(map[string]any{"client_id": id, "client_name": "Codex", "redirect_uris": []string{loop}})
		return http.StatusOK, string(b)
	})
	b := e.browser()
	if rec := b.get(authorizeTo(c.id(), loop, "s")); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Fatalf("switch off: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	e.cfg.Companion.OAuth.AllowLoopbackRedirects = true
	if rec := b.get(authorizeTo(c.id(), "http://127.0.0.1:2222/callback", "s")); rec.Code != http.StatusFound {
		t.Fatalf("switch on, another port: %d %s", rec.Code, rec.Body.String())
	}
}
