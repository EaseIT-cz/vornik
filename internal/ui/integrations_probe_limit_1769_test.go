package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/integrations"
)

// GitHub #1769 (found while fixing #1739): the connection tests of the
// integrations page took any number of passwords a minute. The three handlers
// that test a connection share one limit for each caller.
func TestIntegrationProbes_EachCallerHasALimit_Issue1769(t *testing.T) {
	reg, _ := integrationsProjectRegistry(t)
	prober := &fakeIntegrationProber{result: integrations.ProbeResult{Outcome: integrations.OutcomeFail, Summary: "wrong password"}}
	withFakeIntegrationsRegistry(t, fakeRegistryWithProber("email", prober))
	s := NewServer(WithProjectRegistry(reg))

	form := url.Values{
		"project":   {"form-demo"},
		"imap_host": {"imap.example.com"}, "imap_username": {"a@example.com"}, "imap_password_env": {"guess"},
		"smtp_host": {"smtp.example.com"}, "smtp_username": {"a@example.com"}, "smtp_password_env": {"guess"},
		"from_address": {"a@example.com"},
	}
	post := func(action string, as func(*http.Request) *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.integrationsRouter(rec, as(formRequest("/integrations/email/"+action, form)))
		return rec
	}
	actions := []string{"probe", "save", "recheck"}

	for i := range probesPerWindow {
		rec := post(actions[i%len(actions)], member1739("sk-one"))
		require.Equal(t, http.StatusOK, rec.Code, "test %d: %s", i+1, rec.Body.String())
	}
	require.Equal(t, probesPerWindow, prober.calls)

	for _, action := range actions {
		rec := post(action, member1739("sk-one"))
		assert.Equal(t, http.StatusTooManyRequests, rec.Code, action)
		assert.Contains(t, rec.Body.String(), "try again in a minute", action)
	}
	assert.Equal(t, probesPerWindow, prober.calls, "a refused test must not reach the service")

	assert.Equal(t, http.StatusOK, post("probe", member1739("sk-two")).Code, "another caller")

	// Somebody else's project is refused before it counts.
	outsider := func(r *http.Request) *http.Request { return withProjectScope(r, "other") }
	for range probesPerWindow + 1 {
		assert.Equal(t, http.StatusForbidden, post("probe", outsider).Code)
	}
}
