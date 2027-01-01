package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// GitHub #1796 (found at review, a user meets it at e2e-lane): a local model
// server loads the model on the first request. Loading took longer than the
// 10 s setup allowed, so Test connection and Say hello both called a working
// model silent. Lower because: no lane has a model server with a real model;
// this one answers after 11 s, over real HTTP.
func TestSetup1796_AModelThatIsStillLoading(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
			return
		}
		select {
		case <-time.After(11 * time.Second):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(ts.Close)

	t.Run("Test connection", func(t *testing.T) {
		t.Parallel()
		srv, _, _, _ := newCommitServer(t, onboarding.NewChatValidator())
		code, body := setupPost1354(t, srv, "session/s1/validate", `{"endpoint":"`+ts.URL+`/v1","api_key":"","model":"m"}`)
		require.Equal(t, http.StatusOK, code, body)
		require.Contains(t, body, `"ping_ok":true`)
	})
	t.Run("Say hello", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(WithSetupValidator(onboarding.NewChatValidator()))
		srv.config = &config.Config{}
		srv.config.Chat.Enabled, srv.config.Chat.Endpoint = true, ts.URL+"/v1"
		srv.config.Chat.APIKey, srv.config.Chat.Model = onboarding.KeylessAPIKey, "m"
		require.True(t, srv.setupModelAnswers(t.Context()))
	})
}
