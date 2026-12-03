package agentapi

// GitHub #963 (found 2026-11-29 by the operator: Withings and Google's
// health APIs issue OAuth 2.0 tokens that expire within hours). An API that
// signs in with OAuth 2.0 presents the daemon's stored token as a bearer
// (agent-administered design part 6, §6.14 item 8).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/apigateway"
	"vornik.io/vornik/internal/registry"
)

func oauthClient(t *testing.T, base string, token func() (string, error)) (*Client, *[]string) {
	t.Helper()
	c, _, _ := newClient(t, base, false, "GET", "HEAD")
	p := c.Project("hermes--fin")
	p.APIs[0].Auth = registry.ProjectAPIAuth{OAuth: &registry.ProjectAPIOAuth{
		AuthorizationEndpoint: "https://a.example/auth", TokenEndpoint: "https://a.example/token", ClientID: "cid"}}
	var invalidated []string
	c.OAuthToken = func(_ context.Context, projectID, api string) (string, error) {
		if projectID != "hermes--fin" || api != "fio" {
			t.Errorf("token asked for %s/%s", projectID, api)
		}
		return token()
	}
	c.InvalidateOAuth = func(projectID, api string) { invalidated = append(invalidated, projectID+"/"+api) }
	return c, &invalidated
}

func TestOAuth963_TheStoredTokenIsSentAsABearerAndScrubbed(t *testing.T) {
	srv, up := newUpstream(t)
	c, _ := oauthClient(t, srv.URL, func() (string, error) { return credCanary, nil })
	res, err := c.Call(context.Background(), apigateway.Request{Provider: "fio", Method: "GET", Path: "echo-key"})
	if err != nil {
		t.Fatal(err)
	}
	if got := up.seen[0].Header.Get("Authorization"); got != "Bearer "+credCanary {
		t.Errorf("Authorization %q", got)
	}
	for _, f := range encodedForms(credCanary) {
		if strings.Contains(res.Body, f) {
			t.Fatalf("the token reached the agent in the body: %s", res.Body)
		}
	}
}

func TestOAuth963_NoSignInIsAnAuthErrorBeforeSending(t *testing.T) {
	for name, tok := range map[string]func() (string, error){
		"never connected": func() (string, error) { return "", nil },
		"needs reconnect": func() (string, error) { return "", errors.New("needs reconnect") },
	} {
		t.Run(name, func(t *testing.T) {
			srv, up := newUpstream(t)
			c, _ := oauthClient(t, srv.URL, tok)
			_, err := c.Call(context.Background(), apigateway.Request{Provider: "fio", Method: "GET", Path: "x"})
			if !errors.Is(err, apigateway.ErrGatewayAuth) || !strings.Contains(err.Error(), "not signed in") {
				t.Errorf("err %v", err)
			}
			if len(up.seen) != 0 {
				t.Errorf("a request without a token was sent")
			}
		})
	}
}

// A 401 drops the cached token, keyed by the API's own name, so the next
// call reads or refreshes it again (review 2813 F3).
func TestOAuth963_A401InvalidatesTheCachedToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	c, invalidated := oauthClient(t, srv.URL, func() (string, error) { return "tok", nil })
	res, err := c.Call(context.Background(), apigateway.Request{Provider: "fio", Method: "GET", Path: "x"})
	if err != nil || res.Status != http.StatusUnauthorized {
		t.Fatalf("res %+v err %v", res, err)
	}
	if strings.Join(*invalidated, ",") != "hermes--fin/fio" {
		t.Errorf("invalidated %v", *invalidated)
	}
}
