package registry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1306: a step can only be independent of another agent's step.
func TestWorkflow_IndependentOf(t *testing.T) {
	for name, tc := range map[string]struct {
		of string
		ok bool
	}{
		"the author": {"fix", true}, "a missing step": {"fixx", false},
		"itself": {"review", false}, "a system step": {"publish", false},
		"named by a system step": {"fix", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := &Workflow{ID: "w", Entrypoint: "fix", Steps: map[string]WorkflowStep{
				"fix":     {Type: "agent", Role: "coder", OnSuccess: "review"},
				"review":  {Type: "agent", Role: "reviewer", IndependentOf: []string{tc.of}, OnSuccess: "publish"},
				"publish": {Type: "system", Handler: "forge.open_change_request", OnSuccess: "done"},
			}, Terminals: map[string]WorkflowTerminal{"done": {Status: "COMPLETED"}}}
			if name == "named by a system step" {
				publish, review := w.Steps["publish"], w.Steps["review"]
				publish.IndependentOf, review.IndependentOf = review.IndependentOf, nil
				w.Steps["publish"], w.Steps["review"] = publish, review
			}
			err := w.Validate("w.md")
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, ".independent_of")
		})
	}
}
