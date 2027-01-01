package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/taskanswer"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/scheduler"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/taskcancel"
)

// Phase 26+27 of the conversational task lifecycle (LLD §5.1).
//
// The task detail template (task_detail.html) renders three new
// panels when taskMessageRepo is wired: conversation thread,
// open-checkpoint card, scratchpad summary. Operator actions
// (compose, answer, amend, pause/resume/close) post to these
// handlers, which mirror the api package's logic exactly so the
// state machine can't disagree depending on which surface the
// operator used.

const uiInspectMaxBytes = 64 * 1024

// TaskConversationView is the UI-facing struct mounted on
// TaskDetailData. Empty when conversational lifecycle isn't wired
// or the task has no messages yet.
type TaskConversationView struct {
	Enabled  bool
	Messages []*persistence.TaskMessage
	// Restricted marks the messages under an active Art 18 restriction
	// (GitHub #989, GDPR design §4.27.2 item 3): the operator still reads
	// them, marked, so no one acts on them.
	Restricted     map[string]bool
	OpenCheckpoint *persistence.TaskMessage
	// CheckpointPayload is the parsed metadata of OpenCheckpoint
	// so the template can render options/draft/task_for_human
	// without re-parsing JSON inside the template.
	CheckpointPayload *CheckpointView
	Scratchpad        *persistence.TaskScratchpad
	// ScratchpadOpenQuestions is the list pulled out of the
	// scratchpad's JSON so the template can range over it.
	ScratchpadOpenQuestions []string
	// PhaseTracker shows the operator the lead's phase progress.
	PhaseTracker []PhaseEntry
	// Closeable drives the Close button. Pause and Resume moved to
	// TaskDetailData.Controls (taskStatusControls, GitHub #375).
	Closeable bool
}

// CheckpointView mirrors the executor's CheckpointPayload but
// flattened for templates. The lead's default_if_no_response is left out:
// nothing applies it (GitHub #1409).
type CheckpointView struct {
	Kind         string
	Question     string
	Options      []CheckpointOptionView
	TaskForHuman string
	Draft        string
	ExpectedBy   string
	// AsksBudget: the option "increase" needs an amount (budget_usd).
	AsksBudget bool
}

// CheckpointOptionView is one row in a decision checkpoint.
type CheckpointOptionView struct {
	ID    string
	Label string
}

// PhaseEntry is one row in the phase tracker sidebar.
type PhaseEntry struct {
	Name      string
	Status    string
	IsCurrent bool
}

// loadConversationView builds the TaskConversationView for the
// task detail handler. Best-effort — any read error surfaces as
// "no conversation yet" rather than failing the page.
func (s *Server) loadConversationView(ctx context.Context, task *persistence.Task) TaskConversationView {
	view := TaskConversationView{
		Enabled: s.taskMessageRepo != nil,
	}
	if !view.Enabled || task == nil {
		return view
	}
	msgs, err := s.taskMessageRepo.List(ctx, persistence.TaskMessageFilter{
		TaskID: task.ID,
		Limit:  200,
	})
	if err == nil {
		view.Messages = msgs
		view.Restricted = s.restrictionMarks(ctx, persistence.TextTableTaskMessages, taskMessageIDs(msgs))
	}

	// Unified-timeline merge (2026-05-26): interleave task-scoped
	// steering hints as synthetic TaskMessage rows with
	// MessageKind="hint". The merge happens here rather than in
	// the template so the existing render loop (which already
	// switches on MessageKind for colour + label) doesn't have to
	// learn a second slice. Best-effort — a hint-repo error
	// degrades to "messages only", same as the legacy path.
	if s.hintRepo != nil {
		if hints, hErr := s.hintRepo.ListByTask(ctx, task.ID); hErr == nil && len(hints) > 0 {
			view.Messages = mergeHintsIntoMessages(view.Messages, hints)
		}
	}

	if task.OpenCheckpointID != nil {
		if cp, err := s.taskMessageRepo.GetOpenCheckpoint(ctx, task.ID); err == nil && cp != nil {
			view.OpenCheckpoint = cp
			if cp.Metadata != nil {
				if cv := parseCheckpointView(cp.Metadata); cv != nil {
					view.CheckpointPayload = cv
				}
			}
		}
	}

	if s.taskScratchpadRepo != nil {
		if sp, err := s.taskScratchpadRepo.Get(ctx, task.ID); err == nil && sp != nil {
			view.Scratchpad = sp
			view.ScratchpadOpenQuestions = parseScratchpadQuestions(sp.OpenQuestions)
			view.PhaseTracker = buildPhaseTracker(sp)
		}
	}

	view.Closeable = task.Status == persistence.TaskStatusCompleted ||
		task.Status == persistence.TaskStatusAwaitingInput ||
		task.Status == persistence.TaskStatusAwaitingExternal
	// Pause and Resume are no longer decided here: taskStatusControls decides
	// them with Cancel, Requeue and Watch live for both layouts (GitHub #375).
	return view
}

