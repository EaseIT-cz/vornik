package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"vornik.io/vornik/internal/config"
)

// ReasoningSupport is what a sub-provider kind does with a requested
// reasoning level (reasoning control design B4, GitHub #869).
type ReasoningSupport string

const (
	// ReasoningSent means the route honours the level in its own field; for
	// off that can be sending nothing (Claude: no thinking block).
	ReasoningSent ReasoningSupport = "sent"
	// ReasoningApproximated means a nearer level than asked is sent.
	ReasoningApproximated ReasoningSupport = "approximated"
	// ReasoningUnsupported means the kind sends nothing for the level.
	ReasoningUnsupported ReasoningSupport = "unsupported"
	// ReasoningRefused means the model refused the level and every lower one,
	// and the call was sent without a level. A runtime answer, never a table
	// entry.
	ReasoningRefused ReasoningSupport = "refused"
)

// allLevels maps every level to one answer.
func allLevels(s ReasoningSupport) map[string]ReasoningSupport {
	m := map[string]ReasoningSupport{}
	for _, level := range config.ReasoningLevels {
		m[level] = s
	}
	return m
}

// sentExcept is sent for every level but the named ones, which are
// approximated.
func sentExcept(levels ...string) map[string]ReasoningSupport {
	m := allLevels(ReasoningSent)
	for _, level := range levels {
		m[level] = ReasoningApproximated
	}
	return m
}

// reasoningRow is what one kind does with each level, and with a thinking cap
// (GitHub #1259).
type reasoningRow struct {
	levels map[string]ReasoningSupport
	budget ReasoningSupport
}

// reasoningTable is the one declaration of what each sub-provider kind does
// with each level and the cap. A kind that is not here cannot be registered
// (SubProviders.Add), so a provider added later must declare its mapping.
//
// It states what the code sends. "sent" does not promise that the model tells
// the level from its neighbours: a model may treat them as the same. A level a
// model refuses is sent lower at run time (reasoning_stepdown.go), which is
// counted as approximated.
var reasoningTable = map[string]reasoningRow{
	// OpenAI-compatible routes write reasoning_effort ("none" for off). The
	// cap is llama.cpp's reasoning_budget_tokens: self-hosted servers only.
	"http":         {allLevels(ReasoningSent), ReasoningSent},
	"openrouter":   {allLevels(ReasoningSent), ReasoningUnsupported},
	"ollama_cloud": {allLevels(ReasoningSent), ReasoningUnsupported},
	// Google's page lists nothing above high; higher levels are sent as high.
	"vertex": {sentExcept(ReasoningEffortXHigh, ReasoningEffortMax), ReasoningUnsupported},
	// Bedrock writes reasoning_effort in AdditionalModelRequestFields. A cap
	// has no field that is the same for every model family.
	"bedrock": {allLevels(ReasoningSent), ReasoningUnsupported},
	// The Claude subscription: a thinking budget on the models that take one,
	// output_config.effort on the rest (claudeTakesBudget). off is no thinking
	// on the first and the lowest effort on Claude 4.7 and later, most of which
	// always think. The cap lowers the budget; the rest have none.
	"claude-subscription": {sentExcept(ReasoningEffortOff), ReasoningApproximated},
	// An Anthropic API key: output_config.effort, off as low, because most
	// current Claude models always think. A model that takes fewer levels is
	// sent its highest, or none (claudeEffort); that is not counted. No
	// thinking budget is ever sent, so a cap has nothing to lower.
	"anthropic": {sentExcept(ReasoningEffortOff), ReasoningUnsupported},
	// Codex and the Claude CLI have no "off": their lowest effort is sent.
	"codex-subscription": {sentExcept(ReasoningEffortOff), ReasoningUnsupported},
	"claude-cli":         {sentExcept(ReasoningEffortOff), ReasoningUnsupported},
	// codex-cli ignores the effort flag (design A2).
	"codex-cli": {allLevels(ReasoningUnsupported), ReasoningUnsupported},
}

// reasoningKind is the table row of kind: a named endpoint is an http one
// (GitHub #819).
func reasoningKind(kind string) string {
	if _, named := config.NamedEndpointKind(kind); named {
		return "http"
	}
	return kind
}

