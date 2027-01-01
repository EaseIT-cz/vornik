package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

func newConflictTestDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db := sqlitetest.Memory(t)
	return db
}

// seedRunningExecution inserts a RUNNING execution referencing workflowID,
// along with its backing task row (executions.task_id references tasks.id).
func seedRunningExecution(t *testing.T, execRepo persistence.ExecutionRepository, taskRepo persistence.TaskRepository, id, projectID, workflowID string) {
	t.Helper()
	ctx := context.Background()

	taskID := id + "-task"
	task := &persistence.Task{
		ID:         taskID,
		ProjectID:  projectID,
		WorkflowID: &workflowID,
		Status:     persistence.TaskStatusRunning,
	}
	if err := taskRepo.Create(ctx, task); err != nil {
		t.Fatalf("create task: %v", err)
	}

	exec := &persistence.Execution{
		ID:         id,
		TaskID:     taskID,
		ProjectID:  projectID,
		WorkflowID: workflowID,
		Status:     persistence.ExecutionStatusRunning,
	}
	if err := execRepo.Create(ctx, exec); err != nil {
		t.Fatalf("create execution: %v", err)
	}
}

func TestCollectExecutionConflicts_ValueOnlyWorkflowChange(t *testing.T) {
	// family incident cpp_20260723033332: a reclaim-timeout edit to `research`
	// while an execution references it must NOT conflict — value-only edits
	// apply live. Only StructurallyChangedWorkflows conflict.
	ctx := context.Background()
	db := newConflictTestDB(t)
	execRepo := sqlite.NewExecutionRepository(db.DB)
	taskRepo := sqlite.NewTaskRepository(db.DB)
	seedRunningExecution(t, execRepo, taskRepo, "exec1", "family", "research") // helper: insert a RUNNING exec referencing workflow "research"

	valueOnly := registry.ConfigDiff{ChangedWorkflows: []string{"research"}}
	conf, err := collectExecutionConflicts(ctx, execRepo, taskRepo, valueOnly)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(conf) != 0 {
		t.Fatalf("value-only workflow change must not conflict, got %v", conf)
	}

	structural := registry.ConfigDiff{
		ChangedWorkflows:             []string{"research"},
		StructurallyChangedWorkflows: []string{"research"},
	}
	conf, err = collectExecutionConflicts(ctx, execRepo, taskRepo, structural)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(conf) == 0 {
		t.Fatal("structural workflow change MUST conflict with the in-flight execution")
	}
}

// GitHub #1373: every other change that waits is named, with the settings of a
// waiting project, and the change that conflicts is not named twice.
func TestBlockedReloadReason_NamesWhatWaits_1373(t *testing.T) {
	diff := registry.ConfigDiff{
		ChangedProjects:              []string{"busy", "idle", "renamed"},
		ProjectSettingsTasksRead:     map[string][]string{"busy": {"budget"}, "idle": {"permissions"}},
		AddedProjects:                []string{"fresh"},
		ChangedSwarms:                []string{"ops"},
		ChangedWorkflows:             []string{"research", "tuned"},
		StructurallyChangedWorkflows: []string{"research"},
		DeletedWorkflows:             []string{"old"},
	}
	var conflicts []string
	for _, w := range conflictsWith(diff, "busy", "research") {
		conflicts = append(conflicts, "task t1 references "+w)
	}
	got := blockedReloadReason(diff, conflicts)
	want := "staged config conflicts with in-flight work: task t1 references changed project busy (budget); task t1 references changed workflow research. " +
		"Nothing from this reload is in force until that work ends; the previous settings still apply, also where the change restricts something. " +
		"Also waiting: new project fresh; changed project idle (permissions); changed project renamed; changed swarm ops; changed workflow tuned; deleted workflow old. " +
		"To load these now, take back the change that conflicts."
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if c := conflictsWith(diff, "renamed", "tuned"); len(c) != 0 {
		t.Errorf("a rename and a tuning change must not conflict, got %v", c)
	}
}

// GitHub #1499: only the 1000 newest rows were compared with the change, so a
// reload that breaks an older run passed the check. Found at: review.
func TestCollectConflicts1499_AnOldRunBehind1000NewerIsStillAConflict(t *testing.T) {
	ctx := context.Background()
	db := newConflictTestDB(t)
	execRepo, taskRepo := sqlite.NewExecutionRepository(db.DB), sqlite.NewTaskRepository(db.DB)
	add := func(id, workflow string, at time.Time) {
		if err := taskRepo.Create(ctx, &persistence.Task{ID: "task-" + id, ProjectID: "p", WorkflowID: &workflow, Attempt: 1, MaxAttempts: 1,
			Status: persistence.TaskStatusRunning, Payload: []byte("{}"), CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if err := execRepo.Create(ctx, &persistence.Execution{ID: "exec-" + id, TaskID: "task-" + id, ProjectID: "p", WorkflowID: workflow,
			WorkflowRevision: "v1", Status: persistence.ExecutionStatusRunning, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	add("old", "research", now.Add(-time.Hour))
	for i := 0; i < 1001; i++ {
		add(fmt.Sprint(i), "other", now)
	}
	diff := registry.ConfigDiff{ChangedWorkflows: []string{"research"}, StructurallyChangedWorkflows: []string{"research"}}
	if got, err := collectTaskConflicts(ctx, taskRepo, diff); err != nil || len(got) != 1 {
		t.Errorf("task conflicts = %v, %v; want the old task", got, err)
	}
	if got, err := collectExecutionConflicts(ctx, execRepo, taskRepo, diff); err != nil || len(got) != 1 {
		t.Errorf("execution conflicts = %v, %v; want the old run", got, err)
	}
}
