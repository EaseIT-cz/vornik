package api

// role_thinking_cap (GitHub #1259, reasoning-control design, amendment
// 2026-12-24): a thinking cap a role runs a model under that is not below the
// reply limit, or that has no reasoning level beside it. The cap and the level
// are the ones the agent gets (executor.ReasoningBudgetFor,
// ReasoningLevelFor), the reply limit is role_output_cap's. WARNING only.

import (
	"fmt"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/registry"
)

func (h *DoctorHandlers) checkRoleThinkingCap() DoctorCheck {
	const name = "role_thinking_cap"
	swarms, stop := h.swarmsForRoleCheck(name)
	if stop != nil {
		return *stop
	}
	items, examined, capped := roleThinkingCapFindings(swarms, h.roleCapInputs())
	c := DoctorCheck{Name: name, Status: "OK", Items: items,
		Message: fmt.Sprintf("%d role models examined (primary and fallback), %d with a thinking cap; %d of the caps will not work as set", examined, capped, len(items))}
	if len(items) > 0 {
		c.Status = "WARNING"
	}
	return c
}

// roleThinkingCapFindings returns one line per finding, how many (role, model)
// pairs it examined and how many of those have a cap.
func roleThinkingCapFindings(swarms []*registry.Swarm, in roleCapInputs) (items []string, examined, capped int) {
	examined = eachRoleModel(swarms, in.setup, func(role, model, _ string, r *registry.SwarmRole) {
		budget := executor.ReasoningBudgetFor(model, in.limits, r)
		if budget == 0 {
			return
		}
		capped++
		replyLimit, _ := executor.AgentOutputCap(in.base, in.limits, model, r)
		replyLimit, _ = in.clampToRoute(model, replyLimit)
		if w := config.ReasoningBudgetWarning(executor.ReasoningLevelFor(model, in.limits, r), budget, replyLimit); w != "" {
			items = append(items, fmt.Sprintf("%s: %s: %s. Set the role's reasoning and reasoningBudgetTokens, or runtime.agent_llm.model_limits.%s", role, model, w, model))
		}
	})
	return items, examined, capped
}
