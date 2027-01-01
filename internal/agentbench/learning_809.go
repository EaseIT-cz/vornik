package agentbench

// GitHub #809 (agent-benchmark design, Amendment 2026-11-18 (#809), change 1):
// the learning study's arms differ only in three config switches. They are
// read into the learning axis and left out of the config hash, so the four
// arms share one config_sha256 and any other config difference still refuses.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Learning is the arm's learning axis: which self-learning features ran.
// The zero value is the model alone, and adds no pair to the key.
type Learning struct {
	Instincts       bool `json:"instincts,omitempty"`
	BlackboxTrigger bool `json:"blackboxTrigger,omitempty"`
	Auto            bool `json:"auto,omitempty"`
}

// String is the axis value: "" when every switch is off.
func (l Learning) String() string {
	if l == (Learning{}) {
		return ""
	}
	onOff := func(b bool, on string) string {
		if b {
			return on
		}
		return "off"
	}
	return "instincts=" + onOff(l.Instincts, "on") +
		",blackbox=" + onOff(l.BlackboxTrigger, "bench-trigger") +
		",auto=" + onOff(l.Auto, "on")
}

// learningSwitches are the config paths the learning axis carries. Only
// these are removed from the hash; every tuning value stays in it.
var learningSwitches = [][]string{
	{"instinct", "enabled"},
	{"bench", "learning", "trigger", "enabled"},
	{"bench", "learning", "auto"},
}

// servingPaths are the config paths that say which provider path serves the
// model (GitHub #1004, agent-quality benchmark design §12.47): they leave
// config_sha256 for serving_sha256, which belongs to the models axis. The
// list is positive, so a difference anywhere else still refuses.
var servingPaths = [][]string{
	{"chat", "provider"},
	{"chat", "cli_binary"},
	{"chat", "endpoint"},
	{"chat", "api_key"},
	{"chat", "model"},
	{"chat", "router"},
	{"runtime", "agent_llm", "endpoint"},
	{"runtime", "agent_llm", "api_key"},
	{"runtime", "agent_llm", "model"},
	{"runtime", "agent_llm", "tiers"},
	{"runtime", "agent_llm", "model_limits"},
}

// ServingLimits is the agent model's model_limits entry, recorded in the
// manifest so a model comparison shows each arm's limits (§12.47 item 3).
type ServingLimits struct {
	Model       string `json:"model"`
	ContextSize int    `json:"contextSize,omitempty"`
	MaxTokens   int    `json:"maxTokens,omitempty"`
	Reasoning   string `json:"reasoning,omitempty"`
	// ReasoningBudgetTokens is the model's thinking cap (GitHub #1259).
	ReasoningBudgetTokens int `json:"reasoningBudgetTokens,omitempty"`
	// HasEntry is false when the config has no model_limits entry for the
	// model, so a missing entry does not read as chosen defaults.
	HasEntry bool `json:"hasEntry,omitempty"`
}

// ConfigIdentity is what a daemon config contributes to an arm.
type ConfigIdentity struct {
	ConfigSHA256  string
	ServingSHA256 string
	Learning      Learning
	ServingLimits *ServingLimits
}

// ArmConfigIdentity reads a daemon config file: the SHA-256 of its canonical
// form (keys sorted, comments dropped) without the learning switches and the
// serving layer, the SHA-256 of the serving layer, the learning axis the
// switches set, and the agent model's limits.
func ArmConfigIdentity(raw []byte) (ConfigIdentity, error) {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return ConfigIdentity{}, fmt.Errorf("parse daemon config: %w", err)
	}
	tree, err := stringKeyed(doc)
	if err != nil {
		return ConfigIdentity{}, err
	}
	var id ConfigIdentity
	for i, path := range learningSwitches {
		on := popBool(tree, path)
		switch i {
		case 0:
			id.Learning.Instincts = on
		case 1:
			id.Learning.BlackboxTrigger = on
		case 2:
			id.Learning.Auto = on
		}
	}
	serving := map[string]any{}
	for _, path := range servingPaths {
		if v, ok := popValue(tree, path); ok {
			serving[strings.Join(path, ".")] = v
		}
	}
	id.ServingLimits = agentModelLimits(serving)
	if id.ConfigSHA256, err = canonicalSHA256(tree); err != nil {
		return ConfigIdentity{}, err
	}
	if id.ServingSHA256, err = canonicalSHA256(serving); err != nil {
		return ConfigIdentity{}, err
	}
	return id, nil
}

func canonicalSHA256(v any) (string, error) {
	canon, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:]), nil
}

// popValue removes the value at path, if present.
func popValue(tree any, path []string) (any, bool) {
	m, ok := tree.(map[string]any)
	if !ok {
		return nil, false
	}
	if len(path) == 1 {
		v, present := m[path[0]]
		delete(m, path[0])
		return v, present
	}
	return popValue(m[path[0]], path[1:])
}

// agentModelLimits reads runtime.agent_llm.model_limits[model] from the
// removed serving layer.
func agentModelLimits(serving map[string]any) *ServingLimits {
	model, _ := serving["runtime.agent_llm.model"].(string)
	if model == "" {
		return nil
	}
	out := &ServingLimits{Model: model}
	limits, _ := serving["runtime.agent_llm.model_limits"].(map[string]any)
	entry, ok := limits[model].(map[string]any)
	out.HasEntry = ok
	out.ContextSize = intOf(entry["context_size"])
	out.MaxTokens = intOf(entry["max_tokens"])
	out.Reasoning, _ = entry["reasoning"].(string)
	out.ReasoningBudgetTokens = intOf(entry["reasoning_budget_tokens"])
	return out
}

func intOf(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

// stringKeyed turns the YAML tree into maps with string keys, which
// encoding/json can marshal.
func stringKeyed(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			n, err := stringKeyed(c)
			if err != nil {
				return nil, err
			}
			t[k] = n
		}
		return t, nil
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, c := range t {
			n, err := stringKeyed(c)
			if err != nil {
				return nil, err
			}
			out[fmt.Sprint(k)] = n
		}
		return out, nil
	case []any:
		for i, c := range t {
			n, err := stringKeyed(c)
			if err != nil {
				return nil, err
			}
			t[i] = n
		}
		return t, nil
	}
	return v, nil
}

// popBool removes the value at path and reports whether it was true.
func popBool(tree any, path []string) bool {
	m, ok := tree.(map[string]any)
	if !ok {
		return false
	}
	if len(path) == 1 {
		v, present := m[path[0]]
		delete(m, path[0])
		b, _ := v.(bool)
		return present && b
	}
	return popBool(m[path[0]], path[1:])
}

// learningPair is the key's learning pair, or nil for an all-off arm.
func (a ArmFields) learningPair() []string {
	if v := a.Learning.String(); v != "" {
		return []string{"learning", v}
	}
	return nil
}
