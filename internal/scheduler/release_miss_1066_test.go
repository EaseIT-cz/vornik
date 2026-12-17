package scheduler

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1066 (05-scheduler, amendment 2026-12-16): ReleaseLease now returns
// ErrLeaseNotFound when the lease moved before the release. Found in review
// while designing #1055: both drivers discarded the UPDATE's result, so a
// miss looked like a release that landed. Two callers expect a miss and
// treat it as done; these pin that they do.

// A put-back whose lease is gone is not retried: a retry cannot bring the
// lease back, and nothing is left to put back.
func TestHeldPutBackMissIsNotRetried_1066(t *testing.T) {
	h, repo, m, _ := racedHarness(t, 3)
	repo.failErr = persistence.ErrLeaseNotFound
	if got := h.lease(t); got != "" {
		t.Fatalf("a held retry was dispatched: %q", got)
	}
	if repo.attempts != 1 {
		t.Fatalf("put-back attempts = %d, want 1 (a lease-not-found miss must not be retried)", repo.attempts)
	}
	if testutil.ToFloat64(m.HeldPutBackTotal.WithLabelValues("failed")) != 0 {
		t.Fatal("a put-back whose lease had already moved counted as failed")
	}
}

// A recovery whose release misses counts no recovery, leaves the row, and is
// not logged as an error: it is an expected race, not a failed write. The
// lease moved under the batch (the task was re-leased under a new id), so the
// recovery release by the batch's lease id matches no row. The
// double matches on lease id as both drivers do; no error is injected. A
// second, ordinary expired lease in the same batch is still recovered: the
// miss skips one task, not the rest of the batch.
func TestRecoverExpiredLeasesLeaseMovedIsAMiss_1066(t *testing.T) {
	repo := NewMockTaskRepository()
	// FindExpiredLeases returns the stale copy; the stored row holds the new
	// lease. AddExpiredLease would alias one pointer into both.
	batchTask := newLeasedExpiredTask("task-moved", 1, 3)
	storedTask := newLeasedExpiredTask("task-moved", 1, 3)
	moved := "lease-new"
	storedTask.LeaseID = &moved
	repo.mu.Lock()
	repo.expiredLeases = append(repo.expiredLeases, batchTask)
	repo.tasks["task-moved"] = storedTask
	repo.mu.Unlock()
	repo.AddExpiredLease(newLeasedExpiredTask("task-after", 1, 3))

	s := New(repo, &Config{RecoveryBatchSize: 10})
	s.metrics = NewMetrics(prometheus.NewRegistry())
	var logs bytes.Buffer
	s.logger = zerolog.New(&logs)
	s.recoverExpiredLeases()

	if strings.Contains(logs.String(), `"level":"error"`) {
		t.Fatalf("a recovery miss was logged as an error: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "nothing recovered") {
		t.Fatalf("a recovery miss was not logged: %s", logs.String())
	}
	if got := testutil.ToFloat64(s.metrics.RecoveriesTotal.WithLabelValues("project-recovery")); got != 1 {
		t.Fatalf("recoveries counted = %v, want 1 (task-after only; the miss counts none)", got)
	}
	after, _ := repo.Get(context.Background(), "task-after")
	if after.Status != persistence.TaskStatusQueued {
		t.Fatalf("task-after status = %s, want QUEUED (the batch goes on past a miss)", after.Status)
	}
	task, _ := repo.Get(context.Background(), "task-moved")
	if task.Status != persistence.TaskStatusLeased || task.LeaseID == nil || *task.LeaseID != moved {
		t.Fatalf("row = %s lease %v, want LEASED under %q (a missed release writes nothing)", task.Status, task.LeaseID, moved)
	}
}

// A failed attempt whose release misses publishes no attempt_failed event:
// the live stream never reports an attempt the task row does not record. No
// code changed for this; taskFailed publishes only when the release returned
// nil, and a miss now returns ErrLeaseNotFound.
func TestTaskFailedMissPublishesNothing_1066(t *testing.T) {
	repo := NewMockTaskRepository()
	moved := "lease-new"
	repo.AddTask(&persistence.Task{ID: "t", ProjectID: "p", Status: persistence.TaskStatusLeased, LeaseID: &moved, Attempt: 1, MaxAttempts: 2})
	pub := &capturePublisher{}
	execRepo := newW2ExecRepo()
	execRepo.exec = &persistence.Execution{ID: "exec-a", TaskID: "t", Status: persistence.ExecutionStatusFailed}
	s := NewWithOptions(repo, &Config{LeaseDurationSeconds: 30}, WithExecutionRepository(execRepo), WithLivePublisher(pub))
	s.runningCount = 1
	if err := s.TaskCompleted("t", "lease-old", false, "x"); !errors.Is(err, persistence.ErrLeaseNotFound) {
		t.Fatalf("err = %v, want ErrLeaseNotFound", err)
	}
	if len(pub.events) != 0 {
		t.Fatalf("published %d events for a release that matched no row", len(pub.events))
	}
}
