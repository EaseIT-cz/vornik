package taskanswer

import (
	"context"
	"encoding/json"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/textutil"
)

// The abort option of a recovery question (GitHub #1409;
// swarm-recovery-design.md section 9.1). The executor marks it with AbortAction
// when it stores the question. AbortLabel is the label its prompt asks for; it
// also names the option of a question stored before the mark existed.
const (
	AbortAction = "abort"
	AbortLabel  = "abort with explanation"
)

// afterAbort is what may stand between "abort" and the reason.
const afterAbort = ":,.;!-–—\r\n"

// maxAbortReason bounds the reason stored on the task; the answer keeps all.
const maxAbortReason = 1000

type option struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Action *struct {
		Type string `json:"type"`
	} `json:"action"`
}

func (o option) aborts() bool {
	if o.Action != nil {
		return o.Action.Type == AbortAction
	}
	return strings.EqualFold(strings.TrimSpace(o.Label), AbortLabel)
}

// IsAbortLabel reports whether an option's label starts with AbortLabel. It is
// for a recovery question's options: in any other question more words may
// change the meaning.
func IsAbortLabel(label string) bool {
	_, ok := cutFold(strings.TrimSpace(label), AbortLabel)
	return ok
}

// Aborts reports whether an answer to the question with this metadata is its
// abort option, and what the person said beside it. Without a choice the text
// must be the option's id or label, or start with it and a punctuation mark:
// "abort: wrong month" aborts, "do not abort" does not.
func Aborts(meta json.RawMessage, choice, text string) (why string, yes bool) {
	var question struct {
		Options []option `json:"options"`
	}
	if len(meta) == 0 || json.Unmarshal(meta, &question) != nil {
		return "", false
	}
	choice, text = strings.TrimSpace(choice), strings.TrimSpace(text)
	for _, o := range question.Options {
		if !o.aborts() || (choice != "" && !strings.EqualFold(o.ID, choice)) {
			continue
		}
		for _, name := range []string{o.Label, o.ID, AbortAction} {
			if rest, ok := cutFold(text, name); ok && name != "" {
				if rest = strings.TrimLeft(rest, " \t"); rest == "" || strings.IndexAny(rest, afterAbort) == 0 {
					return strings.TrimLeft(rest, afterAbort+" \t"), true
				}
			}
		}
		if choice != "" {
			return text, true
		}
	}
	return "", false
}

// Messages reads a task's stored messages.
type Messages interface {
	List(ctx context.Context, f persistence.TaskMessageFilter) ([]*persistence.TaskMessage, error)
}

// Abort ends the waiting task as CANCELLED through the cancel primitive, with
// the reason that the recorded answer answerID gives. A waiting parent hears of
// it as of any cancelled child. td may be nil.
//
// The reason goes to chats and webhooks, so it is read back from the store,
// which redacts; an answer that cannot be read gives none.
func Abort(ctx context.Context, tasks taskcancel.Repo, msgs Messages, td taskcancel.Teardown, taskID string, meta json.RawMessage, choice, answerID string) (taskcancel.Outcome, error) {
	why := ""
	if stored, err := msgs.List(ctx, persistence.TaskMessageFilter{TaskID: taskID, IDs: []string{answerID}, Limit: 1}); err == nil && len(stored) == 1 {
		why, _ = Aborts(meta, choice, stored[0].Content)
	}
	reason := taskcancel.AbortedReason(textutil.TruncateBytes(why, maxAbortReason))
	class := persistence.TaskFailureClassCancelled
	return taskcancel.CancelWith(ctx, tasks, td, taskID, []persistence.TaskStatus{persistence.TaskStatusAwaitingInput},
		persistence.TransitionOpts{LastError: &reason, LastErrorClass: &class})
}

// cutFold is strings.CutPrefix in any case.
func cutFold(s, prefix string) (rest string, ok bool) {
	r, n := []rune(s), len([]rune(prefix))
	if len(r) < n || !strings.EqualFold(string(r[:n]), prefix) {
		return s, false
	}
	return string(r[n:]), true
}
