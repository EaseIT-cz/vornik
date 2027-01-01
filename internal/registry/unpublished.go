package registry

import (
	"encoding/json"
	"fmt"

	"vornik.io/vornik/internal/persistence"
)

// UnpublishedWork is what the daemon counted when it kept the work of a
// mission's job at the end of a run (GitHub #1359, missions design 10.15).
type UnpublishedWork struct {
	Commits   int    `json:"commits"`             // that Base lacks and no draft of the task has
	Uncounted bool   `json:"uncounted,omitempty"` // the count failed; Commits says nothing
	Base      string `json:"base"`                // the branch, as origin/<name>
	Ref       string `json:"ref"`                 // where the work is kept
}

// UnpublishedNote is what a mission and a person read of a job that completed,
// published nothing and left commits behind, or "". exec is the task's newest
// run. The words are the daemon's own: no model can leave them out.
func UnpublishedNote(task *persistence.Task, exec *persistence.Execution) string {
	if !completedWell(task, exec) {
		return ""
	}
	var state struct {
		Work *UnpublishedWork `json:"unpublishedWork"`
	}
	if json.Unmarshal(exec.StateSnapshot, &state) != nil || state.Work == nil {
		return ""
	}
	if draft, _ := DraftOf(exec); draft != (Draft{}) {
		return ""
	}
	w := state.Work
	kept := " The work is kept in the project's clone under " + w.Ref + "; a new task does not start with it."
	switch {
	case w.Uncounted:
		return "This run published nothing. Vornik could not check whether the work kept for the task has commits that " + w.Base + " does not have." + kept
	case w.Commits == 0:
		return ""
	}
	commits := "1 commit"
	if w.Commits > 1 {
		commits = fmt.Sprintf("%d commits", w.Commits)
	}
	return "This run published nothing, but the work kept for the task has " + commits + " that " + w.Base +
		" does not have. When the task says that there was nothing to change, it may have taken this work for the project's own." + kept
}

// completedWell: the task ended well, and so did the run given as its newest.
func completedWell(task *persistence.Task, exec *persistence.Execution) bool {
	return task != nil && exec != nil && exec.Status == persistence.ExecutionStatusCompleted &&
		(task.Status == persistence.TaskStatusCompleted || task.Status == persistence.TaskStatusClosed)
}
