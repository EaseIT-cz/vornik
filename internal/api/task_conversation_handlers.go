package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/taskanswer"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/scheduler"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/taskcancel"
)

// Phase 24 of the conversational task lifecycle (LLD:
// https://docs.vornik.io §5.4).
//
// Endpoints — every operator-driven write goes through here:
//
//   POST /api/v1/projects/{p}/tasks/{id}/messages
//   GET  /api/v1/projects/{p}/tasks/{id}/messages?after=<id>&limit=<n>
//   POST /api/v1/projects/{p}/tasks/{id}/messages/{msg_id}/answer
//   POST /api/v1/projects/{p}/tasks/{id}/amend
//   POST /api/v1/projects/{p}/tasks/{id}/pause
//   POST /api/v1/projects/{p}/tasks/{id}/resume
//   POST /api/v1/projects/{p}/tasks/{id}/close
//
// All mutations:
//   1. Validate the requested transition via scheduler.ValidateTransition.
//   2. Write a task_message row BEFORE the state mutation — so even
//      a half-failed write leaves an audit breadcrumb.
//   3. Use TransitionConditional so concurrent answers / amends /
//      closures don't corrupt state. First write wins; second
//      gets 409.

const maxMessageContentBytes = 64 * 1024

// taskConversationDeps captures the shared dependency check —
// every handler in this file requires both the task message repo
// and the (existing) task repo. Centralised so each handler stays
// short.
func (s *Server) taskConversationReady() (string, bool) {
	if s.taskRepo == nil {
		return "task repository not configured", false
	}
	if s.taskMessageRepo == nil {
		return "conversational task lifecycle disabled (task_messages repo not wired)", false
	}
	return "", true
}

// taskFromRequest loads the task and verifies it lives in the URL's
// project. Returns the task on success, or writes the appropriate
// HTTP error and returns nil.
func (s *Server) taskFromRequest(w http.ResponseWriter, r *http.Request) (*persistence.Task, string, string) {
	projectID := extractProjectID(r)
	taskID := extractTaskID(r)
	if projectID == "" || taskID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and taskId are required")
		return nil, "", ""
	}
	task, err := s.taskRepo.Get(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return nil, "", ""
		}
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("failed to get task")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to load task")
		return nil, "", ""
	}
	if task.ProjectID != projectID {
		taskNotFound(w)
		return nil, "", ""
	}
	return task, projectID, taskID
}

// readJSONBody enforces a simple body cap + JSON shape on POST
// handlers. Returns false when the response was already written.
func (s *Server) readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, int64(maxMessageContentBytes)+4096)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// ----------------------------------------------------------------
// GET messages
// ----------------------------------------------------------------

// ListTaskMessages handles GET /tasks/{id}/messages.
func (s *Server) ListTaskMessages(w http.ResponseWriter, r *http.Request) {
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	// GitHub #832: a per-task key reads only its own task's thread, never a
	// sibling's (task-lifecycle design §17.8). Checked before the task is
	// looked up, so the refusal does not say whether the task exists.
	if pathTask := extractTaskID(r); mismatchedTaskScopedKey(r, pathTask) {
		s.logger.Warn().Str("task_id", pathTask).Str("path", r.URL.Path).
			Msg("task messages: refused an agent's task key on another task's thread")
		respondError(w, http.StatusForbidden, "FORBIDDEN", "an agent's task key may read only its own task's messages")
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	if reason := s.agentBuiltinRefusal(r, task.ProjectID, "get_conversation_window"); reason != "" { // GitHub #1715
		respondError(w, http.StatusForbidden, "FORBIDDEN", reason)
		return
	}
	q := r.URL.Query()
	filter := persistence.TaskMessageFilter{TaskID: taskID}
	if v := q.Get("after"); v != "" {
		filter.After = &v
	}
	if v := q.Get("limit"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			filter.Limit = n
		}
	}
	if v := q.Get("kind"); v != "" {
		filter.MessageKinds = strings.Split(v, ",")
	}
	// GitHub #989 (GDPR design §4.27.2 item 1): an agent's task key hands
	// the thread to a model, so messages under an Art 18 restriction are
	// withheld in the SQL and counted; an operator key still reads them.
	filter.WithholdRestricted = isTaskScopedKey(r)
	msgs, err := s.taskMessageRepo.List(r.Context(), filter)
	if err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("ListTaskMessages: List failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list messages")
		return
	}
	body := map[string]any{
		"taskId":   taskID,
		"messages": msgs,
		"count":    len(msgs),
	}
	if !filter.WithholdRestricted {
		if ids := s.restrictedMessageIDs(r.Context(), msgs); len(ids) > 0 {
			body["restrictedIds"] = ids
		}
	}
	if filter.WithholdRestricted {
		if c, ok := s.taskMessageRepo.(persistence.RestrictedMessageCounter); ok {
			if n, cerr := c.CountRestricted(r.Context(), taskID); cerr == nil && n > 0 {
				body["withheld"] = n
				body["withheldNote"] = persistence.WithheldLine(n, "message(s)")
				s.logger.Info().Str("task_id", taskID).Int("withheld", n).
					Msg("task messages: messages under an Art 18 restriction withheld from an agent's read")
			}
		}
	}
	respondJSON(w, http.StatusOK, body)
}

// ----------------------------------------------------------------
// POST messages — generic compose
// ----------------------------------------------------------------

