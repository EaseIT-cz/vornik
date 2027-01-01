package taskanswer

import (
	"context"
	"encoding/json"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Decision is what a person decided about a task.
type Decision struct {
	TaskID string
	Did    string // "approved", "rejected", "paused" or "resumed"
	Step   string // the workflow's approval step it is about; empty for the task itself
	From   persistence.TaskStatus
	Author string
}

// RecordDecision writes who decided what: the audit record
// (autonomy-approval-surface design, section 7). The console, REST and Telegram
// call it after the change: written before it, a refused click left "task
// rejected by operator" on a task that had run (2026-12-26). The change stands
// when the record cannot be written, so the caller logs the error with the author.
func RecordDecision(ctx context.Context, msgs interface {
	Insert(ctx context.Context, m *persistence.TaskMessage) error
}, d Decision) error {
	meta := map[string]any{"kind": d.Did}
	what := "task"
	if d.From != "" {
		meta["from"] = string(d.From)
	}
	if d.Step != "" {
		meta["step"] = d.Step
		what = "step " + d.Step
	}
	raw, _ := json.Marshal(meta)
	msg := &persistence.TaskMessage{
		TaskID:      d.TaskID,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		MessageKind: persistence.TaskMessageKindSystem,
		Content:     what + " " + d.Did + " by operator",
		Metadata:    raw,
		CreatedAt:   time.Now().UTC(),
	}
	if d.Author != "" {
		msg.AuthorID = &d.Author
	}
	return msgs.Insert(ctx, msg)
}
