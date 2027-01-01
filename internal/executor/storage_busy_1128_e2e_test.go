package executor

import (
	"context"
	"sync"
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

// GitHub #1128 and #1286 (permanent-failure design, amendment 2026-12-24).
// Found at: executor-e2e (CI, 2026-12-24: a task's container had finished, the
// checkpoint after it got SQLITE_BUSY, and the task ended FAILED on its only
// attempt). Regression tests at: executor-e2e, here: the real executor and
// scheduler over SQLite, the container runtime mocked, one write made to
// return the driver's own busy error.

// busyWrites fails its first n calls with busy: SQLite's busy error, or a lost
// connection, which with landed breaks after the commit (#1395).
type busyWrites struct {
	mu     sync.Mutex
	n      int
	busy   error
	landed bool
}

func (b *busyWrites) next() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n == 0 {
		return nil
	}
	b.n--
	return b.busy
}

// busyCheckpointExecs is busy for the checkpoint written after a step ran.
type busyCheckpointExecs struct {
	*sqlite.ExecutionRepository
	writes *busyWrites
}

func (r *busyCheckpointExecs) SaveStateSnapshot(ctx context.Context, id string, snapshot []byte, step string, completed []string) error {
	if len(completed) > 0 {
		if err := r.writes.next(); err != nil {
			if r.writes.landed {
				_ = r.ExecutionRepository.SaveStateSnapshot(ctx, id, snapshot, step, completed)
			}
			return err
		}
	}
	return r.ExecutionRepository.SaveStateSnapshot(ctx, id, snapshot, step, completed)
}

// busyCompletionTasks is busy for the write that marks a task COMPLETED.
type busyCompletionTasks struct {
	*sqlite.TaskRepository
	writes *busyWrites
}

func (r *busyCompletionTasks) TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error) {
	if to == persistence.TaskStatusCompleted {
		if err := r.writes.next(); err != nil {
			if r.writes.landed {
				_, _ = r.TaskRepository.TransitionConditional(ctx, id, from, to, opts)
			}
			return false, err
		}
	}
	return r.TaskRepository.TransitionConditional(ctx, id, from, to, opts)
}

// run1128 runs one task to its end with the given numbers of busy writes and
// returns its row and how many containers ran.
func run1128(t *testing.T, attempt, maxAttempts, busyCheckpoints, busyCompletions int) (*persistence.Task, int) {
	t.Helper()
	got, containers, _ := runLosing(t, sqlitetest.BusyError(t), false, attempt, maxAttempts, busyCheckpoints, busyCompletions)
	return got, containers
}

// runLosing is run1128 for any error of the writes. It also returns the ends
// people were told.
func runLosing(t *testing.T, busy error, landed bool, attempt, maxAttempts, busyCheckpoints, busyCompletions int) (*persistence.Task, int, []bool) {
	t.Helper()
	ctx := context.Background()
	db := sqlitetest.File(t, "busy1128.db")
	tasks := &busyCompletionTasks{sqlite.NewTaskRepository(db.DB), &busyWrites{n: busyCompletions, busy: busy, landed: landed}}
	execs := &busyCheckpointExecs{sqlite.NewExecutionRepository(db.DB), &busyWrites{n: busyCheckpoints, busy: busy, landed: landed}}

	rt := NewMockRuntime()
	rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
	e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil)
	e.config.RetryDelay = 0
	told := &toldEnds{}
	e.AddCompletionObserver(told)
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

	const id = "task_1128"
	now := time.Now().UTC()
	require.NoError(t, tasks.Create(ctx, &persistence.Task{
		ID: id, ProjectID: "p1", Status: persistence.TaskStatusQueued, Attempt: attempt, MaxAttempts: maxAttempts,
		Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now,
	}))
	sched := scheduler.NewWithOptions(tasks, &scheduler.Config{PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs))
	require.NoError(t, sched.Start())
	t.Cleanup(func() { _ = sched.Stop() })

	var got *persistence.Task
	require.Eventually(t, func() bool {
		var err error
		got, err = tasks.Get(ctx, id)
		require.NoError(t, err)
		return got.Status == persistence.TaskStatusCompleted || got.Status == persistence.TaskStatusFailed
	}, 60*time.Second, 5*time.Millisecond, "the task never finished")
	require.Eventually(t, func() bool { return !e.IsExecuting(id) }, 30*time.Second, 5*time.Millisecond, "the run never ended")
	return got, rt.StartCalls(), told.ends()
}

// toldEnds collects the ends people are told: true for a completed task.
type toldEnds struct {
	mu   sync.Mutex
	list []bool
}

func (n *toldEnds) NotifyTaskCompleted(_ context.Context, _ *persistence.Task, success bool, _ string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, success)
}

func (n *toldEnds) ends() []bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.list
}

// The CI failure: the step ran, and the checkpoint after it met a locked
// database. The write is repeated, never the step.
func TestStorageBusy1128_ACheckpointIsRepeatedNotTheStep(t *testing.T) {
	got, containers := run1128(t, 1, 1, 2, 0)
	require.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %s", strDeref(got.LastError))
	assert.Equal(t, 1, got.Attempt)
	assert.Equal(t, 1, containers)
}