// ReasoningSupportFor reports what kind does with level, and false when the
// kind or the level is not declared.
func ReasoningSupportFor(kind, level string) (ReasoningSupport, bool) {
	s, ok := reasoningTable[reasoningKind(kind)].levels[level]
	return s, ok
}

// ReasoningBudgetSupportFor reports what kind does with a thinking cap, and
// false when the kind is not declared.
func ReasoningBudgetSupportFor(kind string) (ReasoningSupport, bool) {
	row, ok := reasoningTable[reasoningKind(kind)]
	return row.budget, ok
}

// SubProviders is the router's set of sub-providers by kind. Its map is
// unexported, so a provider is registered only through Add, which refuses a
// kind the reasoning table does not declare.
type SubProviders struct {
	m map[string]Provider
}

// NewSubProviders returns an empty set.
func NewSubProviders() *SubProviders {
	return &SubProviders{m: map[string]Provider{}}
}

// Add registers p under kind, refusing a kind with no reasoning-table entry:
// every provider states how it maps the reasoning levels before it can serve.
// recipient (KindRecipient) is stamped on the leaf provider at or beneath p,
// so every call it serves names who received the prompt (GDPR design §4.24).
func (s *SubProviders) Add(kind string, p Provider, recipient string) error {
	if _, ok := reasoningTable[reasoningKind(kind)]; !ok {
		return fmt.Errorf("chat: sub-provider kind %q has no reasoning-table entry (internal/chat/reasoning_table.go); declare how it maps %s and a thinking cap, or that it cannot", kind, config.ReasoningLevelList())
	}
	stampRecipient(p, recipient)
	s.m[kind] = p
	return nil
}

// Map returns a copy of the registered providers, so writing to it cannot
// register one.
func (s *SubProviders) Map() map[string]Provider {
	return maps.Clone(s.m)
}

// Per-route mappings of a request's level (design B4). Each returns the
// route's own construction-time value when the request carries no level, so
// a request without one is sent as before, and a request level overrides it.

// codexEffort is the Responses reasoning.effort for codex-subscription. Codex
// has no off, so off sends its lowest effort.
func codexEffort(ctx context.Context, route string) string {
	return lowestForOff(ReasoningEffortFromContext(ctx), route)
}

// cliEffort is CLAUDE_CODE_EFFORT_LEVEL for the Claude CLI, mapped the same
// way as Codex's effort.
func cliEffort(ctx context.Context, route string) string {
	return lowestForOff(ReasoningEffortFromContext(ctx), route)
}

func lowestForOff(level, route string) string {
	switch level {
	case "":
		return route
	case ReasoningEffortOff:
		return ReasoningEffortLow
	default:
		return level
	}
}

// Which Claude models take what (Anthropic's effort and extended-thinking
// pages, read 2026-12-24). Claude 4.7 and later take every effort level and
// answer 400 to a thinking budget, and a model not named here is taken for one
// of those. Prefixes, because an id can carry a date.
var (
	claudeNoEffort      = []string{"claude-haiku-4-5", "claude-sonnet-4-5", "claude-opus-4-1", "claude-opus-4-0", "claude-opus-4-20", "claude-sonnet-4-0", "claude-sonnet-4-20", "claude-3"}
	claudeEffortToHigh  = []string{"claude-opus-4-5"}
	claudeEffortNoXHigh = []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-mythos-preview"}
	// These take adaptive thinking and do not think without it; later models
	// think when the field is absent (Anthropic's thinking configuration page).
	claudeThinksWhenAsked = []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-opus-4-7", "claude-opus-4-8"}
)

