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
// primary. Also flagged, whatever the level: a size set for the model or the
// role that the route lowers to under the floor (GitHub #1252: the fallback had
// its own 32768 and ran at the route's 16384). WARNING only. A primary with no
// declared level, and a fallback the role's maxTokens sizes, are not flagged
// while their size takes effect.

import (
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
	swarms, stop := h.swarmsForRoleCheck("role_output_cap")
	if stop != nil {
		return *stop
	}
	items, examined := roleOutputCapFindings(swarms, h.roleCapInputs())
	return roleOutputCapCheck(items, examined, h.chatRouteOf != nil && h.chatRouteMaxTokens != nil)
}

// swarmsForRoleCheck loads the configured swarms, or answers the check when
// it cannot.
func (h *DoctorHandlers) swarmsForRoleCheck(name string) ([]*registry.Swarm, *DoctorCheck) {
	if h.configDir == "" {
		return nil, &DoctorCheck{Name: name, Status: "SKIPPED", Message: "config dir unknown; roles not examined"}
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return nil, &DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v", err)}
	}
	return reg.ListSwarms(), nil
}

func (h *DoctorHandlers) roleCapInputs() roleCapInputs {
	return roleCapInputs{
		base: h.agentMaxTokens, setup: h.agentModel, limits: h.agentModelLimits,
		routeOf: h.chatRouteOf, routeCap: h.chatRouteMaxTokens,
	}
}

// clampToRoute is the model's cap after its route's, and the route.
func (in roleCapInputs) clampToRoute(model string, capTokens int) (clamped int, route string) {
	if in.routeOf == nil || in.routeCap == nil {
		return capTokens, ""
	}
	route = in.routeOf(model)
	if rc := in.routeCap(route); rc > 0 && rc < capTokens {
		return rc, route
	}
	return capTokens, route
}

func roleOutputCapCheck(items []string, examined int, routeCapsApplied bool) DoctorCheck {
	c := DoctorCheck{Name: "role_output_cap", Status: "OK", Items: items}
	c.Message = fmt.Sprintf("%d role models examined (primary and fallback); none with a declared reasoning level, no fallback without a model_limits entry, and none whose own size the route lowers, runs under %d output tokens", examined, roleOutputCapFloor)
	if len(items) > 0 {
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("%d role models examined (primary and fallback); %d run under %d output tokens with a declared reasoning level, as a fallback with no model_limits entry, or because the route lowers the size set for them, and can spend it all on reasoning", examined, len(items), roleOutputCapFloor)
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
	examined := eachRoleModel(swarms, in.setup, func(role, model, as string, r *registry.SwarmRole) {
		if line := roleOutputCapLine(role, model, as, r, in); line != "" {
			out = append(out, line)
		}
	})
	return out, examined
}

// eachRoleModel calls fn for every model a role runs, its primary (setup when
// it names none) and a different fallback, and returns how many.
func eachRoleModel(swarms []*registry.Swarm, setup string, fn func(role, model, as string, r *registry.SwarmRole)) int {
	examined := 0
	for _, sw := range swarms {
		for i := range sw.Roles {
			r := &sw.Roles[i]
			primary := r.Model
			if primary == "" {
				primary = setup
			}
			for _, m := range []struct{ model, as string }{{primary, "primary"}, {r.ModelFallback, "the role's fallback"}} {
				if m.model == "" || (m.as != "primary" && m.model == primary) {
					continue
				}
				examined++
				fn(sw.ID+"/"+r.Name, m.model, m.as, r)
			}
		}
	}
	return examined
}

func roleOutputCapLine(role, model, as string, r *registry.SwarmRole, in roleCapInputs) string {
	level := executor.ReasoningLevelFor(model, in.limits, r)
	capTokens, source := executor.AgentOutputCap(in.base, in.limits, model, r)
	agentWide := source == executor.CapSourceAgentLLM || source == executor.CapSourceAgentDefault
	clamped, route := in.clampToRoute(model, capTokens)
	// The operator sized this model or role and the route undoes it.
	sizeUndone := !agentWide && clamped < capTokens
	if level == "off" && !sizeUndone {
		return ""
	}
	// With no level declared, only an unsized fallback is examined: its cap
	// is the agent-wide one, which was set for the primary, not for it.
	unsized := level == "" && as != "primary" && agentWide
	if level == "" && !unsized && !sizeUndone {
		return ""
	}
	clamp := ""
	asked := capTokens
	if clamped < capTokens {
		capTokens = clamped
		clamp = fmt.Sprintf(", clamped to %d by route %s", clamped, route)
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
	if name, named := config.NamedEndpointKind(route); named {
		routeKnob = config.EndpointPath(name) + ".max_tokens, else chat.max_tokens"
	}
	if unsized {
		return fmt.Sprintf("%s: %s %s, no reasoning level declared and no model_limits entry of its own, runs under max_tokens %d (set by %s%s), sized for the primary, not for it. Set runtime.agent_llm.model_limits.%s.max_tokens to what it needs (at least %d if it reasons) and raise the route cap (%s) to match",
			role, model, label, capTokens, source, clamp, model, roleOutputCapFloor, routeKnob)
	}
	if sizeUndone {
		return fmt.Sprintf("%s: %s %s, is set to %d output tokens by %s but clamped to %d by route %s. Raise the route cap (%s) to at least %d",
			role, model, label, asked, source, clamped, route, routeKnob, asked)
	}
	return fmt.Sprintf("%s: %s %s, reasoning %s, runs under max_tokens %d (set by %s%s). Raise runtime.agent_llm.model_limits.%s.max_tokens (the role's maxTokens wins over it for both models) and the route cap (%s) to at least %d",
		role, model, label, level, capTokens, source, clamp, model, routeKnob, roleOutputCapFloor)
}

// agentModelLimits converts runtime.agent_llm.model_limits as the service
// does for the executor.
func agentModelLimits(in map[string]config.ModelLimitConfig) map[string]executor.ModelLimit {
	out := make(map[string]executor.ModelLimit, len(in))
	for model, l := range in {
		level, _ := config.ModelReasoningLevel(l.Reasoning) // an unknown one is ignored; the start logs it
		out[model] = executor.ModelLimit{MaxTokens: l.MaxTokens, ContextSize: l.ContextSize, Reasoning: level, ReasoningBudgetTokens: l.ReasoningBudgetTokens}
	}
	return out
}
