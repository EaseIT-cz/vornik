package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
	"vornik.io/vornik/internal/svcunit"
)

// TestSetupPage_NamesTheUnitItRunsUnder_1162 pins the hosted case (GitHub
// #1162): a daemon under the Enterprise system unit tells the operator that
// unit's command, never the quickstart's user-unit one. The unit comes from
// detectUnit, which TestMain pins; this test swaps in the system unit's
// cgroup, so the answer no longer depends on the host running the tests.
func TestSetupPage_NamesTheUnitItRunsUnder_1162(t *testing.T) {
	prev := detectUnit
	t.Cleanup(func() { detectUnit = prev })
	detectUnit = func() svcunit.Commands {
		return svcunit.FromCgroup("0::/system.slice/vornik-enterprise.service\n")
	}
	srv := NewServer(WithOnboardingDetector(onboarding.Detector{Config: &config.Config{}}))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "sudo systemctl restart vornik-enterprise") {
		t.Error("under the system unit, the setup page must name its restart command")
	}
	if strings.Contains(body, "systemctl --user restart vornik") {
		t.Error("under the system unit, the setup page must not name the user unit's command")
	}
}
