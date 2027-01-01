package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/steering"
	"vornik.io/vornik/internal/taskanswer"
	"vornik.io/vornik/internal/taskcancel"
)

// handleSteerCallback owns the `steer:*` callback namespace — the button
// taps on a recovery-steering / approval prompt (rendered by the steering
// notifier). Actions:
//   - c       payload "<taskID>:<optionIndex>[:<questionTag>]" — a
//     decision-checkpoint choice (steering.ParseChoice)
//   - approve payload "<taskID>" — approve an AWAITING_APPROVAL task
//   - reject   payload "<taskID>" — reject (cancel) an AWAITING_APPROVAL task
//
// Every path (a) authorizes the operator against the task's project, (b)
// records/applies the choice reusing the same resume machinery as a text
// reply, and (c) EDITS the original message to a "✓ recorded" line with the
// buttons stripped, so the prompt visibly stops looking un-acted-upon.
func (b *Bot) handleSteerCallback(ctx context.Context, chatID, userID int64, callbackID string, msgID int64, action, payload string) error {
	if b.taskRepo == nil {
		return b.answerCallbackQuery(ctx, callbackID, "Task control isn't available.", false)
	}

	taskID := payload // approve/reject carry the bare task id
	var choice steering.Choice
	if action == "c" {
		var ok bool
		if choice, ok = steering.ParseChoice(payload); !ok {
			return b.answerCallbackQuery(ctx, callbackID, "This button is malformed.", false)
		}
		taskID = choice.TaskID
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return b.answerCallbackQuery(ctx, callbackID, "This button is malformed.", false)
	}

	task, err := b.taskRepo.Get(ctx, taskID)
	if err != nil || task == nil {
		return b.answerCallbackQuery(ctx, callbackID, "That task no longer exists.", false)
	}
	// Same project-scope gate as routeReplyToTask — a stale/forged button must
	// not act on a task the operator isn't cleared for.
	if task.ProjectID != "" && !b.UserCanAccessProject(userID, task.ProjectID) {
		return b.answerCallbackQuery(ctx, callbackID, "You are not authorized for this task's project.", true)
	}

	switch action {
	case "c":
		return b.steerChoice(ctx, chatID, userID, callbackID, msgID, task, choice)
	case "approve":
		return b.steerApprove(ctx, chatID, userID, callbackID, msgID, task)
	case "reject":
		return b.steerReject(ctx, chatID, userID, callbackID, msgID, task)
	default:
		return b.answerCallbackQuery(ctx, callbackID, "Unknown steering action.", false)
	}
}

