package api

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1074 (reasoning-control design, amendment 2026-12-16): a role's
// fallback, a reasoning model, ran under the 16384 the primary was sized
// against, spent it on hidden reasoning three times and failed, and nothing
// warned before the primary went down. role_output_cap warns about a model a
// role runs with a declared reasoning level under 32768, and about a fallback
// with no level declared and no model_limits entry of its own that runs under
// 32768 (the incident's configuration), naming the source of the agent's cap
// and the route cap that clamps it.
//
// Found at: production (operator observation, 2026-12-11).
// Regression test at: unit. Lower because: production cannot be reached by a
// test; the check is a pure function of configuration.
func TestRoleOutputCapFindings_1074(t *testing.T) {
	sw := func(roles ...registry.SwarmRole) []*registry.Swarm {
		return []*registry.Swarm{{ID: "companion", Roles: roles}}
	}
	reviewer := registry.SwarmRole{Name: "reviewer", Model: "vllm/default", ModelFallback: "ergo"}
	routes := map[string]string{"ergo": "bedrock", "vllm/default": "http"}
	in := roleCapInputs{
		base:     16384,
		routeOf:  func(m string) string { return routes[m] },
		routeCap: func(r string) int { return map[string]int{"bedrock": 16384, "http": 0}[r] },
	}
	cases := []struct {
		name      string
		swarms    []*registry.Swarm
		limits    map[string]executor.ModelLimit
		base      int
		routeCap  func(string) int
		wantItems int
		has       []string
	}{
		// The incident's own configuration: no level declared, no
		// model_limits entry for the fallback, which runs under the
		// agent-wide 16384 sized for nothing in particular. Only the
		// fallback warns; the primary is what the agent-wide cap is for.
		{name: "the incident as configured, no level declared: the unsized fallback warns",
			swarms: sw(reviewer), wantItems: 1,
			has: []string{"companion/reviewer: ergo the role's fallback", "no reasoning level declared and no model_limits entry",
				"16384", "set by runtime.agent_llm.max_tokens", "runtime.agent_llm.model_limits.ergo.max_tokens", "chat.router.bedrock.max_tokens"}},
		{name: "no level declared, the fallback sized by its own entry: not flagged",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {MaxTokens: 16384}}, wantItems: 0},
		{name: "no level declared, agent-wide cap and route at the floor: not flagged",
			swarms: sw(reviewer), base: 32768, routeCap: func(string) int { return 32768 }, wantItems: 0},
		{name: "no level declared, agent-wide cap raised but the route clamps: the fallback warns",
			swarms: sw(reviewer), base: 32768, wantItems: 1, has: []string{"clamped to 16384 by route bedrock"}},
		{name: "no level declared, the role's maxTokens sizes both: not flagged by the unsized signal",
			swarms: sw(registry.SwarmRole{Name: "reviewer", Model: "vllm/default", ModelFallback: "ergo", MaxTokens: 8192}), wantItems: 0},
		{name: "the incident, with the level declared: the fallback warns",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {Reasoning: "high"}}, wantItems: 1,
			has: []string{"companion/reviewer", "ergo", "the role's fallback", "16384", "runtime.agent_llm.max_tokens",
				"runtime.agent_llm.model_limits.ergo.max_tokens", "chat.router.bedrock.max_tokens"}},
		{name: "the model's entry raised, the route cap still clamps",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {Reasoning: "high", MaxTokens: 32768}}, wantItems: 1,
			has: []string{"clamped to 16384 by route bedrock"}},
		{name: "entry and route raised: clean",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {Reasoning: "high", MaxTokens: 32768}},
			routeCap: func(string) int { return 32768 }, wantItems: 0},
		// GitHub #1252 (production, 2026-12-23): the fallback had its own
		// 32768 and no declared level, the route cut it to 16384, and the
		// check stayed silent for both reasons.
		{name: "no level declared, the fallback's own entry clamped by the route: warns",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {MaxTokens: 32768}}, wantItems: 1,
			has: []string{"companion/reviewer: ergo the role's fallback", "is set to 32768 output tokens by runtime.agent_llm.model_limits.ergo.max_tokens",
				"clamped to 16384 by route bedrock", "chat.router.bedrock.max_tokens"}},
		{name: "reasoning off, own entry clamped by the route: warns, a model may ignore off",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {Reasoning: "off", MaxTokens: 32768}}, wantItems: 1,
			has: []string{"clamped to 16384 by route bedrock"}},
		{name: "own entry clamped, but not under the floor: not flagged",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {MaxTokens: 131072}},
			routeCap: func(string) int { return 32768 }, wantItems: 0},
		{name: "reasoning off: not flagged",
			swarms: sw(reviewer), limits: map[string]executor.ModelLimit{"ergo": {Reasoning: "off"}}, wantItems: 0},
		{name: "the role's level and maxTokens apply to both models",
			swarms:    sw(registry.SwarmRole{Name: "reviewer", Model: "vllm/default", ModelFallback: "ergo", Reasoning: "low", MaxTokens: 8192}),
			wantItems: 2, has: []string{"the role's maxTokens", "(primary)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := in
			in.limits = tc.limits
			if tc.base != 0 {
				in.base = tc.base
			}
			if tc.routeCap != nil {
				in.routeCap = tc.routeCap
			}
			items, examined := roleOutputCapFindings(tc.swarms, in)
			text := strings.Join(items, "\n")
			if len(items) != tc.wantItems {
				t.Fatalf("items = %d, want %d:\n%s", len(items), tc.wantItems, text)
			}
			if examined != 2 {
				t.Errorf("examined = %d, want 2 (the primary and the fallback)", examined)
			}
			for _, w := range tc.has {
				if !strings.Contains(text, w) {
					t.Errorf("missing %q in:\n%s", w, text)
				}
			}
		})
	}
}

