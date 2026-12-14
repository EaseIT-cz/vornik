package executor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1067 (parallel fan-out design, amendment 2026-12-11): a parallel
// branch that names no workflow runs a one-step workflow in its own role,
// not the project's default workflow.

// The fan-out stamps the role only for a branch without a workflow; a
// model's delegatedTasks JSON cannot set it.
func TestParallelBranchSpecs_StampTheRoleOfAWorkflowlessBranch_1067(t *testing.T) {
	step := registry.WorkflowStep{Type: "parallel", Branches: []registry.WorkflowBranch{
		{ID: "a", Role: "researcher", Prompt: "p"},
		{ID: "b", Role: "researcher", Prompt: "p", Workflow: "research"},
	}}
	specs := buildParallelBranchSpecs(step, "fan", 1, "", "")
	require.Len(t, specs, 2)
	assert.Equal(t, "researcher", specs[0].branchRole, "a branch without a workflow runs its role")
	assert.Empty(t, specs[1].branchRole, "a branch with a workflow runs that workflow")
	// Two workflowless branches of one role each run that role (review 6485).
	twin := buildParallelBranchSpecs(registry.WorkflowStep{Type: "parallel", Branches: []registry.WorkflowBranch{
		{ID: "a", Role: "researcher", Prompt: "p"}, {ID: "b", Role: "researcher", Prompt: "q"}}}, "fan", 1, "", "")
	assert.Equal(t, "researcher", twin[0].branchRole)
	assert.Equal(t, "researcher", twin[1].branchRole)

	e, _, _, _, tr := setup()
	parent := &persistence.Task{ID: "parent-1067", ProjectID: "proj-1", Priority: 50}
	var fromModel []delegatedTaskSpec
	require.NoError(t, json.Unmarshal([]byte(`[{"prompt":"x","role":"admin","branch_role":"admin","branchRole":"admin"}]`), &fromModel))
	all := append(append([]delegatedTaskSpec{}, fromModel...), specs[0])
	require.NoError(t, e.createDelegatedTasks(context.Background(), parent, all, persistence.DelegationModeParallel))
	tr.mu.Lock()
	defer tr.mu.Unlock()
	roles := map[string]any{}
	for _, c := range tr.tasks {
		var p struct {
			Context map[string]any `json:"context"`
		}
		require.NoError(t, json.Unmarshal(c.Payload, &p))
		roles[p.Context["prompt"].(string)] = p.Context[branchRoleKey]
	}
	assert.Equal(t, "researcher", roles["p"])
	assert.Nil(t, roles["x"], "a model's JSON cannot stamp a branch role")
}

// Through the executor loop: a child carrying a branch role runs one agent
// step in that role, though the project's default workflow has two steps
// in another role.
func TestBranchChild_RunsOneStepInItsRole_1067(t *testing.T) {
	e, rt, _, _, tr := setup()
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "pipeline"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "coder", Runtime: registry.SwarmRoleRuntime{Image: "coder-image:latest"}},
			{Name: "researcher", Runtime: registry.SwarmRoleRuntime{Image: "researcher-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"pipeline": {ID: "pipeline", Entrypoint: "one",
			Steps: map[string]registry.WorkflowStep{
				"one": {Type: "agent", Role: "coder", OnSuccess: "two"},
				"two": {Type: "agent", Role: "coder", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
	var images []string
	rt.mu.Lock()
	rt.onStart = func(c *runtime.ContainerConfig) { images = append(images, c.Image) }
	rt.mu.Unlock()
	t.Cleanup(func() { _ = e.Stop(context.Background()) })
	tr.AddTask(&persistence.Task{ID: "leg", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"research the market","` + branchRoleKey + `":"researcher"}}`), CreatedAt: time.Now()})
	require.NoError(t, e.Execute("leg"))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)
	got, _ := tr.Get(context.Background(), "leg")
	require.Equal(t, persistence.TaskStatusCompleted, got.Status)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	assert.Equal(t, []string{"researcher-image:latest"}, images, "one step, in the branch's role")
}

// A branch role the swarm does not have fails the leg with the swarm check's
// error, as any workflow naming an unknown role does.
func TestBranchChild_UnknownRoleFails_1067(t *testing.T) {
	e, _, _, _, _ := setup()
	e.SetWorkflowResolver(s6OneStepResolver())
	task := &persistence.Task{ID: "leg", ProjectID: "p1",
		Payload: []byte(`{"context":{"prompt":"x","` + branchRoleKey + `":"nobody"}}`)}
	_, err := e.resolveExecutionPlan(context.Background(), task, &persistence.Execution{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nobody")
}

// Review 6da1: the leg resolves to the same one-step plan every time (a
// resume or a retry re-resolves it); a "-" workflow id means no workflow, so
// the branch role applies; a branch with no role runs the project default,
// as before.
func TestBranchChild_ResolvesIdenticallyAndPinsTheEdges_1067(t *testing.T) {
	e, _, _, _, _ := setup()
	e.SetWorkflowResolver(s6OneStepResolver())
	leg := &persistence.Task{ID: "leg", ProjectID: "p1",
		Payload: []byte(`{"context":{"prompt":"x","` + branchRoleKey + `":"worker"}}`)}
	a, err := e.resolveExecutionPlan(context.Background(), leg, &persistence.Execution{})
	require.NoError(t, err)
	b, err := e.resolveExecutionPlan(context.Background(), leg, &persistence.Execution{})
	require.NoError(t, err)
	assert.Equal(t, "parallel-branch:worker", a.workflow.ID)
	assert.Equal(t, a.workflow.Hash(), b.workflow.Hash(), "a resume rebuilds the same leg")
	dash := "-"
	leg.WorkflowID = &dash
	c, err := e.resolveExecutionPlan(context.Background(), leg, &persistence.Execution{})
	require.NoError(t, err)
	assert.Equal(t, "parallel-branch:worker", c.workflow.ID, `"-" names no workflow`)
	noRole := buildParallelBranchSpecs(registry.WorkflowStep{Type: "parallel", Branches: []registry.WorkflowBranch{{ID: "a", Prompt: "p"}}}, "fan", 1, "", "")
	assert.Empty(t, noRole[0].branchRole, "a branch with no role keeps the project default")
}
