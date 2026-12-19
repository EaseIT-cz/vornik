package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// LLD 25 F8 (GitHub #1033 item 7): a conformance suite that signs in the way
// each client does, from discovery to a working MCP call. The table varies
// only what differs between clients (discovery, registration, redirect,
// protocol version); the protocol-generic steps run once, in
// TestConformance_SharedProtocolSteps.
//
// Evidence: every behaviour is "reported" (issue trackers, forums) unless it
// is one of these "documented" ones: Claude's callback and dynamic
// registration (Anthropic), ChatGPT's and Codex's iss and callback rules
// (OpenAI), Gemini CLI's dynamic registration (Gemini CLI docs). Sources: the
// F5 survey and the F7 design, 2026-12-06.
//
// Checked while writing (F8 "Tests"), 2026-12-06, failure messages as run:
// with F5.6's public probe rule reverted, only the Gemini profile fails, at
// its probe step: "probe /.well-known/oauth-authorization-server/api/v1/
// mcp/companion answered 401, want 200 or 404". With F7's iss reverted,
// every profile fails at the code step: "the code redirect carries iss \"\",
// want the issuer \"https://vornik.example\"".

type conformanceProfile struct {
	name     string
	evidence string   // "documented" or "reported", for the parts that are not documented
	probes   []string // well-known addresses the client asks for before it has a challenge
	cimd     bool     // registers by Client ID Metadata Document instead of DCR
	register []string // redirect URIs it registers
	redirect string   // the redirect it uses at authorize
	loopback bool     // needs companion.oauth.allow_loopback_redirects
	preset   string   // the redirect_presets entry the app needs (LLD 25 F11)
	byHand   bool     // the operator registers its client once, by hand (GitHub #1111)
	secret   bool     // sends a client_secret at the token step, which Vornik ignores (GitHub #1111)
	// docAuth is the auth-method part of the app's metadata document, as
	// recorded; nil is token_endpoint_auth_method none (GitHub #1172).
	docAuth map[string]any
	// assertion sends a private_key_jwt client assertion at the token step,
	// which a public-client server ignores (GitHub #1172).
	assertion bool
	protocol  string // the MCP protocol version it asks for
	want      string // the version Vornik answers (F5.5)
}

var conformanceProfiles = []conformanceProfile{
	{name: "Claude", evidence: "documented", register: []string{cb673}, redirect: cb673,
		protocol: "2025-06-18", want: "2025-06-18"},
	// ChatGPT's document, recorded 2026-12-18 (testdata/chatgpt_client_metadata_2026-12-18.json):
	// private_key_jwt preferred, none supported (GitHub #1172).
	{name: "ChatGPT", evidence: "documented", cimd: true, register: []string{"https://chatgpt.com/connector_platform_oauth_redirect"},
		redirect: "https://chatgpt.com/connector_platform_oauth_redirect", protocol: "2025-06-18", want: "2025-06-18",
		docAuth:   map[string]any{"token_endpoint_auth_method": "private_key_jwt", "token_endpoint_auth_methods_supported": []string{"none", "private_key_jwt"}},
		assertion: true},
	{name: "Codex CLI", evidence: "documented", cimd: true, register: []string{"http://127.0.0.1:1455/callback"},
		redirect: "http://127.0.0.1:53682/callback", loopback: true, protocol: "2025-06-18", want: "2025-06-18"},
	{name: "Gemini CLI", evidence: "reported", probes: []string{oauthServerMetadataPath,
		oauthServerMetadataPath + companionMCPPath, "/.well-known/openid-configuration"},
		register: []string{"http://localhost:7777/oauth/callback"}, redirect: "http://localhost:7777/oauth/callback",
		loopback: true, protocol: "2025-06-18", want: "2025-06-18"},
	{name: "VS Code", evidence: "reported", cimd: true, register: []string{"http://127.0.0.1:33418/"},
		redirect: "http://127.0.0.1:41000/", loopback: true, protocol: "2025-11-25", want: "2025-11-25"},
	{name: "Cursor", evidence: "reported", register: []string{"cursor://anysphere.cursor-mcp/oauth/callback",
		"http://localhost:8787/callback"}, redirect: "http://localhost:8787/callback", loopback: true,
		preset: "cursor", protocol: "2025-03-26", want: "2025-06-18"},
	// GitHub #1111: Home Assistant's MCP client registers no client itself;
	// the operator registers one by hand and enters its client_id (and a
	// placeholder secret) in Application Credentials. It returns through
	// my.home-assistant.io and posts the secret with the code.
	{name: "Home Assistant", evidence: "reported", byHand: true, secret: true,
		register: []string{haCallback1111}, redirect: haCallback1111,
		preset: "home-assistant", protocol: "2025-06-18", want: "2025-06-18"},
}

