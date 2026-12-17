package scheduler

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1055 (permanent-failure design, amendments 2026-12-10 and
// 2026-12-16 #1055): a scheduler release that a write error refuses is
// retried, not left to lease recovery. Found 2026-12-07 in batch 16's make
// test under load: task_492_a sat LEASED for the whole 60 s lease, its error
// the bare MODEL_UNHEALTHY text handleFailure writes. The put-back below
// (lead 1) keeps the error the earlier release wrote, which is prefixed, so
// it could not leave that text; the failed attempt's release in taskFailed
// (lead 2, the tests at the end) could, and logged nothing.

// failingReleaseRepo, once armed, fails ReleaseLease `fails` times and
// counts the put-back attempts; before that (the harness's own setup) it
// delegates.
type failingReleaseRepo struct {
	*leaseHookRepo
	armed    bool
	fails    int
	failErr  error // what a failed attempt returns; nil means "database is locked"
	attempts int
}

func (r *failingReleaseRepo) ReleaseLease(ctx context.Context, taskID, leaseID string, st persistence.TaskStatus, opts persistence.ReleaseOptions) error {
	if !r.armed {
		return r.leaseHookRepo.ReleaseLease(ctx, taskID, leaseID, st, opts)
	}
	r.attempts++
	if r.fails > 0 {
		r.fails--
		if r.failErr != nil {
			return r.failErr
		}
		return errors.New("database is locked")
	}
	return r.leaseHookRepo.ReleaseLease(ctx, taskID, leaseID, st, opts)
}

func racedHarness(t *testing.T, fails int) (*holdHarness, *failingReleaseRepo, *Metrics, *bytes.Buffer) {
	t.Helper()
	exec := &holdingExec{holds: map[string]time.Time{}}
	h := newHoldHarness(t, exec)
	repo := &failingReleaseRepo{leaseHookRepo: &leaseHookRepo{MockTaskRepository: h.repo}, fails: fails}
	h.s.repo = repo
	m := NewMetrics(prometheus.NewRegistry())
	h.s.metrics = m
	var logs bytes.Buffer
	h.s.logger = zerolog.New(&logs)
	exec.holds["raced"] = h.clock().Add(30 * time.Second)
	repo.beforeLease = func() {
		h.failAttempt(t, "raced", h.clock())
		repo.armed = true
	}
	return h, repo, m, &logs
}

func TestHeldPutBackRetried_1055(t *testing.T) {
	h, repo, m, _ := racedHarness(t, 2)
	if got := h.lease(t); got != "" {
		t.Fatalf("a held retry was dispatched: %q", got)
	}
	task, _ := h.repo.Get(context.Background(), "raced")
	if task.Status != persistence.TaskStatusQueued || task.LeaseID != nil || repo.attempts != 3 {
		t.Fatalf("after two failed put-backs: %s lease=%v, %d attempts; want QUEUED, unleased, 3 attempts", task.Status, task.LeaseID, repo.attempts)
	}
	if testutil.ToFloat64(m.HeldPutBackTotal.WithLabelValues("retried_ok")) != 1 {
		t.Fatal("a put-back that succeeded on a retry must count retried_ok")
	}
}

func TestHeldPutBackFirstTry_1055(t *testing.T) {
	h, repo, m, _ := racedHarness(t, 0)
	_ = h.lease(t)
	if repo.attempts != 1 || testutil.ToFloat64(m.HeldPutBackTotal.WithLabelValues("ok")) != 1 {
		t.Fatalf("%d attempts; want 1 and an ok count", repo.attempts)
	}
}

func TestHeldPutBackGivesUp_1055(t *testing.T) {
	h, repo, m, logs := racedHarness(t, 99)
	_ = h.lease(t)
	task, _ := h.repo.Get(context.Background(), "raced")
	if repo.attempts != 3 || task.Status != persistence.TaskStatusLeased {
		t.Fatalf("%d attempts, %s; want 3 attempts and the lease left for recovery", repo.attempts, task.Status)
	}
	if testutil.ToFloat64(m.HeldPutBackTotal.WithLabelValues("failed")) != 1 {
		t.Fatal("a put-back that never landed must count failed")
	}
	if !strings.Contains(logs.String(), "lease recovery will requeue it") || !strings.Contains(logs.String(), `"attempts":3`) {
		t.Fatalf("the warning must name the attempts: %s", logs.String())
	}
}

func TestHeldPutBackStopsOnCancel_1055(t *testing.T) {
	h, repo, _, _ := racedHarness(t, 99)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repo.armed = true
	task := &persistence.Task{ID: "raced"}
	if err := h.s.putBackHeldRetrying(ctx, task); err == nil || repo.attempts > 1 {
		t.Fatalf("a cancelled poll: err %v after %d attempts; want an error and at most one attempt", err, repo.attempts)
	}
}

// failedAttemptHarness leases one attempt-1 task, arms the repository and
// returns the release taskFailed makes for it (lead 2).
func failedAttemptHarness(t *testing.T, fails int, failErr error) (*holdHarness, *failingReleaseRepo, *bytes.Buffer, error) {
	t.Helper()
	h := newHoldHarness(t, &holdingExec{holds: map[string]time.Time{}})
	repo := &failingReleaseRepo{leaseHookRepo: &leaseHookRepo{MockTaskRepository: h.repo}, fails: fails, failErr: failErr}
	h.s.repo = repo
	h.s.metrics = NewMetrics(prometheus.NewRegistry())
	var logs bytes.Buffer
	h.s.logger = zerolog.New(&logs)
	task := w2LeasedTask("failed")
	task.Attempt, task.MaxAttempts = 1, 3
	h.repo.AddTask(task)
	h.s.mu.Lock()
	h.s.runningCount++
	h.s.mu.Unlock()
	repo.armed = true
	return h, repo, &logs, h.s.TaskCompleted("failed", *task.LeaseID, false, unhealthyNote)
}

func TestFailedAttemptReleaseRetried_1055(t *testing.T) {
	h, repo, _, err := failedAttemptHarness(t, 2, nil)
	task, _ := h.repo.Get(context.Background(), "failed")
	if err != nil || repo.attempts != 3 || task.Status != persistence.TaskStatusQueued || task.Attempt != 2 {
		t.Fatalf("after two busy writes: err %v, %d attempts, %s attempt %d; want QUEUED attempt 2 after 3 attempts",
			err, repo.attempts, task.Status, task.Attempt)
	}
	if testutil.ToFloat64(h.s.metrics.FailedAttemptReleaseTotal.WithLabelValues("retried_ok")) != 1 {
		t.Fatal("a release that landed on a retry must count retried_ok")
	}
}

func TestFailedAttemptReleaseGivesUp_1055(t *testing.T) {
	h, repo, logs, err := failedAttemptHarness(t, 99, nil)
	task, _ := h.repo.Get(context.Background(), "failed")
	if err == nil || repo.attempts != 3 || task.Status != persistence.TaskStatusLeased {
		t.Fatalf("err %v, %d attempts, %s; want an error, 3 attempts and the lease left for recovery", err, repo.attempts, task.Status)
	}
	if !strings.Contains(logs.String(), "could not release a failed attempt") || !strings.Contains(logs.String(), `"attempts":3`) {
		t.Fatalf("the warning must say so and name the attempts: %s", logs.String())
	}
	if testutil.ToFloat64(h.s.metrics.FailedAttemptReleaseTotal.WithLabelValues("failed")) != 1 {
		t.Fatal("a release that never landed must count failed")
	}
}

func TestFailedAttemptReleaseMissNotRetried_1055(t *testing.T) {
	h, repo, logs, err := failedAttemptHarness(t, 99, persistence.ErrLeaseNotFound)
	if !errors.Is(err, persistence.ErrLeaseNotFound) || repo.attempts != 1 || logs.Len() != 0 {
		t.Fatalf("a miss: err %v, %d attempts, log %q; want ErrLeaseNotFound, 1 attempt, no warning", err, repo.attempts, logs.String())
	}
	if n := testutil.CollectAndCount(h.s.metrics.FailedAttemptReleaseTotal); n != 0 {
		t.Fatalf("a miss is not counted; %d series", n)
	}
}