// mergeHintsIntoMessages interleaves task-scoped steering hints
// into the conversation thread as synthetic TaskMessage rows with
// MessageKind="hint" (TaskMessageKindHint). Returned slice is
// sorted by CreatedAt ascending — the order the existing template
// already expects. Each hint becomes one synthetic message whose:
//
//   - AuthorKind: "operator" (mirrors the live page's compose box)
//   - MessageKind: "hint" — drives the dedicated colour + 💡 badge
//     in task_detail's render switch
//   - Content: the hint's content, prefixed with an applied/pending
//     marker so the operator can see the state at a glance
//   - Metadata: JSON {hint_id, scope, applied_at, step_id} so
//     future template logic can drill into the original hint
//
// The synthetic rows are NOT persisted to task_messages — they're
// materialised at render time only. Hint state changes (applied →
// consumed) are reflected on the next page render.
func mergeHintsIntoMessages(msgs []*persistence.TaskMessage, hints []*persistence.ExecutionHint) []*persistence.TaskMessage {
	if len(hints) == 0 {
		return msgs
	}
	merged := make([]*persistence.TaskMessage, 0, len(msgs)+len(hints))
	merged = append(merged, msgs...)
	for _, h := range hints {
		if h == nil {
			continue
		}
		applied := "pending"
		if h.AppliedAt != nil {
			applied = "applied " + h.AppliedAt.Format("Jan 02 15:04 MST")
		}
		// Compact two-line content: state badge first, then the
		// hint body. The template's renderMarkdown handles the
		// rest without needing a new template branch.
		content := "_steering hint (" + applied + ")_\n\n" + h.Content
		meta, _ := json.Marshal(map[string]any{
			"hint_id":    h.ID,
			"applied_at": h.AppliedAt,
			"step_id":    h.StepID,
			"scope":      "task",
		})
		merged = append(merged, &persistence.TaskMessage{
			ID:          "hintmsg_" + h.ID,
			TaskID:      h.TaskID,
			AuthorKind:  persistence.TaskMessageAuthorOperator,
			MessageKind: persistence.TaskMessageKindHint,
			Content:     content,
			Metadata:    meta,
			CreatedAt:   h.CreatedAt,
		})
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].CreatedAt.Before(merged[j].CreatedAt)
	})
	return merged
}

