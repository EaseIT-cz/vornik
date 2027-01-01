package telegram

import (
	"context"
	"strings"

	"vornik.io/vornik/internal/deliverables"
)

// taskFiles reads the files of a task that a message may attach or list
// (GitHub #401). Every place in this package that does either calls it.
func (b *Bot) taskFiles(ctx context.Context, taskID string, limit int) (deliverables.Selection, error) {
	return deliverables.Selector{Tasks: b.taskRepo, Runs: b.execRepo, Files: b.artifactRepo, Logger: b.logger}.
		ForTask(ctx, taskID, limit)
}

// forumFilesNote is the line about files that the topic does not get. A task
// that waits for an answer has not failed to make its file yet.
func (b *Bot) forumFilesNote(ctx context.Context, taskID string, waiting bool) string {
	if b.artifactRepo == nil {
		return ""
	}
	sel, err := b.taskFiles(ctx, taskID, 20)
	if err != nil {
		return ""
	}
	if waiting {
		sel.Missing = false
	}
	if note := sel.Note(taskID); note != "" {
		return "\n\n" + note
	}
	return ""
}

// writeFilesNote tells the assistant what its list leaves out, and how to reach
// it when the person asks for more.
func writeFilesNote(sb *strings.Builder, tree *deliverables.Tree) {
	if note := tree.Note(); note != "" {
		sb.WriteString("\n" + note + " Call list_artifacts only if the user asks for them.\n")
	}
}