const haCallback1111 = "https://my.home-assistant.io/redirect/oauth"

type conformanceEnv struct {
	*oauthEnv673
	audit *sqlite.AdminAuditRepository
	mcp   http.Handler
	authd func(http.Handler) http.Handler // the real authentication middleware, authentication on
}

func newConformanceEnv(t *testing.T) *conformanceEnv {
	t.Helper()
	db := sqlitetest.File(t, "conformance.db")
	e := &oauthEnv673{t: t, repo: sqlite.NewCompanionOAuthRepository(db.DB), keys: sqlite.NewAPIKeyRepository(db.DB)}
	e.cfg = &config.Config{}
	e.cfg.Companion.OAuth = config.CompanionOAuthConfig{Enabled: true, PublicURL: base673}
	audit := sqlite.NewAdminAuditRepository(db.DB)
	e.s = NewServer(WithConfig(e.cfg), WithCompanionOAuth(e.repo), WithAPIKeyRepository(e.keys), WithAdminAuditRepository(audit))
	e.mux = http.NewServeMux()
	e.s.registerCompanionOAuth(e.mux)
	// The MCP path behind the real authentication middleware, so an
	// unauthenticated request gets the challenge and a token reaches the
	// handler as its key.
	authd := AuthMiddleware(AuthConfig{Enabled: true, StaticAPIKeys: map[string][]string{"unused-static-key": nil},
		CompanionOAuthTokens: e.repo, APIKeyByID: e.keys,
		CompanionOAuthState: func() (bool, string) { return true, base673 }})
	return &conformanceEnv{oauthEnv673: e, audit: audit, mcp: authd(http.HandlerFunc(e.s.CompanionMCPHandler)), authd: authd}
}

