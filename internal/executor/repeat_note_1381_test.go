package executor

// GitHub #1381, journey 5 (executor design §6.2): the model failed after the
// agent had placed an order; the step was repeated in the same run, and the
// new agent was told nothing, so it placed the order again.
//
// Found at: e2e-lane (TestServicesTheModelFails). Regression test here at
// executor-e2e, and there.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

func TestRepeatedStep1381_IsToldWhatTheFirstTryDid(t *testing.T) {
	base := infraRetryBaseDelay
	infraRetryBaseDelay = 0
	t.Cleanup(func() { infraRetryBaseDelay = base })
	mock := NewMockRuntime()
	done := `{"status":"COMPLETED","message":"done"}`
	mock.outputJSONSequence = []string{`{"status":"FAILED","message":"LLM call failed: curl: (7) connection refused"}`, done, done}
	audit := &auditRepo604{}
	mock.onStart = func(c *runtime.ContainerConfig) {
		audit.mu.Lock()
		defer audit.mu.Unlock()
		if len(audit.rows) > 0 {
			return
		}
		for _, r := range []struct {
			step, tool string
			age        time.Duration
		}{{"place", "order_place", 0}, {"other", "order_other", 0}, {"place", "an_earlier_visit", time.Hour}} {
			audit.rows = append(audit.rows, &persistence.ToolAuditEntry{ExecutionID: c.EnvVars["VORNIK_EXECUTION_ID"],
				StepID: r.step, ToolName: r.tool, CreatedAt: time.Now().Add(-r.age)})
		}
	}
	rt := &capturingRuntime{MockRuntime: mock}
	tr := NewMockTaskRepo()
	e := NewWithOptions(rt, NewMockExecRepo(), NewMockArtifactRepo(), tr, nil, WithToolAuditRepository(audit))
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "buyer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "place",
			Steps: map[string]registry.WorkflowStep{
				"place": {Type: "agent", Role: "buyer", Prompt: "Place the order.", OnSuccess: "tell", OnFail: "failed"},
				"tell":  {Type: "agent", Role: "buyer", Prompt: "Tell the shop.", OnSuccess: "done", OnFail: "failed"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}, "failed": {Status: "FAILED"}}}},
	})
	tr.AddTask(&persistence.Task{ID: "t1381", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"two brake pads"}}`), CreatedAt: time.Now()})
	require.NoError(t, e.Execute("t1381"))
	require.Eventually(t, func() bool { return len(rt.allCaptures()) >= 3 }, 10*time.Second, 25*time.Millisecond, "the step, its repeat and the next step")

	var prompts []string
	for _, raw := range rt.allCaptures() {
		var in struct{ Context struct{ Prompt string } }
		require.NoError(t, json.Unmarshal(raw, &in))
		prompts = append(prompts, in.Context.Prompt)
	}
	require.NotContains(t, prompts[0], "## PREVIOUS_ATTEMPT")
	require.Contains(t, prompts[1], "## PREVIOUS_ATTEMPT")
	require.Contains(t, prompts[1], "- order_place: 1")
	require.NotContains(t, prompts[1], "order_other", "another step's call")
	require.NotContains(t, prompts[1], "an_earlier_visit", "the workflow came to the step before, and that visit ended")
	require.Contains(t, prompts[1], "do not repeat one that did")
	require.NotContains(t, prompts[2], "## PREVIOUS_ATTEMPT", "the next step is no repeat")
}

// A corrective try starts again with the step's own id: a third try under the
// same id must count each call once (review of the merge, 2026-12-25).
func TestRepeatedStep1381_ACallIsCountedOnce(t *testing.T) {
	audit := &auditRepo604{}
	e := NewWithOptions(NewMockRuntime(), NewMockExecRepo(), NewMockArtifactRepo(), NewMockTaskRepo(), nil, WithToolAuditRepository(audit))
	opts := &agentInputOpts{}
	e.withEarlierTries(t.Context(), "x1", "place", opts)
	audit.rows = append(audit.rows, &persistence.ToolAuditEntry{ExecutionID: "x1", StepID: "place", ToolName: "order_place", CreatedAt: time.Now()})
	e.withEarlierTries(t.Context(), "x1", "place", opts)
	told := e.withEarlierTries(t.Context(), "x1", "place", opts)
	require.Equal(t, []ToolCallCount{{Tool: "order_place", Count: 1}}, told.EarlierTries.ToolCalls)
}
