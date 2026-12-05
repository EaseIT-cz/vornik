package chat

// GitHub #1015 (reasoning control design, amendment 2026-12-04): a chat
// template that refuses a reasoning level, learned from its refusal. A
// Qwen-style template on a llama.cpp server whose default is
// enable_thinking=false answers 500 "Conflicting thinking settings:
// enable_thinking=false with reasoning_effort=low" when a level other than off
// arrives without the template's variable. The client recognises that
// refusal, records the variable per endpoint and model (until restart, as B12
// and B17 do for their refusals), and retries once with it; later calls send
// it from the start.

import (
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ReasoningLearned means the model's template refused the level, the client
// learned the template variable from the refusal, and the call was retried
// with it. A runtime answer, never a table entry.
const ReasoningLearned ReasoningSupport = "learned"

var (
	conflictPhrase     = "conflicting thinking settings:"
	conflictAssignment = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]{0,39})=`)
)

// templateVariableConflict reports the template variable a 400 or 500 names
// in a "Conflicting thinking settings:" refusal: of the names assigned after
// the phrase, the one that is not reasoning_effort, whatever order the server
// writes them in. None, or two, is not recognised.
func templateVariableConflict(err error) (string, bool) {
	var ge *GatewayError
	if !errors.As(err, &ge) || (ge.Status != 400 && ge.Status != 500) {
		return "", false
	}
	for _, text := range []string{ge.Message, ge.Body} {
		lower := strings.ToLower(text)
		i := strings.Index(lower, conflictPhrase)
		if i < 0 {
			continue
		}
		var found string
		for _, m := range conflictAssignment.FindAllStringSubmatch(text[i+len(conflictPhrase):], 4) {
			name := m[1]
			if name == "reasoning_effort" || name == found {
				continue
			}
			if found != "" {
				return "", false // two template variables: not recognised
			}
			found = name
		}
		return found, found != ""
	}
	return "", false
}

// learnedTemplateVars maps endpoint and model to the variable learned from a
// refusal, with the model and when it was learned (the doctor reads them,
// GitHub #1014).
var learnedTemplateVars sync.Map

type learnedVar struct {
	model, variable string
	at              time.Time
}

func learnedTemplateVar(endpoint, model string) string {
	v, _ := learnedTemplateVars.Load(reasoningRefusalKey(endpoint, model))
	lv, _ := v.(learnedVar)
	return lv.variable
}

// rememberLearnedTemplateVar records the variable and reports whether it is
// new, so the caller warns once.
func rememberLearnedTemplateVar(endpoint, model, variable string) bool {
	_, loaded := learnedTemplateVars.LoadOrStore(reasoningRefusalKey(endpoint, model),
		learnedVar{model: model, variable: variable, at: time.Now()})
	return !loaded
}

// LearnedTemplateVariable is one model's learned template variable, for the
// doctor: the earliest learned, and how many other variables other endpoints
// learned for the same model. Never the endpoint, which can name an internal
// host.
type LearnedTemplateVariable struct {
	Model, Variable string
	Others          int
}

// LearnedTemplateVariables returns one entry per model, sorted by model.
func LearnedTemplateVariables() []LearnedTemplateVariable {
	byModel := map[string][]learnedVar{}
	learnedTemplateVars.Range(func(_, v any) bool {
		if lv, ok := v.(learnedVar); ok {
			byModel[lv.model] = append(byModel[lv.model], lv)
		}
		return true
	})
	out := make([]LearnedTemplateVariable, 0, len(byModel))
	for model, vs := range byModel {
		sort.Slice(vs, func(i, j int) bool { return vs[i].at.Before(vs[j].at) })
		others := map[string]bool{}
		for _, v := range vs[1:] {
			if v.variable != vs[0].variable {
				others[v.variable] = true
			}
		}
		out = append(out, LearnedTemplateVariable{Model: model, Variable: vs[0].variable, Others: len(others)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}

// learnTemplateConflict decides whether a failed request is one the client
// should retry with a learned template variable: it carried a level and no
// template variable, the model has none configured, and the refusal names
// one. It records the variable, warns once, and returns it.
func (c *Client) learnTemplateConflict(err error, requested string, sentKwargs map[string]any) (string, bool) {
	if requested == "" || sentKwargs != nil || c.reasoningTemplateVars[c.model] != "" {
		return "", false
	}
	variable, ok := templateVariableConflict(err)
	if !ok {
		return "", false
	}
	if rememberLearnedTemplateVar(c.endpoint, c.model, variable) {
		c.logger.Warn().Str("model", c.model).Str("variable", variable).Str("reasoning", requested).
			Msg("the model's chat template refused the reasoning level without its template variable; " +
				"retrying with it, and sending it to this model until restart. To make it permanent, set " +
				"runtime.agent_llm.model_limits.<model>.reasoning_template_variable to this variable")
	}
	return variable, true
}
