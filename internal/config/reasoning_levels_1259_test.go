package config

import (
	"strings"
	"testing"
)

// GitHub #1259: a model_limits level Vornik does not know is ignored, not
// fatal (design B10, HIGH-3), and none is off. An upgrade must not stop the
// daemon over a value that was ignored until then (review of 4529caa3c).
func TestModelReasoningLevel_1259(t *testing.T) {
	for in, want := range map[string]string{"": "", "none": "off", "off": "off", "low": "low", "xhigh": "xhigh", "max": "max"} {
		if got, ok := ModelReasoningLevel(in); got != want || !ok {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"ultra", "High", "minimal"} {
		if got, ok := ModelReasoningLevel(in); got != "" || ok {
			t.Errorf("%q: %q %v, want ignored", in, got, ok)
		}
	}
}

// Validate, which the daemon and `vornikctl config validate` run, takes an
// unknown level and refuses a negative cap.
func TestValidate_ModelReasoning_1259(t *testing.T) {
	c := minValidConfig()
	c.Runtime.AgentLLM.ModelLimits = map[string]ModelLimitConfig{"a": {Reasoning: "ultra"}, "b": {Reasoning: "none", ReasoningBudgetTokens: 2048}}
	if err := c.Validate(); err != nil {
		t.Fatalf("an unknown level must not stop the daemon: %v", err)
	}
	c.Runtime.AgentLLM.ModelLimits["qwen4"] = ModelLimitConfig{ReasoningBudgetTokens: -1}
	err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), "runtime.agent_llm.model_limits.qwen4.reasoning_budget_tokens") || !strings.Contains(err.Error(), "-1") {
		t.Fatalf("a negative cap must be refused by name, got %v", err)
	}
}
