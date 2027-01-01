package scheduler

import (
	"context"
	"sync/atomic"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// abandoningExecutor counts how the scheduler ends a run whose lease is lost.
type abandoningExecutor struct{ cancelled, abandoned atomic.Int32 }

func (e *abandoningExecutor) ExecuteWithContext(context.Context, string) error { return nil }
func (e *abandoningExecutor) IsExecuting(string) bool {
	return e.abandoned.Load() == 0 && e.cancelled.Load() == 0
}
func (e *abandoningExecutor) Cancel(string) error  { e.cancelled.Add(1); return nil }
func (e *abandoningExecutor) Abandon(string) error { e.abandoned.Add(1); return nil }

// GitHub #1539: a node woke up after its lease had ended. The scheduler called
// Cancel, which wrote CANCELLED over the run of the node that had taken over;
// and QUEUED by lease recovery passed for a hand-off, so the old run went on.
func TestDispatch1539_ATakenTaskIsAbandonedNotCancelled(t *testing.T) {
	expired := persistence.TaskFailureClassLeaseExpired
	other, mine := "lease-of-b", "lease-of-a"
	for name, row := range map[string]persistence.Task{
		"under another lease":      {Status: persistence.TaskStatusRunning, LeaseID: &other, Attempt: 2},
		"queued by lease recovery": {Status: persistence.TaskStatusQueued, Attempt: 2},
		"out of attempts":          {Status: persistence.TaskStatusFailed, Attempt: 1, LastErrorClass: &expired},
	} {
		t.Run(name, func(t *testing.T) {
			repo := NewMockTaskRepository()
			row.ID, row.ProjectID = "task-1", "p"
			repo.AddTask(&row)
			exec := &abandoningExecutor{}
			s := New(repo, &Config{LeaseDurationSeconds: 1})
			s.executor = exec
			outcome, _ := s.dispatchViaExecutor(context.Background(), &persistence.Task{
				ID: "task-1", ProjectID: "p", Status: persistence.TaskStatusRunning, LeaseID: &mine, Attempt: 1})
			if outcome != dispatchTerminated || exec.abandoned.Load() != 1 || exec.cancelled.Load() != 0 {
				t.Errorf("outcome %v, abandoned %d, cancelled %d; want terminated, 1, 0", outcome, exec.abandoned.Load(), exec.cancelled.Load())
			}
		})
	}
}
