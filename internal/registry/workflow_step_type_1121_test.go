package registry

// GitHub #1121: an unknown step type's error lists every valid type,
// decide included, built from the same table the check uses.

import (
	"strings"
	"testing"
)

func TestWorkflowValidate1121_UnknownStepTypeListsEveryValidType(t *testing.T) {
	wf := validAgentWorkflow()
	wf.Steps["start"] = WorkflowStep{Type: "decider", OnSuccess: "done"}
	err := wf.Validate("w.md")
	if err == nil {
		t.Fatal("an unknown step type was accepted")
	}
	for name := range validStepTypes {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the error does not name %q: %v", name, err)
		}
	}
	if !strings.Contains(err.Error(), "decide") {
		t.Fatalf("decide missing: %v", err)
	}
}
