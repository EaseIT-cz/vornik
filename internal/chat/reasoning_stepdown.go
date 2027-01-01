package chat

// What a model refused, and what is sent instead (reasoning-control design,
// amendment 2026-12-24, GitHub #1259). A model may take some levels and
// refuse others: a refused level is sent one lower, down to low, then the
// field is left out. A refusal counts against the level sent and no other.
// Before GitHub #1452 a memory that the model takes no level at all let one
// caller's refused off drop every other caller's level. A server may not know
// the thinking cap: it is left out.
// Each answer is remembered per endpoint and model until restart, so it costs
// one retried call, not one per request, and no call fails over reasoning.

import (
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
)

// refusedReasoningLevels holds endpoint|model|level.
var refusedReasoningLevels sync.Map

// reasoningBudgetRefusals holds endpoint|model.
var reasoningBudgetRefusals sync.Map

func refusedLevelKey(endpoint, model, level string) string {
	return reasoningRefusalKey(endpoint, model) + "|" + level
}

// nextLowerLevel is the level under level, or "" under low: off is a choice,
// never a fallback.
func nextLowerLevel(level string) string {
	if i := slices.Index(config.ReasoningLevels, level); i > 1 {
		return config.ReasoningLevels[i-1]
	}
	return ""
}

// reasoningLevelToSend is the level this model gets for the requested one,
// after what it refused before; "" leaves the field out.
func reasoningLevelToSend(endpoint, model, level string) string {
	if level == ReasoningEffortOff && reasoningOffAsLowFor(endpoint, model) {
		level = ReasoningEffortLow
	}
	for level != "" {
		if _, refused := refusedReasoningLevels.Load(refusedLevelKey(endpoint, model, level)); !refused {
			return level
		}
		level = nextLowerLevel(level)
	}
	return ""
}

// learnReasoningRefusal reads a refusal of a request that carried level, and
// reports whether it was about reasoning, so the caller sends the request
// again with what reasoningLevelToSend now answers.
//
// A text that quotes the level, or only names the field, refuses that level.
// When it only names the field at xhigh or max, it refuses both, because most
// models that lack one lack both.
//
// level must be the level the request carried, not the one the caller asked
// for: a caller's retries end because each true answer removes that level.
func learnReasoningRefusal(log zerolog.Logger, endpoint, model, level string, said refusal) bool {
	if level == "" {
		return false
	}
	refused := []string{level}
	switch {
	case level != ReasoningEffortOff && quotesRefusedLevel(said, level):
	case !said.names(reasoningEffortFields...):
		return false
	case level == ReasoningEffortXHigh || level == ReasoningEffortMax:
		refused = []string{ReasoningEffortXHigh, ReasoningEffortMax}
	}
	var dropped []string
	for _, l := range refused {
		if _, known := refusedReasoningLevels.LoadOrStore(refusedLevelKey(endpoint, model, l), true); !known {
			dropped = append(dropped, l)
		}
	}
	for _, l := range dropped {
		instead := reasoningLevelToSend(endpoint, model, l)
		if instead == "" {
			instead = "no level" // the model then thinks as much as it does by default
		}
		log.Warn().Str("model", model).Str("reasoning", l).Str("sent_instead", instead).
			Str("refusal", truncateLogString(said.text, 512)).
			Msg("the model refused this reasoning level; calls that ask for it are sent the level in sent_instead until restart. Set a level the model takes")
	}
	return true
}

// reasoningEffortFields are the names a provider gives the level's field.
var reasoningEffortFields = []string{"reasoning_effort", "reasoning.effort"}

// quotesRefusedLevel reports whether a refusal quotes level as a value it
// does not take. The word alone is not enough: a tool's schema or an image's
// detail can be "high" too, and a level lowered by mistake is lowered for
// every caller until restart. So error.param, when given, must name the
// field; without it the text must speak of reasoning or effort, or be the
// sentence Bedrock answers (B17), which names nothing.
func quotesRefusedLevel(said refusal, level string) bool {
	if said.param != "" && !said.names(reasoningEffortFields...) {
		return false
	}
	text := strings.ToLower(strings.ReplaceAll(said.text, `\"`, `"`))
	if !strings.Contains(text, `"`+level+`"`) && !strings.Contains(text, "'"+level+"'") {
		return false
	}
	return strings.Contains(text, "reasoning") || strings.Contains(text, "effort") ||
		strings.Contains(text, "unsupported value: '"+level+"' is not supported with this model.")
}

// applyReasoning writes the request's level and cap on req, always from what
// the caller asked for and what this model refused, never from a value
// already on req.
func (c *Client) applyReasoning(req *ChatRequest, level string, budget int) {
	if c.reasoningCeiling != "" && slices.Index(config.ReasoningLevels, level) > slices.Index(config.ReasoningLevels, c.reasoningCeiling) {
		level = c.reasoningCeiling
	}
	req.ReasoningEffort = reasoningLevelToSend(c.endpoint, c.model, level)
	if req.ReasoningEffort == ReasoningEffortOff {
		req.ReasoningEffort = "none" // the wire's spelling
	}
	req.ReasoningBudgetTokens = budget
	if _, refused := reasoningBudgetRefusals.Load(reasoningRefusalKey(c.endpoint, c.model)); refused || c.noReasoningBudget {
		req.ReasoningBudgetTokens = 0
	}
}

// learnReasoning reads err as a refusal of what req carried and reports
// whether to send it again after applyReasoning. Each true answer removes or
// lowers something req carried, so a caller's retries end.
func (c *Client) learnReasoning(req ChatRequest, err error) bool {
	var ge *GatewayError
	if !errors.As(err, &ge) {
		return false
	}
	if req.ReasoningBudgetTokens > 0 && refusesField(ge, "reasoning_budget_tokens", 400, 422) {
		if _, known := reasoningBudgetRefusals.LoadOrStore(reasoningRefusalKey(c.endpoint, c.model), true); !known {
			c.logger.Warn().Str("model", c.model).
				Msg("the server refused reasoning_budget_tokens; retrying without the thinking cap, and not sending it for this model again until restart. Remove the cap, or lower the reasoning level instead")
		}
		return true
	}
	level := req.ReasoningEffort
	if level == "none" {
		level = ReasoningEffortOff
	}
	return ge.Status == 400 &&
		learnReasoningRefusal(c.logger, c.endpoint, c.model, level, ge.asRefusal())
}

// reasoningApplied is what the counter records for a request.
func reasoningApplied(requested, sent string) ReasoningSupport {
	switch {
	case sent == "":
		return ReasoningRefused
	case sent == requested, sent == "none" && requested == ReasoningEffortOff:
		return ReasoningSent
	}
	return ReasoningApproximated
}