// The COMPLETED write met a locked database. Its error was dropped, the row
// stayed RUNNING, and the scheduler counted a failed attempt for work that had
// succeeded.
func TestStorageBusy1128_ACompletedTaskIsNotFailed(t *testing.T) {
	got, containers := run1128(t, 1, 1, 0, 2)
	require.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %s", strDeref(got.LastError))
	assert.Equal(t, 1, containers)
}

// A stall that outlasts the repeated write ends the run, but keeps the
// attempt: a task on its last one of three runs again and completes.
func TestStorageBusy1128_AStalledRunKeepsItsAttempt(t *testing.T) {
	got, containers := run1128(t, 3, 3, busyWriteTries, 0)
	require.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %s", strDeref(got.LastError))
	assert.Equal(t, 3, got.Attempt)
	assert.Equal(t, 2, containers)
}

// The bound: a database that stays locked fails the task on the third stall.
func TestStorageBusy1128_TheThirdStallInARowIsSpent(t *testing.T) {
	got, containers := run1128(t, 3, 3, 1000, 0)
	require.Equal(t, persistence.TaskStatusFailed, got.Status)
	assert.Contains(t, strDeref(got.LastError), "SQLITE_BUSY")
	assert.Equal(t, maxStallsInARow, containers)
}

// A task that allows one attempt is not run a second time after its step ran.
func TestStorageBusy1128_AOneAttemptTaskIsNotRunTwice(t *testing.T) {
	got, containers := run1128(t, 1, 1, 1000, 0)
	require.Equal(t, persistence.TaskStatusFailed, got.Status)
	assert.Equal(t, 1, containers)
}

// The same task keeps its attempt when the stall came before any container.
func TestStallNotSpent1128_NothingRan(t *testing.T) {
	busy := sqlitetest.BusyError(t)
	task := &persistence.Task{ID: "t", Attempt: 1, MaxAttempts: 1}
	keyRefused := refuseAgentCredential(map[string]string{}, busy)
	e := &Executor{}
	assert.True(t, e.stallNotSpent(task, &persistence.Execution{}, keyRefused))
	assert.False(t, e.stallNotSpent(task, &persistence.Execution{CompletedSteps: []string{"work"}}, keyRefused),
		"an earlier step ran")
	assert.False(t, e.shouldRetry(keyRefused), "a retry inside the run would spend an attempt")
}

// busyResumeExecs is busy for the write that takes a paused run to RUNNING.
type busyResumeExecs struct {
	*sqlite.ExecutionRepository
	writes *busyWrites
}

func (r *busyResumeExecs) TransitionStatusConditional(ctx context.Context, id string, from []persistence.ExecutionStatus, to persistence.ExecutionStatus) (bool, error) {
	if to == persistence.ExecutionStatusRunning {
		if err := r.writes.next(); err != nil {
			return false, err
		}
	}
	return r.ExecutionRepository.TransitionStatusConditional(ctx, id, from, to)
}

// busyPutBackTasks is busy for the write that takes a task back to PAUSED.
type busyPutBackTasks struct {
	*sqlite.TaskRepository
	writes *busyWrites
}

func (r *busyPutBackTasks) TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error) {
	if to == persistence.TaskStatusPaused {
		if err := r.writes.next(); err != nil {
			return false, err
		}
	}
	return r.TaskRepository.TransitionConditional(ctx, id, from, to, opts)
}

// A resume that met a locked database puts the task back, also when the lock
// outlasts the first try. The put-back was made once, so the task stayed
// RUNNING with no run. CI run 52009435825 met the lock on the execution write.
// Found at: review.
func TestStorageBusy1128_ALockedResumePutsTheTaskBack(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "resume1128.db")
	busy := sqlitetest.BusyError(t)
	tasks := &busyPutBackTasks{sqlite.NewTaskRepository(db.DB), &busyWrites{n: 1, busy: busy}}
	execs := &busyResumeExecs{sqlite.NewExecutionRepository(db.DB), &busyWrites{n: 1, busy: busy}}
	e := NewWithOptions(NewMockRuntime(), execs, &stubArtifactRepo{}, tasks, nil)
	t.Cleanup(func() { _ = e.Stop(ctx) })

	now := time.Now().UTC()
	require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t", ProjectID: "p1", Status: persistence.TaskStatusPaused,
		Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, execs.Create(ctx, &persistence.Execution{ID: "x", TaskID: "t", ProjectID: "p1", WorkflowID: "wf1",
		Status: persistence.ExecutionStatusPaused, CreatedAt: now, UpdatedAt: now}))

	_, err := e.Resume("t")
	require.ErrorIs(t, err, busy)
	require.False(t, e.IsExecuting("t"))
	got, err := tasks.Get(ctx, "t")
	require.NoError(t, err)
	require.Equal(t, persistence.TaskStatusPaused, got.Status, "the task can be resumed again")
	x, err := execs.Get(ctx, "x")
	require.NoError(t, err)
	require.Equal(t, persistence.ExecutionStatusPaused, x.Status)
}