// steerChoice records a decision-checkpoint option tap as a checkpoint answer
// and resumes the task — mirroring routeReplyToTask's answer branch — then
// edits the prompt to "✓ Recorded: <label>".
func (b *Bot) steerChoice(ctx context.Context, chatID, userID int64, callbackID string, msgID int64, task *persistence.Task, choice steering.Choice) error {
	if b.taskMessageRepo == nil || task.OpenCheckpointID == nil {
		return b.answerCallbackQuery(ctx, callbackID, "This decision was already handled.", false)
	}
	checkpointID := *task.OpenCheckpointID
	if !choice.IsFor(checkpointID) {
		return b.answerCallbackQuery(ctx, callbackID, steering.OlderQuestion, true)
	}
	cp, err := b.taskMessageRepo.GetOpenCheckpoint(ctx, task.ID)
	if err != nil || cp == nil || len(cp.Metadata) == 0 {
		return b.answerCallbackQuery(ctx, callbackID, "This decision was already handled.", false)
	}
	if !steering.ChatAnswerable(cp.Metadata) {
		return b.answerCallbackQuery(ctx, callbackID, "This decision has to be made in the web UI.", true)
	}
	var meta struct {
		Options []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"options"`
	}
	if err := json.Unmarshal(cp.Metadata, &meta); err != nil || choice.Option >= len(meta.Options) {
		return b.answerCallbackQuery(ctx, callbackID, "This button is from an older prompt.", false)
	}
	// Map THIS channel's 0-based callback index to the option id here, on the
	// adapter, and hand the primitive an id. The numbering conventions (0-based
	// wire, 1-based rendered text) never meet in shared code, so there is no
	// off-by-one to get wrong in steering.Answerer.
	opt := meta.Options[choice.Option]

	res, err := steering.NewAnswerer(b.taskMessageRepo, b.taskRepo, b.rescheduler, b.taskTeardown).
		Answer(ctx, steering.AnswerRequest{
			TaskID:       task.ID,
			CheckpointID: checkpointID,
			OptionID:     opt.ID,
			AuthorID:     fmt.Sprintf("tg:%d", userID),
			Source:       "telegram_button",
		})
	switch {
	case errors.Is(err, steering.ErrNoOpenCheckpoint),
		errors.Is(err, steering.ErrUnknownOption):
		return b.answerCallbackQuery(ctx, callbackID, "This decision was already handled.", false)
	case errors.Is(err, steering.ErrCheckpointNotChatAnswerable):
		// Not reachable from a steering button today (buildSteeringButtons only
		// renders plain decisions), but the primitive is the authority on which
		// kinds may be answered outside the UI — do not paper over a refusal.
		return b.answerCallbackQuery(ctx, callbackID, "This decision has to be made in the web UI.", true)
	case err != nil:
		return b.answerCallbackQuery(ctx, callbackID, "Could not record your choice: "+err.Error(), true)
	}
	if res.AlreadyHandled {
		b.markSteerRecorded(ctx, chatID, msgID, "✓ Recorded: "+res.RecordedLabel)
		return b.answerCallbackQuery(ctx, callbackID, "This decision was already handled.", false)
	}
	b.markSteerRecorded(ctx, chatID, msgID, res.Recorded())
	return b.answerCallbackQuery(ctx, callbackID, strings.TrimPrefix(res.Recorded(), "✓ "), false)
}

// steerApprove resumes an AWAITING_APPROVAL task.
func (b *Bot) steerApprove(ctx context.Context, chatID, userID int64, callbackID string, msgID int64, task *persistence.Task) error {
	ok, err := b.taskRepo.TransitionConditional(ctx, task.ID,
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval},
		persistence.TaskStatusQueued,
		persistence.TransitionOpts{ClearLease: true})
	if err != nil {
		return b.answerCallbackQuery(ctx, callbackID, "Could not approve: "+err.Error(), true)
	}
	if !ok {
		return b.answerStaleSteer(ctx, chatID, callbackID, msgID, task.ID)
	}
	b.recordDecision(ctx, task, "approved", userID)
	if b.rescheduler != nil {
		b.rescheduler.Wake()
	}
	b.markSteerRecorded(ctx, chatID, msgID, "✅ Approved — task queued.")
	return b.answerCallbackQuery(ctx, callbackID, "Approved.", false)
}

// steerReject cancels an AWAITING_APPROVAL task (and cascades to its children
// when the canceller is wired).
func (b *Bot) steerReject(ctx context.Context, chatID, userID int64, callbackID string, msgID int64, task *persistence.Task) error {
	// Through the cancel primitive (05-scheduler §4.11, GitHub #304): once the
	// row moved, the parent is unblocked and the children are cancelled. The
	// lease is cleared by the write itself (a CANCELLED row holds none, §4.9).
	outcome, err := taskcancel.Cancel(ctx, b.taskRepo, b.taskTeardown, task.ID,
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval, persistence.TaskStatusAwaitingInput})
	if err != nil {
		return b.answerCallbackQuery(ctx, callbackID, "Could not reject: "+err.Error(), true)
	}
	if !outcome.Transitioned {
		return b.answerStaleSteer(ctx, chatID, callbackID, msgID, task.ID)
	}
	b.recordDecision(ctx, task, "rejected", userID)
	if outcome.TeardownErr != nil {
		b.logger.Error().Err(outcome.TeardownErr).Str("task_id", task.ID).
			Msg("steer reject: container did not stop — it may still be running")
	}
	// Without a teardown wired, the downward cascade is the child canceller's
	// (the primitive cascades when it has one, and must not run twice).
	if b.taskTeardown == nil && b.childCanceller != nil {
		b.childCanceller.CancelChildren(ctx, task.ID)
	}
	if b.rescheduler != nil {
		b.rescheduler.Wake()
	}
	b.markSteerRecorded(ctx, chatID, msgID, "✗ Rejected — task cancelled.")
	return b.answerCallbackQuery(ctx, callbackID, "Rejected.", false)
}

// recordDecision writes who approved or rejected a task with a button, as the
// console and the API do (GitHub #1505: a button left no record).
func (b *Bot) recordDecision(ctx context.Context, task *persistence.Task, did string, userID int64) {
	if b.taskMessageRepo == nil {
		return
	}
	author := fmt.Sprintf("tg:%d", userID)
	if err := taskanswer.RecordDecision(ctx, b.taskMessageRepo, taskanswer.Decision{TaskID: task.ID, Did: did, From: task.Status, Author: author}); err != nil {
		b.logger.Error().Err(err).Str("task_id", task.ID).Str("author", author).Msg(did + " with a button: done, but its record could not be written")
	}
}

// markSteerRecorded edits the original prompt to a terminal "recorded" line
// with the buttons stripped, so the operator sees the action landed. Best-
// effort: a nil/zero message id or an edit failure just skips the edit (the
// callback toast still confirms).
// callbackAnswerMax is Telegram's limit on an answerCallbackQuery text.
const callbackAnswerMax = 200

// answerStaleSteer answers an Approve or Reject tap whose write did not move
// the task. When the cancel cascade closed the approval, the answer is its
// reason and the prompt loses its buttons (05-scheduler §4.11 "Amended
// 2026-11-07", GitHub #490); otherwise the answer is the generic one.
func (b *Bot) answerStaleSteer(ctx context.Context, chatID int64, callbackID string, msgID int64, taskID string) error {
	fresh, err := b.taskRepo.Get(ctx, taskID)
	if err == nil && fresh != nil && fresh.Status == persistence.TaskStatusCancelled &&
		fresh.LastError != nil && strings.HasPrefix(*fresh.LastError, persistence.ApprovalClosedPrefix) {
		text := "Closed: " + strings.TrimPrefix(*fresh.LastError, persistence.ApprovalClosedPrefix)
		b.markSteerRecorded(ctx, chatID, msgID, text)
		if r := []rune(text); len(r) > callbackAnswerMax {
			text = string(r[:callbackAnswerMax-1]) + "…"
		}
		return b.answerCallbackQuery(ctx, callbackID, text, false)
	}
	return b.answerCallbackQuery(ctx, callbackID, "This task was already handled or its state changed.", false)
}

func (b *Bot) markSteerRecorded(ctx context.Context, chatID, msgID int64, text string) {
	if msgID == 0 {
		return
	}
	empty := &InlineKeyboardMarkup{InlineKeyboard: [][]inlineKeyboardButton{}}
	if err := b.editMessageTextAndMarkup(ctx, chatID, msgID, text, empty); err != nil {
		b.logger.Warn().Err(err).Int64("chat_id", chatID).Int64("message_id", msgID).
			Msg("steer: failed to edit prompt to recorded state")
	}
}