func hasAnyPrefix(s string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

// claudeEffort is output_config.effort for a level on model: off as low, a
// level the model lacks as its highest below, "" when it takes no effort.
func claudeEffort(model, level string) string {
	level = lowestForOff(level, "")
	switch {
	case hasAnyPrefix(model, claudeNoEffort):
		return ""
	case hasAnyPrefix(model, claudeEffortToHigh) && (level == ReasoningEffortXHigh || level == ReasoningEffortMax),
		hasAnyPrefix(model, claudeEffortNoXHigh) && level == ReasoningEffortXHigh:
		return ReasoningEffortHigh
	}
	return level
}

// claudeTakesBudget reports whether model accepts a thinking budget.
func claudeTakesBudget(model string) bool {
	return hasAnyPrefix(model, claudeNoEffort) || hasAnyPrefix(model, claudeEffortToHigh) || hasAnyPrefix(model, claudeEffortNoXHigh)
}

// claudeForcedTool are the models after 4.6 that take a forced tool, by whole
// name: claude-opus-5 does, claude-opus-5-5 does not (Anthropic, "Define
// tools", Forcing tool use, read 2026-12-24).
var claudeForcedTool = []string{"claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5", "claude-fable-5", "claude-mythos-5"}

// claudeTakesForcedTool reports whether model accepts tool_choice on one tool.
// False for a model not named here: every model takes an offered tool, and the
// newest refuse a forced one.
func claudeTakesForcedTool(model string) bool {
	return claudeTakesBudget(model) || slices.ContainsFunc(claudeForcedTool, func(m string) bool {
		return model == m || strings.HasPrefix(model, m+"-20") // a dated id
	})
}

// claudeBudgetForLevel is the Anthropic thinking budget for a level: 0 for
// off (no thinking block), else 1024 / 4096 / 16384 / 32768, lowered to the
// thinking cap (0 = none) and to half of maxTokens, because Anthropic requires
// budget_tokens below max_tokens. 0 when that leaves less than 1024, the
// smallest it takes. xhigh and max are the same budget: Anthropic advises
// against larger ones on a request that is not batched.
func claudeBudgetForLevel(level string, maxTokens, capTokens int) int {
	budget := min(map[string]int{
		ReasoningEffortLow: 1024, ReasoningEffortMedium: 4096, ReasoningEffortHigh: 16384,
		ReasoningEffortXHigh: 32768, ReasoningEffortMax: 32768,
	}[level], maxTokens/2)
	return capClaudeBudget(budget, capTokens)
}

// capClaudeBudget lowers a budget to the cap, 0 when under Anthropic's 1024.
func capClaudeBudget(budget, capTokens int) int {
	if capTokens > 0 {
		budget = min(budget, capTokens)
	}
	if budget < 1024 {
		return 0
	}
	return budget
}

func reasoningRefusalKey(endpoint, model string) string { return endpoint + "|" + model }

// reasoningOffAsLow remembers, per endpoint and model, that the model
// refused the value "none", so off is sent as "low" (design B17). It lasts
// until restart.
var reasoningOffAsLow sync.Map

func reasoningOffAsLowFor(endpoint, model string) bool {
	_, ok := reasoningOffAsLow.Load(reasoningRefusalKey(endpoint, model))
	return ok
}

// rememberReasoningOffAsLow records it and reports whether it is new, so
// the caller warns once.
func rememberReasoningOffAsLow(endpoint, model string) bool {
	_, loaded := reasoningOffAsLow.LoadOrStore(reasoningRefusalKey(endpoint, model), true)
	return !loaded
}

// refusesField reports whether err has one of the statuses and names field.
func refusesField(err error, field string, statuses ...int) bool {
	var ge *GatewayError
	return errors.As(err, &ge) && slices.Contains(statuses, ge.Status) && ge.asRefusal().names(field)
}

// maxErrorBody is how much of an error body is read for what it refuses.
const maxErrorBody = 64 << 10

// refusal is what a provider's error says: error.param, "" without one, and
// the whole text. It is read from the full body, because GatewayError.Body is
// cut for the log, and cut JSON has no param.
type refusal struct{ param, text string }

func readRefusal(body string) refusal {
	var b struct {
		Error struct {
			Param string `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &b) != nil {
		b.Error.Param = ""
	}
	return refusal{param: b.Error.Param, text: body[:min(len(body), maxErrorBody)]}
}

// asRefusal is the error's refusal, from its message and body when it was
// built without one.
func (g *GatewayError) asRefusal() refusal {
	if g.refusal.text != "" {
		return g.refusal
	}
	return refusal{param: readRefusal(g.Body).param, text: g.Message + " " + g.Body}
}

// names reports whether the refusal is about one of fields: error.param alone
// when it is given, else the text, for providers that send text alone.
func (r refusal) names(fields ...string) bool {
	if r.param != "" {
		return slices.Contains(fields, r.param)
	}
	text := strings.ToLower(r.text)
	return slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(text, f) })
}
