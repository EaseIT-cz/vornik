package scheduler

import (
	"context"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #1395 (permanent-failure design, amendment 2026-12-25): PostgreSQL is
// away for some seconds. Found at e2e-lane (TestServicesTheDatabaseIsAway),
// which covers the release of a run that ended; here is what it cannot place.

var errAway1395 = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}

// More tries than #1055 makes: the attempt is released when the server is back.
func TestFailedAttemptReleaseWaitsForTheDatabase_1395(t *testing.T) {
	h, repo, _, err := failedAttemptHarness(t, 4, errAway1395)
	require.NoError(t, err)
	task, _ := h.repo.Get(context.Background(), "failed")
	assert.Equal(t, persistence.TaskStatusQueued, task.Status)
	assert.Equal(t, 2, task.Attempt)
	assert.Equal(t, 5, repo.attempts)
}

// awayReads loses the connection of its first Get calls.
type awayReads struct {
	*MockTaskRepository
	left int
}

func (r *awayReads) Get(ctx context.Context, id string) (*persistence.Task, error) {
	if r.left > 0 {
		r.left--
		return nil, errAway1395
	}
	return r.MockTaskRepository.Get(ctx, id)
}

// A run ends while the server is away: its COMPLETED is read, not guessed.
func TestReloadAfterTheRunWaitsForTheDatabase_1395(t *testing.T) {
	repo := NewMockTaskRepository()
	repo.AddTask(&persistence.Task{ID: "task-1", ProjectID: "p", Status: persistence.TaskStatusCompleted})
	reads := &awayReads{repo, 0}
	repotest.AssertMiss(t, "TaskRepository.Get", func() (*persistence.Task, error) {
		return reads.Get(context.Background(), "absent")
	})
	reads.left = 1
	s := New(reads, &Config{LeaseDurationSeconds: 60})
	s.executor = &pollingExecutor1128{}
	outcome, note := s.dispatchViaExecutor(context.Background(), &persistence.Task{ID: "task-1", ProjectID: "p"})
	assert.Equal(t, dispatchSucceeded, outcome, note)
}

// clockedExecutor1395 runs until it is cancelled, and notes when that was.
type clockedExecutor1395 struct {
	now       *time.Time
	cancelled *time.Time
}

func (x *clockedExecutor1395) ExecuteWithContext(context.Context, string) error { return nil }
func (x *clockedExecutor1395) IsExecuting(string) bool                          { return x.cancelled == nil }
func (x *clockedExecutor1395) Cancel(string) error                              { at := *x.now; x.cancelled = &at; return nil }

// A healthy run is not cancelled for a lease that could not be renewed, as
// long as nobody else can have it.
func TestRenewalWhileTheDatabaseIsAwayKeepsTheRun_1395(t *testing.T) {
	const lease = 60 * time.Second
	repo := NewMockTaskRepository()
	leaseID := "lease-1"
	task := &persistence.Task{ID: "task-1", ProjectID: "p", Status: persistence.TaskStatusRunning, LeaseID: &leaseID}
	repo.AddTask(task)
	repo.renewLeaseErr = errAway1395
	begin := time.Now()
	now := begin
	s := NewWithOptions(repo, &Config{LeaseDurationSeconds: int(lease / time.Second)},
		WithClock(func() time.Time { now = now.Add(500 * time.Millisecond); return now }))
	x := &clockedExecutor1395{now: &now}
	s.executor = x
	_, _ = s.dispatchViaExecutor(context.Background(), task)

	require.NotNil(t, x.cancelled)
	held := x.cancelled.Sub(begin)
	assert.GreaterOrEqual(t, held, lease-leaseMargin, "cancelled long before the lease ends")
	assert.Less(t, held, lease, "another daemon can have the task by now")
}

func TestRecoveryWhileTheDatabaseIsAwayKeepsTheRun_1395(t *testing.T) {
	repo := NewMockTaskRepository()
	repo.AddExpiredLease(newLeasedExpiredTask("task-away", 1, 3))
	repo.renewLeaseErr = errAway1395
	s := NewWithOptions(repo, &Config{RecoveryBatchSize: 10},
		WithExecutor(&recoveryExecutor{executing: map[string]bool{"task-away": true}}))
	s.recoverExpiredLeases()
	got, err := repo.Get(context.Background(), "task-away")
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusLeased, got.Status, "a running task was requeued beside its own run")
}
