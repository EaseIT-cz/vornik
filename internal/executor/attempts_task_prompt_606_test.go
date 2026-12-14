package executor

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #606 (collaborative-steps design §2.1b, 2026-12-12): an attempt
// child was given only the attempts prompt, so it could not see the task it
// was asked to solve ("Fix the bug described in the task" had no task). An
// attempt now gets the parent task's prompt after its own; an ordinary
// parallel branch is unchanged.

func TestAttempts_ChildSeesTheParentTask_606(t *testing.T) {
	step := registry.WorkflowStep{Type: "parallel", Attempts: &registry.WorkflowAttempts{Role: "coder", Count: 2},
		Branches: []registry.WorkflowBranch{
			{ID: "attempt-1", Role: "coder", Prompt: "Implement it and write your own tests."},
			{ID: "attempt-2", Role: "coder", Prompt: "Implement it and write your own tests."},
		}}
	specs := buildParallelBranchSpecs(step, "implement", 1, "abc", "Solve the Go exercise in polyglot/go/x.")
	for _, sp := range specs {
		if !strings.HasPrefix(sp.Prompt, "Implement it and write your own tests.") ||
			!strings.Contains(sp.Prompt, "## The task\n\nSolve the Go exercise in polyglot/go/x.") {
			t.Fatalf("an attempt's prompt carries the task after its own: %q", sp.Prompt)
		}
	}
	// No task prompt: the attempts prompt stands alone.
	if specs := buildParallelBranchSpecs(step, "implement", 1, "abc", ""); specs[0].Prompt != "Implement it and write your own tests." {
		t.Fatalf("no task prompt adds nothing: %q", specs[0].Prompt)
	}
}

func TestParallelBranch_NotAttemptsKeepsItsOwnPrompt_606(t *testing.T) {
	step := registry.WorkflowStep{Type: "parallel", Branches: []registry.WorkflowBranch{{ID: "a", Role: "r", Prompt: "own prompt"}}}
	if specs := buildParallelBranchSpecs(step, "fan", 1, "", "the task"); specs[0].Prompt != "own prompt" {
		t.Fatalf("an ordinary branch is unchanged: %q", specs[0].Prompt)
	}
}