// PostTaskMessageRequest is the inbound shape for compose (kind=message)
// or directive. Answers go through the dedicated /answer route.
type PostTaskMessageRequest struct {
	Kind     string          `json:"kind"` // "message" | "directive" | "note"
	Content  string          `json:"content"`
	AuthorID string          `json:"authorId,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// PostTaskMessage handles POST /tasks/{id}/messages.
//
// Allowed inbound kinds: "message", "directive". Other kinds
// (checkpoint, plan, phase_marker, note, closure_request, system)
// are written by the daemon, not the operator — they get rejected
// here. "answer" has its own route because it requires the
// checkpoint cross-reference.
func (s *Server) PostTaskMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "")
		return
	}
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	if refuseAgentTaskKey(w, r) { // §17.6, GitHub #463
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	var req PostTaskMessageRequest
	if !s.readJSONBody(w, r, &req) {
		return
	}
	switch req.Kind {
	case persistence.TaskMessageKindMessage,
		persistence.TaskMessageKindDirective:
		// allowed
	case "":
		req.Kind = persistence.TaskMessageKindMessage
	default:
		respondError(w, http.StatusBadRequest, "INVALID_KIND",
			fmt.Sprintf("operator-write kind must be 'message' or 'directive'; got %q", req.Kind))
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "content required")
		return
	}
	// The cap comes before the redaction seam scans, so it must not hand the
	// seam the head of a credential whose tail it cut, nor split a rune
	// (chat-audit retention and redaction design §9.2.5, GitHub #395).
	req.Content = auditredact.CutBeforeScan(req.Content, maxMessageContentBytes)

	msg := &persistence.TaskMessage{
		TaskID:      taskID,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		MessageKind: req.Kind,
		Content:     req.Content,
		CreatedAt:   time.Now().UTC(),
	}
	// The server names the author; the caller's authorId is only a bounded
	// label in metadata (task-lifecycle design §17, GitHub #432).
	principal, label := TaskMessageAuthor(r.Context(), req.AuthorID)
	if principal != "" {
		msg.AuthorID = &principal
	}
	meta, err := WithClientAuthorLabel([]byte(req.Metadata), label)
	if err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	if len(meta) > 0 {
		msg.Metadata = meta
	}
	if err := s.taskMessageRepo.Insert(r.Context(), msg); err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("PostTaskMessage: insert failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to write message")
		return
	}

	// Re-queue policy: any operator-typed input on an at-rest task
	// re-engages the lead, regardless of whether the kind is
	// "message" or "directive". Operators don't reliably
	// distinguish the two in their head ("Refresh the coverage
	// data" reads identical whether labelled message or directive);
	// making messages a no-op was a UX trap. Kind still
	// differentiates intent in the audit log and the lead's
	// prompt-precedence rule.
	//
	// Two re-queue strategies depending on origin (LLD §7.0):
	//
	//  - Waiting states (AWAITING_INPUT / AWAITING_EXTERNAL): the
	//    task didn't fail, it was at-rest. TransitionConditional
	//    clears the lease and flips status; attempt counter
	//    untouched.
	//
	//  - Terminal states (FAILED / CANCELLED / COMPLETED): the
	//    operator is course-correcting. RequeueTerminalTask resets
	//    attempt=1 (granting a fresh max_attempts budget),
	//    preserves max_attempts, and clears last_error /
	//    last_error_class atomically — so the next execution
	//    starts cleanly. CLOSED is intentionally excluded:
	//    archival is one-way.
	requeued := false
	switch task.Status {
	case persistence.TaskStatusAwaitingInput,
		persistence.TaskStatusAwaitingExternal:
		ok, terr := s.taskRepo.TransitionConditional(r.Context(), taskID,
			[]persistence.TaskStatus{task.Status},
			persistence.TaskStatusQueued,
			persistence.TransitionOpts{ClearLease: true})
		if terr != nil {
			s.logger.Error().Err(terr).Str("taskId", taskID).Msg("PostTaskMessage: re-queue failed")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to re-queue task")
			return
		}
		requeued = ok
	case persistence.TaskStatusFailed,
		persistence.TaskStatusCancelled,
		persistence.TaskStatusCompleted:
		ok, detachErr, terr := taskcancel.Reopen(r.Context(), s.taskRepo, s.cancelTeardown(), task)
		if detachErr != nil {
			s.logger.Warn().Err(detachErr).Str("taskId", taskID).Msg("PostTaskMessage: the last attempt's children could not be detached")
		}
		if terr != nil {
			s.logger.Error().Err(terr).Str("taskId", taskID).Msg("PostTaskMessage: terminal re-queue failed")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to re-queue task")
			return
		}
		requeued = ok
	}
	if requeued && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	respondJSON(w, http.StatusCreated, map[string]any{
		"messageId": msg.ID,
		"requeued":  requeued,
	})
}

// ----------------------------------------------------------------
// POST answer — reply to a checkpoint
// ----------------------------------------------------------------

// AnswerCheckpointRequest is the inbound shape for resolving an
// open checkpoint. Content carries the operator's reply text;
// metadata.choice (optional) carries a structured selection from
// a `decision` checkpoint.
type AnswerCheckpointRequest struct {
	Content  string          `json:"content"`
	AuthorID string          `json:"authorId,omitempty"`
	Choice   string          `json:"choice,omitempty"`   // for decision checkpoints
	Metadata json.RawMessage `json:"metadata,omitempty"` // additional structured payload
}

// AnswerCheckpoint handles POST /tasks/{id}/messages/{msg_id}/answer.
// Concurrent first-write-wins: a second operator answering the
// same checkpoint gets 409 with the existing answer attached.
func (s *Server) AnswerCheckpoint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "")
		return
	}
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	if refuseAgentTaskKey(w, r) { // §17.6, GitHub #463
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	checkpointID := extractCheckpointID(r)
	if checkpointID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "checkpoint id required")
		return
	}

	var req AnswerCheckpointRequest
	if !s.readJSONBody(w, r, &req) {
		return
	}

	// Validate the requested transition before any write so an
	// answer to a checkpoint on a CLOSED task gets rejected up
	// front.
	if err := scheduler.ValidateTransition(
		task.Status, persistence.TaskStatusQueued,
		scheduler.TriggerOperatorAnswer,
	); err != nil {
		respondError(w, http.StatusConflict, "INVALID_STATE", err.Error())
		return
	}

	// Confirm the checkpoint is the open one for this task. The
	// task.OpenCheckpointID is denormalised from task_messages and
	// is the authoritative pointer; mismatch → 409.
	if task.OpenCheckpointID == nil || *task.OpenCheckpointID != checkpointID {
		respondError(w, http.StatusConflict, "INVALID_STATE",
			"checkpoint is no longer open (resolved or superseded)")
		return
	}

	// Per-task cost governor resume (LLD 2026-07-24 §3.6, impl review I2/I3/I5):
	// a budget `decision` checkpoint (decision.kind=="budget") is resumed through
	// this same answer path, branching on the chosen option so none is inert and
	// the checkpoint resolves via the normal path (fixing the dangling
	// open_checkpoint_id). "increase" raises the budget (admin-class only) then
	// re-queues; "abandon" cancels; anything else (incl. "reduce scope")
	// re-queues without a raise. Auth + budget parse happen BEFORE any write so a
	// non-admin's rejected attempt leaves no answer/resolution behind.
	var budgetIncrease, budgetAbandon, budgetClampHit bool
	var budgetNewUSD float64
	// Taint-review resume (taint-lineage-tracking §4.5): an untrusted_review
	// checkpoint (decision.kind=="untrusted_review") resumes through this same
	// path. "allow" (admin-class ONLY) records the D7 source-set latch then
	// RE-RUNS the task; "cancel" blocks it. A non-admin allow is refused (no
	// self-serving clear, §9). Auth happens BEFORE any write.
	var taintAllow, taintCancel bool
	var taintSourceSetHash, taintExecutionID string
	// The abort option of a recovery question ends the task (GitHub #1409).
	var aborts bool
	var question json.RawMessage
	cp, cerr := s.taskMessageRepo.GetOpenCheckpoint(r.Context(), taskID)
	if cerr != nil && !errors.Is(cerr, persistence.ErrNotFound) {
		// Not known which question this is: a plain resume could run again
		// what the person stops.
		s.logger.Error().Err(cerr).Str("taskId", taskID).Msg("AnswerCheckpoint: the question could not be read")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read the question; nothing was recorded")
		return
	}
	if cp != nil {
		question = cp.Metadata
		switch {
		case IsBudgetCheckpoint(cp.Metadata):
			switch req.Choice {
			case "increase":
				budgetIncrease = true
			case "abandon":
				budgetAbandon = true
			}
		case IsTaintReviewCheckpoint(cp.Metadata):
			switch req.Choice {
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
			_, aborts = taskanswer.Aborts(cp.Metadata, req.Choice, req.Content)
		}
	}
	if taintAllow && !s.isAdminClassRequest(r) {
		respondError(w, http.StatusForbidden, "ADMIN_SCOPE_REQUIRED",
			"clearing an untrusted-content review requires an admin API key or admin session; a project-scoped key cannot approve its own task's tainted write")
		return
	}
	if budgetIncrease {
		if !s.isAdminClassRequest(r) {
			respondError(w, http.StatusForbidden, "ADMIN_SCOPE_REQUIRED",
				"raising a task budget requires an admin API key or admin session; a project-scoped key cannot raise its own task's ceiling")
			return
		}
		reqBudget, ok := budgetFromAnswerMetadata(req.Metadata)
		if !ok || !budget.ValidTaskBudgetUSD(reqBudget) {
			respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
				"budget_usd (strictly positive) is required in the answer metadata to increase the budget")
			return
		}
		budgetNewUSD, budgetClampHit = s.clampTaskBudgetForProject(task.ProjectID, reqBudget)
		// Before anything is written: a refusal after the answer left the task
		// waiting with its question closed, so nobody could answer it any more.
		if now := s.taskBudgetNow(task); budgetNewUSD <= now {
			msg := fmt.Sprintf("the new budget has to be higher than the current one ($%.2f)", now)
			if budgetClampHit {
				msg = fmt.Sprintf("the project allows at most $%.2f for one task, which is not higher than the current budget ($%.2f)", budgetNewUSD, now)
			}
			respondError(w, http.StatusConflict, "BUDGET_NOT_RAISED", msg)
			return
		}
	}

	// Build the answer message metadata. Carry the choice (if any)
	// and the operator-supplied metadata side-by-side.
	metaMap := map[string]any{}
	if req.Choice != "" {
		metaMap["choice"] = req.Choice
	}
	if len(req.Metadata) > 0 {
		var raw map[string]any
		if err := json.Unmarshal(req.Metadata, &raw); err == nil {
			for k, v := range raw {
				metaMap[k] = v
			}
		}
	}
	principal, label := TaskMessageAuthor(r.Context(), req.AuthorID)
	if label != "" {
		metaMap[ClientSuppliedAuthorKey] = label
	}
	metaBytes, _ := json.Marshal(metaMap)

	if strings.TrimSpace(req.Content) == "" && req.Choice == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "content or choice required")
		return
	}

	// Choice-only answers must still carry readable Content: the chat
	// log renders Content, and the lead agent's conversation view
	// reads Content — an empty answer is invisible to both
	// (regression: task …a691c512ebd1c4fd, the lead re-asked an
	// already-answered checkpoint). Resolve the option label from the
	// open checkpoint's metadata; fall back to the raw choice id.
	content := req.Content
	if strings.TrimSpace(content) == "" && req.Choice != "" {
		content = req.Choice
		if label := persistence.CheckpointOptionLabel(question, req.Choice); label != "" {
			content = label
		}
	}

	// The one answer write path (GitHub #1114 part 2): insert, cut to 64
	// KiB, resolve. The server names the author; the caller's authorId is
	// only a label (task-lifecycle design §17, GitHub #432).
	answerID, err := taskanswer.Record(r.Context(), s.taskMessageRepo, taskanswer.Input{
		TaskID: taskID, CheckpointID: checkpointID, Content: content, Metadata: metaBytes, Principal: principal})
	if err != nil {
		if errors.Is(err, taskanswer.ErrResolve) {
			s.logger.Error().Err(err).Str("taskId", taskID).Msg("AnswerCheckpoint: resolve failed")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "answer recorded but checkpoint resolution failed")
			return
		}
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("AnswerCheckpoint: insert failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to write answer")
		return
	}

	// Budget "increase & resume": raise the (clamped, strictly-increasing)
	// budget AND transition AWAITING_INPUT→QUEUED in one guarded conditional
	// update (WHERE status='AWAITING_INPUT'), so a racing cancel makes the loser
	// a 0-row no-op (F2). This replaces the plain re-queue for this branch.
	if budgetIncrease {
		raised, rerr := s.taskRepo.RaiseTaskBudget(r.Context(), taskID, budgetNewUSD, true)
		if rerr != nil {
			s.logger.Error().Err(rerr).Str("taskId", taskID).Msg("AnswerCheckpoint: budget raise+resume failed")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to raise budget and re-queue task")
			return
		}
		if !raised {
			msg := "budget must strictly increase over the current value, or the task is no longer awaiting input"
			if budgetClampHit {
				msg = fmt.Sprintf("requested budget was clamped to the project max ($%.2f), which is not a strict increase over the current budget", budgetNewUSD)
			}
			respondError(w, http.StatusConflict, "INVALID_STATE", msg)
			return
		}
		if s.rescheduler != nil {
			s.rescheduler.Wake()
		}
		s.logger.Info().Str("taskId", taskID).Float64("budget_usd", budgetNewUSD).Msg("AnswerCheckpoint: per-task budget raised & resumed")
		respondJSON(w, http.StatusOK, map[string]any{
			"messageId": answerID,
			"requeued":  true,
			"budgetUsd": budgetNewUSD,
		})
		return
	}

	// Budget "abandon", taint-review "cancel" (blocking the tainted write) and a
	// recovery question's "abort": cancel the parked task (AWAITING_INPUT→CANCELLED), same F2 race guard as
	// the resume paths, through the cancel primitive (05-scheduler §4.11,
	// GitHub #304): the parent unblock and the child cascade after the write.
	if budgetAbandon || taintCancel || aborts {
		var outcome taskcancel.Outcome
		what := "budget abandon"
		if aborts {
			what = "abort"
			outcome, cerr = taskanswer.Abort(r.Context(), s.taskRepo, s.taskMessageRepo, s.cancelTeardown(), taskID, question, req.Choice, answerID)
		} else {
			if taintCancel {
				what = "taint cancel"
			}
			outcome, cerr = taskcancel.Cancel(r.Context(), s.taskRepo, s.cancelTeardown(), taskID,
				[]persistence.TaskStatus{persistence.TaskStatusAwaitingInput})
		}
		if cerr != nil {
			s.logger.Error().Err(cerr).Str("taskId", taskID).Msg("AnswerCheckpoint: " + what + " failed")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to cancel task")
			return
		}
		if !outcome.Transitioned {
			respondError(w, http.StatusConflict, "INVALID_STATE", "task is no longer awaiting input")
			return
		}
		if outcome.TeardownErr != nil {
			s.logger.Error().Err(outcome.TeardownErr).Str("taskId", taskID).
				Msg("AnswerCheckpoint: " + what + ": container did not stop — it may still be running")
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"messageId": answerID,
			"cancelled": true,
		})
		return
	}

	// Taint-review "allow" (admin-class, gated above): record the D7 latch for
	// the reviewed source set BEFORE the resume, then fall through to the normal
	// AWAITING_INPUT→QUEUED re-run. On the re-run resolveTaintReview recomputes
	// the lineage hash: an unchanged set + complete walk → latch matches → the
	// write proceeds; a new source or incomplete walk → re-parks (D7/F1).
	if taintAllow {
		s.recordTaintReviewLatch(r.Context(), taskID, taintExecutionID, taintSourceSetHash)
	}

	// Atomic AWAITING_INPUT → QUEUED. If the task drifted
	// concurrently (another operator answered first; daemon picked
	// it back up), report 409 with the live status. This is also the
	// budget "reduce scope" path — resumes without raising the budget.
	ok, err := taskanswer.Resume(r.Context(), s.taskRepo, taskID)
	if err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("AnswerCheckpoint: transition failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to re-queue task")
		return
	}
	if !ok {
		// Drift — another operator already answered; respond 409.
		fresh, gerr := s.taskRepo.Get(r.Context(), taskID)
		if gerr != nil {
			respondError(w, http.StatusConflict, "INVALID_STATE", "task no longer in AWAITING_INPUT")
			return
		}
		respondError(w, http.StatusConflict, "INVALID_STATE",
			fmt.Sprintf("task is now %s; checkpoint already resolved", fresh.Status))
		return
	}

	if s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"messageId": answerID,
		"requeued":  true,
	})
}

// ----------------------------------------------------------------
// POST amend — operator changes the brief / scope
// ----------------------------------------------------------------

// AmendBriefRequest carries the new brief text. The original brief
// stays in the task payload; this writes a `system` message
// summarising the change and re-queues the task.
type AmendBriefRequest struct {
	NewBrief string `json:"newBrief"`
	Reason   string `json:"reason,omitempty"`
	AuthorID string `json:"authorId,omitempty"`
}

// AmendBrief handles POST /tasks/{id}/amend.
func (s *Server) AmendBrief(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "")
		return
	}
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	if refuseAgentTaskKey(w, r) { // §17.6, GitHub #463
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	var req AmendBriefRequest
	if !s.readJSONBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.NewBrief) == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "newBrief required")
		return
	}

	if scheduler.IsTerminalTaskStatus(task.Status) {
		respondError(w, http.StatusConflict, "INVALID_STATE",
			fmt.Sprintf("cannot amend a %s task", task.Status))
		return
	}

	// Build a system message that records the amendment shape so
	// the lead's next execution sees what changed.
	body := req.NewBrief
	if req.Reason != "" {
		body = req.Reason + "\n\n---\n\n" + body
	}
	principal, label := TaskMessageAuthor(r.Context(), req.AuthorID)
	amendMeta := map[string]any{
		"kind":   "brief_amendment",
		"reason": req.Reason,
	}
	if label != "" {
		amendMeta[ClientSuppliedAuthorKey] = label
	}
	meta, _ := json.Marshal(amendMeta)
	msg := &persistence.TaskMessage{
		TaskID:      taskID,
		AuthorKind:  persistence.TaskMessageAuthorOperator,
		MessageKind: persistence.TaskMessageKindDirective,
		Content:     body,
		Metadata:    meta,
		CreatedAt:   time.Now().UTC(),
	}
	// The server names the author (task-lifecycle design §17, GitHub #432).
	if principal != "" {
		msg.AuthorID = &principal
	}
	if err := s.taskMessageRepo.Insert(r.Context(), msg); err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("AmendBrief: insert failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to write amendment")
		return
	}

	// Best-effort re-queue per directive policy. RUNNING/LEASED
	// don't transition (LLD §7 trigger 2: queue for next round);
	// other non-terminal states transition to QUEUED.
	requeued := false
	if !scheduler.IsTerminalTaskStatus(task.Status) &&
		task.Status != persistence.TaskStatusRunning &&
		task.Status != persistence.TaskStatusLeased {
		now := time.Now().UTC()
		ok, terr := s.taskRepo.TransitionConditional(r.Context(), taskID,
			[]persistence.TaskStatus{
				persistence.TaskStatusPending,
				persistence.TaskStatusAwaitingInput,
				persistence.TaskStatusAwaitingExternal,
				persistence.TaskStatusCompleted,
				persistence.TaskStatusPaused,
				persistence.TaskStatusQueued,
			},
			persistence.TaskStatusQueued,
			persistence.TransitionOpts{
				BriefAmendedAt: &now,
				ClearLease:     true,
			})
		if terr != nil {
			s.logger.Error().Err(terr).Str("taskId", taskID).Msg("AmendBrief: transition failed")
		}
		requeued = ok
	}
	if requeued && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"messageId": msg.ID,
		"requeued":  requeued,
	})
}

// ----------------------------------------------------------------
// Pause / resume / close
// ----------------------------------------------------------------

// PauseTaskRequest carries optional reason + author.
type PauseTaskRequest struct {
	Reason   string `json:"reason,omitempty"`
	AuthorID string `json:"authorId,omitempty"`
}

// PauseTask handles POST /tasks/{id}/pause.
func (s *Server) PauseTask(w http.ResponseWriter, r *http.Request) {
	s.simpleStatusFlip(w, r,
		"pause",
		[]persistence.TaskStatus{
			persistence.TaskStatusPending,
			persistence.TaskStatusQueued,
			persistence.TaskStatusLeased,
			persistence.TaskStatusRunning,
			persistence.TaskStatusWaitingForChildren,
			persistence.TaskStatusAwaitingInput,
			persistence.TaskStatusAwaitingExternal,
		},
		persistence.TaskStatusPaused,
		scheduler.TriggerOperatorPause,
	)
}

// ResumeTask handles POST /tasks/{id}/resume (executor.ResumeTask decides).
func (s *Server) ResumeTask(w http.ResponseWriter, r *http.Request) {
	s.simpleStatusFlip(w, r,
		"resume",
		[]persistence.TaskStatus{persistence.TaskStatusPaused},
		persistence.TaskStatusQueued,
		scheduler.TriggerOperatorResume,
	)
}

// ApproveTask handles POST /tasks/{id}/approve — the autonomy
// manual-approval gate. A task parked in AWAITING_APPROVAL (created
// under a project with requireApproval) is released into the queue;
// the scheduler then leases and runs it normally. Only AWAITING_APPROVAL
// is approvable — a stuck PENDING task is not (the state-machine
// validator returns the 409). simpleStatusFlip writes the operator
// audit message, runs the atomic transition (ClearLease since the
// destination is QUEUED), and wakes the scheduler. See
// https://docs.vornik.io
func (s *Server) ApproveTask(w http.ResponseWriter, r *http.Request) {
	s.simpleStatusFlip(w, r,
		"approve",
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval},
		persistence.TaskStatusQueued,
		scheduler.TriggerOperatorApprove,
	)
}

// RejectTask handles POST /tasks/{id}/reject — the operator declined an
// approval-gated task, so it never runs. AWAITING_APPROVAL → CANCELLED.
func (s *Server) RejectTask(w http.ResponseWriter, r *http.Request) {
	s.simpleStatusFlip(w, r,
		"reject",
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval},
		persistence.TaskStatusCancelled,
		scheduler.TriggerOperatorReject,
	)
}

// CloseTaskRequest carries the operator's closure reason.
type CloseTaskRequest struct {
	Reason   string `json:"reason,omitempty"`
	AuthorID string `json:"authorId,omitempty"`
}

// CloseTask handles POST /tasks/{id}/close.
func (s *Server) CloseTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "")
		return
	}
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	if refuseAgentTaskKey(w, r) { // §17.6, GitHub #463
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	var req CloseTaskRequest
	limitJSONBody(w, r)
	_ = json.NewDecoder(r.Body).Decode(&req) // body optional; still size-capped

	if err := scheduler.ValidateTransition(
		task.Status, persistence.TaskStatusClosed,
		scheduler.TriggerOperatorClose,
	); err != nil {
		respondError(w, http.StatusConflict, "INVALID_STATE", err.Error())
		return
	}

	// The closer is the authenticated principal; the caller's authorId is
	// only a label (task-lifecycle design §17, GitHub #432).
	closer, label := TaskMessageAuthor(r.Context(), req.AuthorID)
	if closer == "" {
		closer = "operator"
	}

	ok, err := taskcancel.Close(r.Context(), s.taskRepo, s.cancelTeardown(), taskID,
		taskcancel.ClosableStatuses(),
		persistence.TransitionOpts{
			ClosedBy:       &closer,
			SetClosedAtNow: true,
			ClearLease:     true,
		},
	)
	if err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("CloseTask: transition failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to close task")
		return
	}
	if !ok {
		respondError(w, http.StatusConflict, "INVALID_STATE", "task drifted out of close-eligible state")
		return
	}
	// Only now: a close that lost to another change used to leave its "closed"
	// in the conversation (GitHub #1558). The row itself names the closer, so a
	// message that cannot be written does not undo the close.
	if err := s.taskMessageRepo.Insert(r.Context(), TaskClosedMessage(taskID, closer, label, req.Reason)); err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("CloseTask: the task is closed, but its conversation could not say so")
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"taskId":   taskID,
		"status":   string(persistence.TaskStatusClosed),
		"closedBy": closer,
	})
}

// simpleStatusFlip is the shared handler body for pause/resume —
// validate transition, do an atomic conditional UPDATE, write a
// system message, hint the scheduler. Close has its own
// handler because the metadata + closed_at/closed_by fields are
// load-bearing.
func (s *Server) simpleStatusFlip(
	w http.ResponseWriter, r *http.Request,
	verb string,
	from []persistence.TaskStatus,
	to persistence.TaskStatus,
	trigger scheduler.TransitionTrigger,
) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "")
		return
	}
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	if refuseAgentTaskKey(w, r) { // §17.6, GitHub #463
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	if err := scheduler.ValidateTransition(task.Status, to, trigger); err != nil {
		respondError(w, http.StatusConflict, "INVALID_STATE", err.Error())
		return
	}
	// After the change only (taskanswer.RecordDecision).
	did := map[string]string{"approve": "approved", "reject": "rejected", "pause": "paused", "resume": "resumed"}[verb]
	record := func() {
		s.recordDecision(r.Context(), taskanswer.Decision{TaskID: taskID, Did: did, From: task.Status})
	}
	// Pause path: ask the executor's live map FIRST, whatever the status
	// snapshot above says (05-scheduler.md §4.8). executor.Pause resolves
	// activeExecutions[taskID] under the executor mutex — the authoritative
	// answer to "is a container running for this task" — stops it, stamps
	// the pause reason, flips the rows, and BLOCKS until the goroutine's
	// entry is cleared. Until 2026-09-09 this call was gated on
	// `task.Status == RUNNING` read at handler entry, and the bare
	// transition below accepted LEASED and RUNNING alike: a task observed
	// LEASED that reached RUNNING before the conditional write got its row
	// flipped to PAUSED with its container still executing — the same
	// stale-snapshot gate that leaked containers on the cancel path (§4.7).
	//
	// Three answers. Success: done. ErrNoActiveExecution: nothing running
	// here, so the bare transition below flips the row — from
	// PausableWithoutExecution only, never RUNNING. Anything else: there
	// WAS a container and stopping it failed; surface that rather than
	// write a PAUSED row over a running container.
	if verb == "pause" && s.executor != nil {
		if _, err := s.executor.Pause(taskID); err != nil {
			if !errors.Is(err, executor.ErrNoActiveExecution) {
				s.logger.Error().Err(err).Str("taskId", taskID).Msg("pause: executor.Pause failed")
				respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to pause executor: "+err.Error())
				return
			}
			from = executor.PausableWithoutExecution
		} else {
			// executor.Pause already flipped status to PAUSED.
			// Skip the redundant DB transition.
			record()
			respondJSON(w, http.StatusOK, map[string]any{
				"taskId": taskID,
				"status": string(persistence.TaskStatusPaused),
			})
			return
		}
	}

	// A node without an executor (the console node of a cluster with serve_api)
	// stops no run and goes on with none (GitHub #1573).
	if verb == "pause" && s.executor == nil {
		from = executor.PausableWithoutExecution
		if task.Status == persistence.TaskStatusRunning {
			respondError(w, http.StatusConflict, "OTHER_NODE", "the task runs on another node of the cluster; pause it on a worker")
			return
		}
	}
	if verb == "resume" && s.executor == nil {
		ran, err := executor.HasRun(r.Context(), s.executionRepo, taskID)
		if err != nil {
			s.logger.Error().Err(err).Str("taskId", taskID).Msg("resume: the task's runs could not be read")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resume task")
			return
		}
		if ran {
			respondError(w, http.StatusConflict, "OTHER_NODE", "only a worker of the cluster can go on with this task; resume it there")
			return
		}
	}

	if verb == "resume" && s.executor != nil {
		st, err := s.executor.ResumeTask(taskID)
		if errors.Is(err, executor.ErrResumeRefused) {
			respondError(w, http.StatusConflict, "INVALID_STATE", err.Error())
			return
		}
		if err != nil {
			s.logger.Error().Err(err).Str("taskId", taskID).Msg("resume: executor.ResumeTask failed")
			respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to resume task")
			return
		}
		record()
		if st.TaskStatus == persistence.TaskStatusRunning {
			s.emitResumed(r.Context(), st.ExecutionID, requestOperatorID(r))
		} else if s.rescheduler != nil {
			s.rescheduler.Wake()
		}
		respondJSON(w, http.StatusOK, map[string]any{"taskId": taskID, "status": string(st.TaskStatus)})
		return
	}

	var (
		ok  bool
		err error
	)
	if to == persistence.TaskStatusCancelled {
		// reject: through the cancel primitive (05-scheduler §4.11 site #20,
		// GitHub #304): the parent unblock and the child cascade after the
		// write.
		var outcome taskcancel.Outcome
		outcome, err = taskcancel.Cancel(r.Context(), s.taskRepo, s.cancelTeardown(), taskID, from)
		ok = outcome.Transitioned
		if outcome.TeardownErr != nil {
			s.logger.Error().Err(outcome.TeardownErr).Str("taskId", taskID).
				Msg(verb + ": container did not stop — it may still be running")
		}
	} else {
		opts := persistence.TransitionOpts{}
		if to == persistence.TaskStatusQueued {
			opts.ClearLease = true
		}
		ok, err = s.taskRepo.TransitionConditional(r.Context(), taskID, from, to, opts)
	}
	if err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg(verb + ": transition failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to "+verb+" task")
		return
	}
	if !ok {
		respondError(w, http.StatusConflict, "INVALID_STATE", "task drifted out of "+verb+"-eligible state")
		return
	}
	record()
	// Autonomy manual-approval resolution counter (vornik_autonomy_approvals_total).
	if s.apiMetrics != nil && s.apiMetrics.ApprovalsTotal != nil {
		switch verb {
		case "approve":
			s.apiMetrics.ApprovalsTotal.WithLabelValues(task.ProjectID, "approved").Inc()
		case "reject":
			s.apiMetrics.ApprovalsTotal.WithLabelValues(task.ProjectID, "rejected").Inc()
		}
	}
	if to == persistence.TaskStatusQueued && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"taskId": taskID,
		"status": string(to),
	})
}

// SummarizeThreadRequest is the lead's call to compress a span of
// older messages into a single `note` task_message. The lead
// generates the summary text itself; this endpoint just persists
// it and records which message_ids it covered so the prompt
// builder can filter them out of the lead's working window on
// future executions.
type SummarizeThreadRequest struct {
	MessageIDs []string `json:"messageIds"`
	Summary    string   `json:"summary"`
	AuthorID   string   `json:"authorId,omitempty"` // a label only (§17, GitHub #432)
}

// SummarizeThread handles POST /tasks/{id}/summarize.
//
// Phase 32 of the conversational task lifecycle. The lead calls
// this when its conversation window is getting long and it wants
// to compress older messages into a single summary that travels
// with the task as a `note`. Subsequent prompt-building filters
// out the original messages in favour of the summary.
//
// Authority (GitHub #431): only the executor's per-task key of THIS task,
// while the task is RUNNING or LEASED, may call it; a summary may name only
// agent-authored (lead / role:*) messages of this task, and only ever adds a
// row. The author_kind is fixed to "lead".
// see LLD § https://docs.vornik.io §16.2
func (s *Server) SummarizeThread(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "")
		return
	}
	if reason, ok := s.taskConversationReady(); !ok {
		respondError(w, http.StatusServiceUnavailable, "TASK_LIFECYCLE_DISABLED", reason)
		return
	}
	task, _, taskID := s.taskFromRequest(w, r)
	if task == nil {
		return
	}
	if boundTaskID, ok := s.runningAgentTaskKey(r); !ok || boundTaskID != taskID {
		respondError(w, http.StatusForbidden, "FORBIDDEN",
			"summarize is an agent-only call: it needs the per-task key of this running task")
		return
	}
	if reason := s.agentBuiltinRefusal(r, task.ProjectID, "summarize_thread"); reason != "" { // GitHub #1715
		respondError(w, http.StatusForbidden, "FORBIDDEN", reason)
		return
	}
	var req SummarizeThreadRequest
	if !s.readJSONBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Summary) == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "summary required")
		return
	}
	if len(req.MessageIDs) == 0 {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "messageIds required (at least one)")
		return
	}
	ids, status, code, detail := s.summarizableMessageIDs(r.Context(), taskID, req.MessageIDs)
	if status != 0 {
		respondError(w, status, code, detail)
		return
	}
	req.MessageIDs = ids
	// Same pre-seam cap as PostTaskMessage (§9.2.5, GitHub #395).
	req.Summary = auditredact.CutBeforeScan(req.Summary, maxMessageContentBytes)

	authorID, label := TaskMessageAuthor(r.Context(), req.AuthorID) // §17, GitHub #432
	if authorID == "" {
		authorID = "lead"
	}
	summaryMeta := map[string]any{
		"kind":                     "thread_summary",
		"summarized_message_ids":   req.MessageIDs,
		"summarized_message_count": len(req.MessageIDs),
	}
	if label != "" {
		summaryMeta[ClientSuppliedAuthorKey] = label
	}
	meta, _ := json.Marshal(summaryMeta)

	msg := &persistence.TaskMessage{
		TaskID:      taskID,
		AuthorKind:  persistence.TaskMessageAuthorLead,
		AuthorID:    &authorID,
		MessageKind: persistence.TaskMessageKindNote,
		Content:     req.Summary,
		Metadata:    meta,
		CreatedAt:   time.Now().UTC(),
	}
	if err := s.taskMessageRepo.Insert(r.Context(), msg); err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("SummarizeThread: insert failed")
		respondError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to write summary")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"messageId":       msg.ID,
		"summarizedCount": len(req.MessageIDs),
	})
}

// maxSummarizedMessageIDs bounds one summarize call's id list (§16.2.2).
const maxSummarizedMessageIDs = 200

// summarizableMessageIDs de-duplicates ids and checks that each names an
// agent-authored (lead or role:*) message of taskID (GitHub #431, §16.2.2).
// A non-zero status refuses the whole call; the detail names counts only.
func (s *Server) summarizableMessageIDs(ctx context.Context, taskID string, ids []string) ([]string, int, string, string) {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) > maxSummarizedMessageIDs {
		return nil, http.StatusBadRequest, "VALIDATION_ERROR",
			fmt.Sprintf("messageIds: at most %d per call", maxSummarizedMessageIDs)
	}
	// The named ids are looked up directly, wherever they sit in the thread
	// (GitHub #670; an unknown id stays refused below). At most
	// maxSummarizedMessageIDs, under the repositories' 500-row ceiling.
	msgs, err := s.taskMessageRepo.List(ctx, persistence.TaskMessageFilter{TaskID: taskID, IDs: out, Limit: len(out)})
	if err != nil {
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("SummarizeThread: message lookup failed")
		return nil, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read the thread"
	}
	author := make(map[string]string, len(msgs))
	for _, m := range msgs {
		if m != nil && m.TaskID == taskID {
			author[m.ID] = m.AuthorKind
		}
	}
	refused := 0
	for _, id := range out {
		if !persistence.TaskMessageAuthorIsAgent(author[id]) {
			refused++
		}
	}
	if refused > 0 {
		return nil, http.StatusBadRequest, "INVALID_MESSAGE_IDS",
			fmt.Sprintf("%d of %d messageIds do not name a lead or role message of this task; a summary never hides an operator or system message", refused, len(out))
	}
	return out, 0, "", ""
}

// extractCheckpointID pulls /messages/{id}/answer's id out of the URL.
func extractCheckpointID(r *http.Request) string {
	// Path shape: /api/v1/projects/{p}/tasks/{t}/messages/{id}/answer
	parts := strings.Split(r.URL.Path, "/")
	for i, p := range parts {
		if p == "messages" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

// refuseAgentTaskKey answers 403 when an agent's per-task key calls a route
// that writes as the operator (message, directive, answer, amend, close,
// pause, resume, approve, reject). The agent image only reads the thread and
// writes summaries; an agent that "speaks as the operator" is a prompt
// injection path to its own lead (task-lifecycle design §17.6, GitHub #463).
func refuseAgentTaskKey(w http.ResponseWriter, r *http.Request) bool {
	if !IsAgentKey(r.Context()) {
		return false
	}
	respondError(w, http.StatusForbidden, "AGENT_KEY_NOT_OPERATOR",
		"an agent's key cannot write as the operator")
	return true
}

// TaskClosedMessage is the line in a task's conversation that says who closed
// it and why. label is the author the client named, "" for none.
func TaskClosedMessage(taskID, closer, label, reason string) *persistence.TaskMessage {
	meta := map[string]any{"kind": "task_closed", "closedBy": closer, "reason": reason}
	if label != "" {
		meta[ClientSuppliedAuthorKey] = label
	}
	raw, _ := json.Marshal(meta)
	body := reason
	if body == "" {
		body = "closed by operator"
	}
	return &persistence.TaskMessage{
		TaskID:      taskID,
		AuthorKind:  persistence.TaskMessageAuthorSystem,
		MessageKind: persistence.TaskMessageKindSystem,
		Content:     body,
		Metadata:    raw,
		CreatedAt:   time.Now().UTC(),
	}
}
