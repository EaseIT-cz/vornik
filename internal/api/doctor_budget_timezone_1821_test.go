package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1821: the check summed a project's spend from midnight and from the
// first of the month in UTC, while the cap counts both in budget.timezone. For
// 4 to 5 hours a day a New York project got no warning, or one too many.
// Each case also asks budget.Check, so the check and the cap cannot part again.
func TestCheckBudgetUtilisation_CountsInTheProjectsTimeZone_1821(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	for _, tc := range []struct {
		name, now, spentAt, budget string
		want                       string
	}{
		{"the New York day is still 31 December", "2027-01-01T03:00:00Z", "2026-12-31T15:00:00Z", "daily_hard_usd: 10.0", "ERROR"},
		{"the New York month is still December", "2027-01-01T03:00:00Z", "2026-12-10T15:00:00Z", "monthly_hard_usd: 10.0", "ERROR"},
		{"spent on the New York day before", "2026-12-31T20:00:00Z", "2026-12-31T04:00:00Z", "daily_hard_usd: 10.0", "OK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			minimalProjectConfigs(t, dir, fmt.Sprintf("budget:\n  timezone: America/New_York\n  %s\n", tc.budget))
			repo := sqlite.NewTaskLLMUsageRepository(sqlitetest.Memory(t).DB)
			require.NoError(t, repo.Record(t.Context(), &persistence.TaskLLMUsage{
				ID: "u1", ProjectID: "p", StepID: "test", Role: "tester", Model: "m", CostUSD: 10, RecordedAt: at(tc.spentAt),
			}))
			h := &DoctorHandlers{configDir: dir, server: &Server{llmUsageRepo: repo}}

			got := h.checkBudgetUtilisation(t.Context(), at(tc.now))
			require.Equal(t, tc.want, got.Status, "%+v", got)

			reg := registry.New()
			require.NoError(t, reg.Load(dir))
			limit, err := budget.Check(t.Context(), repo, reg.ListProjects()[0], at(tc.now))
			require.NoError(t, err)
			require.Equal(t, limit.Blocked, got.Status == "ERROR", "the check and the cap count the same money")
		})
	}
}