// The message carries its denominator in every state, so "none flagged" is
// distinguishable from "none examined".
func TestRoleOutputCapCheck_Denominator_1074(t *testing.T) {
	c := roleOutputCapCheck(nil, 0, true)
	if c.Status != "OK" || !strings.Contains(c.Message, "0 role models examined") {
		t.Fatalf("empty check = %s %q", c.Status, c.Message)
	}
	c = roleOutputCapCheck([]string{"x"}, 4, true)
	if c.Status != "WARNING" || !strings.Contains(c.Message, "4 role models examined") {
		t.Fatalf("flagged check = %s %q", c.Status, c.Message)
	}
	h := &DoctorHandlers{}
	if got := h.checkRoleOutputCap(); got.Status != "SKIPPED" {
		t.Fatalf("no config dir: status %s, want SKIPPED", got.Status)
	}
}

// A fallback that names the primary is not a second model: it is examined
// once, and never flagged as an unsized fallback.
func TestRoleOutputCapFindings_FallbackSameAsPrimary_1074(t *testing.T) {
	sw := []*registry.Swarm{{ID: "p", Roles: []registry.SwarmRole{{Name: "r", Model: "m", ModelFallback: "m"}}}}
	items, examined := roleOutputCapFindings(sw, roleCapInputs{base: 16384})
	if len(items) != 0 || examined != 1 {
		t.Fatalf("items = %v, examined = %d; want none, 1", items, examined)
	}
}

// Round-2 review: with no chat router wired (a single-provider install) the
// route clamp is not computed, and the message must say so rather than
// report the agent's cap as the final one.
func TestRoleOutputCapCheck_SaysWhenRouteCapsAreNotApplied_1074(t *testing.T) {
	if c := roleOutputCapCheck(nil, 2, false); !strings.Contains(c.Message, "route caps not applied") {
		t.Fatalf("unwired router: message %q does not say the route clamp was skipped", c.Message)
	}
	if c := roleOutputCapCheck(nil, 2, true); strings.Contains(c.Message, "route caps not applied") {
		t.Fatalf("wired router: message %q claims the clamp was skipped", c.Message)
	}
}
