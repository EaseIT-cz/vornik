package registry

import (
	"encoding/json"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// CompletedEnd returns the COMPLETED terminal a run ended in: stepID is the
// run's current step and snapshot the definition it used, so a workflow edited
// since does not change the answer. False when the run ended on a step or in
// another kind of terminal, or has no readable snapshot. The message is
// trimmed (GitHub #1268, swarm-recovery-design.md).
func CompletedEnd(snapshot []byte, stepID *string) (WorkflowTerminal, bool) {
	if len(snapshot) == 0 || stepID == nil {
		return WorkflowTerminal{}, false
	}
	var wf struct{ Terminals map[string]WorkflowTerminal }
	if json.Unmarshal(snapshot, &wf) != nil {
		return WorkflowTerminal{}, false
	}
	end, ok := wf.Terminals[*stepID]
	if !ok || end.Status != "COMPLETED" {
		return WorkflowTerminal{}, false
	}
	end.Message = strings.TrimSpace(end.Message)
	return end, true
}

// EndMessage is what the workflow's author wrote for the completed end the
// task reached, or "". exec is the task's newest run. The text is not
// scrubbed: a model may have written the workflow, so each reader gives
// it the view it gives last_error.
func EndMessage(task *persistence.Task, exec *persistence.Execution) string {
	if !completedWell(task, exec) {
		return ""
	}
	end, _ := CompletedEnd(exec.WorkflowSnapshot, exec.CurrentStepID)
	return end.Message
}
