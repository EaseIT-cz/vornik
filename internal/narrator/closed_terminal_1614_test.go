package narrator

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/executor/livepubsub"
	"vornik.io/vornik/internal/persistence"
)

// Issue #1614: a CLOSED task is terminal. isTerminalTaskStatus omitted
// CLOSED, so taskStillActive reported a closed task as active and the
// sweep suppressed the completion line (or narrated an attempt-failed
// line for a task that had ended).
func TestSweepIdle_CompletionWhenTaskClosed(t *testing.T) {
	h := newTestHarness(t, func(n *Narrator) {
		n.Tasks = &fakeTasksNarr{status: persistence.TaskStatusClosed}
	})
	seedRunningExecution(h)
	h.Sub.push(testExecID, livepubsub.KindStepStarted, livepubsub.StepStartedPayload{StepID: "s1", Role: "worker"})
	h.awaitLine(2 * time.Second)
	h.Executions.set(testExecID, "proj-1", "task-1", persistence.ExecutionStatusCompleted)
	row := h.awaitLine(2 * time.Second)
	if row.Kind != persistence.ExecutionNarrationKindCompletion {
		t.Fatalf("Kind = %q, want completion", row.Kind)
	}
}

func TestTaskStillActive_ClosedTaskIsNotActive(t *testing.T) {
	n := &Narrator{Tasks: &fakeTasksNarr{status: persistence.TaskStatusClosed}}
	active, known := n.taskStillActive(context.Background(), "task-1")
	if !known || active {
		t.Fatalf("taskStillActive(CLOSED) = (%v, %v), want (false, true)", active, known)
	}
}
