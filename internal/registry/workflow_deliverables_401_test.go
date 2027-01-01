package registry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #401: an entry that could never match is refused when the workflow loads.
func TestWorkflowDeliverables401_RefusedAtLoad(t *testing.T) {
	load := func(glob string) error {
		wf := &Workflow{ID: "wf", Entrypoint: "s", Deliverables: []string{glob}, Steps: map[string]WorkflowStep{"s": {Type: "agent", Role: "r", OnSuccess: "done"}},
			Terminals: map[string]WorkflowTerminal{"done": {Status: "COMPLETED"}}}
		return wf.Validate("wf.md")
	}
	require.NoError(t, load("triage-report.md"))
	require.NoError(t, load("deliverable.*"))
	for _, bad := range []string{"", " ", "report.md ", "artifacts/out/report.md", "report[.md"} {
		require.ErrorContains(t, load(bad), "deliverables", "%q", bad)
	}
}

func TestShippedWorkflows401_NameTheirReport(t *testing.T) {
	shipped := loadShippedWorkflows(t)
	for id, want := range map[string]string{"issue-triage": "triage-report.md", "deep-research": "deliverable.*", "parallel-research": "deliverable.*"} {
		if id == "issue-triage" && shipped[id] == nil {
			continue // Community does not ship it
		}
		require.NotNil(t, shipped[id], id)
		require.Equal(t, []string{want}, shipped[id].Deliverables, id)
	}
}
