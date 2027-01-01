package dispatcher

import (
	"context"

	"vornik.io/vornik/internal/deliverables"
)

// selector picks the files of a task that its workflow means for a person
// (GitHub #401). list_artifacts and a file asked for by name do not use it.
func (te *ToolExecutor) selector() deliverables.Selector {
	return deliverables.Selector{Tasks: te.taskRepo, Runs: te.execRepo, Files: te.artifactRepo, Logger: te.logger}
}

func (te *ToolExecutor) taskFiles(ctx context.Context, taskID string, limit int) (deliverables.Selection, error) {
	return te.selector().ForTask(ctx, taskID, limit)
}

// filesNote tells the assistant what its list leaves out and how to reach it.
func filesNote(sel deliverables.Selection, taskID string) string {
	note := sel.Note(taskID)
	if note == "" {
		return ""
	}
	return "\n" + note + " list_artifacts names them when the user asks.\n"
}
