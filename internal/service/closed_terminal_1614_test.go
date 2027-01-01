package service

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/registry"
)

// Issue #1614: a PAUSED execution whose task is CLOSED is an orphan and
// must not block a structural config reload. isTerminalTaskStatus
// omitted CLOSED, so taskTerminalForExec returned false and the
// conflict was raised for a task that has ended.
func TestCollectExecutionConflicts_PausedExecWithClosedTaskIsNotAConflict(t *testing.T) {
	ctx := context.Background()
	db := newConflictTestDB(t)
	execRepo := sqlite.NewExecutionRepository(db.DB)
	taskRepo := sqlite.NewTaskRepository(db.DB)

	workflow := "research"
	if err := taskRepo.Create(ctx, &persistence.Task{ID: "task-1", ProjectID: "family", WorkflowID: &workflow, Status: persistence.TaskStatusClosed}); err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := execRepo.Create(ctx, &persistence.Execution{ID: "exec-1", TaskID: "task-1", ProjectID: "family", WorkflowID: workflow, Status: persistence.ExecutionStatusPaused}); err != nil {
		t.Fatalf("create execution: %v", err)
	}

	diff := registry.ConfigDiff{ChangedWorkflows: []string{"research"}, StructurallyChangedWorkflows: []string{"research"}}
	conf, err := collectExecutionConflicts(ctx, execRepo, taskRepo, diff)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(conf) != 0 {
		t.Fatalf("paused execution with CLOSED task must not conflict, got %v", conf)
	}
}
