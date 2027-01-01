package executor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/scheduler"
)

// GitHub #1385 (design 06 §9.9.3). On 2026-05-12 a restart left a RUNNING
// execution without a container beside a task that was QUEUED again, and the
// task got a second RUNNING execution. Recover had a sweep against that. It never fired
// and is removed; these tests show that nothing needs it: the real Recover, scheduler and executor
// over SQLite, with the runtime's answer for a missing container.
// Found by review; a user would see it at e2e-lane, where the order of
// Recover and the first lease cannot be chosen.

// lockedCleanup1517 answers the first clean-ups of a finished task's other
// executions as a locked database does.
type lockedCleanup1517 struct {
	*sqlite.ExecutionRepository
	err  error
	left atomic.Int32
}

func (r *lockedCleanup1517) SupersedeNonTerminalForTask(ctx context.Context, taskID string) (int64, error) {
	if r.left.Add(-1) >= 0 {
		return 0, r.err
	}
	return r.ExecutionRepository.SupersedeNonTerminalForTask(ctx, taskID)
}

func TestOneRun1385_ATaskNeverHasTwoRunningExecutions(t *testing.T) {
	for name, c := range map[string]struct {
		left       []string // RUNNING executions of the task before the start
		leaseFirst bool
		locked     int // times the last clean-up finds the database locked
	}{
		"the run is marked first":  {left: []string{"exec_a"}},
		"the task is leased first": {left: []string{"exec_a"}, leaseFirst: true},
		"two rows of an old fault": {left: []string{"exec_a", "exec_b"}},
		// GitHub #1517, CI run 52030428975: one lost clean-up left the second row RUNNING.
		"two rows and a locked database": {left: []string{"exec_a", "exec_b"}, locked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := sqlitetest.File(t, "one1385.db")
			tasks := &leaseFirst1418{TaskRepository: sqlite.NewTaskRepository(db.DB)}
			if c.leaseFirst {
				tasks.wait = make(chan struct{})
			}
			execs := &lockedCleanup1517{ExecutionRepository: sqlite.NewExecutionRepository(db.DB)}
			if c.locked > 0 {
				execs.err = sqlitetest.BusyError(t)
				execs.left.Store(int32(c.locked))
			}
			rt := NewMockRuntime()
			rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
			rt.waitGate = make(chan struct{})
			e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil)
			agent := registry.WorkflowStep{Type: "agent", Role: "worker"}
			first, second := agent, agent
			first.OnSuccess, second.OnSuccess = "second", "done"
			e.SetWorkflowResolver(&MockWorkflowResolver{
				projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
				swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
					{Name: "worker", Model: "m1", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
				workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "first",
					Steps:     map[string]registry.WorkflowStep{"first": first, "second": second},
					Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
			})
			t.Cleanup(func() { _ = e.Stop(ctx) })

			now := time.Now().UTC()
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusQueued,
				Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now}))
			for _, id := range c.left {
				require.NoError(t, execs.Create(ctx, &persistence.Execution{ID: id, TaskID: "t1", ProjectID: "p1", WorkflowID: "wf1",
					WorkflowRevision: "v1", Status: persistence.ExecutionStatusRunning}))
				require.NoError(t, execs.SaveStateSnapshot(ctx, id, []byte(`{"currentStepId":"second","completedSteps":["first"]}`), "second", []string{"first"}))
			}
			before := len(c.left)

			// As the daemon starts: recovery, then the scheduler.
			require.NoError(t, e.Recover(ctx))
			if !c.leaseFirst {
				require.Eventually(t, func() bool {
					task, err := tasks.Get(ctx, "t1")
					return err == nil && task.Status == persistence.TaskStatusRunning
				}, 30*time.Second, 5*time.Millisecond)
			}
			sched := scheduler.NewWithOptions(tasks, &scheduler.Config{PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60},
				scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs))
			require.NoError(t, sched.Start())
			t.Cleanup(func() { _ = sched.Stop() })

			running := func() int {
				status := persistence.ExecutionStatusRunning
				id := "t1"
				list, err := execs.List(ctx, persistence.ExecutionFilter{TaskID: &id, Status: &status})
				require.NoError(t, err)
				return len(list)
			}
			require.Eventually(t, func() bool { return rt.StartCalls() == 1 }, 30*time.Second, 5*time.Millisecond, "the run did not go on")
			for range 60 { // the scheduler polls all the while
				require.LessOrEqual(t, running(), before, "the task got another RUNNING execution")
				time.Sleep(5 * time.Millisecond)
			}
			close(rt.waitGate)
			var got *persistence.Task
			require.Eventually(t, func() bool {
				var err error
				got, err = tasks.Get(ctx, "t1")
				require.NoError(t, err)
				return got.Status == persistence.TaskStatusCompleted && running() == 0 && !e.IsExecuting("t1")
			}, 30*time.Second, 5*time.Millisecond, "the task did not end")
			assert.Equal(t, 1, got.Attempt)
			time.Sleep(300 * time.Millisecond) // the scheduler goes on polling
			assert.Equal(t, 1, rt.StartCalls(), "only the interrupted step runs")
			got, err := tasks.Get(ctx, "t1")
			require.NoError(t, err)
			assert.Equal(t, persistence.TaskStatusCompleted, got.Status)
			id := "t1"
			all, err := execs.List(ctx, persistence.ExecutionFilter{TaskID: &id})
			require.NoError(t, err)
			assert.Len(t, all, before, "the task got another execution")
		})
	}
}
