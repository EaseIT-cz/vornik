package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
	"vornik.io/vornik/internal/persistence"
)

// openSetup1354 is the operator's newest setup session.
type openSetup1354 struct {
	sess *persistence.InstallationOnboardingSession
}

func (openSetup1354) HasCommitted(context.Context) (bool, error) { return false, nil }
func (o openSetup1354) ListByOperator(_ context.Context, op string, _ int) ([]*persistence.InstallationOnboardingSession, error) {
	if op != o.sess.OperatorID {
		return nil, nil
	}
	return []*persistence.InstallationOnboardingSession{o.sess}, nil
}

// GitHub #1354: reloading an interrupted setup showed an empty form and locked
// the later steps again. Found at: review, seen by a user on the page.
func TestSetupPage_1354_AnInterruptedSetupGoesOn(t *testing.T) {
	page := func(cfg *config.Config, sess persistence.InstallationOnboardingSession) string {
		t.Helper()
		sess.OperatorID = "op"
		if sess.UpdatedAt.IsZero() {
			sess.UpdatedAt = time.Now()
		}
		srv := NewServer(WithSingleTenantOperatorID("op"),
			WithOnboardingDetector(onboarding.Detector{Config: cfg, Sessions: openSetup1354{&sess}}))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/setup", nil)
		srv.Handler().ServeHTTP(rec, req.WithContext(api.ContextWithAuthEnabled(req.Context(), false)))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	tested := []byte(`{"endpoint":"http://models.test/v1","api_key":"","model":"m-tested"}`)
	fresh := func() *config.Config {
		cfg := config.DefaultConfig()
		cfg.Chat.Enabled, cfg.Chat.Endpoint, cfg.Chat.APIKey = false, "http://found.test/v1", "found-key"
		return cfg
	}

	body := page(fresh(), persistence.InstallationOnboardingSession{CurrentStep: "configure-chat", ProposedConfig: tested})
	require.Contains(t, body, `value="http://models.test/v1"`)
	require.Contains(t, body, `value="m-tested"`)
	require.Contains(t, body, "If the service needs a key, enter it again")
	require.NotContains(t, body, "found-key", "a key found for one address is not offered to another")
	require.True(t, useCaseDisabled(body, "assistant"), "a test alone does not open the next step")

	saved := persistence.InstallationOnboardingSession{CurrentStep: onboarding.StepChatSaved, ProposedConfig: tested}
	body = page(fresh(), saved)
	require.Contains(t, body, "The model is saved")
	require.False(t, useCaseDisabled(body, "assistant"), "a saved model opens the next step")
	require.NotContains(t, body, `id="mem-save-btn" disabled`)

	// The daemon restarted since and still has no model: it was taken out.
	saved.UpdatedAt = processStart.Add(-time.Hour)
	body = page(fresh(), saved)
	require.NotContains(t, body, "The model is saved")
	require.True(t, useCaseDisabled(body, "assistant"))

	// Finished, or already in the running config: nothing is resumed.
	body = page(fresh(), persistence.InstallationOnboardingSession{CurrentStep: onboarding.StepComplete, ProposedConfig: tested})
	require.Contains(t, body, `value="http://found.test/v1"`)
	running := fresh()
	running.Chat.Enabled, running.Chat.Provider, running.Chat.Model = true, "http", "m-running"
	body = page(running, persistence.InstallationOnboardingSession{CurrentStep: "configure-chat", ProposedConfig: tested})
	require.Contains(t, body, `value="m-running"`)
	require.NotContains(t, body, "models.test")

	// The memory step's last test.
	body = page(fresh(), persistence.InstallationOnboardingSession{CurrentStep: onboarding.StepChatSaved,
		ProposedConfig: []byte(`{"enabled":true,"embedding_endpoint":"http://embed.test/v1","embedding_model":"e"}`)})
	require.Contains(t, body, `value="http://embed.test/v1"`)
}

// GitHub #1354: "Fetch available models" asked for a key before it called.
func TestSetupPage_1354_TheKeyMayStayBlank(t *testing.T) {
	rec := httptest.NewRecorder()
	NewServer(WithOnboardingDetector(onboarding.Detector{Config: config.DefaultConfig()})).Handler().
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	body := rec.Body.String()
	require.Contains(t, body, "needs no key: leave this blank")
	require.False(t, strings.Contains(body, "!p.api_key"))
}

// Seen in a browser on the setup page: in the light theme the badge ("Saved")
// and the title of a test's result were pale text on a pale ground. The -200
// shades are for the dark theme only, on every page.
func TestTemplates_1354_StatusTextIsReadableInTheLightTheme(t *testing.T) {
	files, err := filepath.Glob("templates/*.html")
	require.NoError(t, err)
	require.Greater(t, len(files), 50, "the templates were not found")
	pale := regexp.MustCompile(`[^:]text-(amber|emerald|rose)-200`)
	for _, f := range files {
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		require.Empty(t, pale.FindAllString(string(src), -1), "%s: use text-<colour>-800 dark:text-<colour>-200", f)
	}
}
