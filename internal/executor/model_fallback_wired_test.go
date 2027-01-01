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

// modelFallbackPlan builds a minimal single-agent workflow whose only role
// declares both a primary `model` and a `modelFallback`. Shared by the wired
// model-fallback tests below so the swarm/workflow shape stays in one place.
func modelFallbackPlan(primary, fallback string) *executionPlan {
	return &executionPlan{
		swarm: &registry.Swarm{ID: "s", Roles: []registry.SwarmRole{
			{
				Name:          "w",
				Model:         primary,
				ModelFallback: fallback,
				Runtime:       registry.SwarmRoleRuntime{Image: "img"},
			},
		}},
		workflow: &registry.Workflow{
			ID:            "wf",
			Entrypoint:    "step1",
			MaxIterations: 10,
			MaxStepVisits: 10,
			Steps: map[string]registry.WorkflowStep{
				"step1": {Type: "agent", Role: "w", OnSuccess: "done"},
			},
			Terminals: map[string]registry.WorkflowTerminal{
				"done": {Status: "COMPLETED"},
			},
		},
	}
}

// TestModelFallback_LaunchesContainerWithFallbackModel is the wired,
// end-to-end half of the in-execution model fallback (Tier-2 "LLM egress
// proxy + model-fallback" of the 2026-06-20 journey coverage; shipped 279a31fd9). The existing unit tests cover the
// pieces in isolation — isModelShapedFailure classification (retry_test.go),
// RecordModelFallback metrics (metrics_test.go), and that a fallback re-run
// *happens* (fallback_recovery_cov_test.go asserts StartCalls>=2). None of
// them assert WHICH model the executor actually launched the container with on
// the fallback attempt.
//
// This test closes that gap by driving the real executeWorkflowAttempt loop
// against a MockRuntime that records the VORNIK_LLM_MODEL env captured on each
// StartContainer call, then asserting the sequence is
// [primary-model, backup-model]: the primary on the first attempt, the
// configured fallback on the model-fallback re-run.
//
// The trigger is a "Tool iteration limit reached" agent failure — chosen
// deliberately because it is an isModelShapedFailure marker that is NEITHER an
// infra-retry marker (so the cheaper same-model infra retry does not swallow
// it first) NOR a classifyShapeFailure shape (so the same-model shape retry is
// skipped), routing the failure straight to executeAgentStepWithFallback's
// model-swap branch. PROVIDER_ERROR — used by the sibling
// fallback_recovery_cov_test.go — is also an infra marker, so it actually
// recovers via the infra-retry layer on the SAME model and never exercises the
// model swap; that subtlety is why this test exists alongside it.
func TestModelFallback_LaunchesContainerWithFallbackModel(t *testing.T) {
	rt := NewMockRuntime()
	// First agent run fails with a model-shaped, non-infra, non-shape error;
	// the fallback re-run succeeds.
	rt.outputJSONSequence = []string{
		`{"status":"FAILED","message":"Tool iteration limit reached"}`,
		`{"status":"COMPLETED","message":"ok"}`,
	}
	er := NewMockExecRepo()
	ar := NewMockArtifactRepo()
	tr := NewMockTaskRepo()
	e := NewWithOptions(rt, er, ar, tr, nil)
	e.config.RetryDelay = 0

	plan := modelFallbackPlan("primary-model", "backup-model")
	exec := &persistence.Execution{ID: "x-fallback-wired", TaskID: "t", ProjectID: "p"}
	require.NoError(t, er.Create(context.Background(), exec))
	task := &persistence.Task{ID: "t", ProjectID: "p", CreatedAt: time.Now()}

	_, _, _, err := e.executeWorkflowAttempt(context.Background(), task, exec, plan, time.Minute)
	require.NoError(t, err,
		"workflow should complete after the model-shaped failure triggers a fallback retry")

	models := rt.LLMModelsLaunched()
	require.Len(t, models, 2,
		"expected exactly two container launches: primary attempt + fallback re-run")
	assert.Equal(t, "primary-model", models[0],
		"the first attempt must run on the role's primary model")
	assert.Equal(t, "backup-model", models[1],
		"the fallback re-run must launch the container with the configured modelFallback — "+
			"the fallback model has to be the one actually called, not merely the metrics label")
}

