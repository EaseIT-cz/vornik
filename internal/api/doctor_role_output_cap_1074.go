package api

// role_output_cap (GitHub #1074, reasoning-control design, amendment
// 2026-12-16): a model a role runs with a declared reasoning level (the
// role's, else the model's model_limits entry; not "off"), whose output cap
// is under roleOutputCapFloor. The cap is the one the agent runs under
// (executor.AgentOutputCap, the function applyTokenLimits calls), clamped by
// the route's cap (config.ChatConfig.RouteMaxTokens, the value the router is
// built with). A reasoning model can spend the whole cap on reasoning tokens
// and return no content; the incident's fallback did so three times
// in one step. Also flagged, with no level declared: a role's fallback with
// no model_limits.max_tokens of its own and no role maxTokens, running under
// the agent-wide cap (the incident's configuration), which was sized for the
// primary. WARNING only. A primary with no declared level, and a fallback the
// role's maxTokens sizes, are not flagged.

import (
	"errors"
	"fmt"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/registry"
)

// roleOutputCapFloor is the smallest cap that held the incident's model on
// the 2026-12-07 bench (16384 capped it 65 times in 40 tasks; 32768 did not).
// A constant, not a setting, until a second model needs another.
const roleOutputCapFloor = 32768

// roleCapInputs is the configuration the check reads.
type roleCapInputs struct {
	base     int // runtime.agent_llm.max_tokens, else chat.max_tokens; 0 = the agent's default
	setup    string
	limits   map[string]executor.ModelLimit
	routeOf  func(model string) string // the live router's RouteOf; nil = not wired
	routeCap func(route string) int
}

func (h *DoctorHandlers) checkRoleOutputCap() DoctorCheck {
	if h.configDir == "" {
		return DoctorCheck{Name: "role_output_cap", Status: "SKIPPED", Message: "config dir unknown; roles not examined"}
	}
	reg := registry.New()
	if err := reg.Load(h.configDir); err != nil {
		var ve *registry.ValidationError
		if !errors.As(err, &ve) {
			return DoctorCheck{Name: "role_output_cap", Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v", err)}
		}
	}
	items, examined := roleOutputCapFindings(reg.ListSwarms(), roleCapInputs{
		base: h.agentMaxTokens, setup: h.agentModel, limits: h.agentModelLimits,
		routeOf: h.chatRouteOf, routeCap: h.chatRouteMaxTokens,
	})
	return roleOutputCapCheck(items, examined, h.chatRouteOf != nil && h.chatRouteMaxTokens != nil)
}

func roleOutputCapCheck(items []string, examined int, routeCapsApplied bool) DoctorCheck {
	c := DoctorCheck{Name: "role_output_cap", Status: "OK", Items: items}
	c.Message = fmt.Sprintf("%d role models examined (primary and fallback); none with a declared reasoning level, and no fallback without a model_limits entry, runs under %d output tokens", examined, roleOutputCapFloor)
	if len(items) > 0 {
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("%d role models examined (primary and fallback); %d run under %d output tokens with a declared reasoning level, or as a fallback with no model_limits entry, and can spend it all on reasoning", examined, len(items), roleOutputCapFloor)
	}
	if !routeCapsApplied {
		c.Message += "; route caps not applied (no chat router wired): each cap is the agent's, and chat.max_tokens can clamp it lower"
	}
	return c
}

// roleOutputCapFindings returns one line per (role, model) under the floor,
// and how many (role, model) pairs it examined.
func roleOutputCapFindings(swarms []*registry.Swarm, in roleCapInputs) ([]string, int) {
	var out []string
	examined := 0
	for _, sw := range swarms {
		for i := range sw.Roles {
			r := &sw.Roles[i]
			primary := r.Model
			if primary == "" {
				primary = in.setup
			}
			for _, m := range []struct{ model, as string }{{primary, "primary"}, {r.ModelFallback, "the role's fallback"}} {
				if m.model == "" || (m.as != "primary" && m.model == primary) {
					continue
				}
				examined++
				if line := roleOutputCapLine(sw.ID+"/"+r.Name, m.model, m.as, r, in); line != "" {
					out = append(out, line)
				}
			}
		}
	}
	return out, examined
}

func roleOutputCapLine(role, model, as string, r *registry.SwarmRole, in roleCapInputs) string {
	level := executor.ReasoningLevelFor(model, in.limits, r)
	if level == "off" {
		return ""
	}
	capTokens, source := executor.AgentOutputCap(in.base, in.limits, model, r)
	// With no level declared, only an unsized fallback is examined: its cap
	// is the agent-wide one, which was set for the primary, not for it.
	unsized := level == "" && as != "primary" &&
		(source == executor.CapSourceAgentLLM || source == executor.CapSourceAgentDefault)
	if level == "" && !unsized {
		return ""
	}
	clamp, route := "", ""
	if in.routeOf != nil && in.routeCap != nil {
		route = in.routeOf(model)
		if rc := in.routeCap(route); rc > 0 && rc < capTokens {
			capTokens = rc
			clamp = fmt.Sprintf(", clamped to %d by route %s", rc, route)
		}
	}
	if capTokens >= roleOutputCapFloor {
		return ""
	}
	label := as
	if as == "primary" {
		label = "(primary)"
	}
	routeKnob := "the route's chat.router.<route>.max_tokens, else chat.max_tokens"
	if route != "" {
		routeKnob = fmt.Sprintf("chat.router.%s.max_tokens, else chat.max_tokens", route)
	}
	if unsized {
		return fmt.Sprintf("%s: %s %s, no reasoning level declared and no model_limits entry of its own, runs under max_tokens %d (set by %s%s), sized for the primary, not for it. Set runtime.agent_llm.model_limits.%s.max_tokens to what it needs (at least %d if it reasons) and raise the route cap (%s) to match",
			role, model, label, capTokens, source, clamp, model, roleOutputCapFloor, routeKnob)
	}
	return fmt.Sprintf("%s: %s %s, reasoning %s, runs under max_tokens %d (set by %s%s). Raise runtime.agent_llm.model_limits.%s.max_tokens (the role's maxTokens wins over it for both models) and the route cap (%s) to at least %d",
		role, model, label, level, capTokens, source, clamp, model, routeKnob, roleOutputCapFloor)
}

// agentModelLimits converts runtime.agent_llm.model_limits as the service
// does for the executor: an invalid reasoning level is ignored.
func agentModelLimits(in map[string]config.ModelLimitConfig) map[string]executor.ModelLimit {
	out := make(map[string]executor.ModelLimit, len(in))
	for model, l := range in {
		level := l.Reasoning
		if !registry.ValidReasoningLevel(level) {
			level = ""
		}
		out[model] = executor.ModelLimit{MaxTokens: l.MaxTokens, ContextSize: l.ContextSize, Reasoning: level}
	}
	return out
}
