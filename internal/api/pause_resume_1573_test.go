package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1573: a node without an executor, the console node of a cluster,
// changed the row of a task whose run only a worker can stop or go on with.
// The journey TestClusterConsoleLeavesTheWorkersTaskAlone does it on the page.
func TestPauseResume1573_ANodeWithoutAnExecutorLeavesARunAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		verb   string
		status persistence.TaskStatus
		run    *persistence.Execution
		code   int
	}{
		"pause a running task":        {"pause", persistence.TaskStatusRunning, &persistence.Execution{ID: "e"}, http.StatusConflict},
		"pause a queued task":         {"pause", persistence.TaskStatusQueued, nil, http.StatusOK},
		"resume a run":                {"resume", persistence.TaskStatusPaused, &persistence.Execution{ID: "e"}, http.StatusConflict},
		"resume what never ran":       {"resume", persistence.TaskStatusPaused, nil, http.StatusOK},
		"pause a task that starts":    {"pause", persistence.TaskStatusLeased, nil, http.StatusOK},
		"pause one that waits for us": {"pause", persistence.TaskStatusAwaitingInput, &persistence.Execution{ID: "e"}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			wrote := false
			srv := tcServer(&mocks.MockTaskRepository{
				GetFunc: func(context.Context, string) (*persistence.Task, error) { return tcTask(tc.status), nil },
				TransitionConditionalFunc: func(_ context.Context, _ string, from []persistence.TaskStatus, _ persistence.TaskStatus, _ persistence.TransitionOpts) (bool, error) {
					for _, st := range from {
						if st == persistence.TaskStatusRunning {
							t.Error("the write accepts a task that started to run meanwhile")
						}
					}
					wrote = true
					return true, nil
				},
			}, &tcStubMessageRepo{})
			srv.executionRepo = &mocks.MockExecutionRepository{GetByTaskIDFunc: func(context.Context, string) (*persistence.Execution, error) {
				if tc.run == nil {
					return nil, persistence.ErrNotFound
				}
				return tc.run, nil
			}}
			rec, req := httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, tcURL("/"+tc.verb), nil)
			if tc.verb == "pause" {
				srv.PauseTask(rec, req)
			} else {
				srv.ResumeTask(rec, req)
			}
			if rec.Code != tc.code || wrote != (tc.code == http.StatusOK) {
				t.Fatalf("HTTP %d, wrote %v; want %d: %s", rec.Code, wrote, tc.code, rec.Body)
			}
			if tc.code == http.StatusConflict && !strings.Contains(rec.Body.String(), "OTHER_NODE") {
				t.Fatalf("no reason: %s", rec.Body)
			}
		})
	}
}
