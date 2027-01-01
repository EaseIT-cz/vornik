package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatview"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/steering"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/taskstatus"
	"vornik.io/vornik/internal/textutil"
)

// Phase 28 of the conversational task lifecycle (LLD §5.2).
//
// Telegram becomes a per-task interactive surface. Notifications
// posted by NotifyTaskCompleted record their (chat_id, message_id)
// → task_id mapping (internal/taskreply, #1382). When the operator REPLIES to
// a question's notice, the bot records the reply as the `answer`. A
// reply to any other notice goes to the assistant with the task named.
//
// Also adds /inbox: a single command that lists every task in
// AWAITING_INPUT across projects.

// replyAuthorAndMeta is who wrote a reply and how it reached the task.
func replyAuthorAndMeta(msg *Message) (string, map[string]any) {
	authorID := msg.Username
	if authorID == "" {
		authorID = fmt.Sprintf("tg:%d", msg.UserID)
	}

	meta := map[string]any{
		"source":              "telegram",
		"chat_id":             msg.ChatID,
		"reply_to_message_id": msg.ReplyToMessageID,
	}
	if msg.MessageThreadID != 0 {
		// Phase 29 — reply routed via Forum Topic, not reply-id.
		// Audit-log readers use this to tell the two paths apart.
		meta["source"] = "telegram_forum"
		meta["thread_id"] = msg.MessageThreadID
	}
	return authorID, meta
}

// routeReplyToTask gives a message of a task's forum topic to the task: as the
// `answer` to its open checkpoint, else as a `directive`, which re-queues the
// task when its state allows. A swiped reply in a chat never becomes a
// directive (takeTaskReply, #1382).
//
// Returns (handled, err). handled=true means the message was
// fully processed by this function and HandleMessage should not
// fall through to the dispatcher LLM. handled=false means the
// caller should try the normal dispatch path.
func (b *Bot) routeReplyToTask(ctx context.Context, msg *Message, taskID string) (bool, error) {
	if b.taskMessageRepo == nil || b.taskRepo == nil {
		return false, nil
	}

	task, err := b.taskRepo.Get(ctx, taskID)
	if err != nil {
		// Task vanished — fall through to dispatcher.
		b.logger.Warn().Err(err).Str("task_id", taskID).Msg("telegram: replied-to task no longer exists; falling through")
		return false, nil
	}

	// Per-project authorization. A message in a forum topic must not
	// inject an operator directive/answer into a
	// task whose project the user isn't scoped for. Use the loaded
	// task.ProjectID as authoritative. Returning (true, nil)
	// prevents fall-through to the dispatcher.
	if !b.mayReplyToTask(ctx, msg, task) {
		return true, nil
	}
	if handled, aerr := b.answerOpenQuestion(ctx, msg, task, ""); handled {
		return true, aerr
	}
	// With no question open any more, the words are a directive.
	authorID, meta := replyAuthorAndMeta(msg)

	kind := persistence.TaskMessageKindDirective
	metaBytes, _ := json.Marshal(meta)

	tmsg := &persistence.TaskMessage{
		TaskID:      taskID,
		MessageKind: kind,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		AuthorID:    &authorID,
		Content:     msg.Text,
		Metadata:    metaBytes,
		CreatedAt:   time.Now().UTC(),
	}
	if err := b.taskMessageRepo.Insert(ctx, tmsg); err != nil {
		_ = b.sendMessage(ctx, msg.ChatID, "⚠️ Could not record your reply: "+err.Error())
		return true, err
	}

	// Mirror the API/UI handler's re-queue policy (LLD §7.0).
	// Waiting states keep their attempt counter; terminal
	// states (FAILED / CANCELLED / COMPLETED) reset attempt=1
	// via RequeueTerminalTask so the corrected task gets a
	// fresh max_attempts budget and last_error is cleared.
	// CLOSED is excluded — archival is one-way.
	requeued := false
	switch task.Status {
	case persistence.TaskStatusAwaitingInput,
		persistence.TaskStatusAwaitingExternal:
		ok, _ := b.taskRepo.TransitionConditional(ctx, taskID,
			[]persistence.TaskStatus{task.Status},
			persistence.TaskStatusQueued,
			persistence.TransitionOpts{ClearLease: true})
		requeued = ok
	case persistence.TaskStatusFailed,
		persistence.TaskStatusCancelled,
		persistence.TaskStatusCompleted:
		ok, detachErr, err := taskcancel.Reopen(ctx, b.taskRepo, b.taskTeardown, task)
		if detachErr != nil || err != nil {
			b.logger.Warn().Err(errors.Join(detachErr, err)).Str("task_id", taskID).Msg("reply: re-queue of an ended task")
		}
		requeued = ok
	}
	if requeued && b.rescheduler != nil {
		b.rescheduler.Wake()
	}

	ack := "✓ recorded as " + kind
	if requeued {
		ack += "; task re-queued"
	}
	b.ackReply(ctx, msg, ack)
	return true, nil
}

