package registry

// GitHub #953: a step's maxToolIterations lowers its role's tool budget; a
// negative value is refused at load. Design: dynamic-tool-budget-design.md §15.

import (
	"strings"
	"testing"
)

func TestWorkflow953_MaxToolIterationsParsesAndRefusesNegative(t *testing.T) {
	md := func(v string) string {
		return "---\nworkflowId: \"w\"\ndisplayName: \"W\"\ndescription: \"d\"\nversion: \"1.0\"\nentrypoint: \"a\"\nsteps:\n  a:\n    type: \"agent\"\n    role: \"coder\"\n    maxToolIterations: " + v + "\n    on_success: \"done\"\nterminals:\n  done:\n    status: \"COMPLETED\"\n---\n\n## Prompts\n\n### a\n\nDo it.\n"
	}
	wf, err := ParseWorkflowMarkdown([]byte(md("12")), "w.md")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := wf.Steps["a"].MaxToolIterations; got != 12 {
		t.Fatalf("MaxToolIterations = %d, want 12", got)
	}
	if err := wf.Validate("w.md"); err != nil {
		t.Errorf("a positive value was refused: %v", err)
	}
	wf, err = ParseWorkflowMarkdown([]byte(md("-1")), "w.md")
	if err == nil {
		err = wf.Validate("w.md")
	}
	if err == nil || !strings.Contains(err.Error(), "maxToolIterations") {
		t.Errorf("a negative value was not refused by name: %v", err)
	}
}
