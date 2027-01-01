package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1340 (2026-12-25): a deploy waited more than 60 rounds for a moment
// with no running task, because the scheduler leased the next queued task
// whenever one ended. While the task drain is set it leases nothing. Design:
// 2026-10-08-deploy-idle-gate-design.md §15.

// drainOnLease sets the drain while the lease query runs: the interleaving a
// check before the query alone cannot catch.
type drainOnLease struct {
	*MockTaskRepository
	during func()
}

func (r *drainOnLease) LeaseTask(ctx context.Context, opts persistence.LeaseOptions) (*persistence.Task, error) {
	task, err := r.MockTaskRepository.LeaseTask(ctx, opts)
	r.during()
	return task, err
}

func queuedTask1340(id string) *persistence.Task {
	task := w2LeasedTask(id)
	task.Status, task.LeaseID, task.CreatedAt = persistence.TaskStatusQueued, nil, time.Now()
	task.Attempt, task.MaxAttempts = 1, 3
	return task
}

func assertQueuedUnchanged1340(t *testing.T, repo *MockTaskRepository, id string) {
	t.Helper()
	got, err := repo.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != persistence.TaskStatusQueued || got.LeaseID != nil || got.Attempt != 1 || got.LastError != nil {
		t.Fatalf("task = %s attempt %d lease %v error %v, want it QUEUED unchanged", got.Status, got.Attempt, got.LeaseID, got.LastError)
	}
}

func TestTaskDrain1340_NothingIsLeasedWhileHeld(t *testing.T) {
	var held atomic.Bool
	held.Store(true)
	h := newHoldHarness(t, plainExec{})
	h.s.startsHeld = held.Load
	h.repo.AddTask(queuedTask1340("t1"))
	if got := h.lease(t); got != "" {
		t.Fatalf("leased %q while queued tasks are held", got)
	}
	assertQueuedUnchanged1340(t, h.repo, "t1")
	held.Store(false)
	if got := h.lease(t); got != "t1" {
		t.Fatalf("after the drain leased %q, want t1", got)
	}
}

func TestTaskDrain1340_SetDuringTheLeaseStartsNothing(t *testing.T) {
	var held atomic.Bool
	repo := NewMockTaskRepository()
	repo.AddTask(queuedTask1340("t1"))
	ex := &wedgedExecutor{started: make(chan string, 1), stopped: make(chan string, 1)}
	s := NewWithOptions(&drainOnLease{repo, func() { held.Store(true) }},
		&Config{MaxConcurrency: 1, LeaseDurationSeconds: 60, PollInterval: time.Minute},
		WithExecutor(ex), WithTaskStartsHeld(held.Load))
	s.schedule()
	if !held.Load() {
		t.Fatal("the lease query never ran; the test proves nothing")
	}
	// schedule adds a dispatch before it returns, so none can start later.
	if n := s.runningCount; n != 0 {
		t.Fatalf("%d task(s) dispatched after the drain was set, want 0", n)
	}
	assertQueuedUnchanged1340(t, repo, "t1")
}
