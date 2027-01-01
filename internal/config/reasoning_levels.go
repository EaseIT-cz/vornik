package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// ReasoningLevels is the one list of reasoning levels, lowest first: what a
// role, a model_limits entry, the config assistant and a request may set
// (reasoning-control design, amendment 2026-12-24, GitHub #1259). They are
// Vornik's own names; each provider maps them to its field.
var ReasoningLevels = []string{"off", "low", "medium", "high", "xhigh", "max"}

// ReasoningLevelList is the levels as an error message names them.
func ReasoningLevelList() string { return strings.Join(ReasoningLevels, ", ") }

// ValidReasoningLevel reports whether level is one of ReasoningLevels, or
// empty (unset).
func ValidReasoningLevel(level string) bool {
	return level == "" || slices.Contains(ReasoningLevels, level)
}

// ModelReasoningLevel is a model_limits level as the daemon applies it. "none",
// the wire's spelling, is off. An unknown level is "" and false: it is ignored
// with a warning, not refused, because stopping the daemon over a default is
// out of proportion (design B10, HIGH-3).
func ModelReasoningLevel(level string) (string, bool) {
	if level == "none" {
		return "off", true
	}
	if !ValidReasoningLevel(level) {
		return "", false
	}
	return level, true
}

// validateModelReasoning refuses a negative thinking cap in model_limits, in
// model order so the first error is stable.
func (c *Config) validateModelReasoning() error {
	limits := c.Runtime.AgentLLM.ModelLimits
	models := make([]string, 0, len(limits))
	for m := range limits {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		if n := limits[m].ReasoningBudgetTokens; n < 0 {
			return fmt.Errorf("runtime.agent_llm.model_limits.%s.reasoning_budget_tokens: %d is negative; leave it out for no cap", m, n)
		}
	}
	return nil
}

// ReasoningBudgetWarning says why a thinking cap will not do what it reads as
// doing, or "": replyLimit is the output-token limit it runs under, 0 when
// unknown.
func ReasoningBudgetWarning(level string, budget, replyLimit int) string {
	switch {
	case budget <= 0 || level == "off":
		return ""
	case replyLimit > 0 && budget >= replyLimit:
		return fmt.Sprintf("thinking cap %d is not below the reply limit %d: thinking can use the whole reply and leave no answer", budget, replyLimit)
	case level == "":
		return fmt.Sprintf("thinking cap %d has no reasoning level beside it: a cap does not turn thinking on, so a model that is off by default stays off", budget)
	}
	return ""
}
