package executor

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1274: the consuming agent received the summary with the keys
// Expected/Staged/Missing/Empty, while the shipped workflows tell it to call
// out every `missing` and `empty` part.
//
// Found at: review, by reading.
func TestChildArtifactSummary_1274_KeysAreTheOnesThePromptsName(t *testing.T) {
	parent, e, _ := twoChildrenWithFindingsAndResponses()
	opts := &agentInputOpts{}
	e.stageResumeChildArtifacts(context.Background(), parent, includeStep("findings-*.md"), opts, "deep-research")

	b, err := json.Marshal(buildAgentContextMap("t", "p", currentDateTimeContext{}, opts)["inputArtifactsSummary"])
	require.NoError(t, err)
	require.JSONEq(t, `{"expected":2,"staged":2,"missing":[],"empty":[],"unread":[]}`, string(b))
}
