package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #352 (TZ-1) — audit 2026-10-12 (W3-11 independent review, F2): the
// fail-closed key mint was pinned only at helper level
// (injectPerTaskKey returns an error). This test drives the CALL SITE, so a
// call site that discards the error and starts the container on the static key
// fails here even though the helper still behaves.

// TestExecuteAgentStep_MintFailureNeverStartsContainer drives the
// call site through Execute: with a minter wired that fails, the step never
// reaches StartContainer.
func TestExecuteAgentStep_MintFailureNeverStartsContainer(t *testing.T) {
	rt := NewMockRuntime()
	tr := NewMockTaskRepo()
	e := NewWithOptions(rt, NewMockExecRepo(), NewMockArtifactRepo(), tr, nil)
	e.config.RetryDelay = 0
	minter := &stubAPIKeyMinter{mintErr: errors.New("key repository unavailable")}
	e.apiKeyMinter = minter
	wf := &registry.Workflow{
		ID: "wf", Entrypoint: "s",
		Steps:     map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "worker", OnSuccess: "done"}},
		Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}},
	}
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "sw", DefaultWorkflowID: wf.ID}},
		swarms: map[string]*registry.Swarm{"sw": {ID: "sw", Roles: []registry.SwarmRole{{
			Name: "worker", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{wf.ID: wf},
	})
	tr.AddTask(&persistence.Task{ID: "t-mint", ProjectID: "p1", Status: persistence.TaskStatusLeased,
		Attempt: 1, MaxAttempts: 1, CreatedAt: time.Now()})

	require.NoError(t, e.Execute("t-mint"))
	require.Eventually(t, func() bool {
		got, _ := tr.Get(context.Background(), "t-mint")
		return got != nil && (got.Status == persistence.TaskStatusFailed || got.Status == persistence.TaskStatusQueued ||
			got.Status == persistence.TaskStatusCompleted)
	}, 5*time.Second, 10*time.Millisecond, "the task must leave RUNNING")
	got, _ := tr.Get(context.Background(), "t-mint")
	assert.NotEqual(t, persistence.TaskStatusCompleted, got.Status, "a step whose key mint failed must not complete")
	assert.Zero(t, rt.StartCalls(), "#352: a container started although the per-task key mint failed")
}
