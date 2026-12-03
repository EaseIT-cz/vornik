package service

// GitHub #963 (found 2026-11-29 by the operator: a Hermes-managed project
// could not connect Withings or Google's health APIs). End to end through the
// real verb path, connector and REST client (agent-administered design part
// 6, §6.14): an oauth2 API resolves as a connector ref, its expired grant is
// refreshed against a Withings-shaped token endpoint, and the call carries
// the new token as a bearer the agent never sees.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/apigateway"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcpconnect"
	"vornik.io/vornik/internal/persistence"
)

// fakeWithings answers its token endpoint as Withings does (action, a body
// wrapper, errors as HTTP 200) and echoes the bearer on its API.
type fakeWithings struct {
	srv       *httptest.Server
	mu        sync.Mutex
	tokenForm url.Values
	bearer    string
}

func newFakeWithings(t *testing.T) *fakeWithings {
	fw := &fakeWithings{}
	fw.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fw.mu.Lock()
		defer fw.mu.Unlock()
		switch r.URL.Path {
		case "/v2/oauth2":
			_ = r.ParseForm()
			fw.tokenForm = r.PostForm
			if r.PostForm.Get("action") != "requesttoken" || r.PostForm.Has("resource") {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": 503, "error": "Invalid Params"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 0, "body": map[string]any{
				"access_token": "fresh-at", "refresh_token": "fresh-rt", "expires_in": 10800, "scope": "user.metrics"}})
		case "/api/measure":
			fw.bearer = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"echo":"` + r.Header.Get("Authorization") + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fw.srv.Close)
	return fw
}

func TestAgentAdmin963_AnOAuthAPIRefreshesItsGrantAndCalls(t *testing.T) {
	f := newAgentAdminFixtureWith(t, func(cfg *config.Config) { cfg.Server.PublicBaseURL = "http://127.0.0.1:1" })
	ctx := context.Background()
	fw := newFakeWithings(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Health"})
	f.approve(f.do(agentadmin.VerbAddAPI, agentadmin.AddAPIInput{Project: "finance", Name: "withings", BaseURL: fw.srv.URL + "/api",
		Methods: []string{"GET"}, Auth: agentadmin.APIAuthInput{Mode: "oauth2",
			AuthorizationEndpoint: fw.srv.URL + "/oauth2_user/authorize2", TokenEndpoint: fw.srv.URL + "/v2/oauth2",
			Scopes: []string{"user.metrics"}, ClientID: "cid", ClientSecretCredential: "WITHINGS_SECRET",
			TokenParams: map[string]string{"action": "requesttoken"}, TokenResponsePath: "body"}}))
	f.storeCredential("WITHINGS_SECRET", "client-secret-canary")

	ref, ok := f.c.mcpServerRef("hermes--finance", "withings")
	if !ok || ref.URL != fw.srv.URL+"/api" || ref.Auth.TokenEndpoint != fw.srv.URL+"/v2/oauth2" || !ref.Auth.OmitResource ||
		ref.Auth.TokenParams["action"] != "requesttoken" || ref.Auth.ClientSecretFrom != "secret://hermes/WITHINGS_SECRET" {
		t.Fatalf("ref %+v ok %v", ref, ok)
	}

	// Before any sign-in the call is refused before it is sent.
	cl := f.c.agentAPIReader("hermes--finance")
	if _, err := cl.Call(ctx, apigateway.Request{Provider: "withings", Method: "GET", Path: "measure"}); err == nil ||
		!strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("an unsigned call: %v", err)
	}

	past := time.Now().Add(-time.Hour).UTC()
	if err := f.c.mcpConnector().Tokens.Upsert(ctx, &persistence.MCPOAuthToken{ProjectID: "hermes--finance", ServerName: "withings",
		Resource: fw.srv.URL + "/api", ClientID: "cid", AccessToken: "old-at", RefreshToken: "old-rt",
		ExpiresAt: &past, Scopes: "user.metrics", ConnectedBy: "device:x", ConnectedAt: past}); err != nil {
		t.Fatal(err)
	}
	res, err := cl.Call(ctx, apigateway.Request{Provider: "withings", Method: "GET", Path: "measure"})
	if err != nil || res.Status != 200 {
		t.Fatalf("the call: %+v %v", res, err)
	}
	fw.mu.Lock()
	form, bearer := fw.tokenForm, fw.bearer
	fw.mu.Unlock()
	if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "old-rt" || form.Get("client_secret") != "client-secret-canary" {
		t.Errorf("refresh form %v", form)
	}
	if bearer != "Bearer fresh-at" {
		t.Errorf("the API saw %q", bearer)
	}
	if strings.Contains(res.Body, "fresh-at") {
		t.Errorf("the token reached the agent: %s", res.Body)
	}
}

