package executor

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #606 (collaborative-steps design §2.1): an `attempts` branch runs on
// its own model. The model rides on the child task as context.task_model,
// which every agent step of that task uses, so it applies whatever roles
// the child's workflow has.

func TestParallelBranchSpecs_CarryTheBranchModel_606(t *testing.T) {
	step := registry.WorkflowStep{Type: "parallel", Branches: []registry.WorkflowBranch{
		{ID: "attempt-1", Role: "implementer", Prompt: "fix", Model: "qwen3.6:35b"},
		{ID: "attempt-2", Role: "implementer", Prompt: "fix"},
	}}
	specs := buildParallelBranchSpecs(step, "attempt", 1, "", "")
	require.Len(t, specs, 2)
	assert.Equal(t, "qwen3.6:35b", specs[0].model)
	assert.Equal(t, "", specs[1].model)
	assert.False(t, specs[0].noMergeBack, "plain branches merge back as before")

	step.Attempts = &registry.WorkflowAttempts{Role: "implementer", Count: 2}
	specs = buildParallelBranchSpecs(step, "attempt", 1, "abc123", "")
	for i, sp := range specs {
		assert.True(t, sp.noMergeBack, "attempt %d must not merge back", i)
		assert.Equal(t, "abc123", sp.baseCommit)
		assert.Equal(t, step.Branches[i].ID, sp.branchID)
	}
}

// Design §2.2a: the fan-out stamps the attempt flags; a model's
// delegatedTasks JSON cannot set them (the spec fields are unexported and
// the payload is built only from spec fields).
func TestCreateDelegatedTasks_StampsAttemptFlagsOnlyFromTheFanOut_606(t *testing.T) {
	e, _, _, _, tr := setup()
	parent := &persistence.Task{ID: "parent-606b", ProjectID: "proj-1", Priority: 50}
	var fromModel []delegatedTaskSpec
	require.NoError(t, json.Unmarshal([]byte(`[{"prompt":"x","no_merge_back":true,"noMergeBack":true,"base_commit":"evil","branch_id":"attempt-1"}]`), &fromModel))
	specs := append(append([]delegatedTaskSpec{}, fromModel...), delegatedTaskSpec{Prompt: "fix", parallelStepID: "attempt", parentAttempt: 1, noMergeBack: true, baseCommit: "abc123", branchID: "attempt-2"})
	require.NoError(t, e.createDelegatedTasks(context.Background(), parent, specs, persistence.DelegationModeParallel))
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var stamped, clean int
	for _, c := range tr.tasks {
		var p struct {
			BranchID string         `json:"branch_id"`
			Context  map[string]any `json:"context"`
		}
		require.NoError(t, json.Unmarshal(c.Payload, &p))
		switch p.Context["prompt"] {
		case "fix":
			if p.Context["no_merge_back"] == true && p.Context["base_commit"] == "abc123" && p.BranchID == "attempt-2" {
				stamped++
			}
		case "x":
			if _, ok := p.Context["no_merge_back"]; !ok && p.Context["base_commit"] == nil && p.BranchID == "" {
				clean++
			}
		}
	}
	assert.Equal(t, 1, stamped, "the fan-out's attempt carries its flags")
	assert.Equal(t, 1, clean, "a model's JSON cannot set them")
}

func TestCreateDelegatedTasks_StampsTheTaskModel_606(t *testing.T) {
	e, _, _, _, tr := setup()
	parent := &persistence.Task{ID: "parent-606", ProjectID: "proj-1", Priority: 50}
	specs := []delegatedTaskSpec{{Prompt: "fix", model: "gemma4:31b", parallelStepID: "attempt", parentAttempt: 1}, {Prompt: "fix"}}
	require.NoError(t, e.createDelegatedTasks(context.Background(), parent, specs, persistence.DelegationModeParallel))
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var withModel, without int
	for _, c := range tr.tasks {
		var p struct {
			Context map[string]any `json:"context"`
		}
		require.NoError(t, json.Unmarshal(c.Payload, &p))
		if p.Context["task_model"] == "gemma4:31b" {
			withModel++
		} else if _, ok := p.Context["task_model"]; !ok {
			without++
		}
	}
	assert.Equal(t, 1, withModel)
	assert.Equal(t, 1, without)
}

func TestEffectiveRoleModelForTask_TaskModel_606(t *testing.T) {
	e := &Executor{}
	impl := &registry.SwarmRole{Name: "implementer", Model: "role-model"}
	reviewer := &registry.SwarmRole{Name: "reviewer", Model: "role-model"}
	task := &persistence.Task{Payload: json.RawMessage(`{"context":{"task_model":"glm-5"}}`)}
	assert.Equal(t, "glm-5", e.effectiveRoleModelForTask(task, impl))
	assert.Equal(t, "glm-5", e.effectiveRoleModelForTask(task, reviewer), "every role of the task")
	op := &persistence.Task{Payload: json.RawMessage(`{"context":{"task_model":"glm-5","operator_model_override":{"implementer":"fallback"}}}`)}
	assert.Equal(t, "fallback", e.effectiveRoleModelForTask(op, impl), "an operator's fallback still wins")
	assert.Equal(t, "role-model", e.effectiveRoleModelForTask(&persistence.Task{Payload: json.RawMessage(`{}`)}, impl))
}
