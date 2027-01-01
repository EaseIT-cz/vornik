package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// buildExecutionsData powers the cross-task Executions list (IA completion).
// Pure builder: formats rows (current step deref, started-ago, duration) so
// the template stays declarative. countExecutionStatuses derives the
// filter-palette counts from a page slice (the restricted-auth fallback,
// mirroring tasks.go).

func ptr[T any](v T) *T { return &v }

func TestBuildExecutionsData_FormatsRows(t *testing.T) {
	now := time.Date(2026, 6, 9, 12, 0, 0, 0, time.UTC)
	step := "research"
	execs := []*persistence.Execution{
		{
			ID: "exec-running", TaskID: "task-1", ProjectID: "family", WorkflowID: "research",
			Status: persistence.ExecutionStatusRunning, CurrentStepID: &step,
			StartedAt: ptr(now.Add(-90 * time.Second)), // running 90s
		},
		{
			ID: "exec-done", TaskID: "task-2", ProjectID: "family", WorkflowID: "research",
			Status:    persistence.ExecutionStatusCompleted,
			StartedAt: ptr(now.Add(-10 * time.Minute)), CompletedAt: ptr(now.Add(-7 * time.Minute)), // ran 3m
		},
	}

	data := buildExecutionsData(execs, now)
	if data.CurrentPage != "executions" {
		t.Errorf("CurrentPage = %q; want executions", data.CurrentPage)
	}
	if len(data.Executions) != 2 {
		t.Fatalf("rows = %d; want 2", len(data.Executions))
	}

	run := data.Executions[0]
	if run.CurrentStep != "research" {
		t.Errorf("running current step = %q; want research", run.CurrentStep)
	}
	if run.Duration != "1m30s" {
		t.Errorf("running duration = %q; want 1m30s (now - started)", run.Duration)
	}

	done := data.Executions[1]
	if done.CurrentStep != "—" {
		t.Errorf("completed current step = %q; want — (nil CurrentStepID)", done.CurrentStep)
	}
	if done.Duration != "3m0s" {
		t.Errorf("completed duration = %q; want 3m0s (completed - started)", done.Duration)
	}
}

func TestBuildExecutionsData_HasLiveRows(t *testing.T) {
	now := time.Date(2026, 6, 9, 12, 0, 0, 0, time.UTC)

	t.Run("any live row sets HasLiveRows", func(t *testing.T) {
		execs := []*persistence.Execution{
			{ID: "a", Status: persistence.ExecutionStatusCompleted},
			{ID: "b", Status: persistence.ExecutionStatusRunning},
		}
		if !buildExecutionsData(execs, now).HasLiveRows {
			t.Error("HasLiveRows = false; want true when a RUNNING row is present")
		}
	})

	t.Run("all-terminal rows clear HasLiveRows", func(t *testing.T) {
		execs := []*persistence.Execution{
			{ID: "a", Status: persistence.ExecutionStatusCompleted},
			{ID: "b", Status: persistence.ExecutionStatusFailed},
			{ID: "c", Status: persistence.ExecutionStatusCancelled},
		}
		if buildExecutionsData(execs, now).HasLiveRows {
			t.Error("HasLiveRows = true; want false when every row is terminal")
		}
	})

	t.Run("empty page has no live rows", func(t *testing.T) {
		if buildExecutionsData(nil, now).HasLiveRows {
			t.Error("HasLiveRows = true; want false for an empty page")
		}
	})
}

func TestExecutionsList_AutoRefreshGatedOnLiveRows(t *testing.T) {
	render := func(execs []*persistence.Execution) string {
		execRepo := &mocks.MockExecutionRepository{
			ListFunc: func(context.Context, persistence.ExecutionFilter) ([]*persistence.Execution, error) {
				return execs, nil
			},
			CountFunc: func(context.Context, persistence.ExecutionFilter) (int64, error) { return 0, nil },
		}
		srv := NewServer(WithExecutionRepository(execRepo))
		rec := httptest.NewRecorder()
		srv.ExecutionsList(rec, httptest.NewRequest(http.MethodGet, "/ui/executions", nil))
		return rec.Body.String()
	}

	t.Run("live rows keep the auto-refresh trigger", func(t *testing.T) {
		body := render([]*persistence.Execution{{ID: "e1", TaskID: "t1", Status: persistence.ExecutionStatusRunning}})
		if !strings.Contains(body, "hx-trigger") {
			t.Error("expected hx-trigger present while a live execution is listed")
		}
	})

	t.Run("all-terminal page drops the auto-refresh trigger", func(t *testing.T) {
		body := render([]*persistence.Execution{{ID: "e1", TaskID: "t1", Status: persistence.ExecutionStatusCompleted}})
		if strings.Contains(body, "hx-trigger") {
			t.Error("expected no hx-trigger once every listed execution is terminal (polling must stop)")
		}
	})
}

