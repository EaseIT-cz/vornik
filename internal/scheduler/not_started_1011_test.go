package scheduler

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1011 (05-scheduler, amendment 2026-12-05): a dispatch whose
// execution never started (the executor could not write the execution record:
// SQLITE_BUSY under load) went to taskFailed and spent the task's attempt;
// on its only attempt the task ended FAILED. A NotStarted error now releases
// the task to QUEUED with the attempt unchanged, three times in a row at most.
//
// Found at: executor-e2e (TestHeldRetries492 under load, 2026-12-04).
// Regression tests at: executor-e2e (internal/executor
// not_started_1011_e2e_test.go) and here, unit, for the outcome mapping.

// notStarted1011 is the executor's not-started error, as the scheduler sees it.
type notStarted1011 struct{ err error }

func (e *notStarted1011) Error() string            { return e.err.Error() }
func (e *notStarted1011) Unwrap() error            { return e.err }
func (e *notStarted1011) DispatchNotStarted() bool { return true }

const busy1011 = "failed to create execution record: database is locked (5) (SQLITE_BUSY)"

// startFailExec fails ExecuteWithContext with the next error in its list;
// once the list is spent it runs instantly and marks the task COMPLETED, as
// the real executor does.
type startFailExec struct {
	mu    sync.Mutex
	errs  []error
	calls int
	repo  *MockTaskRepository
}

func (e *startFailExec) ExecuteWithContext(_ context.Context, taskID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if len(e.errs) == 0 {
		e.repo.mu.Lock()
		e.repo.tasks[taskID].Status = persistence.TaskStatusCompleted
		e.repo.mu.Unlock()
		return nil
	}
	err := e.errs[0]
	e.errs = e.errs[1:]
	return err
}
func (e *startFailExec) IsExecuting(string) bool { return false }
func (e *startFailExec) Cancel(string) error     { return nil }

func newNotStartedScheduler1011(t *testing.T, exec *startFailExec) (*Scheduler, *MockTaskRepository) {
	t.Helper()
	repo := NewMockTaskRepository()
	exec.repo = repo
	s := NewWithOptions(repo, &Config{LeaseDurationSeconds: 60, PollInterval: time.Minute}, WithExecutor(exec))
	return s, repo
}

// dispatch1011 leases the task as the poll would and runs one dispatch.
func dispatch1011(t *testing.T, s *Scheduler, repo *MockTaskRepository, id string) *persistence.Task {
	t.Helper()
	repo.mu.Lock()
	task, ok := repo.tasks[id]
	if !ok {
		task = w2LeasedTask(id)
		task.Attempt, task.MaxAttempts = 1, 1
		cls := "SOME_CLASS"
		task.LastErrorClass = &cls
		repo.tasks[id] = task
	}
	lease := "lease-" + id
	task.Status, task.LeaseID = persistence.TaskStatusLeased, &lease
	cp := *task
	repo.mu.Unlock()
	s.mu.Lock()
	s.runningCount++
	s.mu.Unlock()
	s.dispatchWg.Add(1)
	s.dispatchTask(&cp)
	repo.mu.Lock()
	defer repo.mu.Unlock()
	got := *repo.tasks[id]
	return &got
}

func TestNotStarted1011_ReleasedWithTheAttemptKept(t *testing.T) {
	exec := &startFailExec{errs: []error{&notStarted1011{errors.New(busy1011)}}}
	s, repo := newNotStartedScheduler1011(t, exec)
	got := dispatch1011(t, s, repo, "task_1011_a")
	if got.Status != persistence.TaskStatusQueued || got.Attempt != 1 {
		t.Fatalf("status %s attempt %d; want QUEUED, attempt 1 kept", got.Status, got.Attempt)
	}
	if got.LastError == nil || !strings.HasPrefix(*got.LastError, "not started: ") || !strings.Contains(*got.LastError, "SQLITE_BUSY") {
		t.Fatalf("last error %v; want the not-started note with the cause", got.LastError)
	}
	if got.LastErrorClass == nil || *got.LastErrorClass != "SOME_CLASS" {
		t.Fatalf("error class %v; want it kept", got.LastErrorClass)
	}
	if s.runningCount != 0 {
		t.Fatalf("running count %d; the slot must be freed", s.runningCount)
	}
	// The next dispatch starts and completes.
	if got := dispatch1011(t, s, repo, "task_1011_a"); got.Status != persistence.TaskStatusCompleted {
		t.Fatalf("after the not-started release the task did not run: %s", got.Status)
	}
}

func TestNotStarted1011_ThirdInARowFailsAndSpendsTheAttempt(t *testing.T) {
	ns := func() error { return &notStarted1011{errors.New(busy1011)} }
	exec := &startFailExec{errs: []error{ns(), ns(), ns()}}
	s, repo := newNotStartedScheduler1011(t, exec)
	for i := 1; i <= 2; i++ {
		if got := dispatch1011(t, s, repo, "task_1011_b"); got.Status != persistence.TaskStatusQueued {
			t.Fatalf("strike %d: %s, want QUEUED", i, got.Status)
		}
	}
	got := dispatch1011(t, s, repo, "task_1011_b")
	if got.Status != persistence.TaskStatusFailed {
		t.Fatalf("strike 3: %s, want FAILED (the bound)", got.Status)
	}
	if got.LastError == nil || !strings.Contains(*got.LastError, "SQLITE_BUSY") {
		t.Fatalf("last error %v; want the storage error", got.LastError)
	}
}

func TestNotStarted1011_AStartedDispatchResetsTheCount(t *testing.T) {
	ns := func() error { return &notStarted1011{errors.New(busy1011)} }
	exec := &startFailExec{errs: []error{ns(), ns()}}
	s, repo := newNotStartedScheduler1011(t, exec)
	dispatch1011(t, s, repo, "task_1011_c")
	dispatch1011(t, s, repo, "task_1011_c")
	if s.notStartedCount("task_1011_c") != 2 {
		t.Fatalf("count %d, want 2", s.notStartedCount("task_1011_c"))
	}
	dispatch1011(t, s, repo, "task_1011_c") // starts and completes
	if n := s.notStartedCount("task_1011_c"); n != 0 {
		t.Fatalf("a started dispatch must clear the count, got %d", n)
	}
}

func TestNotStarted1011_APlainStartErrorFailsAsBefore(t *testing.T) {
	exec := &startFailExec{errs: []error{errors.New("task task_1011_d is already being executed")}}
	s, repo := newNotStartedScheduler1011(t, exec)
	got := dispatch1011(t, s, repo, "task_1011_d")
	if got.Status != persistence.TaskStatusFailed {
		t.Fatalf("a plain start error: %s, want FAILED as before", got.Status)
	}
}