func (c *conformanceEnv) mcpCall(token, method string, params any) (*httptest.ResponseRecorder, map[string]any) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, companionMCPPath, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	c.mcp.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// signIn runs registration, authorize, consent and the token exchange for p
// and returns the client id and the token response.
func (c *conformanceEnv) signIn(t *testing.T, p conformanceProfile) (string, map[string]any) {
	t.Helper()
	clientID := ""
	if p.cimd {
		doc := newCIMDServer(t, c.oauthEnv673)
		doc.doc.Store(func(id string) (int, string) {
			d := map[string]any{"client_id": id, "client_name": p.name, "redirect_uris": p.register,
				"token_endpoint_auth_method": "none"}
			for k, v := range p.docAuth {
				d[k] = v
			}
			b, _ := json.Marshal(d)
			return http.StatusOK, string(b)
		})
		clientID = doc.id()
	} else {
		code, id := registerWith(c.oauthEnv673, p.register...)
		if code != http.StatusCreated {
			t.Fatalf("registration with %v answered %d; the operator needs: %s", p.register, code, conformanceNeeds(p))
		}
		clientID = id
	}
	raw, _ := c.companionKey(nil)
	b := c.browser()
	rec := b.get(authorizeTo(clientID, p.redirect, "st-"+p.name))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || loc == nil || loc.Path != oauthConsentPath {
		t.Fatalf("authorize: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	flow := loc.Query().Get("flow")
	b.get(oauthConsentPath + "?flow=" + flow)
	rec = b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673)
	back := rec.Header().Get("Location")
	if !strings.HasPrefix(back, p.redirect) {
		t.Fatalf("the code went to %q, want %q", back, p.redirect)
	}
	q, _ := url.Parse(back)
	if iss := q.Query().Get("iss"); iss != base673 {
		t.Fatalf("the code redirect carries iss %q, want the issuer %q", iss, base673)
	}
	if q.Query().Get("state") != "st-"+p.name || q.Query().Get("code") == "" {
		t.Fatalf("code redirect %q", back)
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {q.Query().Get("code")},
		"code_verifier": {verifier673}, "redirect_uri": {p.redirect}, "client_id": {clientID}, "resource": {resource673}}
	if p.assertion {
		form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
		form.Set("client_assertion", "eyJhbGciOiJSUzI1NiJ9.e30.c2ln")
	}
	if p.secret {
		form.Set("client_secret", "placeholder")
	}
	tok := c.form(oauthTokenPath, form)
	var out map[string]any
	_ = json.Unmarshal(tok.Body.Bytes(), &out)
	if tok.Code != http.StatusOK || out["access_token"] == nil || out["refresh_token"] == nil {
		t.Fatalf("token exchange: %d %v", tok.Code, out)
	}
	return clientID, out
}

func conformanceNeeds(p conformanceProfile) string {
	var needs []string
	if p.loopback {
		needs = append(needs, "companion.oauth.allow_loopback_redirects: true")
	}
	if p.preset != "" {
		needs = append(needs, "companion.oauth.redirect_presets: ["+p.preset+"]")
	}
	if len(needs) == 0 {
		return "nothing (the defaults)"
	}
	return strings.Join(needs, "; ")
}

func TestConformance_EachClientSignsInAndCallsTools(t *testing.T) {
	for _, p := range conformanceProfiles {
		t.Run(p.name, func(t *testing.T) {
			c := newConformanceEnv(t)
			c.cfg.Companion.OAuth.AllowLoopbackRedirects = p.loopback
			if p.preset != "" {
				c.cfg.Companion.OAuth.RedirectPresets = []string{p.preset}
			}
			// 1. The challenge, then every probe the client makes before it:
			// a served document (200) or nothing (404), never "log in".
			if rec, _ := c.mcpCall("", "tools/list", nil); rec.Code != http.StatusUnauthorized ||
				!strings.Contains(rec.Header().Get("WWW-Authenticate"), `resource_metadata="`+base673+oauthResourceMetadataPath+companionMCPPath+`"`) {
				t.Fatalf("unauthenticated MCP call: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
			}
			// Probes go through the real authentication middleware in front of
			// the OAuth routes (and their /.well-known/ catch-all).
			router := c.authd(c.mux)
			for _, probe := range p.probes {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
					t.Fatalf("probe %s answered %d, want 200 or 404", probe, rec.Code)
				}
			}
			// 2 to 4: register, authorize, consent, the code with iss, the token.
			_, tok := c.signIn(t, p)
			access := tok["access_token"].(string)
			// The MCP calls a client makes next.
			_, init := c.mcpCall(access, "initialize", map[string]any{"protocolVersion": p.protocol, "capabilities": map[string]any{},
				"clientInfo": map[string]any{"name": p.name, "version": "1"}})
			res, _ := init["result"].(map[string]any)
			if res == nil || res["protocolVersion"] != p.want {
				t.Fatalf("initialize asked %s: %v, want %s", p.protocol, init, p.want)
			}
			rec, list := c.mcpCall(access, "tools/list", nil)
			tools, _ := list["result"].(map[string]any)["tools"].([]any)
			if rec.Code != http.StatusOK || len(tools) == 0 {
				t.Fatalf("tools/list with the access token: %d %v", rec.Code, list)
			}
		})
	}
}

// Without the setting a profile needs, its sign-in is refused: the suite
// states each client's configuration, and the public guide must match it.
func TestConformance_EachClientNeedsWhatItsProfileSays(t *testing.T) {
	for _, p := range conformanceProfiles {
		if !p.loopback && p.preset == "" {
			continue
		}
		t.Run(p.name, func(t *testing.T) {
			c := newConformanceEnv(t)
			if p.cimd {
				doc := newCIMDServer(t, c.oauthEnv673)
				doc.doc.Store(func(id string) (int, string) {
					b, _ := json.Marshal(map[string]any{"client_id": id, "client_name": p.name, "redirect_uris": p.register})
					return http.StatusOK, string(b)
				})
				if rec := c.browser().get(authorizeTo(doc.id(), p.redirect, "s")); rec.Code != http.StatusBadRequest {
					t.Fatalf("without %s the sign-in went on: %d", conformanceNeeds(p), rec.Code)
				}
				return
			}
			if code, _ := registerWith(c.oauthEnv673, p.register...); code == http.StatusCreated {
				t.Fatalf("without %s the client registered", conformanceNeeds(p))
			}
		})
	}
}

// The protocol-generic steps, once, on one sign-in, in the order a client
// meets them.
func TestConformance_SharedProtocolSteps(t *testing.T) {
	c := newConformanceEnv(t)
	client := c.register()
	b := c.browser()
	// plain PKCE is refused, back at the redirect with iss.
	rec := b.get(strings.Replace(authorizeURL673(client, "s"), "code_challenge_method=S256", "code_challenge_method=plain", 1))
	if loc, _ := url.Parse(rec.Header().Get("Location")); rec.Code != http.StatusFound || loc.Query().Get("error") != "invalid_request" ||
		loc.Query().Get("iss") != base673 {
		t.Fatalf("plain PKCE: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// scope is ignored (Vornik advertises none); the sign-in goes on.
	rec = b.get(authorizeURL673(client, "s") + "&scope=" + url.QueryEscape("openid offline_access"))
	if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), oauthConsentPath) {
		t.Fatalf("a scope parameter: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// One full sign-in; the token request omits resource, which is accepted.
	raw, _ := c.companionKey(nil)
	flow := b.start(client)
	q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673))
	tok := c.form(oauthTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")},
		"code_verifier": {verifier673}, "redirect_uri": {cb673}, "client_id": {client}})
	first := decode673(t, tok)
	if tok.Code != http.StatusOK {
		t.Fatalf("token without resource: %d %v", tok.Code, first)
	}
	refresh := func(rt string) *httptest.ResponseRecorder {
		return c.form(oauthTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {client}})
	}
	// Refresh rotates.
	second := decode673(t, refresh(first["refresh_token"].(string)))
	if second["refresh_token"] == first["refresh_token"] || !c.live(second["access_token"].(string)) {
		t.Fatalf("refresh did not rotate: %v", second)
	}
	// RFC 7009 revocation ends access.
	if rec := c.form(oauthRevokePath, url.Values{"token": {second["access_token"].(string)}, "client_id": {client}}); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if c.live(second["access_token"].(string)) {
		t.Fatal("a revoked access token is still live")
	}
	// The old refresh token used again is refused.
	if rec := refresh(first["refresh_token"].(string)); rec.Code != http.StatusBadRequest {
		t.Fatalf("a reused refresh token: %d", rec.Code)
	}
	// Each step left an audit row whose detail is a JSON object (F5.1).
	rows, err := c.audit.List(context.Background(), persistence.AdminAuditFilter{PageSize: 200})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if strings.HasPrefix(r.Action, "companion.oauth.") {
			seen[r.Action] = true
			if r.After != "" && !json.Valid([]byte(r.After)) {
				t.Errorf("%s: detail %q is not JSON", r.Action, r.After)
			}
		}
	}
	for _, want := range []string{"companion.oauth.register", "companion.oauth.code_exchange", "companion.oauth.refresh", "companion.oauth.revoke"} {
		if !seen[want] {
			t.Errorf("no %s audit row (saw %v)", want, seen)
		}
	}
}

