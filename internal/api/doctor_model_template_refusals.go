package api

// GitHub #1014 (model-health breaker design, amendment 2026-12-05):
// model_template_refusals tells the operator when a model's chat template
// refused requests. A refusal no longer counts toward a circuit, so this is
// where a model whose template refuses the reasoning level, or every request,
// shows. Both records are in memory since the daemon started.

import (
	"fmt"
	"time"

	"vornik.io/vornik/internal/chat"
)

const templateVariableKey = "runtime.agent_llm.model_limits.%s.reasoning_template_variable"

// checkModelTemplateRefusals warns per model with a learned template variable
// or template rejections since start. Diagnostic only: the fix is a config
// key.
func (h *DoctorHandlers) checkModelTemplateRefusals() DoctorCheck {
	return modelTemplateRefusals(chat.LearnedTemplateVariables(), chat.TemplateRejections())
}

func modelTemplateRefusals(learned []chat.LearnedTemplateVariable, rejected []chat.TemplateRejection) DoctorCheck {
	const name = "model_template_refusals"
	var items []string
	for _, l := range learned {
		more := ""
		if l.Others > 0 {
			more = fmt.Sprintf(" (another endpoint learned %d other variable(s) for this model)", l.Others)
		}
		items = append(items, fmt.Sprintf("%s: its chat template refused the reasoning level until Vornik sent %s%s. "+
			"Vornik keeps sending it until restart; to make it permanent, set "+templateVariableKey+": %s.",
			l.Model, l.Variable, more, l.Model, l.Variable))
	}
	for _, r := range rejected {
		items = append(items, fmt.Sprintf("%s: %d request(s) refused while the server rendered its chat template since the daemon started, "+
			"the last at %s. If the refusal names a thinking setting, set "+templateVariableKey+"; otherwise check the template the server loads.",
			r.Model, r.Count, r.Last.UTC().Format(time.RFC3339), r.Model))
	}
	if len(items) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: "no model's chat template has refused a request since the daemon started"}
	}
	return DoctorCheck{Name: name, Status: "WARNING", Items: items,
		Message: fmt.Sprintf("%d model(s) with a learned template variable, %d with template refusals, since the daemon started", len(learned), len(rejected))}
}
