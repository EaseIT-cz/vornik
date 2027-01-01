package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// Who may delegate (GitHub #1428; delegation-engine design, amendment
// 2026-12-26).

// auditActionDelegationRefused is the admin audit action of a refused answer.
const auditActionDelegationRefused = "delegation.refused"

// delegationRefusedMarker is how classifyShapeFailure knows a refusal, so the
// corrective run is told about delegation and not about JSON.
const delegationRefusedMarker = "delegation refused:"

// delegationRefusal decides whether the engine may act on specs. reason is
// "" when it may, else the metric and audit label. msg names the role and the
// setting, never the model's own text.
//
// A step that names delegated_workflow is the operator's permission to start
// that workflow, whatever the role says, and no other.
//
// Denial comes first: to be told to add a prompt would cost a denied role a
// run it cannot win.
func delegationRefusal(step registry.WorkflowStep, role *registry.SwarmRole, specs []delegatedTaskSpec) (reason, msg string) {
	if role != nil && role.Permissions.DelegationDenied() {
		pin := strings.TrimSpace(step.DelegatedWorkflow)
		for _, s := range specs {
			if wf := strings.TrimSpace(s.Workflow); pin != "" && (wf == "" || wf == pin) {
				continue
			}
			msg = fmt.Sprintf("%s role %q may not delegate (permissions.delegationAllowed is false)", delegationRefusedMarker, role.Name)
			if pin != "" {
				msg += fmt.Sprintf("; this step may start workflow %q only", pin)
			}
			return "not_allowed", msg
		}
	}
	for i, s := range specs {
		if strings.TrimSpace(s.Prompt) == "" {
			return "no_prompt", fmt.Sprintf("%s entry %d of delegatedTasks has no prompt", delegationRefusedMarker, i+1)
		}
	}
	return "", ""
}

// recordDelegationRefusal counts one refused answer and writes its audit row.
func (e *Executor) recordDelegationRefusal(ctx context.Context, task *persistence.Task, workflowID, stepID, role, reason string, entries int) {
	e.metrics.RecordDelegationGuardRejection(reason)
	e.writeAuditRow(ctx, auditActionDelegationRefused, task.ID, map[string]any{
		"task_id":  task.ID,
		"project":  task.ProjectID,
		"workflow": workflowID,
		"step_id":  stepID,
		"role":     role,
		"reason":   reason,
		"entries":  entries,
	})
}

// refuseDelegation judges the delegatedTasks in a finished step's result and
// records a refusal. It returns the step's contract error, "" when there is
// none. It reads the result as the workflow loop does, a plan written as prose
// included. A result the loop does not act on (a plan role's) is not judged.
func (e *Executor) refuseDelegation(ctx context.Context, a *endedAgent, resultBytes []byte) string {
	if a.opts == nil || !a.opts.JudgeDelegation {
		return ""
	}
	var result agentStepResult
	if json.Unmarshal(resultBytes, &result) != nil {
		return ""
	}
	salvageDelegatedTasksFromMessage(&result)
	reason, msg := delegationRefusal(a.step, a.contractRole, result.DelegatedTasks)
	if reason == "" {
		return ""
	}
	workflowID := ""
	if a.plan != nil && a.plan.workflow != nil {
		workflowID = a.plan.workflow.ID
	}
	e.recordDelegationRefusal(ctx, a.task, workflowID, a.stepID, a.step.Role, reason, len(result.DelegatedTasks))
	return "schema violation: " + msg
}
