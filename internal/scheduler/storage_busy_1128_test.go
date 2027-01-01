package scheduler

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1128 (permanent-failure design, amendment 2026-12-24): a lease that
// could not be renewed because the SQLite database was locked is not a lost
// lease. Found by review; a user would see it at executor-e2e, where a stall
// of three renewals needs 17 s of real time, so the two scheduler branches are
// tested here.

// The dispatch watch does not cancel the run, however many renewals wait.
func TestRenewalOnALockedDatabaseKeepsTheRun_1128(t *testing.T) {
	repo := NewMockTaskRepository()
	leaseID := "lease-1"
	repo.AddTask(&persistence.Task{ID: "task-1", ProjectID: "p", Status: persistence.TaskStatusRunning, LeaseID: &leaseID})
	repo.renewLeaseErr = sqlitetest.BusyError(t)
	leased := "lease-1"
	task := &persistence.Task{ID: "task-1", ProjectID: "p", Status: persistence.TaskStatusRunning, LeaseID: &leased}

	// As TestDispatchViaExecutor_NoCancelWhenLeaseClearedByHandoff: 45 polls
	// of 100 ms hold more than the three renewals that used to cancel.
	s := New(repo, &Config{LeaseDurationSeconds: 1})
	exec := &pollingExecutor1128{left: 45}
	s.executor = exec
	_, _ = s.dispatchViaExecutor(context.Background(), task)

	assert.GreaterOrEqual(t, repo.renewLeaseCalls, 3)
	assert.Zero(t, exec.cancels, "a locked database cancelled a healthy run")
}

// The recovery sweep leaves an active task alone when its renewal waits.
func TestRecoveryOnALockedDatabaseKeepsTheRun_1128(t *testing.T) {
	repo := NewMockTaskRepository()
	repo.AddExpiredLease(newLeasedExpiredTask("task-busy", 1, 3))
	repo.renewLeaseErr = sqlitetest.BusyError(t)
	s := NewWithOptions(repo, &Config{RecoveryBatchSize: 10},
		WithExecutor(&recoveryExecutor{executing: map[string]bool{"task-busy": true}}))
	s.recoverExpiredLeases()

	got, err := repo.Get(context.Background(), "task-busy")
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusLeased, got.Status, "a running task was requeued beside its own run")
	assert.Equal(t, 1, got.Attempt)
}

// pollingExecutor1128 reports a run for `left` polls and counts cancels.
type pollingExecutor1128 struct{ left, cancels int }

func (p *pollingExecutor1128) ExecuteWithContext(context.Context, string) error { return nil }
func (p *pollingExecutor1128) IsExecuting(string) bool                          { p.left--; return p.left >= 0 }
func (p *pollingExecutor1128) Cancel(string) error                              { p.cancels++; return nil }
