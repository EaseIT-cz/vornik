package registry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1300: a setting that can never work is refused when the file loads.
func TestWorkflow_DescriptionFrom(t *testing.T) {
	for _, tc := range []struct {
		handler, from string
		ok            bool
	}{
		{"forge.open_change_request", "run", true},
		{"forge.open_change_request", "", true},
		{"forge.open_change_request", "runn", false},
		{"forge.open_change_request", "publish", false},
		{"forge.post_review", "run", false},
	} {
		w := &Workflow{ID: "w", Entrypoint: "run", Steps: map[string]WorkflowStep{
			"run":     {Type: "agent", Role: "coder", OnSuccess: "publish"},
			"publish": {Type: "system", Handler: tc.handler, DescriptionFrom: tc.from, OnSuccess: "done"},
		}, Terminals: map[string]WorkflowTerminal{"done": {Status: "COMPLETED"}}}
		err := w.Validate("w.md")
		if tc.ok {
			require.NoError(t, err, "%+v", tc)
		} else {
			require.ErrorContains(t, err, "steps.publish.description_from", "%+v", tc)
		}
	}
}