// mayReplyToTask tells a person without access to the task's project so.
func (b *Bot) mayReplyToTask(ctx context.Context, msg *Message, task *persistence.Task) bool {
	if task.ProjectID == "" || b.UserCanAccessProject(msg.UserID, task.ProjectID) {
		return true
	}
	b.ackReply(ctx, msg, "You are not authorized for this task's project.")
	return false
}

// answerOpenQuestion answers the task's open question through the one shared
// path, which refuses the kinds that need the web UI and notices when somebody
// answered first (GitHub #1321). asked is the question the replied-to message
// asked, "" when that is not known. False means that no question is open.
func (b *Bot) answerOpenQuestion(ctx context.Context, msg *Message, task *persistence.Task, asked string) (bool, error) {
	if task.OpenCheckpointID == nil {
		return false, nil
	}
	// A reply to an older question's notice does not answer this one
	// (GitHub #1326).
	if asked != "" && asked != *task.OpenCheckpointID {
		b.ackReply(ctx, msg, steering.OlderQuestion)
		return true, nil
	}
	authorID, meta := replyAuthorAndMeta(msg)
	source, _ := meta["source"].(string)
	ack, err := steering.NewAnswerer(b.taskMessageRepo, b.taskRepo, b.rescheduler, b.taskTeardown).AnswerInWords(ctx, task, msg.Text, authorID, source, meta)
	if errors.Is(err, steering.ErrNoOpenCheckpoint) {
		return false, nil
	}
	if err != nil {
		b.logger.Error().Err(err).Str("task_id", task.ID).Msg("telegram: an answer could not be recorded")
	}
	b.ackReply(ctx, msg, ack)
	return true, err
}

// ackReply answers in the forum topic the reply came from, so the thread stays
// self-contained; otherwise, or when that fails, in the main chat.
func (b *Bot) ackReply(ctx context.Context, msg *Message, ack string) {
	if msg.MessageThreadID != 0 && b.forumEnabled() {
		_, err := b.sendForumMessage(ctx, msg.MessageThreadID, ack)
		if err == nil {
			return
		}
		b.logger.Warn().Err(err).
			Int64("chat_id", msg.ChatID).
			Int64("thread_id", msg.MessageThreadID).
			Msg("forum: failed to ack in topic; falling back to main chat")
	}
	_ = b.sendMessage(ctx, msg.ChatID, ack)
}

// routeForumReplyIfApplicable handles inbound messages posted
// inside a Telegram Forum Topic. When forum routing is enabled
// and the (chat_id, message_thread_id) pair maps to a known task,
// the reply is routed straight to task_messages via
// routeReplyToTask — bypassing both the record of task messages
// and the dispatcher LLM.
//
// Returns (handled, err). handled=true means HandleMessage
// should not fall through to subsequent routing. handled=false
// means: not a forum message, or thread not mapped to a task —
// the reply and dispatcher paths take over.
func (b *Bot) routeForumReplyIfApplicable(ctx context.Context, msg *Message) (bool, error) {
	if !b.forumEnabled() || msg == nil || msg.MessageThreadID == 0 {
		return false, nil
	}
	// Slash-command escape hatch: an operator inside a topic who
	// types /help wants help, not to record "/help" as a directive
	// on the task. Mirrors the reply path's slash-prefix
	// guard.
	if strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
		return false, nil
	}
	thread, err := b.threadRepo.GetByThread(ctx, msg.ChatID, msg.MessageThreadID)
	if err != nil {
		// ErrNotFound → unknown topic, fall through to dispatcher.
		// Any other error: log + fall through so the operator
		// still gets *some* response.
		if !errors.Is(err, persistence.ErrNotFound) {
			b.logger.Warn().Err(err).
				Int64("chat_id", msg.ChatID).
				Int64("thread_id", msg.MessageThreadID).
				Msg("forum: thread lookup failed; falling through")
		}
		return false, nil
	}
	return b.routeReplyToTask(ctx, msg, thread.TaskID)
}

