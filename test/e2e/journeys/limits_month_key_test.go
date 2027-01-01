//go:build e2e_journeys

package journeys

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// book records money that was spent at a moment, for a task or for none.
func book(t *testing.T, w *testbed.World, project, task string, usd float64, at time.Time) {
	t.Helper()
	var id any
	if task != "" {
		id = task
	}
	if _, err := w.DB(t).Exec(`INSERT INTO task_llm_usage (id, project_id, task_id, role, model, cost_usd, recorded_at) VALUES (?, ?, ?, 'earlier-work', ?, ?, ?)`,
		fmt.Sprintf("booked-%d", time.Now().UnixNano()), project, id, testbed.ModelName, usd, at.UTC().Format("2006-01-02T15:04:05.000000000Z")); err != nil {
		t.Fatal(err)
	}
}

// The monthly limit holds as the daily one does: last month's money does not
// count, this month's stops new work and a task that comes back. (GitHub #1506)
func TestTheMonthlyLimit(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/till.yaml": capped("till", "  monthly_hard_usd: 10\n")}})
	now := time.Now().UTC()
	book(t, w, "till", "", 100, time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Add(-time.Hour))
	id, status, body := ask(t, w, "till", "", "first")
	if status >= 300 {
		t.Fatalf("last month's money stops this month's work: HTTP %d: %s", status, body)
	}
	w.WaitTask(t, id, "COMPLETED")
	putBack(t, w, id, "FAILED")
	book(t, w, "till", "", 12, now)
	if _, status, body := ask(t, w, "till", "", "second"); status != http.StatusTooManyRequests || !strings.Contains(body, "BUDGET_EXCEEDED") {
		t.Errorf("new work over the monthly limit: HTTP %d: %s", status, body)
	}
	before := calls(t, w, id)
	call(t, w, http.MethodPost, "/api/v1/projects/till/tasks/"+id+"/retry", map[string]any{}, nil)
	w.WaitTask(t, id, "AWAITING_INPUT")
	if n := calls(t, w, id) - before; n != 0 {
		t.Errorf("a retry made %d model calls over the monthly limit", n)
	}
}

// A soft limit stops nothing. (GitHub #1506)
func TestASoftLimitStopsNothing(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/till.yaml": capped("till", "  daily_soft_usd: 1\n  monthly_soft_usd: 1\n")}})
	book(t, w, "till", "", 12, time.Now())
	id, status, body := ask(t, w, "till", "", "first")
	if status >= 300 {
		t.Fatalf("HTTP %d: %s", status, body)
	}
	w.WaitTask(t, id, "COMPLETED")
}

// "A key at its cap is refused new work" (guides, Observability): its own, and
// not another key's. (GitHub #1506)
func TestAKeyAtItsCap(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/till.yaml": capped("till", "  daily_hard_usd: 100\n")}})
	keyID, key := w.CreateKey(t, "till", "capped")
	_, other := w.CreateKey(t, "till", "other")
	path := "/api/v1/projects/till"
	limit := func(usd int) {
		t.Helper()
		call(t, w, http.MethodPut, path+"/keys/"+keyID+"/budget", map[string]any{"budgetCapUsd": usd}, nil)
	}
	order := func(key string) (id string, status int, body string) {
		t.Helper()
		var made struct{ TaskID string }
		status, body = w.CallAs(t, key, http.MethodPost, path+"/tasks", map[string]any{
			"taskType": "request", "context": map[string]string{"prompt": "Ring the bell"}}, &made)
		return made.TaskID, status, body
	}
	limit(5)
	id, status, body := order(key)
	if status >= 300 {
		t.Fatalf("below the cap: HTTP %d: %s", status, body)
	}
	w.WaitTask(t, id, "COMPLETED")
	putBack(t, w, id, "FAILED")
	book(t, w, "till", id, 6, time.Now())
	if _, status, body := order(key); status != http.StatusPaymentRequired || !strings.Contains(body, "BUDGET_EXCEEDED") {
		t.Errorf("a new task over the key's cap: HTTP %d: %s", status, body)
	}
	// It could run its finished work again, and pay for it. Found 2026-12-27.
	var run string
	if err := w.DB(t).QueryRow("SELECT id FROM executions WHERE task_id = ?", id).Scan(&run); err != nil {
		t.Fatal(err)
	}
	for _, again := range []string{path + "/tasks/" + id + "/retry", "/api/v1/executions/" + run + "/retry-from-step", "/api/v1/executions/" + run + "/fork-from-step"} {
		status, body := w.CallAs(t, key, http.MethodPost, again, map[string]any{"step_id": "answer"}, nil)
		if status != http.StatusPaymentRequired || !strings.Contains(body, "BUDGET_EXCEEDED") {
			t.Errorf("%s by the key at its cap: HTTP %d: %s", again, status, body)
		}
	}
	if other, status, body := order(other); status >= 300 {
		t.Errorf("another key is refused: HTTP %d: %s", status, body)
	} else {
		w.WaitTask(t, other, "COMPLETED")
	}
	limit(50)
	if _, status, body := order(key); status >= 300 {
		t.Errorf("after a higher cap: HTTP %d: %s", status, body)
	}
}
