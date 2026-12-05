package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1011: the start failures are NotStartedError; "already being
// executed" is not (another goroutine owns that run).
func TestNotStartedError1011_Classification(t *testing.T) {
	db := sqlitetest.File(t, "ns1011unit.db")
	tasks := sqlite.NewTaskRepository(db.DB)
	execs := &busyCreateExecs{ExecutionRepository: sqlite.NewExecutionRepository(db.DB), failures: 1}
	e := NewWithOptions(NewMockRuntime(), execs, &stubArtifactRepo{}, tasks, nil)
	t.Cleanup(func() { _ = e.Stop(context.Background()) })

	var ns *NotStartedError
	// The task row cannot be read.
	if err := e.ExecuteWithContext(context.Background(), "task_missing"); !errors.As(err, &ns) {
		t.Fatalf("a missing task: %v, want NotStartedError", err)
	}
	// The execution record cannot be written.
	if err := tasks.Create(context.Background(), &persistence.Task{ID: "task_ns", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	err := e.ExecuteWithContext(context.Background(), "task_ns")
	if !errors.As(err, &ns) || !strings.Contains(err.Error(), "failed to create execution record") || !ns.DispatchNotStarted() {
		t.Fatalf("a failed record write: %v, want NotStartedError", err)
	}
	// Already being executed: a plain error.
	e.mu.Lock()
	e.activeExecutions["task_live"] = nil
	e.mu.Unlock()
	if err := e.ExecuteWithContext(context.Background(), "task_live"); err == nil || errors.As(err, &ns) {
		t.Fatalf("already executing: %v, want a plain error", err)
	}
	e.mu.Lock()
	delete(e.activeExecutions, "task_live")
	e.mu.Unlock()
}
