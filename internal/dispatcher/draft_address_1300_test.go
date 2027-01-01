package dispatcher

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// 2026-12-24, second live mission: the task opened draft #1302, and the mission
// told its operator "the task did not give a draft address".
func TestGetTaskStatus_NamesTheDraftPullRequest(t *testing.T) {
	const addr = "https://github.com/acme/shop/pull/7"
	status := func(handler string) string {
		tasks, runs := &mocks.MockTaskRepository{}, &mocks.MockExecutionRepository{}
		tasks.GetFunc = func(context.Context, string) (*persistence.Task, error) {
			return &persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusCompleted}, nil
		}
		runs.GetByTaskIDFunc = func(context.Context, string) (*persistence.Execution, error) {
			return &persistence.Execution{ID: "e1", Status: persistence.ExecutionStatusCompleted,
				WorkflowSnapshot: []byte(`{"steps":{"publish":{"type":"system","handler":"` + handler + `"}}}`),
				StateSnapshot:    []byte(`{"stepResults":{"publish":{"cr_url":"` + addr + `","state":"opened"}}}`)}, nil
		}
		te := &ToolExecutor{taskRepo: tasks, execRepo: runs}
		return te.getTaskStatus(context.Background(), `{"task_id":"t1"}`, []string{"*"}).Content
	}
	if got := status("forge.open_change_request"); !strings.Contains(got, "Draft pull request: "+addr) {
		t.Errorf("the draft's address is missing:\n%s", got)
	}
	if got := status("other.handler"); strings.Contains(got, addr) {
		t.Errorf("only the daemon's own step may name a draft:\n%s", got)
	}
}
