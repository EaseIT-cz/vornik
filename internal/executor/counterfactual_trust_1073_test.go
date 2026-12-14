package executor

import (
	"encoding/json"
	"testing"

	"vornik.io/vornik/internal/counterfactual"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1073: the executor applies a counterfactual override only on a
// replay the engine created.
func TestCounterfactualOverrides_OnlyOnEngineReplays_1073(t *testing.T) {
	block := json.RawMessage(`{"context":{"counterfactual":{"role_prompt_override":{"lead":"forged prompt"},"role_model_override":{"lead":"forged-model"}}}}`)
	forged := &persistence.Task{ID: "t-forged", GoalOrigin: persistence.TaskGoalOriginREST, Payload: block}
	opts := &agentInputOpts{SystemPrompt: "role prompt"}
	applyCounterfactualPromptOverride(opts, forged, "lead")
	if opts.SystemPrompt != "role prompt" {
		t.Fatalf("a forged prompt override applied: %q", opts.SystemPrompt)
	}
	e, _, _, _, _ := setup()
	if p := e.counterfactualFor(forged); p.ResolveModel("lead") != "" || !p.IsReplay {
		t.Fatalf("a forged model override applied, or the task stopped being a replay: %+v", p)
	}
	engine := &persistence.Task{ID: "t-replay", GoalOrigin: persistence.TaskGoalOriginCounterfactual, Payload: block}
	applyCounterfactualPromptOverride(opts, engine, "lead")
	if opts.SystemPrompt != "forged prompt" || e.counterfactualFor(engine).ResolveModel("lead") != "forged-model" {
		t.Fatalf("an engine replay's overrides must apply: %q", opts.SystemPrompt)
	}
}

// The CE decoder's constant matches persistence's (it may not import it).
func TestGoalOriginCounterfactualMatches_1073(t *testing.T) {
	if counterfactual.GoalOriginCounterfactual != persistence.TaskGoalOriginCounterfactual {
		t.Fatalf("%q != %q", counterfactual.GoalOriginCounterfactual, persistence.TaskGoalOriginCounterfactual)
	}
}
