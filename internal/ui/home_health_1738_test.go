package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/config"
)

type failingReadiness1738 struct{ asked *int }

func (f failingReadiness1738) ReadinessChecks(context.Context) []AdminReadinessCheck {
	*f.asked++
	return []AdminReadinessCheck{{Name: "database", Status: "error", Error: "dial tcp db-host-1738: refused"}}
}

// GitHub #1738 (audit #1697): the home page showed the doctor's failed checks
// and the raw error of a readiness check to a key of one project. Both belong
// to the whole installation, so only an operator gets them.
func TestHome_InstallationHealthIsForAnOperator_1738(t *testing.T) {
	asked := 0
	h := overviewServer(nil,
		WithOperatorCapability(config.AdminConfig{Enabled: true, AllowedKeys: []string{adminKey480UI}}),
		WithLastDoctorErrors(func() ([]string, time.Time, bool) { return []string{"model_health_1738"}, time.Now(), true }),
		WithAdminReadinessProvider(failingReadiness1738{&asked})).Handler()
	get := func(r *http.Request) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("home: %d", rec.Code)
		}
		return rec.Body.String()
	}
	plain := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) }
	key := func(k string, projects ...string) *http.Request {
		ctx := api.ContextWithAPIKeyForTesting(api.ContextWithAuthEnabled(context.Background(), true), k)
		if len(projects) > 0 {
			ctx = api.ContextWithProjectScope(ctx, projects...)
		}
		return plain().WithContext(ctx)
	}
	for _, tc := range []struct {
		who  string
		r    *http.Request
		sees bool
	}{
		{"a key of one project", key("sk-vornik-alpha", "alpha"), false},
		{"a key without a project limit that is not an administrator's", key("sk-static"), false},
		{"an administrator's key", key(adminKey480UI), true},
		{"an administrator's session", setupAuthRequest(http.MethodGet, "/", auth.RoleAdmin), true},
		{"the owner of a managed instance", setupAuthRequest(http.MethodGet, "/", auth.RoleTenantAdmin), true},
		{"sign-in off", withAuthOff(plain()), true},
	} {
		asked = 0
		body := get(tc.r)
		for _, text := range []string{"model_health_1738", "db-host-1738", `data-block="health"`} {
			if strings.Contains(body, text) != tc.sees {
				t.Errorf("%s: the page shows %q = %v, want %v", tc.who, text, !tc.sees, tc.sees)
			}
		}
		if (asked > 0) != tc.sees {
			t.Errorf("%s: the readiness checks ran %d times", tc.who, asked)
		}
		// Whoever is not shown the health is not told that all is healthy.
		if !tc.sees && (!strings.Contains(body, "All clear: nothing waits for you.") || strings.Contains(body, "nothing is unhealthy")) {
			t.Errorf("%s: the all-clear line speaks of a health the page does not show", tc.who)
		}
	}
	// Control: an operator with nothing wrong is told so.
	ok := renderOverview(t, overviewServer(nil))
	if !strings.Contains(ok, "nothing waits for you and nothing is unhealthy.") {
		t.Error("an operator's all-clear line lost the health")
	}
}
