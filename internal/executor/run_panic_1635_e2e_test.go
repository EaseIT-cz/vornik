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
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/scheduler"
)

// faultyRuntime1635 panics when the container of a step starts.
type faultyRuntime1635 struct {
	*MockRuntime
	starts atomic.Int32
}

func (r *faultyRuntime1635) StartContainer(context.Context, *runtime.ContainerConfig) (string, error) {
	r.starts.Add(1)
	panic("a fault")
}

// GitHub #1635: a panic in a run ended the daemon for all projects, and the
// next start resumed the run and ended again. Here it would end the test
// binary. The real scheduler and executor over SQLite.
func TestRunPanic1635_EndsTheTaskAndNothingElse(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "panic1635.db")
	tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
	rt := &faultyRuntime1635{MockRuntime: NewMockRuntime()}
	e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil)
	e.config.ProjectWorkspacePath = t.TempDir()
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "worker", Model: "m1", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "first",
			Steps:     map[string]registry.WorkflowStep{"first": {Type: "agent", Role: "worker", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	t.Cleanup(func() { _ = e.Stop(ctx) })
	now := time.Now().UTC()
	require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusQueued,
		Attempt: 1, MaxAttempts: 2, Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now}))
	sched := scheduler.NewWithOptions(tasks, &scheduler.Config{PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs))
	require.NoError(t, sched.Start())
	t.Cleanup(func() { _ = sched.Stop() })

	var got *persistence.Task
	require.Eventually(t, func() bool {
		var err error
		got, err = tasks.Get(ctx, "t1")
		return err == nil && got.Status == persistence.TaskStatusFailed && !e.IsExecuting("t1")
	}, 60*time.Second, 10*time.Millisecond, "the task did not end")
	require.NotNil(t, got.LastError)
	assert.Contains(t, *got.LastError, "program fault")
	assert.NotContains(t, *got.LastError, "goroutine", "the stack belongs in the log")
	assert.Equal(t, int32(2), rt.starts.Load(), "the task's attempts bound the repetition")

	unlock, free := e.wsLock().TryLock("p1")
	require.True(t, free, "the project's lock was not given back")
	unlock()
}

// A panic after the task has ended (the work that follows the last status
// write) keeps that end, and leaves no execution shown as running.
func TestRunPanic1635_AnEndedTaskKeepsItsEnd(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "panic1635end.db")
	tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
	e := NewWithOptions(NewMockRuntime(), execs, &stubArtifactRepo{}, tasks, nil)
	t.Cleanup(func() { _ = e.Stop(ctx) })
	now := time.Now().UTC()
	task := &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusCompleted,
		Attempt: 1, MaxAttempts: 2, CreatedAt: now, UpdatedAt: now}
	require.NoError(t, tasks.Create(ctx, task))
	run := &persistence.Execution{ID: "x1", TaskID: "t1", ProjectID: "p1", WorkflowID: "wf1",
		Status: persistence.ExecutionStatusRunning, StartedAt: &now, CreatedAt: now, UpdatedAt: now}
	require.NoError(t, execs.Create(ctx, run))

	func() {
		defer e.endPanickedRun(ctx, task, run)
		panic("a fault")
	}()

	got, err := tasks.Get(ctx, "t1")
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusCompleted, got.Status)
	gotRun, err := execs.Get(ctx, "x1")
	require.NoError(t, err)
	assert.True(t, gotRun.Status.IsTerminal(), "the execution is still %s", gotRun.Status)
}
