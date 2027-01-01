package steering

import (
	"context"
	"errors"

	"vornik.io/vornik/internal/persistence"
)

// AnswerInWords records a typed reply as the answer to the task's open
// question and returns what to tell the person, for every channel with replies
// (GitHub #1382). The words are the answer; an option they match is recorded
// beside them. ErrNoOpenCheckpoint means that nothing is asked any more.
func (a *Answerer) AnswerInWords(ctx context.Context, task *persistence.Task, text, authorID, source string, details map[string]any) (string, error) {
	if task.OpenCheckpointID == nil {
		return "", ErrNoOpenCheckpoint
	}
	choice := ""
	if cp, err := a.msgs.GetOpenCheckpoint(ctx, task.ID); err == nil && cp != nil {
		choice = MatchChoice(cp.Metadata, text)
	}
	res, err := a.Answer(ctx, AnswerRequest{
		TaskID: task.ID, CheckpointID: *task.OpenCheckpointID,
		FreeText: text, Choice: choice,
		AuthorID: authorID, Source: source, Details: details,
	})
	switch {
	case errors.Is(err, ErrNoOpenCheckpoint):
		return "", err
	case errors.Is(err, ErrCheckpointNotChatAnswerable):
		return "This decision has to be made in the web UI. Nothing was recorded.", nil
	case errors.Is(err, ErrEmptyAnswer):
		return "Your reply has no text. Nothing was recorded.", nil
	case err != nil:
		return "⚠️ Could not record your reply. Please send it again in a moment.", err
	case res.AlreadyHandled:
		return "✓ recorded, but this question was already answered; the task goes on with the first answer.", nil
	case res.Aborted:
		return "✓ recorded as answer; the task is stopped", nil
	}
	return "✓ recorded as answer; task re-queued", nil
}