// LLD 25 F9.4 (GitHub #1035): a 2026-07-28 client on the same endpoint as
// the 2025 profiles. It signs in as Claude does, then sends no initialize:
// server/discover, tools/list and tools/call, each with the version in
// _meta and the standard headers, through the real authentication
// middleware with the OAuth access token. A 2025-11-25 initialize on the
// same sign-in still answers.
func TestConformance_ModernClientOnTheSameEndpoint(t *testing.T) {
	c := newConformanceEnv(t)
	_, tok := c.signIn(t, conformanceProfiles[0])
	access := tok["access_token"].(string)
	call := func(method string, params map[string]any) (*httptest.ResponseRecorder, map[string]any) {
		if params == nil {
			params = map[string]any{}
		}
		params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28",
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "modern", "version": "1"}}
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req := httptest.NewRequest(http.MethodPost, companionMCPPath, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok {
			req.Header.Set("Mcp-Name", name)
		}
		rec := httptest.NewRecorder()
		c.mcp.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}
	result := func(out map[string]any) map[string]any { r, _ := out["result"].(map[string]any); return r }

	rec, out := call("server/discover", nil)
	if rec.Code != http.StatusOK || result(out)["resultType"] != "complete" || rec.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("server/discover: %d %v (session %q)", rec.Code, out, rec.Header().Get("Mcp-Session-Id"))
	}
	rec, out = call("tools/list", nil)
	if tools, _ := result(out)["tools"].([]any); rec.Code != http.StatusOK || len(tools) == 0 || result(out)["cacheScope"] != "private" {
		t.Fatalf("tools/list: %d %v", rec.Code, out)
	}
	rec, out = call("tools/call", map[string]any{"name": "whoami", "arguments": map[string]any{}})
	if rec.Code != http.StatusOK || result(out)["resultType"] != "complete" {
		t.Fatalf("tools/call whoami: %d %v", rec.Code, out)
	}
	_, init := c.mcpCall(access, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "legacy", "version": "1"}})
	if result(init)["protocolVersion"] != "2025-11-25" {
		t.Fatalf("a 2025-11-25 initialize on the same endpoint: %v", init)
	}
}

// GitHub #1111: with only redirect_presets: [home-assistant] set, Home
// Assistant signs in and the default apps (Claude, ChatGPT) still do.
func TestConformance_HomeAssistantPresetKeepsDefaults_1111(t *testing.T) {
	ran := 0
	for _, p := range conformanceProfiles {
		if p.name != "Claude" && p.name != "ChatGPT" && p.name != "Home Assistant" {
			continue
		}
		ran++
		t.Run(p.name, func(t *testing.T) {
			c := newConformanceEnv(t)
			c.cfg.Companion.OAuth.RedirectPresets = []string{"home-assistant"}
			if _, tok := c.signIn(t, p); tok["access_token"] == nil {
				t.Fatalf("no access token for %s", p.name)
			}
		})
	}
	// A renamed profile must not shrink this test to a subset (review of
	// #1111, finding 7).
	if ran != 3 {
		t.Fatalf("ran %d of the 3 profiles Claude, ChatGPT and Home Assistant; was one renamed?", ran)
	}
}
