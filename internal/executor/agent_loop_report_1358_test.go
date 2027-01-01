package executor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// An agent that was stopped while it read the same files in circles ends clean
// and says degenerate_loop. The audit scan finds only repeats next to each
// other, so before GitHub #1358 the step's row said ok (LLD 09 §8.2d).
func TestAgentsOwnLoopReportReachesTheStepRow_1358(t *testing.T) {
	origBase, origMax := infraRetryBaseDelay, infraRetryMaxDelay
	infraRetryBaseDelay, infraRetryMaxDelay = 0, 0
	t.Cleanup(func() { infraRetryBaseDelay, infraRetryMaxDelay = origBase, origMax })
	rt := NewMockRuntime()
	rt.outputJSON = `{"status":"COMPLETED","message":"findings","agentOutcome":"degenerate_loop","agentOutcomeDetail":"read the same things in circles: 20 calls brought nothing new"}`
	er := NewMockExecRepo()
	outcomes := newStubStepOutcomeRepo()
	e := NewWithOptions(rt, er, NewMockArtifactRepo(), NewMockTaskRepo(), nil, WithStepOutcomeRepository(outcomes))
	e.config.RetryDelay = 0
	exec := &persistence.Execution{ID: "x-1358", TaskID: "t", ProjectID: "p"}
	require.NoError(t, er.Create(context.Background(), exec))
	task := &persistence.Task{ID: "t", ProjectID: "p", CreatedAt: time.Now()}

	_, _, _, err := e.executeWorkflowAttempt(context.Background(), task, exec, stopPlan(""), time.Minute)

	require.NoError(t, err)
	require.Len(t, outcomes.rows, 1)
	assert.Equal(t, "degenerate_loop", outcomes.rows[0].Outcome)
	assert.Contains(t, outcomes.rows[0].ErrorDetail, "20 calls brought nothing new")
}