// TestModelFallback_NoFallbackConfigured_StaysOnPrimary is the negative
// characterization: a role WITHOUT a modelFallback must never swap models even
// on a model-shaped failure. Guards executeAgentStepWithFallback's
// `roleConfig.ModelFallback == ""` early return — without it a future change
// could start fabricating a fallback target. The single launch stays on the
// primary model and the original error surfaces.
func TestModelFallback_NoFallbackConfigured_StaysOnPrimary(t *testing.T) {
	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{
		`{"status":"FAILED","message":"Tool iteration limit reached"}`,
	}
	er := NewMockExecRepo()
	e := NewWithOptions(rt, er, NewMockArtifactRepo(), NewMockTaskRepo(), nil)
	e.config.RetryDelay = 0

	plan := modelFallbackPlan("primary-model", "") // no fallback configured
	exec := &persistence.Execution{ID: "x-no-fallback", TaskID: "t", ProjectID: "p"}
	require.NoError(t, er.Create(context.Background(), exec))
	task := &persistence.Task{ID: "t", ProjectID: "p", CreatedAt: time.Now()}

	_, _, _, err := e.executeWorkflowAttempt(context.Background(), task, exec, plan, time.Minute)
	require.Error(t, err, "with no fallback and a persistent model-shaped failure the step must fail")

	models := rt.LLMModelsLaunched()
	for i, m := range models {
		assert.Equal(t, "primary-model", m,
			"launch %d must stay on the primary model when no modelFallback is configured", i)
	}
}

// TestModelFallback_OperatorOverrideAppliedAtLaunch is the regression for the
// 2026-06-20 bug: operator_model_override (the "Fallback model" button /
// `model: fallback` steer-hint, and the recovery `model_fallback` action) was
// resolved by effectiveRoleModelForTask but only fed metrics labels — the
// container still launched on the role's PRIMARY model. The override must be
// the model the container is ACTUALLY started with, or the operator/model-health
// mitigation is silently a no-op.
func TestModelFallback_OperatorOverrideAppliedAtLaunch(t *testing.T) {
	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{`{"status":"COMPLETED","message":"ok"}`}
	er := NewMockExecRepo()
	e := NewWithOptions(rt, er, NewMockArtifactRepo(), NewMockTaskRepo(), nil)
	e.config.RetryDelay = 0

	plan := modelFallbackPlan("primary-model", "backup-model")
	exec := &persistence.Execution{ID: "x-op-override", TaskID: "t", ProjectID: "p"}
	require.NoError(t, er.Create(context.Background(), exec))

	payload, err := WithOperatorModelOverride(json.RawMessage(`{}`), map[string]string{"w": "operator-chosen"})
	require.NoError(t, err)
	task := &persistence.Task{ID: "t", ProjectID: "p", Payload: payload, CreatedAt: time.Now()}

	_, _, _, err = e.executeWorkflowAttempt(context.Background(), task, exec, plan, time.Minute)
	require.NoError(t, err)

	models := rt.LLMModelsLaunched()
	require.Len(t, models, 1, "single successful step → exactly one container launch")
	assert.Equal(t, "operator-chosen", models[0],
		"operator_model_override must be the model the container actually launches with, not the role primary")
}

// GitHub #1756: the chat proxy lets an agent use only the model its step was
// started with (and its role's), and reads it from InFlightStep. While each
// container starts, that record must name the model in its environment, also
// under an operator's override and in the fallback run, or the proxy refuses
// the agent's own model.
func TestInFlightStep_NamesTheModelTheContainerGets_1756(t *testing.T) {
	override, err := WithOperatorModelOverride(json.RawMessage(`{}`), map[string]string{"w": "operator-chosen"})
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		payload json.RawMessage
		outputs []string
		want    []string
	}{
		"the role's model, then its backup": {nil, []string{
			`{"status":"FAILED","message":"Tool iteration limit reached"}`, `{"status":"COMPLETED","message":"ok"}`},
			[]string{"primary-model", "backup-model"}},
		"an operator's override": {override, []string{`{"status":"COMPLETED","message":"ok"}`}, []string{"operator-chosen"}},
	} {
		t.Run(name, func(t *testing.T) {
			rt := NewMockRuntime()
			rt.outputJSONSequence = tc.outputs
			er := NewMockExecRepo()
			e := NewWithOptions(rt, er, NewMockArtifactRepo(), NewMockTaskRepo(), nil)
			e.config.RetryDelay = 0
			var recorded []string
			rt.onStart = func(c *runtime.ContainerConfig) {
				step, _ := e.InFlightStep("x-1756")
				require.Equal(t, "w", step.Role)
				require.Equal(t, c.EnvVars["VORNIK_LLM_MODEL"], step.Model)
				recorded = append(recorded, step.Model)
			}
			exec := &persistence.Execution{ID: "x-1756", TaskID: "t", ProjectID: "p"}
			require.NoError(t, er.Create(context.Background(), exec))
			task := &persistence.Task{ID: "t", ProjectID: "p", Payload: tc.payload, CreatedAt: time.Now()}
			_, _, _, err := e.executeWorkflowAttempt(context.Background(), task, exec, modelFallbackPlan("primary-model", "backup-model"), time.Minute)
			require.NoError(t, err)
			require.Equal(t, tc.want, recorded)
		})
	}
}

