package agentbench

import (
	"strings"
	"testing"
)

// GitHub #1004 finding 11 (agent-quality benchmark design §12.47): the
// serving layer leaves config_sha256 for serving_sha256, which belongs to the
// models axis, so a model comparison passes compare and nothing else does.

const cfgA1004 = `
chat:
  provider: router
  model: model-a
  timeout: 60s
  max_tool_iterations: 10
  system_prompt: be brief
  model_capabilities:
    vision-model: [text]
  router:
    default: http
    model_fallbacks:
      model-a: model-a-twin
    http:
      endpoint: https://serving-a.example/v1
      api_key: ${KEY_A}
      model: model-a
runtime:
  agent_llm:
    endpoint: https://serving-a.example/v1
    api_key: ${KEY_A}
    model: model-a
    context_size: 65536
    timeout: 5m
    model_limits:
      model-a:
        context_size: 131072
        max_tokens: 8192
        reasoning: low
        reasoning_budget_tokens: 2048
instinct:
  enabled: false
`

func identity1004(t *testing.T, cfg string) ConfigIdentity {
	t.Helper()
	id, err := ArmConfigIdentity([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestServingLeavesTheConfigHash1004(t *testing.T) {
	a := identity1004(t, cfgA1004)
	if a.ConfigSHA256 == "" || a.ServingSHA256 == "" {
		t.Fatalf("empty hashes: %+v", a)
	}
	// Another model, served from another endpoint, with its own limits.
	b := identity1004(t, strings.NewReplacer(
		"model-a-twin", "model-b-twin", "model-a", "model-b",
		"serving-a.example", "serving-b.example", "KEY_A", "KEY_B",
		"131072", "32768", "reasoning: low", "reasoning: high").Replace(cfgA1004))
	if a.ConfigSHA256 != b.ConfigSHA256 {
		t.Fatal("a change confined to the serving layer changed config_sha256")
	}
	if a.ServingSHA256 == b.ServingSHA256 {
		t.Fatal("a serving change left serving_sha256 unchanged")
	}
	// A chat behaviour setting, a capability declaration, or an agent_llm
	// setting outside serving changes config_sha256 (fail closed).
	for name, edit := range map[string][2]string{
		"max_tool_iterations": {"max_tool_iterations: 10", "max_tool_iterations: 20"},
		"system_prompt":       {"system_prompt: be brief", "system_prompt: be thorough"},
		"model_capabilities":  {"vision-model: [text]", "vision-model: [text, vision]"},
		"agent context_size":  {"context_size: 65536", "context_size: 32768"},
		"unlisted model key":  {"instinct:\n  enabled: false", "instinct:\n  enabled: false\nnarration:\n  model: model-z"},
	} {
		c := identity1004(t, strings.Replace(cfgA1004, edit[0], edit[1], 1))
		if c.ConfigSHA256 == a.ConfigSHA256 {
			t.Errorf("%s: a non-serving change left config_sha256 unchanged", name)
		}
	}
	// The learning switch still leaves both hashes alone.
	l := identity1004(t, strings.Replace(cfgA1004, "instinct:\n  enabled: false", "instinct:\n  enabled: true", 1))
	if l.ConfigSHA256 != a.ConfigSHA256 || l.ServingSHA256 != a.ServingSHA256 || !l.Learning.Instincts {
		t.Fatalf("learning switch: %+v", l)
	}
	// An empty serving layer still yields a hash.
	if e := identity1004(t, "instinct:\n  enabled: false\n"); e.ServingSHA256 == "" {
		t.Fatal("an empty serving layer gave no serving_sha256")
	}
}

func TestServingLimitsRecordTheAgentModel1004(t *testing.T) {
	a := identity1004(t, cfgA1004)
	want := ServingLimits{Model: "model-a", ContextSize: 131072, MaxTokens: 8192, Reasoning: "low", ReasoningBudgetTokens: 2048, HasEntry: true}
	if a.ServingLimits == nil || *a.ServingLimits != want {
		t.Fatalf("serving limits %+v, want %+v", a.ServingLimits, want)
	}
}

func arm1004(models map[string]string, cfg, serving, version string) ArmFields {
	return ArmFields{HarnessVersion: version, Name: "a", BinarySHA256: "bin", ConfigSHA256: cfg,
		ServingSHA256: serving, Models: models, AgentImages: map[string]string{"coder": "img"},
		ContextPolicy: "p", TaskSetSHA256: "set", TierPolicySHA256: "tier", Probes: []string{"x"}}
}

func TestModelsAxisCarriesServing1004(t *testing.T) {
	a := arm1004(map[string]string{"coder": "model-a"}, "cfg", "serve-a", HarnessVersion)
	b := arm1004(map[string]string{"coder": "model-b"}, "cfg", "serve-b", HarnessVersion)
	if err := CheckComparableExcept(a, b, []string{"models"}); err != nil {
		t.Fatalf("a models comparison differing in model and serving: %v", err)
	}
	sameModel := arm1004(map[string]string{"coder": "model-a"}, "cfg", "serve-b", HarnessVersion)
	if err := CheckComparableExcept(a, sameModel, []string{"probes"}); err == nil || !strings.Contains(err.Error(), "models") {
		t.Fatalf("a serving change under another declaration must refuse on models: %v", err)
	}
	other := arm1004(map[string]string{"coder": "model-b"}, "cfg-2", "serve-b", HarnessVersion)
	if err := CheckComparableExcept(a, other, []string{"models"}); err == nil || !strings.Contains(err.Error(), "config_sha256") {
		t.Fatalf("a models comparison must still refuse a config difference: %v", err)
	}
	// Batches of one arm must agree on serving.
	if err := CheckMergeable(a, sameModel); err == nil {
		t.Fatal("two batches of one arm with different serving merged")
	}
}

func TestOldJournalsKeepTheirKeys1004(t *testing.T) {
	// A harness-13 arm has no serving hash: its models value, and so its
	// key, is what it was before this change.
	old := arm1004(map[string]string{"coder": "model-a"}, "cfg", "", "13")
	pairs := pairMap(old.fieldPairs())
	if v := axisValue(pairs, "models"); strings.Contains(v, "serving") {
		t.Fatalf("a harness-13 arm's models value changed: %q", v)
	}
	if old.Partial() {
		t.Fatal("a complete harness-13 arm became partial")
	}
	if !arm1004(map[string]string{"coder": "model-a"}, "cfg", "", HarnessVersion).Partial() {
		t.Fatal("a harness-14 arm without a serving hash must be partial")
	}
	if HarnessVersion != "14" {
		t.Fatalf("harness version %s, want 14", HarnessVersion)
	}
}

// The #1004 case, the acceptance test: two daemons whose configs differ in
// model, endpoint and limits pass a models comparison; add a chat behaviour
// difference and it refuses.
func TestTwoDaemonModelComparison1004(t *testing.T) {
	armFrom := func(cfg, model string) ArmFields {
		id := identity1004(t, cfg)
		a := arm1004(map[string]string{"coder": model}, id.ConfigSHA256, id.ServingSHA256, HarnessVersion)
		a.Learning = id.Learning
		return a
	}
	cfgB := strings.NewReplacer("model-a-twin", "model-b-twin", "model-a", "model-b",
		"serving-a.example", "serving-b.example", "131072", "32768").Replace(cfgA1004)
	a, b := armFrom(cfgA1004, "model-a"), armFrom(cfgB, "model-b")
	if err := CheckComparableExcept(a, b, []string{"models"}); err != nil {
		t.Fatalf("two daemons differing only in serving: %v", err)
	}
	c := armFrom(strings.Replace(cfgB, "max_tool_iterations: 10", "max_tool_iterations: 30", 1), "model-b")
	if err := CheckComparableExcept(a, c, []string{"models"}); err == nil || !strings.Contains(err.Error(), "config_sha256") {
		t.Fatalf("a chat behaviour difference must refuse: %v", err)
	}
}

// Review f67d F1, F3: a block of an unexpected shape stays in config_sha256
// (popValue removes only a leaf it reached through maps), and a value shared
// through a YAML alias is not removed from its anchor.
func TestServingSplitOnOddYAMLShapes1004(t *testing.T) {
	for name, pair := range map[string][2]string{
		"scalar agent_llm": {"runtime:\n  agent_llm: model-a\n", "runtime:\n  agent_llm: model-b\n"},
		"null chat":        {"chat: null\nother: 1\n", "chat: null\nother: 2\n"},
		"scalar chat":      {"chat: 5\n", "chat: 6\n"},
		"scalar runtime":   {"runtime: x\n", "runtime: y\n"},
	} {
		a, b := identity1004(t, pair[0]), identity1004(t, pair[1])
		if a.ConfigSHA256 == b.ConfigSHA256 {
			t.Errorf("%s: two different configs share config_sha256", name)
		}
	}
	// The anchor lives outside serving; an alias under chat.model is popped,
	// and the anchored copy stays in the config hash.
	anchored := "defaults: &m\n  name: model-a\nchat:\n  model: *m\n"
	other := "defaults: &m\n  name: model-b\nchat:\n  model: *m\n"
	if identity1004(t, anchored).ConfigSHA256 == identity1004(t, other).ConfigSHA256 {
		t.Fatal("popping an alias removed its anchor from config_sha256")
	}
	if !harnessAtLeast("14-rc1", 14) || harnessAtLeast("13", 14) {
		t.Fatal("harnessAtLeast: a non-numeric version must count as new, 13 as old")
	}
}
