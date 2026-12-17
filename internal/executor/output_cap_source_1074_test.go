package executor

import (
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1074 (reasoning-control design, amendment 2026-12-11): the agent is
// told where its output cap came from, and whether it runs the role's
// fallback, so an output-cap failure can say both.
func TestApplyTokenLimits_StampsTheCapSourceAndFallback_1074(t *testing.T) {
	role := &registry.SwarmRole{Model: "primary", ModelFallback: "ergo"}
	cases := []struct {
		name, model  string
		base         string // runtime.agent_llm.max_tokens
		limits       map[string]ModelLimit
		roleCap      int
		cfCap        bool
		wantSource   string
		wantFallback bool
	}{
		{name: "agent default", model: "primary", wantSource: "the agent's default (8192)"},
		{name: "agent_llm", model: "primary", base: "16384", wantSource: "runtime.agent_llm.max_tokens"},
		{name: "model_limits", model: "ergo", base: "16384", limits: map[string]ModelLimit{"ergo": {MaxTokens: 32768}},
			wantSource: "runtime.agent_llm.model_limits.ergo.max_tokens", wantFallback: true},
		{name: "a zero model_limits entry is skipped", model: "ergo", base: "16384", limits: map[string]ModelLimit{"ergo": {Reasoning: "high"}},
			wantSource: "runtime.agent_llm.max_tokens", wantFallback: true},
		{name: "role maxTokens", model: "ergo", roleCap: 8192, limits: map[string]ModelLimit{"ergo": {MaxTokens: 32768}},
			wantSource: "the role's maxTokens", wantFallback: true},
		{name: "counterfactual budget", model: "primary", roleCap: 8192, cfCap: true, wantSource: "a counterfactual budget"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{ModelLimits: tc.limits, AgentLLMEnv: map[string]string{}}
			if tc.base != "" {
				cfg.AgentLLMEnv["VORNIK_LLM_MAX_TOKENS"] = tc.base
			}
			e := &Executor{config: cfg}
			r := *role
			r.MaxTokens = tc.roleCap
			task := &persistence.Task{}
			if tc.cfCap {
				task = replayTaskWithBudget(t)
			}
			env := map[string]string{}
			e.applyTokenLimits(env, tc.model, task, &r)
			if env["VORNIK_LLM_MAX_TOKENS_SOURCE"] != tc.wantSource {
				t.Errorf("source = %q, want %q", env["VORNIK_LLM_MAX_TOKENS_SOURCE"], tc.wantSource)
			}
			if got := env["VORNIK_LLM_ROLE_FALLBACK"] == "1"; got != tc.wantFallback {
				t.Errorf("fallback flag = %v, want %v", got, tc.wantFallback)
			}
		})
	}
}

// replayTaskWithBudget is a trusted counterfactual replay whose budget caps
// max_tokens at 1000 (#1073: only an engine replay's overrides apply).
func replayTaskWithBudget(t *testing.T) *persistence.Task {
	t.Helper()
	task := replayTask("cf-budget")
	task.Payload = []byte(`{"context":{"prompt":"x","counterfactual":{"provenance":{"original_task_id":"o","variable":"budget","label":"x"},"original_tools":[],"budget_override":{"max_tokens":1000}}}}`)
	return task
}
