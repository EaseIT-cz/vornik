package persistence

import "testing"

// Issue #1614: one shared answer to "has it ended?" for tasks and
// executions, replacing the local copies.
func TestTaskStatus_IsTerminal(t *testing.T) {
	terminal := []TaskStatus{TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusClosed}
	for _, s := range terminal {
		if !s.IsTerminal() {
			t.Errorf("%q.IsTerminal() = false, want true", s)
		}
	}
	nonTerminal := []TaskStatus{
		TaskStatusPending, TaskStatusQueued, TaskStatusLeased, TaskStatusRunning,
		TaskStatusWaitingForChildren, TaskStatusAwaitingInput, TaskStatusAwaitingExternal,
		TaskStatusPaused, TaskStatusAwaitingApproval, TaskStatus(""), TaskStatus("garbage"),
	}
	for _, s := range nonTerminal {
		if s.IsTerminal() {
			t.Errorf("%q.IsTerminal() = true, want false", s)
		}
	}
}

func TestExecutionStatus_IsTerminal(t *testing.T) {
	terminal := []ExecutionStatus{ExecutionStatusCompleted, ExecutionStatusFailed, ExecutionStatusCancelled}
	for _, s := range terminal {
		if !s.IsTerminal() {
			t.Errorf("%q.IsTerminal() = false, want true", s)
		}
	}
	nonTerminal := []ExecutionStatus{ExecutionStatusPending, ExecutionStatusRunning, ExecutionStatusPaused, ExecutionStatus(""), ExecutionStatus("garbage")}
	for _, s := range nonTerminal {
		if s.IsTerminal() {
			t.Errorf("%q.IsTerminal() = true, want false", s)
		}
	}
}
