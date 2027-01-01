package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1566: GitHub App and Slack events have no relay. A node that only
// relays took them into its own database, where no worker finds them. It
// must not serve them, so that the provider sees the failure.
func TestProviderWebhooks1566_NotOnARelayNode(t *testing.T) {
	for name, tc := range map[string]struct {
		caps config.NodeCapabilities
		want int
	}{
		"relay node":                {config.NodeCapabilities{ServeWebhooks: true, RelayMode: true}, http.StatusNotFound},
		"webhooks beside a worker":  {config.NodeCapabilities{ServeWebhooks: true, RunWorkers: true}, http.StatusOK},
		"worker":                    {config.NodeCapabilities{ServeAPI: true, RunWorkers: true}, http.StatusOK},
		"API node without a worker": {config.NodeCapabilities{ServeAPI: true, ServeWebhooks: true, RelayMode: true}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			taken := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
			mux := http.NewServeMux()
			registerProviderWebhookRoutes(mux, &Server{githubAppWebhook: taken, slackWebhook: taken}, tc.caps)
			for _, path := range []string{"/api/v1/github-app/webhook", "/api/v1/slack/webhook"} {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
				if rec.Code != tc.want {
					t.Errorf("%s: %d, want %d", path, rec.Code, tc.want)
				}
			}
		})
	}
}
