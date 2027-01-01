package dispatcher

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1383: both chat prompts forbid markdown, so both must name the one
// exception: a value to copy goes in backticks.
func TestPromptsAskForBackticksAroundACopiedValue1383(t *testing.T) {
	for name, out := range map[string]string{
		"generic": BuildSystemPrompt("p1", nil),
		"lead":    BuildLeadSystemPrompt(&registry.Project{ID: "p1"}, nil, "You are the lead.", nil),
	} {
		if strings.Count(out, "no markdown, no emoji.\n"+copyValueRule) != 1 {
			t.Errorf("%s prompt: the exception must follow the no-markdown rule", name)
		}
	}
}