// TestExecutionsList_PagesPastTheFirstPage covers issue #1597: the
// executions list previously ignored ?page= and always showed the
// newest limit rows, so rows past the first page were unreachable.
// Found at: UI (the level a user observes it at).
func TestExecutionsList_PagesPastTheFirstPage(t *testing.T) {
	all := make([]*persistence.Execution, 0, 11)
	for i := 1; i <= 11; i++ {
		all = append(all, &persistence.Execution{
			ID: fmt.Sprintf("exec_%04d", i), TaskID: fmt.Sprintf("task_%04d", i),
			ProjectID: "p1", WorkflowID: "wf", Status: persistence.ExecutionStatusCompleted,
		})
	}
	render := func(target string) string {
		execRepo := &mocks.MockExecutionRepository{
			ListFunc: func(_ context.Context, f persistence.ExecutionFilter) ([]*persistence.Execution, error) {
				start := f.Offset
				if start > len(all) {
					start = len(all)
				}
				end := start + f.PageSize
				if end > len(all) {
					end = len(all)
				}
				return all[start:end], nil
			},
			CountFunc: func(context.Context, persistence.ExecutionFilter) (int64, error) { return int64(len(all)), nil },
			CountByStatusFunc: func(context.Context, string) (map[persistence.ExecutionStatus]int64, error) {
				return map[persistence.ExecutionStatus]int64{persistence.ExecutionStatusCompleted: int64(len(all))}, nil
			},
		}
		srv := NewServer(WithExecutionRepository(execRepo))
		rec := httptest.NewRecorder()
		srv.ExecutionsList(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Body.String()
	}

	page1 := render("/ui/executions?limit=10")
	if !strings.Contains(page1, "Showing 1–10 of 11") {
		t.Error("page 1: expected 'Showing 1–10 of 11 executions'")
	}
	if !strings.Contains(page1, `href="/ui/executions?limit=10&amp;page=2"`) && !strings.Contains(page1, `href="/ui/executions?page=2&amp;limit=10"`) {
		t.Errorf("page 1: expected a Next link to page 2 with limit preserved; body has no page=2 link")
	}
	if strings.Contains(page1, `href="/ui/executions/exec_0011"`) {
		t.Error("page 1: must not show the 11th execution")
	}

	page2 := render("/ui/executions?limit=10&page=2")
	if !strings.Contains(page2, `href="/ui/executions/exec_0011"`) {
		t.Error("page 2: expected the last execution (exec_0011)")
	}
	if strings.Contains(page2, `href="/ui/executions/exec_0001"`) {
		t.Error("page 2: must not repeat page 1 rows")
	}
	if !strings.Contains(page2, "Showing 11–11 of 11") {
		t.Error("page 2: expected 'Showing 11–11 of 11 executions'")
	}
	if !strings.Contains(page2, `rel="prev"`) {
		t.Error("page 2: expected a Prev link")
	}
	if strings.Contains(page2, `rel="next"`) {
		t.Error("page 2: must not offer a Next link (last page)")
	}

	// A status filter survives the pager link (Next URL built from the
	// request query, not rebuilt from scratch).
	filtered := render("/ui/executions?limit=10&status=COMPLETED")
	if !strings.Contains(filtered, "status=COMPLETED") || !strings.Contains(filtered, "page=2") {
		t.Error("filtered page 1: expected a Next link preserving status=COMPLETED and page=2")
	}

	// Out-of-range page clamps to the last page.
	clamped := render("/ui/executions?limit=10&page=99")
	if !strings.Contains(clamped, `href="/ui/executions/exec_0011"`) {
		t.Error("page=99: expected clamping to the last page")
	}

	// Malformed page defaults to 1.
	malformed := render("/ui/executions?limit=10&page=abc")
	if !strings.Contains(malformed, `href="/ui/executions/exec_0001"`) || strings.Contains(malformed, `href="/ui/executions/exec_0011"`) {
		t.Error("page=abc: expected page 1 rows")
	}
}

// Without a total that can be trusted the pager names none, and older rows stay
// reachable: when the count fails, and for a session limited to some projects,
// whose count would include the projects of others (#1597).
func TestExecutionsList_PagesWithoutATotal(t *testing.T) {
	for _, c := range []struct {
		name string
		req  func(target string) *http.Request
	}{
		{"the count fails", func(u string) *http.Request { return httptest.NewRequest(http.MethodGet, u, nil) }},
		{"a limited session", func(u string) *http.Request { return scopedRequest(http.MethodGet, u, "p1") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			limited := c.name == "a limited session"
			repo := &mocks.MockExecutionRepository{
				ListFunc: func(_ context.Context, f persistence.ExecutionFilter) ([]*persistence.Execution, error) {
					if limited && (len(f.ProjectIDs) != 1 || f.ProjectIDs[0] != "p1") {
						t.Errorf("the list is not limited to p1: %v", f.ProjectIDs)
					}
					var out []*persistence.Execution
					for i := f.Offset; i < min(f.Offset+f.PageSize, 11); i++ {
						out = append(out, &persistence.Execution{ID: fmt.Sprintf("exec_%04d", i+1), TaskID: "task_1", ProjectID: "p1", Status: persistence.ExecutionStatusCompleted})
					}
					return out, nil
				},
				CountFunc: func(context.Context, persistence.ExecutionFilter) (int64, error) {
					if limited {
						t.Error("a limited session must not count the rows of others")
					}
					return 0, errors.New("the database is slow")
				},
				CountByStatusFunc: func(context.Context, string) (map[persistence.ExecutionStatus]int64, error) { return nil, nil },
			}
			page := func(u string) string {
				rec := httptest.NewRecorder()
				NewServer(WithExecutionRepository(repo)).ExecutionsList(rec, c.req(u))
				return rec.Body.String()
			}
			first, last := page("/ui/executions?limit=10"), page("/ui/executions?limit=10&page=2")
			if !strings.Contains(first, `rel="next"`) || strings.Contains(first, "10 of ") {
				t.Error("page 1 has a Next link and names no total")
			}
			if !strings.Contains(last, `href="/ui/executions/exec_0011"`) || strings.Contains(last, `rel="next"`) || !strings.Contains(last, `rel="prev"`) {
				t.Error("page 2 shows the oldest row, a Prev link and no Next link")
			}
		})
	}
}

func TestBuildExecutionPalette_NonZeroInOrder(t *testing.T) {
	counts := map[persistence.ExecutionStatus]int64{
		persistence.ExecutionStatusRunning:   2,
		persistence.ExecutionStatusFailed:    1,
		persistence.ExecutionStatusCompleted: 0, // zero → omitted
	}
	pills := buildExecutionPalette(executionStatusOrder, counts)
	// Order follows executionStatusOrder (Running before Failed); zero dropped.
	if len(pills) != 2 {
		t.Fatalf("pills = %d; want 2 (zero-count Completed dropped)", len(pills))
	}
	if pills[0].Status != persistence.ExecutionStatusRunning || pills[0].Count != 2 {
		t.Errorf("pill[0] = %+v; want Running x2", pills[0])
	}
	if pills[1].Status != persistence.ExecutionStatusFailed || pills[1].Count != 1 {
		t.Errorf("pill[1] = %+v; want Failed x1", pills[1])
	}
}

func TestCountExecutionStatuses(t *testing.T) {
	execs := []*persistence.Execution{
		{Status: persistence.ExecutionStatusRunning},
		{Status: persistence.ExecutionStatusRunning},
		{Status: persistence.ExecutionStatusFailed},
	}
	counts := countExecutionStatuses(execs)
	if counts[persistence.ExecutionStatusRunning] != 2 {
		t.Errorf("running = %d; want 2", counts[persistence.ExecutionStatusRunning])
	}
	if counts[persistence.ExecutionStatusFailed] != 1 {
		t.Errorf("failed = %d; want 1", counts[persistence.ExecutionStatusFailed])
	}
}
