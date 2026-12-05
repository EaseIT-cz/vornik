package executor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/scheduler"
)

// GitHub #1011 (05-scheduler, amendment 2026-12-05). Found at: executor-e2e
// (TestHeldRetries492 failed three times under load on 2026-12-04; the third
// state dump showed a task FAILED with "failed to create execution record:
// database is locked (5) (SQLITE_BUSY)"). Regression test at: executor-e2e,
// here: the real executor and scheduler over SQLite, the container runtime
// mocked, the execution repository wrapped so Create fails the way the
// measured run did.

// busyCreateExecs fails the first `failures` Create calls with the measured
// SQLITE_BUSY error and counts every call.
type busyCreateExecs struct {
	persistence.ExecutionRepository
	mu       sync.Mutex
	failures int
	creates  int
}

func (r *busyCreateExecs) Create(ctx context.Context, e *persistence.Execution) error {
	r.mu.Lock()
	r.creates++
	fail := r.creates <= r.failures
	r.mu.Unlock()
	if fail {
		return errors.New("database is locked (5) (SQLITE_BUSY)")
	}
	return r.ExecutionRepository.Create(ctx, e)
}

func (r *busyCreateExecs) createCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.creates
}

func runNotStarted1011(t *testing.T, failures int) (*persistence.Task, *busyCreateExecs, *MockRuntime) {
	t.Helper()
	ctx := context.Background()
	db := sqlitetest.File(t, "notstarted1011.db")
	tasks := sqlite.NewTaskRepository(db.DB)
	execs := &busyCreateExecs{ExecutionRepository: sqlite.NewExecutionRepository(db.DB), failures: failures}

	rt := NewMockRuntime()
	rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
	e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil)
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "worker", Model: "m1", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"wf1": {
			ID: "wf1", Entrypoint: "work",
			Steps:     map[string]registry.WorkflowStep{"work": {Type: "agent", Role: "worker", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}},
		}},
	})
	t.Cleanup(func() { _ = e.Stop(context.Background()) })

	const id = "task_1011"
	now := time.Now().UTC()
	require.NoError(t, tasks.Create(ctx, &persistence.Task{
		ID: id, ProjectID: "p1", Status: persistence.TaskStatusQueued, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now,
	}))

	sched := scheduler.NewWithOptions(tasks, &scheduler.Config{PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs))
	require.NoError(t, sched.Start())
	t.Cleanup(func() { _ = sched.Stop() })

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		got, err := tasks.Get(ctx, id)
		require.NoError(t, err)
		if got.Status == persistence.TaskStatusCompleted || got.Status == persistence.TaskStatusFailed {
			return got, execs, rt
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, _ := tasks.Get(ctx, id)
	t.Fatalf("the task never finished: status %s, last error %v, %d Create calls", got.Status, got.LastError, execs.createCalls())
	return nil, nil, nil
}

// A busy database while the execution record is written no longer spends the
// task's only attempt: the dispatch is released, the next one starts, and the
// task completes on attempt 1 with one container run. Before the fix it ended
// FAILED.
func TestNotStarted1011_ABusyDatabaseDoesNotSpendTheAttempt(t *testing.T) {
	got, execs, rt := runNotStarted1011(t, 1)
	require.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %v", got.LastError)
	require.Equal(t, 1, got.Attempt, "the attempt was spent on a run that never started")
	require.Equal(t, 2, execs.createCalls())
	rt.mu.Lock()
	starts := rt.startCalls
	rt.mu.Unlock()
	require.Equal(t, 1, starts, "exactly one container run")
}

// The bound: a Create that always fails ends the task FAILED after exactly
// three tries, with the storage error, as before.
func TestNotStarted1011_APermanentFailureStillFailsAfterThree(t *testing.T) {
	got, execs, _ := runNotStarted1011(t, 1000)
	require.Equal(t, persistence.TaskStatusFailed, got.Status)
	require.Equal(t, 3, execs.createCalls())
	require.NotNil(t, got.LastError)
	require.True(t, strings.Contains(*got.LastError, "SQLITE_BUSY"), "last error %q", *got.LastError)
}
