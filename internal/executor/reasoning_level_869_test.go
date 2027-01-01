package executor

import (
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #869 (reasoning control design B2): the agent's reasoning level is
// the role's, else the effective model's model_limits entry, else nothing.
// Before the change no level was resolved at all, so every model reasoned at
// its own default and the companion reviewer spent its cap thinking.
//
// Found at: production (companion reviews failed on the output cap).
// Regression test at: unit. Lower because: the level is resolved here; the
// agent and proxy have their own tests.
func TestReasoningLevelFor_869(t *testing.T) {
	limits := map[string]ModelLimit{"glm-5.3-flash": {Reasoning: "low"}, "other": {}}
	for _, tc := range []struct {
		name, model, role, want string
	}{
		{"model default", "glm-5.3-flash", "", "low"},
		{"role beats model", "glm-5.3-flash", "off", "off"},
		{"role alone", "other", "high", "high"},
		{"nothing set", "other", "", ""},
		{"unknown model", "nope", "", ""},
	} {
		role := &registry.SwarmRole{Reasoning: tc.role}
		if got := reasoningLevelFor(tc.model, limits, role); got != tc.want {
			t.Errorf("%s: level = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestApplyTokenLimits_InjectsReasoning_869(t *testing.T) {
	e := &Executor{config: &Config{ModelLimits: map[string]ModelLimit{"glm-5.3-flash": {Reasoning: "off"}}}}
	env := map[string]string{"VORNIK_LLM_MODEL": "glm-5.3-flash"}
	e.applyTokenLimits(env, env["VORNIK_LLM_MODEL"], &persistence.Task{}, &registry.SwarmRole{})
	if env["VORNIK_LLM_REASONING"] != "off" {
		t.Fatalf("VORNIK_LLM_REASONING = %q, want off", env["VORNIK_LLM_REASONING"])
	}
	env = map[string]string{"VORNIK_LLM_MODEL": "unlisted"}
	e.applyTokenLimits(env, env["VORNIK_LLM_MODEL"], &persistence.Task{}, &registry.SwarmRole{})
	if v, ok := env["VORNIK_LLM_REASONING"]; ok {
		t.Fatalf("an unset level must not be injected, got %q", v)
	}
}

// The warm path passes a model its roleEnv does not carry (a global default);
// the level must follow the model passed, not the env (slice 1 code review).
func TestApplyTokenLimits_FollowsThePassedModel_869(t *testing.T) {
	e := &Executor{config: &Config{ModelLimits: map[string]ModelLimit{"global-model": {Reasoning: "low", MaxTokens: 4096}}}}
	env := map[string]string{} // warm roleEnv: no VORNIK_LLM_MODEL
	e.applyTokenLimits(env, "global-model", &persistence.Task{}, &registry.SwarmRole{})
	if env["VORNIK_LLM_REASONING"] != "low" || env["VORNIK_LLM_MAX_TOKENS"] != "4096" {
		t.Fatalf("env = %v, want reasoning low and max tokens 4096 from the passed model", env)
	}
}

// GitHub #1259: the thinking cap resolves as the level does (the role's, else
// the effective model's, so a fallback takes its own model's), and level off
// has nothing to cap.
func TestApplyTokenLimits_InjectsTheThinkingCap_1259(t *testing.T) {
	e := &Executor{config: &Config{ModelLimits: map[string]ModelLimit{
		"qwen4":    {Reasoning: "xhigh", ReasoningBudgetTokens: 2048},
		"fallback": {Reasoning: "max"},
		"quiet":    {Reasoning: "off", ReasoningBudgetTokens: 2048},
		"cap-only": {ReasoningBudgetTokens: 4096},
	}}}
	for _, tc := range []struct {
		name, model           string
		role                  registry.SwarmRole
		wantLevel, wantBudget string
	}{
		{"the model's", "qwen4", registry.SwarmRole{}, "xhigh", "2048"},
		{"the role's wins", "qwen4", registry.SwarmRole{Reasoning: "low", ReasoningBudgetTokens: 512}, "low", "512"},
		{"each on its own", "qwen4", registry.SwarmRole{Reasoning: "low"}, "low", "2048"},
		{"the fallback takes its own model's", "fallback", registry.SwarmRole{Model: "qwen4", ModelFallback: "fallback"}, "max", ""},
		{"off has no cap", "quiet", registry.SwarmRole{}, "off", ""},
		{"a role's off drops the model's cap", "qwen4", registry.SwarmRole{Reasoning: "off"}, "off", ""},
		{"a cap alone is passed", "cap-only", registry.SwarmRole{}, "", "4096"},
		{"nothing set", "unlisted", registry.SwarmRole{}, "", ""},
	} {
		env := map[string]string{}
		e.applyTokenLimits(env, tc.model, &persistence.Task{}, &tc.role)
		if env["VORNIK_LLM_REASONING"] != tc.wantLevel || env["VORNIK_LLM_REASONING_BUDGET_TOKENS"] != tc.wantBudget {
			t.Errorf("%s: level %q cap %q, want %q %q", tc.name, env["VORNIK_LLM_REASONING"], env["VORNIK_LLM_REASONING_BUDGET_TOKENS"], tc.wantLevel, tc.wantBudget)
		}
		if _, set := env["VORNIK_LLM_REASONING_BUDGET_TOKENS"]; set && tc.wantBudget == "" {
			t.Errorf("%s: an absent cap must not be written", tc.name)
		}
	}
}
