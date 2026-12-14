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

// GitHub #1055 (permanent-failure design, amendment 2026-12-10 #1055): a
// put-back of a retry leased inside its hold is retried, not left to lease
// recovery. Found 2026-12-07 in batch 16's make test under load:
// task_492_a sat LEASED for the whole 60 s lease, its error the bare
// MODEL_UNHEALTHY text the put-back keeps, after a put-back that only
// logged a warning on failure.

// failingReleaseRepo, once armed, fails ReleaseLease `fails` times and
// counts the put-back attempts; before that (the harness's own setup) it
// delegates.
type failingReleaseRepo struct {
	*leaseHookRepo
	armed    bool
	fails    int
	attempts int
}

func (r *failingReleaseRepo) ReleaseLease(ctx context.Context, taskID, leaseID string, st persistence.TaskStatus, opts persistence.ReleaseOptions) error {
	if !r.armed {
		return r.leaseHookRepo.ReleaseLease(ctx, taskID, leaseID, st, opts)
	}
	r.attempts++
	if r.fails > 0 {
		r.fails--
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
