package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/scheduler"
)

// lostRelease1675 loses the first releases of a lease, as a locked database does.
type lostRelease1675 struct {
	TaskRepository
	losses int32
	calls  atomic.Int32
}

func (r *lostRelease1675) ReleaseLease(ctx context.Context, taskID, leaseID string, to persistence.TaskStatus, opts persistence.ReleaseOptions) error {
	if r.calls.Add(1) <= r.losses {
		return errors.New("database is locked (5) (SQLITE_BUSY)")
	}
	return r.TaskRepository.ReleaseLease(ctx, taskID, leaseID, to, opts)
}

// parked1675 restarts a run that delegates and then waits, on its last attempt,
// while the first releases of its lease are lost.
func parked1675(t *testing.T, losses int32) (*resumed1418, *Executor, *lostRelease1675) {
	t.Helper()
	h := newResumed1418(t, registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "last"},
		`{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"part","role":"worker","workflow":"idle"}]}`, 1, true)
	e := h.executor(t)
	lost := &lostRelease1675{TaskRepository: e.taskRepo, losses: losses}
	e.taskRepo = lost
	require.NoError(t, e.Recover(context.Background()))
	require.Eventually(t, func() bool { return lost.calls.Load() > 0 && !e.IsExecuting("t1") }, 30*time.Second, time.Millisecond)
	require.Equal(t, persistence.TaskStatusWaitingForChildren, h.task(t).Status)
	return h, e, lost
}

// GitHub #1675: a lost release is repeated. Found at: executor-e2e (CI,
// TestResumedFailure1427, 2026-12-29: the lease was still there after 60 s).
func TestStaleLease1675_ALostReleaseIsRepeated(t *testing.T) {
	h, _, lost := parked1675(t, 1)
	require.Eventually(t, func() bool { return h.task(t).LeaseID == nil }, 30*time.Second, 5*time.Millisecond)
	assert.Equal(t, persistence.TaskStatusWaitingForChildren, h.task(t).Status)
	assert.EqualValues(t, 2, lost.calls.Load())
}

// GitHub #1675. A task that waits for its subtasks kept its lease when no
// release got through. The subtasks queued it again, the scheduler passes over a
// queued task with a lease, and lease recovery then counted a failed attempt: on
// the last one the task ended FAILED with all its subtasks done.
func TestStaleLease1675_AJobWhoseSubtasksAreDoneGoesOn(t *testing.T) {
	ctx := context.Background()
	h, e, _ := parked1675(t, 1000)
	task := h.task(t)
	require.Equal(t, "old-lease", strDeref(task.LeaseID))
	past := time.Now().UTC().Add(-time.Second)
	task.LeaseExpiresAt = &past
	require.NoError(t, h.tasks.Update(ctx, task))

	h.output(`{"status":"COMPLETED","message":"done"}`)
	children, err := h.tasks.GetChildren(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, children, 1)
	require.NoError(t, h.tasks.UpdateStatus(ctx, children[0].ID, persistence.TaskStatusCompleted))
	e.unblockParentIfChildrenDone(ctx, "t1")
	require.Equal(t, persistence.TaskStatusQueued, h.task(t).Status)

	s := scheduler.NewWithOptions(h.tasks, &scheduler.Config{PollInterval: 25 * time.Millisecond, LeaseDurationSeconds: 60,
		RecoveryInterval: 25 * time.Millisecond, RecoveryIdleGrace: 100 * time.Millisecond},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(h.execs))
	require.NoError(t, s.Start())
	t.Cleanup(func() { _ = s.Stop() })
	require.Eventually(t, func() bool {
		st := h.task(t).Status
		return st == persistence.TaskStatusCompleted || st == persistence.TaskStatusFailed
	}, 30*time.Second, 5*time.Millisecond)
	got := h.task(t)
	assert.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %s", strDeref(got.LastError))
	assert.Equal(t, 1, got.Attempt, "waiting for subtasks is no failed attempt")
}

// A repeat finds the task without this run's lease: another node may work on
// it, so the row stays as it is, where the first release would queue it.
func TestStaleLease1675_ARepeatLeavesATaskItNoLongerHolds(t *testing.T) {
	for again, want := range map[bool]persistence.TaskStatus{true: persistence.TaskStatusRunning, false: persistence.TaskStatusQueued} {
		h := newResumed1418(t, registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "last"}, `{"status":"COMPLETED"}`, 3, true)
		e := h.executor(t)
		task := h.task(t)
		task.Status, task.LeaseID, task.LeasedAt, task.LeasedBy, task.LeaseExpiresAt = persistence.TaskStatusRunning, nil, nil, nil, nil
		require.NoError(t, h.tasks.Update(context.Background(), task))
		e.mu.Lock()
		done := e.releaseRecoveredTask(&executionHandle{taskID: "t1", leaseID: "old-lease", attempt: task.Attempt, again: again})
		e.mu.Unlock()
		assert.True(t, done)
		assert.Equal(t, want, h.task(t).Status, "again=%v", again)
	}
}
