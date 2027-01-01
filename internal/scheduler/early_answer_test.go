package scheduler

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

type stillRunning struct{}

func (stillRunning) Error() string          { return "task t is already being executed" }
func (stillRunning) AlreadyExecuting() bool { return true }

// The earlier run ends while the dispatch waits: the task runs on and no
// attempt is spent (2026-12-25; the whole path is
// TestAnswerBeforeTheOldRunHasEnded_RunsTheTaskOn in internal/executor).
func TestStartExecution_WaitsForTheEarlierRun(t *testing.T) {
	exec := &startFailExec{errs: []error{stillRunning{}, stillRunning{}}}
	s, repo := newNotStartedScheduler1011(t, exec)
	if got := dispatch1011(t, s, repo, "task_early_a"); got.Status != persistence.TaskStatusCompleted || got.Attempt != 1 {
		t.Fatalf("status %s attempt %d; want COMPLETED on attempt 1", got.Status, got.Attempt)
	}
}

// A run that never ends is refused as before, inside the lease.
func TestStartExecution_ARunThatOutlivesTheWaitIsRefused(t *testing.T) {
	errs := make([]error, 1000)
	for i := range errs {
		errs[i] = stillRunning{}
	}
	s, repo := newNotStartedScheduler1011(t, &startFailExec{errs: errs})
	s.config.LeaseDurationSeconds = 1
	began := time.Now()
	if got := dispatch1011(t, s, repo, "task_early_b"); got.Status != persistence.TaskStatusFailed {
		t.Fatalf("status %s, want FAILED", got.Status)
	}
	if took := time.Since(began); took < 400*time.Millisecond || took > 10*time.Second {
		t.Fatalf("waited %s; want about half of the 1 s lease", took)
	}
}
