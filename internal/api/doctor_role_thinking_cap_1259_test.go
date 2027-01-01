package api

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1259: a thinking cap that is not below the reply limit, or that has
// no level beside it, is a warning, for the role and for its fallback, each
// under its own model's limits and its own route's cap.
func TestRoleThinkingCap_1259(t *testing.T) {
	in := roleCapInputs{
		base:     16384,
		routeOf:  func(m string) string { return map[string]string{"small": "http"}[m] },
		routeCap: func(r string) int { return map[string]int{"http": 2000}[r] },
		limits: map[string]executor.ModelLimit{
			"qwen4":    {Reasoning: "xhigh", ReasoningBudgetTokens: 2048, MaxTokens: 8000},
			"cap-only": {ReasoningBudgetTokens: 2048},
			"small":    {Reasoning: "high", ReasoningBudgetTokens: 2048},
			"off":      {Reasoning: "off", ReasoningBudgetTokens: 99999},
		},
	}
	for _, tc := range []struct {
		name             string
		role             registry.SwarmRole
		want             []string // one part per finding
		examined, capped int
	}{
		{"a level and a cap under the limit", registry.SwarmRole{Model: "qwen4"}, nil, 1, 1},
		{"no cap", registry.SwarmRole{Model: "plain"}, nil, 1, 0},
		{"off", registry.SwarmRole{Model: "off"}, nil, 1, 0},
		{"no level", registry.SwarmRole{Model: "cap-only"}, []string{"a cap does not turn thinking on"}, 1, 1},
		{"the role's cap is at its reply limit", registry.SwarmRole{Model: "qwen4", MaxTokens: 4096, ReasoningBudgetTokens: 4096}, []string{"4096 is not below the reply limit 4096"}, 1, 1},
		{"the fallback's route lowers the reply limit", registry.SwarmRole{Model: "qwen4", ModelFallback: "small"}, []string{"small: thinking cap 2048 is not below the reply limit 2000"}, 2, 2},
	} {
		tc.role.Name = "reviewer"
		items, examined, capped := roleThinkingCapFindings([]*registry.Swarm{{ID: "s", Roles: []registry.SwarmRole{tc.role}}}, in)
		if len(items) != len(tc.want) || examined != tc.examined || capped != tc.capped {
			t.Errorf("%s: %v (examined %d, capped %d), want %d findings, %d, %d", tc.name, items, examined, capped, len(tc.want), tc.examined, tc.capped)
			continue
		}
		for i, w := range tc.want {
			if !strings.Contains(items[i], w) || !strings.HasPrefix(items[i], "s/reviewer: ") {
				t.Errorf("%s: %q does not say %q", tc.name, items[i], w)
			}
		}
	}
	if got := (&DoctorHandlers{}).checkRoleThinkingCap(); got.Status != "SKIPPED" {
		t.Errorf("no config dir: %s, want SKIPPED", got.Status)
	}
}

// The doctor reads model_limits as the daemon applies it: an unknown level is
// no level, and none is off.
func TestAgentModelLimits_ReadsLevelsAsTheDaemonDoes_1259(t *testing.T) {
	got := agentModelLimits(map[string]config.ModelLimitConfig{"typo": {Reasoning: "ultra"}, "none": {Reasoning: "none"}, "ok": {Reasoning: "max"}})
	for model, want := range map[string]string{"typo": "", "none": "off", "ok": "max"} {
		if got[model].Reasoning != want {
			t.Errorf("%s: %q, want %q", model, got[model].Reasoning, want)
		}
	}
}
