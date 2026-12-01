package playbook

// GitHub #954: recovery instincts learned since migration 266 are scoped to
// the workflow they were learned in (trigger task_type); one scoped to another
// workflow is not offered, an unscoped one is offered everywhere.
// Design: https://docs.vornik.io

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

func scopedTrigger(t *testing.T, class, workflow string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{"error_class": class, "task_type": workflow})
	require.NoError(t, err)
	return b
}

func TestLearnedRemediationsForWorkflow954(t *testing.T) {
	repo := &fakeLister{rowsByStatus: map[string][]*persistence.Instinct{
		persistence.InstinctStatusActive: {
			{ID: "dev", Action: "a", Confidence: 0.9, Trigger: scopedTrigger(t, "Timeout", "dev-pipeline")},
			{ID: "other", Action: "b", Confidence: 0.8, Trigger: scopedTrigger(t, "Timeout", "research")},
			{ID: "unscoped", Action: "c", Confidence: 0.7, Trigger: scopedTrigger(t, "Timeout", "")},
		},
	}}
	ids := func(workflow string) map[string]bool {
		got, err := LearnedRemediationsForWorkflow(context.Background(), repo, "Timeout", "proj1", "", workflow, 10)
		require.NoError(t, err)
		m := map[string]bool{}
		for _, r := range got {
			m[r.InstinctID] = true
		}
		return m
	}
	dev := ids("dev-pipeline")
	if !dev["dev"] || !dev["unscoped"] || dev["other"] {
		t.Errorf("for dev-pipeline got %v; want dev and unscoped, not research's", dev)
	}
	if all := ids(""); !all["dev"] || !all["other"] || !all["unscoped"] {
		t.Errorf("with no workflow given got %v; want all three (no filter)", all)
	}
}
