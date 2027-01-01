package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// maxCheckpointDepth caps the number of consecutive CHECKPOINT-source
// tasks the executor will chain. A pathologically expensive prompt
// that hits the iteration cap on every attempt would otherwise loop
// forever — each link in the chain costs LLM dollars. Three is enough
// to break a large feature into 3× the iteration budget without
// turning a stuck task into an unbounded burner.
const maxCheckpointDepth = 3

// checkpointPromptTemplate is the prompt the executor injects into
// the follow-up task when an agent step hit the tool-iteration limit.
// The template is deliberately short and points at the project's
// commit log rather than embedding the previous prompt verbatim — the
// upstream task's prompt is already in the project's git history (the
// lead's plan output and any role's commits) and the agent that picks
// up the continuation is expected to read the recent commit messages
// to understand what's been done.
//
// `previousPrompt` is the original task's prompt as best the
// executor could extract it (CreateTaskRequest.Context.prompt). May
// be empty when the parent had no payload — the message is still
// useful in that case because the lead can read git log.
const checkpointPromptTemplate = `[checkpoint continuation]

The previous task %s hit the agent's tool-iteration limit (VORNIK_MAX_TOOL_ITERATIONS) on step %s. Partial work was committed and merged to the project repository — read the most recent commits ('cd project && git log --oneline -8') to see what was completed.

Continue from there toward the original goal:

%s

If the work appears already done, verify against the original acceptance criteria and finish; otherwise pick up the next concrete subtask. Prefer one tight focused step over re-doing what the previous attempt accomplished.`

// scheduleCheckpointFollowUp creates a follow-up Task that continues
// the work of `parent` after the agent hit its tool-iteration limit.
// Returns the new task's ID on success, or an empty string + error
// when the chain has reached maxCheckpointDepth (in which case the
// parent should stay FAILED with the iteration-limit class and the
// operator gets a hard signal that splitting hasn't worked).
//
// The follow-up task:
//   - inherits ProjectID, WorkflowID, Priority from the parent
//   - sets ParentTaskID = parent.ID and CreationSource = CHECKPOINT
//     so dashboards can render the chain
//   - gets a fresh attempt budget (Attempt=1, MaxAttempts inherited)
//   - prompt is the checkpoint template above; the previous prompt
//     is best-effort extracted from the parent's Payload
//
// Workspace state from the parent is assumed to already be merged to
// the project's main branch — the caller (executor.go terminal-
// failure path) calls cleanupWorktree(true) before invoking this.
func (e *Executor) scheduleCheckpointFollowUp(ctx context.Context, parent *persistence.Task, executionID, failedStepID, errorMsg string) (string, error) {
	if parent == nil {
		return "", fmt.Errorf("nil parent task")
	}
	depth, err := e.countCheckpointDepth(ctx, parent)
	if err != nil {
		// Best-effort: a DB error on the depth walk shouldn't stop
		// the continuation. Log and proceed; the worst case is one
		// extra link in the chain, which is bounded by the next
		// failure's depth check.
		e.logger.Warn().Err(err).Str("task_id", parent.ID).
			Msg("checkpoint: depth walk failed, scheduling follow-up anyway")
		depth = 0
	}
	if depth >= maxCheckpointDepth {
		return "", fmt.Errorf("checkpoint depth %d reached cap %d — refusing further continuation", depth, maxCheckpointDepth)
	}

	prevPrompt := extractPromptFromTask(parent)
	if prevPrompt == "" {
		prevPrompt = "(original prompt unavailable; consult parent task " + parent.ID + " in the UI)"
	}

	prompt := fmt.Sprintf(checkpointPromptTemplate, parent.ID, failedStepID, prevPrompt)
	// GitHub #1122: the failed execution's output files, staged into the
	// continuation's artifacts/in/ through the ordinary input staging.
	ids, names := e.continuationInputs(ctx, parent.ProjectID, executionID)
	pctx := map[string]any{"prompt": prompt}
	if len(ids) > 0 {
		// Each name quoted, control characters escaped: a file name must not
		// carry text into the prompt (GitHub #1150 F1-EX5).
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = strconv.Quote(n)
		}
		pctx["prompt"] = prompt + "\n\nFiles the previous run wrote, if they were staged, are in artifacts/in/: " + strings.Join(quoted, ", ") + "."
		pctx["inputArtifactIDs"] = ids
	}
	if job := missionJob(parent); job != nil { // GitHub #1260: it goes on from the parent's kept work
		pctx["forge_job"] = job
	}
	payload, err := json.Marshal(map[string]any{
		"taskType": "continuation",
		"context":  pctx,
	})
	if err != nil {
		return "", fmt.Errorf("marshal checkpoint payload: %w", err)
	}

	maxAttempts := parent.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 1
	}

	parentID := parent.ID
	// One continuation per parent (GitHub #1122): the key lands on the
	// partial unique index (project_id, idempotency_key).
	idemKey := persistence.ContinuationKeyPrefix + parent.ID
	child := &persistence.Task{
		IdempotencyKey: &idemKey,
		ID:             persistence.GenerateID("task"),
		ProjectID:      parent.ProjectID,
		WorkflowID:     parent.WorkflowID,
		ParentTaskID:   &parentID,
		CreationSource: persistence.TaskCreationSourceCheckpoint,
		GoalOrigin:     persistence.TaskGoalOriginCheckpoint,
		// Rule 5: a checkpoint CONTINUATION inherits the original actor, dated
		// by its own creation — it is the same person's work, continued, and it
		// counts in the period it actually ran.
		//
		// A review argued this rule was void because "checkpoint continuation
		// does not create a task row". That conflated two mechanisms: RESUME
		// answers an AWAITING_INPUT checkpoint and mints a fresh EXECUTION on
		// the SAME row (so there is no actor decision to make there), while
		// CONTINUATION — this code — builds a genuinely new child Task. The
		// finding was rejected with this line as the evidence; see design
		// §3.1.3.
		CreatedByActor: parent.CreatedByActor,
		Status:         persistence.TaskStatusQueued,
		Priority:       parent.Priority,
		Payload:        payload,
		Attempt:        1,
		MaxAttempts:    maxAttempts,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}

	if err := inheritReplay(parent, child); err != nil { // #1076, #1108 item 10
		return "", err
	}
	if err := e.taskRepo.Create(ctx, child); err != nil {
		if errors.Is(err, persistence.ErrDuplicateKey) {
			return e.existingContinuation(ctx, parent.ProjectID, idemKey), errContinuationExists
		}
		return "", fmt.Errorf("create checkpoint task: %w", err)
	}

	e.logger.Info().
		Str("parent_task_id", parent.ID).
		Str("child_task_id", child.ID).
		Str("project_id", parent.ProjectID).
		Str("failed_step_id", failedStepID).
		Int("depth", depth+1).
		Str("error", errorMsg).
		Msg("checkpoint: scheduled follow-up after iteration-limit failure")
	return child.ID, nil
}

