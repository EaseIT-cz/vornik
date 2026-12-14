package executor

import (
	"vornik.io/vornik/internal/counterfactual"
	"vornik.io/vornik/internal/persistence"
)

// counterfactualFor is the counterfactual block a task's overrides may come
// from (#1073): its own block when the engine created it, else nothing but
// IsReplay. An ignored block is logged once per task.
func (e *Executor) counterfactualFor(task *persistence.Task) counterfactual.Payload {
	if task == nil {
		return counterfactual.Payload{}
	}
	p := counterfactual.ForTask(task.Payload, task.GoalOrigin)
	if p.Untrusted {
		if _, seen := e.untrustedCounterfactual.LoadOrStore(task.ID, true); !seen {
			e.logger.Warn().Str("task_id", task.ID).Str("goal_origin", task.GoalOrigin).
				Msg("counterfactual: a task not created by the engine carries a counterfactual block; its overrides are ignored")
		}
	}
	return p
}
