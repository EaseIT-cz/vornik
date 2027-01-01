package fixitdoctor

import (
	"strconv"
	"strings"
)

// Guardrail-hit reasons — the label values on
// vornik_fixit_guardrail_hits_total{reason}.
const (
	GuardrailReasonUnknownKind   = "unknown_kind"
	GuardrailReasonParamsInvalid = "params_invalid"
	// GuardrailReasonNotAllowed: a click on an action that is not this
	// person's to take (Authority.Refusal, GitHub #1440).
	GuardrailReasonNotAllowed = "not_allowed"
	// GuardrailReasonTerminalOnly: an action that would turn on a feature
	// Fix-It leaves to vornikctl (terminalOnlyNote, GitHub #1503).
	GuardrailReasonTerminalOnly = "terminal_only"
	// GuardrailReasonImpossible: a setting change that cannot be made, such as
	// one of a role the swarm does not have (GitHub #1632).
	GuardrailReasonImpossible = "impossible"
)

// terminalOnlyFeatures are the switches a repair chat does not turn on, with
// the feature each belongs to: their checks need parts that are not wired
// here, and a repair button must not open a consultation that sends data out
// (GitHub #1503; fix-it-doctor-design.md §5.3b).
var terminalOnlyFeatures = map[string]string{
	"config_assistant.enabled":         "config-assistant",
	"config_assistant.consult.enabled": "architect-consult",
}

// terminalOnlyNote is the sentence that takes the place of an action which
// would turn on one of terminalOnlyFeatures, else "".
func terminalOnlyNote(a ProposedAction) string {
	feature := terminalOnlyFeatures[strings.TrimSpace(a.Params["key"])]
	if feature == "" {
		return ""
	}
	switch a.Kind {
	case ActionKindConfigApplyGate:
	case ActionKindConfigApply:
		if on, err := strconv.ParseBool(strings.TrimSpace(a.Params["value"])); err == nil && !on {
			return "" // turning it off is an ordinary change
		}
	default:
		return ""
	}
	return "This chat cannot turn that on. An administrator can, in a terminal: vornikctl doctor feature enable " + feature + " --apply"
}

// withTerminalNotes adds to the assistant's message what to do in place of
// each action that ValidateActions drops as terminal-only.
func withTerminalNotes(message string, actions []ProposedAction) string {
	for _, a := range actions {
		if note := terminalOnlyNote(a); note != "" && !strings.Contains(message, note) {
			message = strings.TrimSpace(message + "\n\n" + note)
		}
	}
	return message
}

// ValidateActions filters an envelope's proposed actions down to the
// ones that resolve to an ActionKind this edition allows AND carry
// valid params for that kind. Every dropped action increments the
// guardrail-hit metric (nil-safe) with a reason label so operators can
// see how often the LLM proposes out-of-vocabulary or malformed
// actions. The caller sees only the surviving, valid proposals — when
// none survive, the envelope is message-only (fix-it-doctor-design.md
// §5.2/§6: "the server DROPS any unknown/param-invalid action").
//
// This is deliberately independent of whether the LLM even HAD
// config_apply in its response_format enum (Community builds never do,
// via EnvelopeResponseFormat) — a compromised/fine-tuned/prompt-
// injected model could still emit it in free text that ParseEnvelope's
// prose fallback happens to pick up as structured JSON, so the server
// re-validates against AllowedActionKinds(edition) regardless of what
// schema was offered.
func ValidateActions(actions []ProposedAction, edition string, metrics *Metrics) []ProposedAction {
	allowed := make(map[ActionKind]bool, len(allActionKinds))
	for _, k := range AllowedActionKinds(edition) {
		allowed[k] = true
	}

	out := make([]ProposedAction, 0, len(actions))
	for _, a := range actions {
		if !allowed[a.Kind] {
			metrics.recordGuardrailHit(GuardrailReasonUnknownKind)
			continue
		}
		if !validActionParams(a.Kind, a.Params) {
			metrics.recordGuardrailHit(GuardrailReasonParamsInvalid)
			continue
		}
		if terminalOnlyNote(a) != "" {
			metrics.recordGuardrailHit(GuardrailReasonTerminalOnly)
			continue
		}
		out = append(out, a)
	}
	return out
}

// The settings of a role that role_setting may propose.
const (
	RoleSettingMaxTokens = "maxTokens"
	RoleSettingModel     = "model"
)

// validActionParams checks the minimal param contract each ActionKind
// needs to be meaningful downstream (task 3.3's dispatcher will
// re-validate more strictly against live state; this is the
// structural/presence-shape gate that keeps a malformed or
// injection-shaped proposal from ever reaching the operator as a
// rendered card).
func validActionParams(kind ActionKind, params map[string]string) bool {
	switch kind {
	case ActionKindConfigApplyGate:
		return nonEmptyParam(params, "key")
	case ActionKindConfigApply:
		return nonEmptyParam(params, "key") && nonEmptyParam(params, "value")
	case ActionKindRoleSetting:
		setting := params["setting"]
		return nonEmptyParam(params, "role") && nonEmptyParam(params, "value") &&
			(setting == RoleSettingMaxTokens || setting == RoleSettingModel)
	case ActionKindRetryTask:
		return nonEmptyParam(params, "task_id")
	case ActionKindReprobeIntegration:
		return nonEmptyParam(params, "integration_id")
	case ActionKindSetSecret:
		return nonEmptyParam(params, "key")
	case ActionKindLinkOut:
		return validLinkOutURL(params["url"])
	default:
		return false
	}
}

func nonEmptyParam(params map[string]string, key string) bool {
	return strings.TrimSpace(params[key]) != ""
}

// validLinkOutURL restricts link_out targets to same-origin absolute
// paths ("/ui/..."). Rejects empty values, scheme-qualified URLs
// (http://, javascript:, data:), protocol-relative ("//host/..."), and
// anything containing whitespace — so prompt-injected content in the
// grounding bundle can never turn a "navigate here" proposal into an
// external redirect or an exfiltration channel. link_out is the one
// action kind task 3.2 actually wires end-to-end (pure client-side
// navigation, no server mutation), so this guard is the whole of its
// safety story.
func validLinkOutURL(url string) bool {
	url = strings.TrimSpace(url)
	if url == "" || !strings.HasPrefix(url, "/") {
		return false
	}
	if strings.HasPrefix(url, "//") {
		return false
	}
	if strings.Contains(url, "://") {
		return false
	}
	if strings.ContainsAny(url, " \t\n\r") {
		return false
	}
	return true
}