// Connect is refused before the redirect while the app's client secret is
// not stored (§6.14 item 5).
func TestAgentAdmin963_ConnectWaitsForTheClientSecret(t *testing.T) {
	f := newAgentAdminFixtureWith(t, func(cfg *config.Config) { cfg.Server.PublicBaseURL = "http://127.0.0.1:1" })
	fw := newFakeWithings(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Health"})
	f.approve(f.do(agentadmin.VerbAddAPI, agentadmin.AddAPIInput{Project: "finance", Name: "withings", BaseURL: fw.srv.URL + "/api",
		Methods: []string{"GET"}, Auth: agentadmin.APIAuthInput{Mode: "oauth2",
			AuthorizationEndpoint: fw.srv.URL + "/auth", TokenEndpoint: fw.srv.URL + "/v2/oauth2", ClientID: "cid", ClientSecretCredential: "WITHINGS_SECRET"}}))
	res := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "finance",
		Name: agentadmin.OAuthCredentialName("withings"), Purpose: "sign in", Kind: "oauth"})
	slot, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), requestIDOf(res))
	if err != nil {
		t.Fatalf("slot: %+v %v", res, err)
	}
	_, _, err = agentOAuthConnect{f.svc}.Start(context.Background(), f.device, *slot, slot.RenderedSHA256)
	const want = "add the client secret first: the sign-in needs the app's client secret, which is not stored yet"
	if err == nil || err.Error() != want {
		t.Fatalf("Connect without the client secret: %v", err)
	}
}

// Review 9bd8 F2: through the real connector, a Google-shaped API's sign-in
// leaves off the resource parameter Google refuses and carries the offline
// parameters that make Google issue a refresh token.
func TestAgentAdmin963_AGoogleShapedSignInOmitsResource(t *testing.T) {
	f := newAgentAdminFixtureWith(t, func(cfg *config.Config) { cfg.Server.PublicBaseURL = "http://127.0.0.1:1" })
	fw := newFakeWithings(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Health"})
	f.approve(f.do(agentadmin.VerbAddAPI, agentadmin.AddAPIInput{Project: "finance", Name: "fit", BaseURL: fw.srv.URL + "/api",
		Methods: []string{"GET"}, Auth: agentadmin.APIAuthInput{Mode: "oauth2",
			AuthorizationEndpoint: fw.srv.URL + "/o/oauth2/auth", TokenEndpoint: fw.srv.URL + "/token", ClientID: "cid",
			Scopes:          []string{"https://www.googleapis.com/auth/fitness.activity.read"},
			AuthorizeParams: map[string]string{"access_type": "offline", "prompt": "consent"}}}))
	ref, ok := f.c.mcpServerRef("hermes--finance", "fit")
	if !ok {
		t.Fatal("the API does not resolve")
	}
	begun, err := f.c.mcpConnector().BeginWith(context.Background(), ref, "device:x", mcpconnect.BeginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(begun.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Has("resource") || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("client_id") != "cid" ||
		u.Path != "/o/oauth2/auth" || q.Get("code_challenge") == "" {
		t.Errorf("authorize URL %s", begun.AuthorizationURL)
	}
}
