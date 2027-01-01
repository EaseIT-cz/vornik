package executor

// GitHub #1251: a run the watchdog marked FAILED (STUCK_EXECUTION) between two
// steps was rewritten as CANCELLED: the step guard stopped the run, and
// runExecution then wrote CANCELLED without looking at the row.
// Found at: review. A user sees it on the execution's page, so this drives the
// real Execute loop (mock runtime) over a real SQLite database. Design:
// 05-scheduler.md §4.12 C4, "Amended 2026-12-23".

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

func TestTaskTerminal_1251_TheOtherWritersExecutionRecordStands(t *testing.T) {
	for _, tc := range []struct {
		name       string
		task       persistence.TaskStatus
		recordExec bool // the other writer recorded the execution too
		want       persistence.ExecutionStatus
	}{
		{"watchdog failed both", persistence.TaskStatusFailed, true, persistence.ExecutionStatusFailed},
		{"operator closed the task only", persistence.TaskStatusClosed, false, persistence.ExecutionStatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := sqlitetest.File(t, "terminal1251.db")
			tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
			rt := NewMockRuntime()
			rt.outputJSON = `{"status":"COMPLETED","message":"ok"}`
			rt.onStart = func(*runtime.ContainerConfig) { // while step one runs
				if tc.recordExec {
					x, err := execs.GetByTaskID(ctx, "t1")
					require.NoError(t, err)
					require.NoError(t, execs.RecordFailure(ctx, x.ID, "no progress for 30m", "STUCK_EXECUTION"))
				}
				require.NoError(t, tasks.UpdateStatus(ctx, "t1", tc.task))
			}
			e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil)
			e.config.RetryDelay = 0
			step := func(next string) registry.WorkflowStep {
				return registry.WorkflowStep{Type: "agent", Role: "worker", Prompt: "do it", OnSuccess: next}
			}
			e.SetWorkflowResolver(&MockWorkflowResolver{
				projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
				swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
					{Name: "worker", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
				workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "one",
					Steps:     map[string]registry.WorkflowStep{"one": step("two"), "two": step("done")},
					Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
			})
			t.Cleanup(func() { _ = e.Stop(ctx) })
			now := time.Now().UTC()
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusLeased,
				Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"go"}}`), CreatedAt: now, UpdatedAt: now}))

			require.NoError(t, e.Execute("t1"))
			require.Eventually(t, func() bool { return !e.IsExecuting("t1") }, 10*time.Second, 5*time.Millisecond)

			require.Equal(t, 1, rt.StartCalls(), "the step guard stops the run before step two")
			got, err := tasks.Get(ctx, "t1")
			require.NoError(t, err)
			require.Equal(t, tc.task, got.Status)
			x, err := execs.GetByTaskID(ctx, "t1")
			require.NoError(t, err)
			require.Equal(t, tc.want, x.Status)
			if tc.recordExec {
				require.NotNil(t, x.ErrorCode)
				require.Equal(t, "STUCK_EXECUTION", *x.ErrorCode)
			}
		})
	}
}