// countCheckpointDepth returns the number of continuations in the line
// ending at task: task itself when it is a CHECKPOINT task, then its
// consecutive CHECKPOINT-source ancestors. The walk stops
// at the first non-checkpoint task (typically the original USER /
// AUTONOMOUS / DELEGATION task) and at any chain longer than
// maxCheckpointDepth*2 + 1 steps to bound a malformed loop. A nil ParentTaskID
// terminates cleanly with depth=0.
func (e *Executor) countCheckpointDepth(ctx context.Context, t *persistence.Task) (int, error) {
	depth := 0
	// The task itself counts when it is a continuation (GitHub #1124): the
	// result is the number of continuations in the line ending at t, so a
	// cap of 3 refuses a fourth. Counting ancestors only let four through.
	if t != nil && t.CreationSource == persistence.TaskCreationSourceCheckpoint {
		depth = 1
	}
	cursor := t
	guard := maxCheckpointDepth*2 + 1
	for cursor != nil && cursor.ParentTaskID != nil && guard > 0 {
		guard--
		parent, err := e.ancestorOrEnd(ctx, *cursor.ParentTaskID)
		if err != nil {
			return depth, err
		}
		if parent == nil {
			return depth, nil // ancestor row is gone; the chain ends here
		}
		if parent.CreationSource != persistence.TaskCreationSourceCheckpoint {
			return depth, nil
		}
		depth++
		cursor = parent
	}
	return depth, nil
}

// extractPromptFromTask returns the original prompt from a task's
// payload, or "" when the payload is missing / not JSON / has no
// prompt field. Mirrors the shape autonomy/manager.go writes
// (CreateTaskRequest.Context.prompt). Best-effort: an unparseable
// payload yields "" so the caller substitutes a placeholder.
func extractPromptFromTask(t *persistence.Task) string {
	if t == nil || len(t.Payload) == 0 {
		return ""
	}
	var typed struct {
		Context struct {
			Prompt string `json:"prompt"`
		} `json:"context"`
	}
	if err := json.Unmarshal(t.Payload, &typed); err != nil {
		return ""
	}
	return typed.Context.Prompt
}

// errContinuationExists reports that the parent already has its
// continuation (the idempotency index refused a second).
var errContinuationExists = errors.New("checkpoint: continuation already scheduled")

