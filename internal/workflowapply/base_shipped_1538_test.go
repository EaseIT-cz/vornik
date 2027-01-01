package workflowapply

import (
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// A proposal records the hash of the workflow as the daemon loaded it; the
// apply compares it with the file. For issue-triage the two differed, because
// the load check fills in the schema of a daemon tool, so every proposal for it
// was refused as "changed" (found 2026-12-27 on every shipped workflow).
func TestCheckBase1538_AnUnchangedShippedWorkflowIsTheBase(t *testing.T) {
	dir := filepath.Join("..", "..", "configs")
	reg := registry.New()
	if _, err := reg.LoadUsable(dir); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, wf := range reg.ListWorkflows() {
		raw, err := os.ReadFile(filepath.Join(dir, "workflows", wf.ID+".md"))
		if err != nil {
			continue // a file with another name
		}
		checked++
		if err := CheckBase(&persistence.WorkflowProposal{WorkflowID: wf.ID, BaseHash: wf.Hash()}, raw); err != nil {
			t.Errorf("%s: %v", wf.ID, err)
		}
	}
	if checked < 20 {
		t.Fatalf("only %d workflows checked", checked)
	}
}