// renderInbox lists the operator's awaiting-input tasks across
// projects. Powers the /inbox command.
//
// Filter: status = AWAITING_INPUT only (deliberately leaves
// AWAITING_EXTERNAL out — operator action isn't blocking those,
// time/event is). Limit 25 for chat readability.
func (b *Bot) renderInbox(ctx context.Context, chatID, userID int64) (string, error) {
	if b.taskRepo == nil {
		return "Inbox unavailable: task repository not configured.", nil
	}
	awaiting := persistence.TaskStatusAwaitingInput
	// Per-user project scoping: a scoped operator never sees other projects'
	// awaiting-input tasks.
	// TaskFilter narrows only by status, so when a scope applies we widen
	// PageSize and post-filter, then trim back to 25 for chat readability.
	allowed := b.AllowedProjectsForUser(userID)
	if len(allowed) == 0 {
		return NoProjectText, nil
	}
	every := slices.Contains(allowed, authz.AllProjects)
	pageSize := 25
	if !every {
		pageSize = 200
	}
	tasks, err := b.taskRepo.List(ctx, persistence.TaskFilter{
		Status:   &awaiting,
		PageSize: pageSize,
	})
	if err != nil {
		return "", fmt.Errorf("list awaiting tasks: %w", err)
	}
	if !every {
		filtered := tasks[:0]
		for _, t := range tasks {
			if authz.ScopeAllows(allowed, t.ProjectID) {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
		if len(tasks) > 25 {
			tasks = tasks[:25]
		}
	}
	if len(tasks) == 0 {
		return "📭 Inbox is empty — no tasks awaiting your input.", nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "📬 %d task(s) awaiting your input:\n\n", len(tasks))
	view := b.taskTextView(ctx, chatID)
	for _, t := range tasks {
		title := taskTitleFromPayload(t.Payload, 80, view)
		if title == "" {
			title = t.ID
		}
		phase := ""
		if t.CurrentPhase != nil && *t.CurrentPhase != "" {
			phase = " — " + *t.CurrentPhase
		}
		// /status shows the task; there is no /task command (#916 item 1).
		fmt.Fprintf(&sb, "• %s%s\n  /status %s\n\n", title, phase, t.ID)
	}
	return sb.String(), nil
}

// taskTitleFromPayload is the start of the task's prompt, through the chat's
// view (taskTextView) and then cut to maxLen, for /tasks and /inbox. Empty when
// the payload has no prompt: the caller shows the task's id.
func taskTitleFromPayload(payload []byte, maxLen int, view func(string) string) string {
	p := view(promptFromPayload(payload))
	if maxLen > 3 && len(p) > maxLen {
		p = textutil.TruncateBytes(p, maxLen-3) + "..."
	}
	return p
}

// --- Task-control command cluster (/tasks /status /cancel /retry) -----------
//
// Deterministic, zero-LLM-spend ops commands. All wrap the task repo the bot
// already holds (no executor/queue on the bot — the scheduler reaper picks up
// the DB transition, exactly as the reply-router re-queue does). Every command
// honours the same per-user project scope /inbox uses.

// handleTasksCmd implements /tasks [project] — recent tasks for the active or
// named project, scoped to the user's allowed projects.
func (b *Bot) handleTasksCmd(ctx context.Context, chatID, userID int64, parts []string) string {
	if b.taskRepo == nil {
		return "Tasks unavailable: task repository not configured."
	}
	filter := persistence.TaskFilter{PageSize: 15}
	if len(parts) > 1 && strings.TrimSpace(parts[1]) != "" {
		project := strings.TrimSpace(parts[1])
		if !b.UserCanAccessProject(userID, project) {
			return fmt.Sprintf("You are not authorized for project '%s'.", project)
		}
		filter.ProjectID = &project
	} else if allowed := b.AllowedProjectsForUser(userID); !slices.Contains(allowed, authz.AllProjects) {
		// Scoped user, no explicit project: constrain to the allowlist in one
		// query. The filter reads an empty list as every project.
		if len(allowed) == 0 {
			return NoProjectText
		}
		filter.ProjectIDs = allowed
	}
	tasks, err := b.taskRepo.List(ctx, filter)
	if err != nil {
		b.logger.Error().Err(err).Msg("/tasks: list failed")
		return msgListUnavailable // never the error text (#916 item 3)
	}
	if len(tasks) == 0 {
		return "📭 No recent tasks."
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "🗂 %d recent task(s):\n\n", len(tasks))
	view := b.taskTextView(ctx, chatID)
	for _, t := range tasks {
		title := taskTitleFromPayload(t.Payload, 60, view)
		if title == "" {
			title = t.ID
		}
		fmt.Fprintf(&sb, "• [%s] %s\n  /status %s\n\n", taskstatus.Label(t.Status), title, t.ID)
	}
	return sb.String()
}

// loadScopedTask fetches a task by id and enforces the caller's project scope.
// Returns (task, "") on success or (nil, message) with an operator-facing
// reason (missing id / not found / not authorized) to send back verbatim.
func (b *Bot) loadScopedTask(ctx context.Context, userID int64, parts []string, usage string) (*persistence.Task, string) {
	if b.taskRepo == nil {
		return nil, "Task repository not configured."
	}
	if len(parts) < 2 || strings.TrimSpace(parts[1]) == "" {
		return nil, usage
	}
	id := strings.TrimSpace(parts[1])
	t, err := b.taskRepo.Get(ctx, id)
	if err != nil || t == nil {
		return nil, fmt.Sprintf("Task '%s' not found.", id)
	}
	// Scope check AFTER load, phrased as not-found so a scoped operator can't
	// probe the existence of other projects' task IDs.
	if !b.UserCanAccessProject(userID, t.ProjectID) {
		return nil, fmt.Sprintf("Task '%s' not found.", id)
	}
	return t, ""
}

// handleStatusCmd implements /status <id> — a task's status + last step,
// composed from the task row + its current/most-recent execution.
//
// The task's last error takes the chat's view (#497 L3): raw only in an
// admin-linked user's private chat, scrubbed before the cut elsewhere.
func (b *Bot) handleStatusCmd(ctx context.Context, chatID, userID int64, parts []string) string {
	t, msg := b.loadScopedTask(ctx, userID, parts, "Usage: /status <task-id>")
	if t == nil {
		return msg
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Task %s\n  Project: %s\n  Status: %s", t.ID, t.ProjectID, taskstatus.Label(t.Status))
	if t.MaxAttempts > 0 {
		fmt.Fprintf(&sb, "  (attempt %d/%d)", t.Attempt, t.MaxAttempts)
	}
	if t.CurrentPhase != nil && *t.CurrentPhase != "" {
		fmt.Fprintf(&sb, "\n  Phase: %s", *t.CurrentPhase)
	}
	if b.execRepo != nil {
		if exec, err := b.execRepo.GetByTaskID(ctx, t.ID); err == nil && exec != nil {
			if exec.CurrentStepID != nil && *exec.CurrentStepID != "" {
				fmt.Fprintf(&sb, "\n  Current step: %s", *exec.CurrentStepID)
			}
			if len(exec.CompletedSteps) > 0 {
				fmt.Fprintf(&sb, "\n  Completed steps: %d", len(exec.CompletedSteps))
			}
		}
	}
	if t.LastError != nil && *t.LastError != "" {
		fmt.Fprintf(&sb, "\n  Last error: %s", chatview.Cut(b.taskTextView(ctx, chatID)(*t.LastError), 200))
	}
	return sb.String()
}

// handleCancelCmd implements /cancel <id> through the shared cancel primitive
// (05-scheduler.md §4.11): the atomic conditional write, then — only if the
// row moved — the executor stops the running execution, unblocks a waiting
// parent and cascades to children. The comment here used to say "the
// scheduler/executor reaper tears down any running process"; no such reaper
// exists, and the container ran on (GitHub #300 audit, site #6).
func (b *Bot) handleCancelCmd(ctx context.Context, userID int64, parts []string) string {
	t, msg := b.loadScopedTask(ctx, userID, parts, "Usage: /cancel <task-id>")
	if t == nil {
		return msg
	}
	return b.cancelScopedTask(ctx, t)
}

// cancelScopedTask cancels a task the user may act on (loaded through
// loadScopedTask). Shared by /cancel and /stop tasks (#644).
func (b *Bot) cancelScopedTask(ctx context.Context, t *persistence.Task) string {
	// The client surfaces' from-set (operator decision 2026-10-13, GitHub
	// #326): parked tasks cancel as from the UI; an approval is answered
	// with approve/reject, not cancelled here.
	from := persistence.ClientCancellableTaskStatuses()
	outcome, err := taskcancel.Cancel(ctx, b.taskRepo, b.taskTeardown, t.ID, from)
	if err != nil {
		b.logger.Error().Err(err).Str("task_id", t.ID).Msg("/cancel: transition failed")
		return msgCancelUnavailable
	}
	if !outcome.Transitioned {
		// Phrased from a re-read, not the snapshot loaded above, which is
		// what is stale in the race (05-scheduler §4.11 "Amended
		// 2026-10-12", GitHub #326).
		fresh, gerr := b.taskRepo.Get(ctx, t.ID)
		if gerr != nil || fresh == nil {
			return fmt.Sprintf("Task %s was not cancelled; its current status could not be read.", t.ID)
		}
		return fmt.Sprintf("Task %s was not cancelled: %s.", t.ID, taskcancel.RefusalReasonInWords(fresh.Status, from))
	}
	if outcome.TeardownErr != nil {
		b.logger.Error().Err(outcome.TeardownErr).Str("task_id", t.ID).
			Msg("/cancel: container did not stop — it may still be running")
	}
	if b.rescheduler != nil {
		b.rescheduler.Wake()
	}
	return fmt.Sprintf("🛑 Cancelled task %s.", t.ID)
}

// handleRetryCmd implements /retry <id> — re-queue a terminal (failed /
// cancelled / completed) task, bumping its attempt budget.
func (b *Bot) handleRetryCmd(ctx context.Context, userID int64, parts []string) string {
	t, msg := b.loadScopedTask(ctx, userID, parts, "Usage: /retry <task-id>")
	if t == nil {
		return msg
	}
	ok, detachErr, err := taskcancel.Retry(ctx, b.taskRepo, b.taskTeardown, t.ID, 1, t.MaxAttempts)
	if detachErr != nil {
		b.logger.Warn().Err(detachErr).Str("task_id", t.ID).Msg("/retry: the last attempt's children could not be detached")
	}
	if err != nil {
		b.logger.Error().Err(err).Str("task_id", t.ID).Msg("/retry: requeue failed")
		return msgRetryUnavailable
	}
	if !ok {
		return fmt.Sprintf("Task %s can't be retried in status %s (only failed / cancelled / completed tasks).", t.ID, taskstatus.Label(t.Status))
	}
	if b.rescheduler != nil {
		b.rescheduler.Wake()
	}
	return fmt.Sprintf("🔁 Re-queued task %s.", t.ID)
}

// The task-control replies for a store failure: fixed sentences, the error
// only in the log (Telegram task-control design, Amendment 2026-11-25,
// #916 item 3). The chat model's tools use the same words.
const (
	msgListUnavailable   = "Could not list tasks right now. Try again in a moment."
	msgCancelUnavailable = "Could not cancel the task right now. Try again in a moment."
	msgRetryUnavailable  = "Could not retry the task right now. Try again in a moment."
)
