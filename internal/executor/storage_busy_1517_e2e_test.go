package executor

import (
	"context"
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

// busyFailureExecs and busyFailureTasks are busy for the two writes that record
// a failed run.
type busyFailureExecs struct {
	*sqlite.ExecutionRepository
	writes *busyWrites
}

func (r *busyFailureExecs) RecordFailure(ctx context.Context, id, msg, code string) error {
	if err := r.writes.next(); err != nil {
		return err
	}
	return r.ExecutionRepository.RecordFailure(ctx, id, msg, code)
}

type busyFailureTasks struct {
	*sqlite.TaskRepository
	writes *busyWrites
}

func (r *busyFailureTasks) UpdateIfStatus(ctx context.Context, task *persistence.Task, allowed []persistence.TaskStatus) (bool, error) {
	if err := r.writes.next(); err != nil {
		return false, err
	}
	return r.TaskRepository.UpdateIfStatus(ctx, task, allowed)
}

// GitHub #1517, found by review of the end of a run: a locked database lost
// the record of a failure. The execution of a FAILED task stayed RUNNING, and
// the task lost the class of its error. Here because no user can lock the
// database at that write.
func TestStorageBusy1517_AFailureIsRecordedAfterTheLock(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "busy1517.db")
	busy := sqlitetest.BusyError(t)
	tasks := &busyFailureTasks{sqlite.NewTaskRepository(db.DB), &busyWrites{n: 2, busy: busy}}
	execs := &busyFailureExecs{sqlite.NewExecutionRepository(db.DB), &busyWrites{n: 2, busy: busy}}
	rt := NewMockRuntime()
	rt.waitCode = 7
	e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil)
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "worker", Model: "m1", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "work",
			Steps:     map[string]registry.WorkflowStep{"work": {Type: "agent", Role: "worker", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	t.Cleanup(func() { _ = e.Stop(ctx) })
	now := time.Now().UTC()
	require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusQueued,
		Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now}))
	sched := scheduler.NewWithOptions(tasks, &scheduler.Config{PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs))
	require.NoError(t, sched.Start())
	t.Cleanup(func() { _ = sched.Stop() })

	var got *persistence.Task
	require.Eventually(t, func() bool {
		var err error
		got, err = tasks.Get(ctx, "t1")
		require.NoError(t, err)
		return got.Status == persistence.TaskStatusFailed && got.LeaseID == nil && !e.IsExecuting("t1")
	}, 30*time.Second, 5*time.Millisecond, "the task did not end")
	exec, err := execs.GetByTaskID(ctx, "t1")
	require.NoError(t, err)
	assert.Equal(t, persistence.ExecutionStatusFailed, exec.Status, "the execution of a FAILED task still says RUNNING")
	require.NotNil(t, exec.ErrorCode)
	require.NotNil(t, got.LastErrorClass)
	assert.Equal(t, *exec.ErrorCode, *got.LastErrorClass)
}
