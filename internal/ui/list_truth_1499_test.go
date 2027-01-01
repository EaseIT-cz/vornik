package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// oldestFirst1499 lists as the PostgreSQL store does: by due time, the oldest
// first unless asked otherwise, up to the page size.
type oldestFirst1499 struct {
	persistence.ReminderRepository
	rows []*persistence.Reminder
}

func (r oldestFirst1499) List(_ context.Context, f persistence.ReminderListFilter) ([]*persistence.Reminder, error) {
	// Oldest first unless asked otherwise, up to the page size — plus the
	// Offset the #1613 chunk walk relies on.
	rows := slices.Clone(r.rows)
	slices.SortFunc(rows, func(a, b *persistence.Reminder) int {
		return a.FireAt.Compare(b.FireAt)
	})
	if f.NewestFirst {
		slices.Reverse(rows)
	}
	var out []*persistence.Reminder
	for _, rem := range rows {
		if f.Status != "" && rem.Status != f.Status {
			continue
		}
		out = append(out, rem)
	}
	if f.Offset >= len(out) {
		return nil, nil
	}
	out = out[f.Offset:]
	if f.PageSize > 0 && len(out) > f.PageSize {
		out = out[:f.PageSize]
	}
	return out, nil
}

// GitHub #1499 (found at review): with more than 200 past reminders the page
// showed only those, not the one that is still to come, and called 200 the
// total.
func TestReminders1499_ThePendingOneIsShownBehind500Past(t *testing.T) {
	var repo oldestFirst1499
	for i := 0; i < 500; i++ {
		repo.rows = append(repo.rows, &persistence.Reminder{ProjectID: "home", ID: fmt.Sprintf("past%d", i), Status: persistence.ReminderStatusFired, FireAt: time.Now().Add(-time.Hour)})
	}
	repo.rows = append(repo.rows, &persistence.Reminder{ProjectID: "home", ID: "coming", Content: "water the plants", Status: persistence.ReminderStatusPending, FireAt: time.Now().Add(time.Hour)})
	rec := httptest.NewRecorder()
	NewServer(WithReminderRepository(repo)).Reminders(rec, httptest.NewRequest(http.MethodGet, "/ui/reminders", nil))
	body := rec.Body.String()
	require.Contains(t, body, "water the plants")
	require.Contains(t, body, "200 shown, there are more")
	require.NotContains(t, body, "200 total")

	repo.rows = repo.rows[498:]
	rec = httptest.NewRecorder()
	NewServer(WithReminderRepository(repo)).Reminders(rec, httptest.NewRequest(http.MethodGet, "/ui/reminders", nil))
	require.Contains(t, rec.Body.String(), "3 total")
}

// The numbers of a session that sees some projects only were those of the page.
func TestExecutions1499_AScopedSessionCountsItsProjects(t *testing.T) {
	srv := NewServer(WithExecutionRepository(&mocks.MockExecutionRepository{
		ListFunc: func(context.Context, persistence.ExecutionFilter) ([]*persistence.Execution, error) {
			return []*persistence.Execution{{ID: "e", TaskID: "t", ProjectID: "project-a", Status: persistence.ExecutionStatusCompleted}}, nil
		},
		CountByStatusFunc: func(_ context.Context, project string) (map[persistence.ExecutionStatus]int64, error) {
			return map[string]map[persistence.ExecutionStatus]int64{
				"project-a": {persistence.ExecutionStatusCompleted: 501},
				"project-b": {persistence.ExecutionStatusFailed: 3000},
				"":          {persistence.ExecutionStatusFailed: 9999},
			}[project], nil
		}}))
	rec := httptest.NewRecorder()
	srv.ExecutionsList(rec, scopedUIRequest(http.MethodGet, "/ui/executions", []string{"project-a"}))
	require.Contains(t, rec.Body.String(), `<span class="text-xs text-gray-500">501</span>`)
}