// Bounds on the files a continuation receives (GitHub #1122): the same
// per-file figure as requireInputStageMaxBytes, applied here because the
// inputArtifactIDs staging path has no byte check of its own.
const (
	continuationMaxFiles     = 20
	continuationMaxFileBytes = 8 << 20
	continuationMaxBytes     = 32 << 20
	// continuationListPage is the one page of the failed run's artifact rows
	// read; a full page is logged (GitHub #1150 F1-EX4).
	continuationListPage = 1000
)

// continuationInputs selects the failed execution's OUTPUT rows: the
// newest per file name (CreatedAt), skipping a row over 8 MiB or with no
// size, stopping at 20 rows or 32 MiB. It returns their ids and names,
// both sorted by name. A listing error hands nothing on (logged).
func (e *Executor) continuationInputs(ctx context.Context, projectID, executionID string) ([]string, []string) {
	if e.artifactRepo == nil || executionID == "" {
		return nil, nil
	}
	ex := executionID
	rows, err := e.artifactRepo.List(ctx, persistence.ArtifactFilter{ProjectID: &projectID, ExecutionID: &ex, PageSize: continuationListPage})
	if err != nil {
		e.logger.Warn().Err(err).Str("execution_id", executionID).Msg("checkpoint: could not list the failed run's files; the continuation gets none")
		return nil, nil
	}
	if len(rows) >= continuationListPage {
		e.logger.Warn().Str("execution_id", executionID).Int("page", continuationListPage).
			Msg("checkpoint: the failed run wrote more files than one listing; the continuation considered the first 1000")
	}
	newest := map[string]*persistence.Artifact{}
	for _, a := range rows {
		if a == nil || a.ArtifactClass != persistence.ArtifactClassOutput {
			continue
		}
		if cur, ok := newest[a.Name]; !ok || a.CreatedAt.After(cur.CreatedAt) {
			newest[a.Name] = a
		}
	}
	names := make([]string, 0, len(newest))
	for n := range newest {
		names = append(names, n)
	}
	sort.Strings(names)
	var ids, kept []string
	var total int64
	for _, n := range names {
		a := newest[n]
		if a.SizeBytes == nil || *a.SizeBytes > continuationMaxFileBytes {
			continue
		}
		if len(ids) == continuationMaxFiles || total+*a.SizeBytes > continuationMaxBytes {
			break
		}
		total += *a.SizeBytes
		ids = append(ids, a.ID)
		kept = append(kept, n)
	}
	return ids, kept
}

// existingContinuation is the id of the parent's continuation, when the
// task repository can look it up by key; "" otherwise.
func (e *Executor) existingContinuation(ctx context.Context, projectID, key string) string {
	g, ok := e.taskRepo.(interface {
		GetByIdempotencyKey(ctx context.Context, projectID, key string) (*persistence.Task, error)
	})
	if !ok {
		return ""
	}
	t, err := g.GetByIdempotencyKey(ctx, projectID, key)
	if err != nil || t == nil {
		return ""
	}
	return t.ID
}

// scheduleContinuationIfDone is the executor's failure tail for an
// iteration-limit failure whose partial work merged (GitHub #1122). It
// re-reads the task and schedules a continuation only when the stored
// status is FAILED: an attempt the scheduler will retry stays LEASED, and
// a row another writer settled is CANCELLED or CLOSED. The tail runs in
// the failed execution's goroutine, holding its lease, so no other
// execution of the parent can start between handleFailure and this read.
func (e *Executor) scheduleContinuationIfDone(ctx context.Context, task *persistence.Task, executionID, stepID, errMsg string) {
	fresh, err := e.taskRepo.Get(ctx, task.ID)
	if err != nil || fresh == nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).Msg("checkpoint: could not re-read the task; no continuation scheduled")
		return
	}
	if fresh.Status != persistence.TaskStatusFailed {
		e.logger.Debug().Str("task_id", task.ID).Str("status", string(fresh.Status)).
			Msg("checkpoint: the task is not terminally failed; no continuation")
		return
	}
	childID, err := e.scheduleCheckpointFollowUp(ctx, fresh, executionID, stepID, errMsg)
	switch {
	case errors.Is(err, errContinuationExists):
		e.logger.Info().Str("task_id", task.ID).Str("checkpoint_task_id", childID).
			Msg("checkpoint: continuation already scheduled")
	case err != nil:
		e.logger.Warn().Err(err).Str("task_id", task.ID).
			Msg("checkpoint: follow-up task creation skipped — partial work is merged but the operator will need to reschedule manually")
	default:
		e.logger.Info().Str("task_id", task.ID).Str("checkpoint_task_id", childID).
			Msg("checkpoint: continuation task scheduled — partial work merged to project")
	}
}
