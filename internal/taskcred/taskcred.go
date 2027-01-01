// Package taskcred reads the values a task's tools issued for the person (a
// viewing password, an access code) and writes them for a private chat, once
// for every channel. Design: 2026-07-11-tool-credential-carryover-design.md.
package taskcred

import (
	"context"
	"errors"
	"strings"

	"vornik.io/vornik/internal/codespan"
	"vornik.io/vornik/internal/persistence"
)

// Children lists a task's subtasks; persistence.TaskRepository has it.
type Children interface {
	GetChildren(ctx context.Context, parentTaskID string) ([]*persistence.Task, error)
}

// maxWalk bounds the subtasks read for one task.
const maxWalk = 32

// ForTask returns the values of the task's latest execution. A task that only
// handed its work on has none of its own, so then its subtasks in the same
// project are read. tasks may be nil. The values that could be read are
// returned beside an error.
func ForTask(ctx context.Context, repo persistence.TaskCredentialRepository, tasks Children, task *persistence.Task) ([]*persistence.TaskCredential, error) {
	if repo == nil || task == nil {
		return nil, nil
	}
	out, err := repo.ListByTaskLatestExecution(ctx, task.ID)
	if len(out) > 0 || tasks == nil {
		return out, err
	}
	errs := []error{err}
	seen, queue := map[string]bool{task.ID: true}, []string{task.ID}
	for i := 0; i < len(queue) && i < maxWalk; i++ {
		children, err := tasks.GetChildren(ctx, queue[i])
		errs = append(errs, err)
		for _, c := range children {
			if c == nil || seen[c.ID] || c.ProjectID != task.ProjectID {
				continue
			}
			seen[c.ID], queue = true, append(queue, c.ID)
			creds, err := repo.ListByTaskLatestExecution(ctx, c.ID)
			out, errs = append(out, creds...), append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

// Mark stands before every value that is sent. The model never sees a value, so
// a quotation of the message must not bring it back: BeforeValues cuts there.
const Mark = "🔑"

// BeforeValues is a sent message up to its first value. Slack returns the mark
// by its name.
func BeforeValues(text string) string {
	text, _, _ = strings.Cut(text, Mark)
	text, _, _ = strings.Cut(text, ":key:")
	return text
}

// Section is the part of a completion notice that holds the values, each as
// code. Only a chat that one person reads may get it (GitHub #518).
func Section(creds []*persistence.TaskCredential) string {
	var sb strings.Builder
	sb.WriteString("\n\n" + Mark + " Access credentials:")
	for _, c := range creds {
		sb.WriteString("\n" + c.Label + ": " + codespan.Quote(c.Value))
		if c.ArtifactURL != "" {
			sb.WriteString("\n  " + c.ArtifactURL)
		}
	}
	return sb.String()
}
