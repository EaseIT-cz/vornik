package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1268, review of 0db19a676: once a completed end's message is shown,
// it must be true on every route to that end. forge.open_change_request
// succeeds without a change request when nothing changed, forge.post_review
// succeeds without posting when nothing is new, an adaptive parent ends after
// its child, and dev-pipeline's checkpoint is also reached with a subtask
// blocked. The outcome is in the result; the message must not claim one.
func TestShippedEndMessages_1268_ClaimNoOutcomeTheRouteDoesNotProve(t *testing.T) {
	files, err := filepath.Glob("../../configs/workflows/*.md")
	require.NoError(t, err)
	examined := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		wf, err := ParseWorkflowMarkdown(raw, filepath.Base(f))
		require.NoError(t, err)
		for id, end := range wf.Terminals {
			if end.Status != "COMPLETED" || end.Message == "" {
				continue
			}
			examined++
			for _, step := range wf.Steps {
				if step.OnSuccess != id {
					continue
				}
				switch step.Handler {
				case "forge.open_change_request":
					require.NotRegexp(t, `(?i)(PR|request) opened`, end.Message, f)
				case "forge.post_review":
					require.NotRegexp(t, `(?i)review posted|check run`, end.Message, f)
				}
			}
			switch wf.ID + "/" + id {
			case "adaptive/delegated":
				require.False(t, strings.Contains(end.Message, "running"), end.Message)
			case "dev-pipeline/checkpoint":
				require.False(t, strings.Contains(end.Message, "landed"), end.Message)
			}
		}
	}
	require.Greater(t, examined, 10, "the path is wrong")
}
