package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
)

// The publishing step of a mission's task can stop for the operator. The answer
// runs that step alone, on the commit that was held (GitHub #1297, missions
// design 10.15). A run from the first step would start at the task's own kept
// work, find the bug gone and publish nothing.

// heldPublish is what a run stores when its publishing step stops.
type heldPublish struct {
	Commit  string    `json:"commit"`  // the task's kept work when it stopped
	Payload string    `json:"payload"` // hash of the task's payload; an edited task runs anew
	At      time.Time `json:"at"`
	// Review is the set of outside sources to be allowed. Empty: the step
	// stopped for another reason, and any answer lets it try again.
	Review string `json:"review,omitempty"`
	// Change is what the operator is shown (held_change_1295.go).
	Change *HeldChange `json:"change,omitempty"`
}

func payloadHash(task *persistence.Task) string {
	sum := sha256.Sum256(task.Payload)
	return hex.EncodeToString(sum[:])
}

// holdPublish notes that the running step has stopped with its work done. It
// runs before the task is handed over; without the note the task runs anew. sig
// is nil when the step stopped for another reason than outside text.
func (e *Executor) holdPublish(ctx context.Context, task *persistence.Task, execution *persistence.Execution, sig *TaintReviewSignal) {
	if !isMissionJob(task) || e.config.ProjectWorkspacePath == "" {
		return
	}
	dir := filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	commit := revParseCommit(ctx, dir, missionWorkRef+task.ID)
	if commit == "" {
		return
	}
	if sig == nil {
		sig = &TaintReviewSignal{}
	}
	change := heldChangeOf(ctx, dir, taskBaseBranch(task), commit, e.secretsDetector)
	change.say(sig.DraftTitle, sig.DraftText, e.secretsDetector)
	// The stored state is the one from before this step.
	st := loadExecutionState(execution)
	st.HeldPublish = &heldPublish{Commit: commit, Payload: payloadHash(task), At: time.Now().UTC(), Review: sig.SourceSetHash, Change: change}
	if err := e.saveExecutionState(ctx, execution, st); err != nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).Msg("mission: the held publishing step was not noted; an answer runs the whole task again")
	}
}

// seedHeldPublish lets a new run of the task start at the publishing step its
// last run stopped at. Whatever does not fit leaves the usual run from the
// first step.
func (e *Executor) seedHeldPublish(ctx context.Context, task *persistence.Task, execution *persistence.Execution) {
	if !isMissionJob(task) || execution.CurrentStepID != nil || e.workflows == nil || e.config.ProjectWorkspacePath == "" {
		return
	}
	prev, err := e.execRepo.GetByTaskID(ctx, task.ID)
	if err != nil || prev == nil {
		return
	}
	st := loadExecutionState(prev)
	held := st.HeldPublish
	if held == nil {
		return
	}
	if why := e.heldPublishStale(ctx, task, prev, st.CurrentStepID, held); why != "" {
		e.logger.Info().Str("task_id", task.ID).Str("reason", why).Msg("mission: the held publishing step is not continued; the task runs from its first step")
		return
	}
	st.HeldPublish = nil
	snap, err := json.Marshal(st)
	if err != nil {
		return
	}
	execution.CurrentStepID = &st.CurrentStepID
	execution.CompletedSteps = append([]string{}, st.CompletedSteps...)
	execution.StateSnapshot = snap
	execution.ParentExecutionID = &prev.ID
	e.logger.Info().Str("task_id", task.ID).Str("step", st.CurrentStepID).Str("commit", held.Commit).
		Msg("mission: the operator answered; only the held publishing step runs again")
}

// heldPublishStale says why the step cannot simply run again, or "".
func (e *Executor) heldPublishStale(ctx context.Context, task *persistence.Task, prev *persistence.Execution, step string, held *heldPublish) string {
	if s, ok := e.workflowStep(prev.WorkflowID, step); !ok || s.Type != "system" || taskWorkflowID(task) != prev.WorkflowID {
		return "the workflow no longer has the step"
	}
	if payloadHash(task) != held.Payload {
		return "the task was changed"
	}
	projectDir := filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	if revParseCommit(ctx, projectDir, missionWorkRef+task.ID) != held.Commit {
		return "the kept work is not the work that was held"
	}
	if held.Review != "" && !slices.Contains(taintlineage.ReadLatchHashes(ctx, e.taskMessageRepo, task.ID), held.Review) {
		return "the outside sources were not allowed"
	}
	if e.taskMessageRepo == nil {
		return "the task's messages cannot be read"
	}
	told, err := e.taskMessageRepo.List(ctx, persistence.TaskMessageFilter{TaskID: task.ID,
		MessageKinds: []string{persistence.TaskMessageKindDirective}, Newest: true, Limit: 1})
	switch {
	case err != nil:
		return "the task's messages cannot be read"
	case len(told) > 0 && told[0].CreatedAt.After(held.At):
		return "the operator gave a new instruction"
	}
	return ""
}

func (e *Executor) workflowStep(workflowID, step string) (registry.WorkflowStep, bool) {
	wf := e.workflows.GetWorkflow(workflowID)
	if wf == nil {
		return registry.WorkflowStep{}, false
	}
	s, ok := wf.Steps[step]
	return s, ok
}
