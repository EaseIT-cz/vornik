// Package taskanswer is the one write path for an answer to a waiting task
// (GitHub #1114 part 2; push design, amendment 2026-12-15, change 1). The
// REST answer, the console answer and the companion reply tool call it, so
// the three cannot drift apart again. This package owns only the write and
// the transition: callers keep their checks, their branches (budget,
// cancel, taint latch), their notices, the scheduler wake and SSE events.
//
// Every answer is an operator-kind row. That holds for a companion reply
// too, by design: it carries the authority of the key that created the
// task, as that key's delegate prompt does. The row's author_id (the key's
// principal) and the caller's metadata (reply writes via: companion) tell
// the surfaces apart.
package taskanswer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
)

// MaxContentBytes is the cut every task message gets (64 KiB, as
// PostTaskMessage and the console's message form).
const MaxContentBytes = 64 * 1024

// ErrResolve means the answer row was written but the checkpoint could not
// be marked resolved; the caller must not resume the task.
var ErrResolve = errors.New("answer recorded but checkpoint resolution failed")

// Input is one answer. CheckpointID empty means a park without a question:
// the content is written as a plain message.
type Input struct {
	TaskID       string
	CheckpointID string
	Content      string
	Metadata     []byte // the caller's, written verbatim
	Principal    string // the server-named author; empty leaves it unset
}

// Record cuts the content, inserts the row (an answer to the checkpoint, or
// a message) and resolves the checkpoint. It returns the new message id.
// A resolve error is ErrResolve. A resolve that updates no row (a
// concurrent answer closed the checkpoint first) cannot be told apart and
// is success: MarkCheckpointResolved does not report rows affected. Two
// concurrent answers therefore both write a row; Resume lets only one of
// them resume the task.
func Record(ctx context.Context, msgs persistence.TaskMessageRepository, in Input) (string, error) {
	m := &persistence.TaskMessage{
		TaskID:      in.TaskID,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		MessageKind: persistence.TaskMessageKindMessage,
		Content:     auditredact.CutBeforeScan(in.Content, MaxContentBytes),
		Metadata:    in.Metadata,
		CreatedAt:   time.Now().UTC(),
	}
	if in.CheckpointID != "" {
		cp := in.CheckpointID
		m.ParentID = &cp
		m.MessageKind = persistence.TaskMessageKindAnswer
	}
	if in.Principal != "" {
		p := in.Principal
		m.AuthorID = &p
	}
	if err := msgs.Insert(ctx, m); err != nil {
		return "", fmt.Errorf("insert answer: %w", err)
	}
	if in.CheckpointID != "" {
		if err := msgs.MarkCheckpointResolved(ctx, in.TaskID, in.CheckpointID); err != nil {
			return m.ID, fmt.Errorf("%w: %v", ErrResolve, err)
		}
	}
	return m.ID, nil
}

// Resume moves the task from AWAITING_INPUT to QUEUED. false with no error
// means the task was no longer waiting (a lost race); an error is a
// database error, never reported as a lost race.
func Resume(ctx context.Context, tasks persistence.TaskRepository, taskID string) (bool, error) {
	return tasks.TransitionConditional(ctx, taskID,
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingInput},
		persistence.TaskStatusQueued,
		persistence.TransitionOpts{ClearLease: true})
}
