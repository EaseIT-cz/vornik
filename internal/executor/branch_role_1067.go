package executor

import (
	"encoding/json"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1067 (parallel fan-out design, amendment 2026-12-11): a parallel
// branch that names no workflow runs one agent step in its role.

// branchStepID is the one step of a branch leg's workflow.
const branchStepID = "branch"

// branchRole returns the role a task's branch leg runs in: set only when the
// task names no workflow and the fan-out stamped context.branch_role.
func branchRole(task *persistence.Task) string {
	if task == nil || (task.WorkflowID != nil && *task.WorkflowID != "" && *task.WorkflowID != "-") || len(task.Payload) == 0 {
		return ""
	}
	var m struct {
		Context map[string]any `json:"context"`
	}
	if json.Unmarshal(task.Payload, &m) != nil {
		return ""
	}
	role, _ := m.Context[branchRoleKey].(string)
	return role
}

// branchWorkflow is the one-step workflow a branch leg runs: one agent step
// in role with no step prompt (the task prompt is the branch prompt), then
// COMPLETED. Its id names the role, so executions show which leg ran.
func branchWorkflow(role string) *registry.Workflow {
	return &registry.Workflow{
		ID:         "parallel-branch:" + role,
		Entrypoint: branchStepID,
		Steps: map[string]registry.WorkflowStep{
			branchStepID: {Type: "agent", Role: role, OnSuccess: "done"},
		},
		Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}},
	}
}