func parseCheckpointView(meta []byte) *CheckpointView {
	var raw struct {
		Kind         string `json:"kind"`
		Question     string `json:"question"`
		TaskForHuman string `json:"task_for_human"`
		Draft        string `json:"draft"`
		ExpectedBy   string `json:"expected_by"`
		Options      []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"options"`
	}
	if err := json.Unmarshal(meta, &raw); err != nil {
		return nil
	}
	out := &CheckpointView{
		Kind:         raw.Kind,
		Question:     raw.Question,
		TaskForHuman: raw.TaskForHuman,
		Draft:        raw.Draft,
		ExpectedBy:   raw.ExpectedBy,
		AsksBudget:   api.IsBudgetCheckpoint(meta),
	}
	for _, o := range raw.Options {
		out.Options = append(out.Options, CheckpointOptionView{ID: o.ID, Label: o.Label})
	}
	return out
}

func parseScratchpadQuestions(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	var out []string
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

func buildPhaseTracker(sp *persistence.TaskScratchpad) []PhaseEntry {
	if sp == nil || len(sp.PhaseHistory) == 0 {
		return nil
	}
	var raw []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(sp.PhaseHistory, &raw); err != nil {
		return nil
	}
	out := make([]PhaseEntry, 0, len(raw))
	for _, p := range raw {
		out = append(out, PhaseEntry{
			Name:      p.Name,
			Status:    p.Status,
			IsCurrent: sp.CurrentPhase != nil && *sp.CurrentPhase == p.Name,
		})
	}
	return out
}

// ----------------------------------------------------------------
// Action handlers — POST endpoints under /ui/tasks/<id>/...
// ----------------------------------------------------------------

// TaskConversationAction multiplexes the per-action POST routes.
// Path shape on the wire: /ui/tasks/{id}/{action}, where action is
// one of: message | directive | answer | amend | pause | resume | close.
//
// By the time this handler runs the /ui prefix has already been
// stripped by uiSubtreeHandler, so r.URL.Path is /tasks/{id}/{action}.
//
// Each action mutates state via the same atomic primitives the
// API handlers use (TaskMessageRepository + TaskRepository.
// TransitionConditional). After the mutation, a non-HTMX caller is
// redirected back to the task detail page with a notice query param
// so the toast banner explains what happened (POST-redirect-GET,
// unchanged since Phase 26+27). An HTMX caller (HX-Request header —
// the inbox's inline approve/reject/answer controls, task 4.3 design
// §5.6) instead gets the re-rendered attention-queue row fragment, so
// the item resolves in place without leaving the page.
func (s *Server) TaskConversationAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.taskMessageRepo == nil || s.taskRepo == nil {
		http.Error(w, "task lifecycle not configured", http.StatusServiceUnavailable)
		return
	}
	// Every action here writes as the operator; an agent's per-task key is
	// never the operator (task-lifecycle design §17.6, GitHub #463).
	if api.IsAgentKey(r.Context()) {
		http.Error(w, "AGENT_KEY_NOT_OPERATOR: an agent's key cannot write as the operator", http.StatusForbidden)
		return
	}

	// Path is /tasks/{id}/{action} after the /ui prefix is stripped
	// upstream; tolerate both shapes so the handler works regardless
	// of whether someone wires it directly under /ui or behind the
	// subtree handler.
	trimmed := strings.TrimPrefix(r.URL.Path, "/ui")
	trimmed = strings.TrimPrefix(trimmed, "/tasks/")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	taskID := parts[0]
	action := parts[1]

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	task, err := s.taskRepo.Get(ctx, taskID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Multi-tenant scope gate (S1, audit 2026-07-03): a project-scoped caller
	// must not drive conversation/lifecycle actions on another tenant's task.
	// The /tasks/{id} route carries no project segment, so the scope check
	// must happen here, after the load — mirroring TaskCancel/TaskRetry.
	if task != nil && !s.uiRequireProjectScope(w, r, task.ProjectID) {
		return
	}

	notice := ""
	switch action {
	case "message", "directive":
		notice = s.uiPostMessage(ctx, task, r, persistence.TaskMessageKindMessage, action == "directive")
	case "answer":
		notice = s.uiAnswerCheckpoint(ctx, task, r)
	case "amend":
		notice = s.uiAmendBrief(ctx, task, r)
	case "pause":
		notice = s.uiPauseTask(ctx, task)
	case "resume":
		notice = s.uiResumeTask(ctx, task)
	case "close":
		notice = s.uiCloseTask(ctx, task, r)
	case "approve":
		notice = s.uiApproveTask(ctx, task)
	case "reject":
		notice = s.uiRejectTask(ctx, task)
	default:
		http.Error(w, "unknown action: "+action, http.StatusBadRequest)
		return
	}

	// Task 4.3 (design §5.6): an inline attention-queue action arrives
	// via htmx's hx-post, which always sends HX-Request. Return the
	// re-rendered row fragment instead of the legacy redirect so the
	// item resolves in place — the decision happens where it's shown.
	// Non-HTMX callers (curl, the task-detail page's plain <form>
	// posts, any future integration) are unaffected: no HX-Request
	// header, same 303 as before this task.
	if r.Header.Get("HX-Request") != "" {
		tellHTMX(w, taskNotices[notice])
		s.renderInboxItemFragment(w, r.WithContext(ctx), taskID)
		return
	}

	target := fmt.Sprintf("/ui/tasks/%s", taskID)
	if notice != "" {
		target += "?notice=" + notice
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) uiPostMessage(ctx context.Context, task *persistence.Task, r *http.Request, defaultKind string, isDirective bool) string {
	content := strings.TrimSpace(r.FormValue("content"))
	if content == "" {
		return "empty-message"
	}
	// A cut before the seam: rune-safe, and a straddling secret-alphabet run
	// is dropped whole, so the seam is never handed a credential's head
	// (chat-audit design §9.2.5 for the REST cap; GitHub #414 for this one).
	content = auditredact.CutBeforeScan(content, uiInspectMaxBytes)
	kind := defaultKind
	if isDirective {
		kind = persistence.TaskMessageKindDirective
	}
	// The server names the author; the form's "author" is only a bounded
	// label in metadata (task-lifecycle design §17, GitHub #432).
	authorID, authorLabel := api.TaskMessageAuthor(r.Context(), r.FormValue("author"))
	msg := &persistence.TaskMessage{
		TaskID:      task.ID,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		MessageKind: kind,
		Content:     content,
		CreatedAt:   time.Now().UTC(),
	}
	if authorID != "" {
		msg.AuthorID = &authorID
	}
	if authorLabel != "" {
		msg.Metadata, _ = json.Marshal(map[string]any{api.ClientSuppliedAuthorKey: authorLabel})
	}
	if err := s.taskMessageRepo.Insert(ctx, msg); err != nil {
		s.logger.Error().Err(err).Str("task_id", task.ID).Msg("uiPostMessage: insert failed")
		return "message-failed"
	}
	// Phase 80 — push the new message to any SSE subscribers so
	// the conversation pane re-renders without polling. Best-effort;
	// a missing/full bus drops silently.
	if s.sseBus != nil {
		s.sseBus.Publish(task.ID, SSEEvent{Kind: "message", Data: "new-message"})
	}
	// Re-queue policy mirrors the API handler in
	// task_conversation_handlers.go — keep these two surfaces in
	// lockstep so the state machine can't disagree depending on
	// which client the operator used.
	//
	// Two strategies depending on origin (LLD §7.0):
	//
	//  - Waiting states (AWAITING_INPUT / AWAITING_EXTERNAL): the
	//    task didn't fail, it was at-rest. TransitionConditional
	//    clears the lease; attempt counter untouched.
	//
	//  - Terminal states (FAILED / CANCELLED / COMPLETED): the
	//    operator is course-correcting a bad outcome.
	//    RequeueTerminalTask resets attempt=1 (granting a fresh
	//    max_attempts budget), preserves max_attempts, and
	//    clears last_error / last_error_class atomically. CLOSED
	//    is intentionally excluded — archival is one-way.
	requeued := false
	switch task.Status {
	case persistence.TaskStatusAwaitingInput,
		persistence.TaskStatusAwaitingExternal:
		ok, _ := s.taskRepo.TransitionConditional(ctx, task.ID,
			[]persistence.TaskStatus{task.Status},
			persistence.TaskStatusQueued,
			persistence.TransitionOpts{ClearLease: true})
		requeued = ok
	case persistence.TaskStatusFailed,
		persistence.TaskStatusCancelled,
		persistence.TaskStatusCompleted:
		ok, detachErr, err := taskcancel.Reopen(ctx, s.taskRepo, s.cancelTeardown(), task)
		if detachErr != nil || err != nil {
			s.logger.Warn().Err(errors.Join(detachErr, err)).Str("task_id", task.ID).Msg("uiPostMessage: re-queue of an ended task")
		}
		requeued = ok
	}
	if requeued {
		if s.rescheduler != nil {
			s.rescheduler.Wake()
		}
		if s.sseBus != nil {
			s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: "QUEUED"})
		}
	}
	if isDirective {
		if requeued {
			return "directive-requeued"
		}
		return "directive-recorded"
	}
	if requeued {
		return "message-requeued"
	}
	return "message-sent"
}

// clampTaskBudget applies the project's optional MaxTaskBudgetUSD ceiling to a
// requested per-task budget, returning the (possibly clamped) value and whether
// the clamp reduced it. Nil-safe on registry/project.
func (s *Server) clampTaskBudget(projectID string, requested float64) (float64, bool) {
	if s.projectReg == nil {
		return requested, false
	}
	proj := s.projectReg.GetProject(projectID)
	if proj == nil {
		return requested, false
	}
	clamped := budget.ClampTaskBudget(proj, requested)
	return clamped, clamped < requested
}

func (s *Server) uiAnswerCheckpoint(ctx context.Context, task *persistence.Task, r *http.Request) string {
	checkpointID := strings.TrimSpace(r.FormValue("checkpoint_id"))
	content := strings.TrimSpace(r.FormValue("content"))
	choice := strings.TrimSpace(r.FormValue("choice"))
	// The server names the author; the form's "author" is only a bounded
	// label in metadata (task-lifecycle design §17, GitHub #432).
	authorID, authorLabel := api.TaskMessageAuthor(r.Context(), r.FormValue("author"))
	if checkpointID == "" {
		return "missing-checkpoint"
	}
	if content == "" && choice == "" {
		return "empty-answer"
	}
	if err := scheduler.ValidateTransition(task.Status, persistence.TaskStatusQueued, scheduler.TriggerOperatorAnswer); err != nil {
		return "checkpoint-stale"
	}
	if task.OpenCheckpointID == nil || *task.OpenCheckpointID != checkpointID {
		return "checkpoint-resolved"
	}

	// Per-task cost governor resume (LLD 2026-07-24 §3.6, impl review I2/I3/I5):
	// budget `decision` checkpoints resume through this same answer path,
	// branching on the option. "increase" raises the budget (admin-class only)
	// then re-queues; "abandon" cancels; anything else re-queues without a raise.
	// Auth + parse happen BEFORE writes so a non-admin's rejected attempt leaves
	// no answer/resolution behind.
	var budgetIncrease, budgetAbandon, budgetClampHit bool
	var budgetNewUSD float64
	// Taint-review resume twin (taint-lineage-tracking §4.5): mirrors the API
	// AnswerCheckpoint untrusted_review branch. "allow" (admin-class only)
	// records the D7 latch then re-runs; "cancel" blocks.
	var taintAllow, taintCancel bool
	var taintSourceSetHash, taintExecutionID string
	// The abort option of a recovery question ends the task (GitHub #1409).
	var aborts bool
	var question json.RawMessage
	cp, cerr := s.taskMessageRepo.GetOpenCheckpoint(ctx, task.ID)
	if cerr != nil && !errors.Is(cerr, persistence.ErrNotFound) {
		s.logger.Error().Err(cerr).Str("task_id", task.ID).Msg("uiAnswerCheckpoint: the question could not be read")
		return "answer-failed"
	}
	if cp != nil {
		question = cp.Metadata
		switch {
		case api.IsBudgetCheckpoint(cp.Metadata):
			switch choice {
			case "increase":
				budgetIncrease = true
			case "abandon":
				budgetAbandon = true
			}
		case api.IsTaintReviewCheckpoint(cp.Metadata):
			switch choice {
			case "allow":
				taintAllow = true
			case "cancel":
				taintCancel = true
			}
			taintSourceSetHash = taintlineage.CheckpointSourceSetHash(cp.Metadata)
			if cp.ExecutionID != nil {
				taintExecutionID = *cp.ExecutionID
			}
		default:
			_, aborts = taskanswer.Aborts(cp.Metadata, choice, content)
		}
	}
	if taintAllow {
		adminClass := !api.IsAuthEnabledFromContext(r.Context()) || api.SessionRoleFromContext(r.Context()) == auth.RoleAdmin
		if !adminClass {
			return "taint-admin-required"
		}
	}
	if budgetIncrease {
		adminClass := !api.IsAuthEnabledFromContext(r.Context()) || api.SessionRoleFromContext(r.Context()) == auth.RoleAdmin
		if !adminClass {
			return "budget-admin-required"
		}
		raw := strings.TrimSpace(r.FormValue("budget_usd"))
		reqBudget, perr := strconv.ParseFloat(raw, 64)
		if perr != nil || !budget.ValidTaskBudgetUSD(reqBudget) {
			return "budget-value-required"
		}
		budgetNewUSD, budgetClampHit = s.clampTaskBudget(task.ProjectID, reqBudget)
		// Before anything is written: a refusal after the answer left the task
		// waiting with its question closed, so nobody could answer it any more.
		var project *registry.Project
		if s.projectReg != nil {
			project = s.projectReg.GetProject(task.ProjectID)
		}
		if budgetNewUSD <= budget.EffectiveTaskBudgetUSD(project, task.BudgetUSD) {
			if budgetClampHit {
				return "budget-clamped-no-increase"
			}
			return "budget-not-raised"
		}
	}

	// Choice-only answers must still carry readable Content: the chat
	// log renders Content, and the lead agent's conversation view reads
	// Content — an empty answer is invisible to both (regression: task
	// …a691c512ebd1c4fd, the lead re-asked an already-answered
	// checkpoint). Resolve the option label from the open checkpoint's
	// metadata; fall back to the raw choice id when it doesn't resolve.
	if content == "" && choice != "" {
		content = choice
		if label := persistence.CheckpointOptionLabel(question, choice); label != "" {
			content = label
		}
	}
	answerMeta := map[string]any{"choice": choice}
	if authorLabel != "" {
		answerMeta[api.ClientSuppliedAuthorKey] = authorLabel
	}
	meta, _ := json.Marshal(answerMeta)
	// The one answer write path (GitHub #1114 part 2). A failed resolve now
	// stops here, as the REST answer does, instead of resuming a task whose
	// checkpoint is still open.
	answerID, err := taskanswer.Record(ctx, s.taskMessageRepo, taskanswer.Input{
		TaskID: task.ID, CheckpointID: checkpointID, Content: content, Metadata: meta, Principal: authorID})
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", task.ID).Msg("uiAnswerCheckpoint: answer write failed")
		return "answer-failed"
	}

	// Budget "increase & resume": clamped, strictly-increasing raise + guarded
	// AWAITING_INPUT→QUEUED in one update (F2 race guard).
	if budgetIncrease {
		raised, rerr := s.taskRepo.RaiseTaskBudget(ctx, task.ID, budgetNewUSD, true)
		if rerr != nil {
			s.logger.Error().Err(rerr).Str("task_id", task.ID).Msg("uiAnswerCheckpoint: budget raise+resume failed")
			return "answer-failed"
		}
		if !raised {
			if budgetClampHit {
				return "budget-clamped-no-increase"
			}
			return "checkpoint-stale"
		}
		if s.rescheduler != nil {
			s.rescheduler.Wake()
		}
		if s.sseBus != nil {
			s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: "QUEUED"})
			s.sseBus.Publish(task.ID, SSEEvent{Kind: "message", Data: "budget-raised"})
		}
		return "budget-raised"
	}

	// Budget "abandon", and taint-review "cancel" (blocking the write):
	// cancel the parked task.
	if budgetAbandon || taintCancel {
		outcome, err := taskcancel.Cancel(ctx, s.taskRepo, s.cancelTeardown(), task.ID,
			[]persistence.TaskStatus{persistence.TaskStatusAwaitingInput})
		return s.parkedCancelled(task.ID, "task-cancelled", outcome, err)
	}
	if aborts {
		outcome, err := taskanswer.Abort(ctx, s.taskRepo, s.taskMessageRepo, s.cancelTeardown(), task.ID, question, choice, answerID)
		return s.parkedCancelled(task.ID, "task-aborted", outcome, err)
	}

	// Taint-review "allow" (admin-class, gated above): record the D7 latch for
	// the reviewed source set before the resume, then fall through to the normal
	// AWAITING_INPUT→QUEUED re-run.
	if taintAllow && taintSourceSetHash != "" {
		marker := &persistence.TaskMessage{
			TaskID:      task.ID,
			AuthorKind:  persistence.TaskMessageAuthorSystem,
			MessageKind: persistence.TaskMessageKindSystem,
			Content:     "untrusted-content review cleared for the reviewed source set",
			Metadata:    taintlineage.LatchMarkerMetadata(taintSourceSetHash),
		}
		if taintExecutionID != "" {
			marker.ExecutionID = &taintExecutionID
		}
		if err := s.taskMessageRepo.Insert(ctx, marker); err != nil {
			s.logger.Warn().Err(err).Str("task_id", task.ID).Msg("uiAnswerCheckpoint: failed to record taint review latch")
		}
	}

	ok, err := taskanswer.Resume(ctx, s.taskRepo, task.ID)
	if err != nil {
		// A database error, not a lost race (GitHub #1114 part 2).
		s.logger.Error().Err(err).Str("task_id", task.ID).Msg("uiAnswerCheckpoint: transition failed")
		return "answer-failed"
	}
	if !ok {
		return "checkpoint-stale"
	}
	if s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	if s.sseBus != nil {
		s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: "QUEUED"})
		s.sseBus.Publish(task.ID, SSEEvent{Kind: "message", Data: "answer-sent"})
	}
	return "answer-sent"
}

func (s *Server) uiAmendBrief(ctx context.Context, task *persistence.Task, r *http.Request) string {
	newBrief := strings.TrimSpace(r.FormValue("new_brief"))
	reason := strings.TrimSpace(r.FormValue("reason"))
	// The server names the author; the form's "author" is only a bounded
	// label in metadata (task-lifecycle design §17, GitHub #432).
	authorID, authorLabel := api.TaskMessageAuthor(r.Context(), r.FormValue("author"))
	if newBrief == "" {
		return "empty-amend"
	}
	if scheduler.IsTerminalTaskStatus(task.Status) {
		return "task-terminal"
	}
	body := newBrief
	if reason != "" {
		body = reason + "\n\n---\n\n" + body
	}
	amendMeta := map[string]any{"kind": "brief_amendment", "reason": reason}
	if authorLabel != "" {
		amendMeta[api.ClientSuppliedAuthorKey] = authorLabel
	}
	meta, _ := json.Marshal(amendMeta)
	msg := &persistence.TaskMessage{
		TaskID:      task.ID,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		MessageKind: persistence.TaskMessageKindDirective,
		Content:     body,
		Metadata:    meta,
		CreatedAt:   time.Now().UTC(),
	}
	if authorID != "" {
		msg.AuthorID = &authorID
	}
	if err := s.taskMessageRepo.Insert(ctx, msg); err != nil {
		return "amend-failed"
	}
	requeued := false
	if !scheduler.IsTerminalTaskStatus(task.Status) &&
		task.Status != persistence.TaskStatusRunning &&
		task.Status != persistence.TaskStatusLeased {
		now := time.Now().UTC()
		ok, _ := s.taskRepo.TransitionConditional(ctx, task.ID,
			[]persistence.TaskStatus{
				persistence.TaskStatusPending,
				persistence.TaskStatusAwaitingInput,
				persistence.TaskStatusAwaitingExternal,
				persistence.TaskStatusCompleted,
				persistence.TaskStatusPaused,
				persistence.TaskStatusQueued,
			},
			persistence.TaskStatusQueued,
			persistence.TransitionOpts{BriefAmendedAt: &now, ClearLease: true})
		requeued = ok
	}
	if requeued && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	return "brief-amended"
}

// uiPauseTask is the pause-specific handler. RUNNING tasks must
// route through executor.Pause so the in-flight goroutine gets
// SIGTERM + ctx-cancel; otherwise the goroutine runs to
// completion (success or failure) and overwrites task.Status with
// FAILED/COMPLETED 24s+ later, masking the operator's intent.
//
// Live evidence: T-…1c44 (2026-05-23) — UI pause flipped
// task.Status to PAUSED via uiSimpleFlip but executor's goroutine
// kept running, hit the merge step, and handleFailure overwrote
// PAUSED with FAILED.
//
// For non-RUNNING states (PENDING / QUEUED / LEASED /
// WAITING_FOR_CHILDREN / AWAITING_*), there is no executor
// goroutine to cancel; the bare TransitionConditional path is
// correct.
func (s *Server) uiPauseTask(ctx context.Context, task *persistence.Task) string {
	// Ask the executor's live map FIRST, whatever the status snapshot says
	// (05-scheduler.md §4.8). executor.Pause stops the container, flips
	// execution_status + task.Status to PAUSED atomically, cancels ctx, and
	// BLOCKS until the activeExecutions entry is cleared; a successful Pause
	// makes the bare TransitionConditional below redundant. Until 2026-09-09
	// this was gated on `task.Status == RUNNING`, and a LEASED snapshot that
	// reached RUNNING before the bare flip got a PAUSED row over a running
	// container — the cancel path's §4.7 leak, one verb over.
	if s.executor != nil {
		err := s.executor.Pause(task.ID)
		switch {
		case err == nil:
			// executor.Pause already flipped task.Status to PAUSED.
			s.recordFlip(ctx, task, "paused")
			if s.sseBus != nil {
				s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: string(persistence.TaskStatusPaused)})
			}
			return "paused"
		case errors.Is(err, executor.ErrNoActiveExecution):
			// Nothing running here: the bare flip below.
		default:
			// There WAS a live execution and stopping it failed. A PAUSED
			// row over a running container is the state §4.8 forbids;
			// surface the failure instead of flipping around it.
			s.logger.Error().Err(err).Str("task_id", task.ID).Msg("uiPauseTask: executor.Pause failed")
			return "pause-failed"
		}
	}

	// Nothing running here, or no executor: the console node of a cluster, whose
	// tasks run on a worker (GitHub #1573). The bare flip may pause a task that
	// has not started, but never a RUNNING row that it could not stop.
	notice := s.uiSimpleFlip(ctx, task, executor.PausableWithoutExecution, persistence.TaskStatusPaused, "paused", false)
	if s.executor == nil && notice == "paused-stale" && task.Status == persistence.TaskStatusRunning {
		return "paused-elsewhere"
	}
	return notice
}

// uiResumeTask ends the task's pause. The executor decides what that means, as
// for REST and vornikctl (executor.ResumeTask, 05-scheduler.md §4.8).
func (s *Server) uiResumeTask(ctx context.Context, task *persistence.Task) string {
	if s.executor == nil {
		switch ran, err := executor.HasRun(ctx, s.execRepo, task.ID); {
		case err != nil:
			s.logger.Error().Err(err).Str("task_id", task.ID).Msg("uiResumeTask: its runs could not be read")
			return "resumed-failed"
		case ran: // only a worker can go on with it; the queue starts it again (GitHub #1573)
			return "resumed-elsewhere"
		}
	}
	if s.executor == nil || task.Status != persistence.TaskStatusPaused {
		return s.uiSimpleFlip(ctx, task,
			[]persistence.TaskStatus{persistence.TaskStatusPaused},
			persistence.TaskStatusQueued, "resumed", true)
	}
	to, err := s.executor.ResumeTask(task.ID)
	if errors.Is(err, executor.ErrResumeRefused) {
		return "resumed-stale"
	}
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", task.ID).Msg("uiResumeTask: executor.ResumeTask failed")
		return "resumed-failed"
	}
	s.recordFlip(ctx, task, "resumed")
	if to != persistence.TaskStatusRunning && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	if s.sseBus != nil {
		s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: string(to)})
	}
	return "resumed"
}

// uiApproveTask releases an autonomy task parked in AWAITING_APPROVAL
// into the queue. The scheduler then leases and runs it normally. See
// https://docs.vornik.io
func (s *Server) uiApproveTask(ctx context.Context, task *persistence.Task) string {
	return s.uiSimpleFlip(ctx, task,
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval},
		persistence.TaskStatusQueued, "approved", true)
}

// parkedCancelled is what the console says and logs after an answer cancelled
// a task parked in AWAITING_INPUT (budget "abandon", taint-review "cancel", a
// recovery question's "abort") through the cancel primitive (05-scheduler
// §4.11, GitHub #304): the conditional write, then the parent unblock and the
// child cascade. The lease is cleared by the write itself (a CANCELLED row
// holds none, §4.9).
func (s *Server) parkedCancelled(taskID, notice string, outcome taskcancel.Outcome, err error) string {
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", taskID).Msg("checkpoint cancel: the task could not be cancelled")
		return "answer-failed"
	}
	if !outcome.Transitioned {
		return "checkpoint-stale"
	}
	if outcome.TeardownErr != nil {
		s.logger.Error().Err(outcome.TeardownErr).Str("task_id", taskID).
			Msg("checkpoint cancel: container did not stop — it may still be running")
	}
	if s.sseBus != nil {
		s.sseBus.Publish(taskID, SSEEvent{Kind: "status", Data: "CANCELLED"})
	}
	return notice
}

// uiRejectTask declines an approval-gated task — it never runs.
func (s *Server) uiRejectTask(ctx context.Context, task *persistence.Task) string {
	return s.uiSimpleFlip(ctx, task,
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval},
		persistence.TaskStatusCancelled, "rejected", false)
}

// recordFlip writes who paused, resumed, approved or rejected a task, after
// the change (taskanswer.RecordDecision). A record that cannot be written is logged.
func (s *Server) recordFlip(ctx context.Context, task *persistence.Task, did string) {
	author, _ := api.TaskMessageAuthor(ctx, "")
	if err := taskanswer.RecordDecision(ctx, s.taskMessageRepo, taskanswer.Decision{TaskID: task.ID, Did: did, From: task.Status, Author: author}); err != nil {
		s.logger.Error().Err(err).Str("task_id", task.ID).Str("author", author).Msg(did + ": done, but its record could not be written")
	}
}

func (s *Server) uiSimpleFlip(ctx context.Context, task *persistence.Task,
	from []persistence.TaskStatus, to persistence.TaskStatus, verb string, wakeOnSuccess bool,
) string {
	var ok bool
	if to == persistence.TaskStatusCancelled {
		// A cancel goes through the primitive (05-scheduler §4.11, GitHub
		// #304): the parent unblock and the child cascade after the write.
		outcome, err := taskcancel.Cancel(ctx, s.taskRepo, s.cancelTeardown(), task.ID, from)
		if err != nil {
			// A failed write is not a stale row (review-20261009-7123 F3).
			s.logger.Error().Err(err).Str("task_id", task.ID).Msg(verb + ": cancel failed")
			return verb + "-failed"
		}
		ok = outcome.Transitioned
		if outcome.TeardownErr != nil {
			s.logger.Error().Err(outcome.TeardownErr).Str("task_id", task.ID).
				Msg(verb + ": container did not stop — it may still be running")
		}
	} else {
		opts := persistence.TransitionOpts{}
		if to == persistence.TaskStatusQueued {
			opts.ClearLease = true
		}
		var err error
		if ok, err = s.taskRepo.TransitionConditional(ctx, task.ID, from, to, opts); err != nil {
			s.logger.Error().Err(err).Str("task_id", task.ID).Msg(verb + ": transition failed")
			return verb + "-failed"
		}
	}
	if !ok {
		return verb + "-stale"
	}
	s.recordFlip(ctx, task, verb)
	if wakeOnSuccess && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	if s.sseBus != nil {
		s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: string(to)})
	}
	return verb
}

func (s *Server) uiCloseTask(ctx context.Context, task *persistence.Task, r *http.Request) string {
	reason := strings.TrimSpace(r.FormValue("reason"))
	// The server names the author; the form's "author" is only a bounded
	// label in metadata (task-lifecycle design §17, GitHub #432).
	authorID, authorLabel := api.TaskMessageAuthor(r.Context(), r.FormValue("author"))
	if err := scheduler.ValidateTransition(task.Status, persistence.TaskStatusClosed, scheduler.TriggerOperatorClose); err != nil {
		return "close-not-eligible"
	}
	closer := authorID
	if closer == "" {
		closer = "operator"
	}
	// The parent-unblock sweep runs inside: without it a parent of a closed
	// child sat in WAITING_FOR_CHILDREN forever.
	ok, _ := taskcancel.Close(ctx, s.taskRepo, s.cancelTeardown(), task.ID,
		taskcancel.ClosableStatuses(),
		persistence.TransitionOpts{ClosedBy: &closer, SetClosedAtNow: true, ClearLease: true})
	if !ok {
		return "close-stale"
	}
	// Only now, as in the API's CloseTask (GitHub #1558).
	if err := s.taskMessageRepo.Insert(ctx, api.TaskClosedMessage(task.ID, closer, authorLabel, reason)); err != nil {
		s.logger.Error().Err(err).Str("taskId", task.ID).Msg("ui: the task is closed, but its conversation could not say so")
	}
	if s.sseBus != nil {
		s.sseBus.Publish(task.ID, SSEEvent{Kind: "status", Data: "CLOSED"})
	}
	return "task-closed"
}

func taskMessageIDs(msgs []*persistence.TaskMessage) []string {
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}