// GitHub #1756, two branches at once: every branch of an `attempts` step is a
// child task with an execution of its own, so neither replaces the other's
// record. The children come from the real fan-out and run at the same time.
func TestInFlightStep_BranchesDoNotShareARecord_1756(t *testing.T) {
	e, rt, er, _, tr := setup()
	e.config.RetryDelay = 0
	parent := &persistence.Task{ID: "par", ProjectID: "p", Attempt: 1, Status: persistence.TaskStatusRunning}
	tr.AddTask(parent)
	pexec := &persistence.Execution{ID: "x-par", TaskID: "par", ProjectID: "p", Status: persistence.ExecutionStatusRunning}
	require.NoError(t, er.Create(context.Background(), pexec))
	var state executionState
	_, _, paused, err := e.handleParallelStep(context.Background(), parent, pexec, "fan", registry.WorkflowStep{Type: "parallel", Join: "j",
		Branches: []registry.WorkflowBranch{{ID: "a", Role: "w", Prompt: "p", Model: "model-a"}, {ID: "b", Role: "w", Prompt: "p", Model: "model-b"}}}, nil, &state)
	require.NoError(t, err)
	require.True(t, paused, "the parent waits; it runs no agent itself")
	require.Zero(t, rt.StartCalls())
	_, known := e.InFlightStep("x-par")
	require.False(t, known)

	children, err := tr.GetChildren(context.Background(), "par")
	require.NoError(t, err)
	require.Len(t, children, 2)
	rt.outputJSON = `{"status":"COMPLETED","message":"ok"}`
	rt.waitGate = make(chan struct{}) // both containers run until it closes
	done := make(chan error, 2)
	for _, c := range children {
		x := &persistence.Execution{ID: "x-" + c.ID, TaskID: c.ID, ProjectID: "p"}
		require.NoError(t, er.Create(context.Background(), x))
		go func() {
			_, _, _, err := e.executeWorkflowAttempt(context.Background(), c, x, modelFallbackPlan("primary-model", ""), time.Minute)
			done <- err
		}()
	}
	require.Eventually(t, func() bool { return rt.StartCalls() == 2 }, 10*time.Second, time.Millisecond)
	got := map[string]bool{}
	for _, c := range children {
		step, ok := e.InFlightStep("x-" + c.ID)
		require.True(t, ok)
		require.Equal(t, taskModel(c.Payload), step.Model, "a branch is judged by its own model")
		got[step.Model] = true
	}
	require.Equal(t, map[string]bool{"model-a": true, "model-b": true}, got)
	close(rt.waitGate)
	require.NoError(t, <-done)
	require.NoError(t, <-done)
}

// GitHub #1756: what an agent may use while the daemon does not know its step.
func TestTaskModels_1756(t *testing.T) {
	e := NewWithOptions(nil, nil, nil, nil, &Config{AgentLLMEnv: map[string]string{"VORNIK_LLM_MODEL": "default"}})
	swarm := &registry.Swarm{Roles: []registry.SwarmRole{{Name: "w", Model: "m", ModelFallback: "b"}, {Name: "plain"}}}
	require.ElementsMatch(t, []string{"m", "m", "b", "default"}, e.TaskModels(nil, swarm))
	require.ElementsMatch(t, []string{"branch", "m", "b", "branch"},
		e.TaskModels(&persistence.Task{Payload: json.RawMessage(`{"context":{"task_model":"branch"}}`)}, swarm))
}

// GitHub #1756: the proxy's answer while the database cannot be read runs the
// step again, on the same model, instead of failing the task.
func TestModelCheckUnavailable_StepRunsAgain_1756(t *testing.T) {
	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{
		`{"status":"FAILED","message":"LLM call failed: gateway error 503: the daemon could not read the task's model; this is temporary, try again"}`,
		`{"status":"COMPLETED","message":"ok"}`}
	er := NewMockExecRepo()
	e := NewWithOptions(rt, er, NewMockArtifactRepo(), NewMockTaskRepo(), nil)
	exec := &persistence.Execution{ID: "x-again", TaskID: "t", ProjectID: "p"}
	require.NoError(t, er.Create(context.Background(), exec))
	plan := modelFallbackPlan("primary-model", "backup-model")
	step := plan.workflow.Steps["step1"]
	step.Retry = registry.WorkflowStepRetry{InitialDelay: "1ms"}
	plan.workflow.Steps["step1"] = step
	_, _, _, err := e.executeWorkflowAttempt(context.Background(), &persistence.Task{ID: "t", ProjectID: "p", CreatedAt: time.Now()}, exec, plan, time.Minute)
	require.NoError(t, err)
	require.Equal(t, []string{"primary-model", "primary-model"}, rt.LLMModelsLaunched())
}
