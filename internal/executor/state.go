package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// executionState tracks the progress of a workflow execution across steps.
type executionState struct {
	CurrentStepID  string          `json:"currentStepId,omitempty"`
	CompletedSteps []string        `json:"completedSteps,omitempty"`
	LastResult     json.RawMessage `json:"lastResult,omitempty"`
	// StepResults is the per-step result.json body, keyed by
	// step ID. Populated on every successful step termination
	// so downstream steps (call_project + spawn_project payloads
	// in particular) can interpolate ${outputs.<step>.<field>}
	// references. Bounded by workflow length × result size —
	// typically <100 KB total.
	//
	// Inter-project orchestration Phase D (LLD §6.1).
	StepResults map[string]json.RawMessage `json:"stepResults,omitempty"`
	// CallResume is set by a call_project step at dispatch and read by the
	// caller's resume, which routes on the call's outcome (GitHub #636,
	// #664; inter-project orchestration design, amendment 2026-11-06).
	CallResume          *callResume `json:"callResume,omitempty"`
	ApprovalPendingStep string      `json:"approvalPendingStep,omitempty"`
	// ApprovalPendingSince is when this wait began. It tells two visits of
	// one approval step apart (GitHub #1508).
	ApprovalPendingSince string         `json:"approvalPendingSince,omitempty"`
	ApprovalGrantedStep  string         `json:"approvalGrantedStep,omitempty"`
	VisitCounts          map[string]int `json:"visitCounts,omitempty"`
	Iterations           int            `json:"iterations,omitempty"`
	// PlanSteps and PlanIndex track progress within a "plan" step so that
	// execution can resume from the right role after a daemon restart.
	PlanSteps       []string `json:"planSteps,omitempty"`
	PlanIndex       int      `json:"planIndex,omitempty"`
	PlanLeadMessage string   `json:"planLeadMessage,omitempty"` // coordinator message forwarded as context to the first planned role
	// PlanStartHEAD is the git HEAD of the worktree sampled before the
	// lead planning step runs. It bounds the range used for patch
	// generation so commits made during lead planning (the lead can
	// opt to do the whole task itself) and during per-role execution
	// are all captured. Persisted across checkpoints so a resumed
	// execution doesn't re-sample after later commits.
	PlanStartHEAD string `json:"planStartHEAD,omitempty"`
	// PlanLeadStepID is the synthetic step ID of the lead planning
	// row. The lead's pending_validation outcome is held open until
	// the rest of the plan has run so the executor can attribute
	// child failures back to the lead — a child that fails marks
	// the lead's row as `downstream_rejected` with
	// attributed_to_step pointing at the bad child. Persisted so a
	// resume after a daemon restart still finalizes the right row.
	PlanLeadStepID string `json:"planLeadStepID,omitempty"`
	// PausedReason distinguishes WHY an execution was paused so the
	// Recover() path on the next daemon start knows which paused
	// executions should auto-resume vs. which need an external
	// signal.
	//
	//   "shutdown"          — the daemon was stopped cleanly. Auto-
	//                         resume on next start.
	//   "awaiting_children" — delegation pause; resumes when child
	//                         tasks complete (queue / scheduler
	//                         drives this, not Recover).
	//   "operator"          — manual vornikctl Pause; stays paused
	//                         until vornikctl Resume.
	//   "awaiting_approval" — an approval step is waiting for a
	//                         human; resuming the execution grants
	//                         it. Before 2026-10-13 this was recorded
	//                         as "operator" (outcome-quality LLD §S7
	//                         #13); Resume keys the approval on
	//                         ApprovalPendingStep, so both resume.
	//   ""                  — legacy / unknown; default to NOT
	//                         auto-resuming so we don't surprise an
	//                         operator who paused for a reason we
	//                         can't read.
	PausedReason string `json:"pausedReason,omitempty"`
	// PendingRecovery carries failure context from the previous
	// step to the next (typically a lead 'recover' role) so the
	// recovery step can propose alternative approaches via a
	// `decision` checkpoint instead of just failing the task.
	// Populated by workflow.go's on_fail handler when the failing
	// error has structured signals (RecoverableVerifierError,
	// future failure classes per the swarm-recovery LLD); cleared
	// by the recovery step's normal completion. nil = no recovery
	// context pending for the next step.
	PendingRecovery *RecoveryContext `json:"pendingRecovery,omitempty"`
	// previousAttemptChecked: this run has decided whether its first agent
	// step gets context.previousAttempt (GitHub #604, executor design §6.2).
	// Not persisted: each run decides again, for its own first agent step.
	previousAttemptChecked bool
	// InFlightStepID / InFlightContainerID / InFlightTempRoot record the
	// container running the CURRENT step, persisted right after it starts and
	// before the executor blocks on its exit. If the daemon crashes UNCLEANLY
	// mid-step (a clean shutdown drains the container first), recovery adopts
	// the still-existing container instead of re-spawning — so the step's side
	// effects don't run twice (executor crash-mid-step idempotency). These are
	// cleared implicitly when the workflow loop's next saveCheckpoint
	// overwrites the snapshot from its in-memory state (which carries none).
	InFlightStepID      string `json:"inFlightStepId,omitempty"`
	InFlightContainerID string `json:"inFlightContainerId,omitempty"`
	InFlightTempRoot    string `json:"inFlightTempRoot,omitempty"`
	// InFlightBaseline is what the running step is judged against. Nil in a
	// checkpoint of a daemon before 2027.1.0.
	InFlightBaseline *stepBaseline `json:"inFlightBaseline,omitempty"`
	// ComplexityTier is the planner's complexity verdict for this task
	// (trivial|standard|complex|open_ended). Written by the planning
	// step's outcome handler (lead outcome, or dev-pipeline analyst),
	// read on every subsequent worker spawn to scale the role's
	// tool-iteration budget. Empty = standard (no scaling). Part of the
	// snapshot so it survives resume. See
	// https://docs.vornik.io
	ComplexityTier string `json:"complexityTier,omitempty"`
	// ParallelJoin is the DESCRIPTOR written once at the pause checkpoint of
	// a declarative `parallel` fan-out step (parallel-fanout LLD §4.5). It
	// carries the join step id, the join policy, and the branch→child
	// mapping so the CROSS-GOROUTINE wake path
	// (unblockParentIfChildrenDone) can evaluate the join policy without
	// loading the workflow definition — and so a legacy delegation join,
	// which leaves this nil, keeps its byte-identical all-or-nothing
	// behaviour. NO verdict is persisted here: succeeded/total are derived
	// at resume from GetChildren. Written once per WAITING_FOR_CHILDREN
	// window by the paused parent and read-only for the rest of that
	// window (the wake path reads but never mutates it). Nil for every
	// non-parallel execution.
	ParallelJoin *ParallelJoinState `json:"parallelJoin,omitempty"`
	// ParallelBase is what a decide join needs from the fan-out: the base
	// commit every branch started from and each branch's model
	// (collaborative steps, #606). Unlike ParallelJoin it is NOT cleared on
	// resume, because the join runs after the resume; a new fan-out (a
	// parent retry) replaces it, so it never carries an earlier attempt's
	// base commit.
	ParallelBase *ParallelBaseState `json:"parallelBase,omitempty"`
	// StepHandoffs is, per succeeded agent step, the harvested output entries
	// that step handed to the next one (the tagged plan.stepOutputArtifacts).
	// The live handoff is in memory; this copy exists so an automatic resume
	// (auto_resume.go, GitHub #123) can restage the last carried step's outputs
	// for the step it resumes at. Written on every succeeded agent step; read
	// only when AutoResumedFrom is set.
	StepHandoffs map[string][]map[string]string `json:"stepHandoffs,omitempty"`
	// AutoResumedFrom names the FAILED execution this one was seeded from by
	// an automatic resume (permanent-failure design §8.3 D5). Empty for every
	// other execution.
	AutoResumedFrom string `json:"autoResumedFrom,omitempty"`
	// HeldPublish is set when a mission's publishing step waits for the
	// operator (held_publish_1297.go).
	HeldPublish *heldPublish `json:"heldPublish,omitempty"`
	// UnpublishedWork is counted when the work of a mission's job is kept
	// (unpublished_1359.go).
	UnpublishedWork *registry.UnpublishedWork `json:"unpublishedWork,omitempty"`
}

// ParallelJoinState is the descriptor-only record of an in-flight parallel
// fan-out's join (parallel-fanout LLD §4.5). It is written once at the pause
// checkpoint and never carries a verdict — the join policy is re-evaluated
// from the authoritative child statuses (GetChildren) both by the wake path
// and at resume.
type ParallelJoinState struct {
	// JoinStepID is the non-parallel consumer step the parent resumes at.
	JoinStepID string `json:"joinStepId"`
	// Policy is the raw join_policy string (all | best_effort | quorum:<n>).
	// Carried so the wake path evaluates the policy without the workflow def.
	Policy string `json:"policy"`
	// ChildTaskIDs are the delegated leg task ids (descriptor / telemetry).
	ChildTaskIDs []string `json:"childTaskIds,omitempty"`
	// BranchIDs are the declared branch ids, in workflow order (lets the
	// resume-time telemetry name legs).
	BranchIDs []string `json:"branchIds,omitempty"`
}

// ParallelBaseState is recorded when a parallel step fans out (#606).
type ParallelBaseState struct {
	StepID     string   `json:"stepId"`
	Attempt    int      `json:"attempt"`
	BaseCommit string   `json:"baseCommit,omitempty"`
	BranchIDs  []string `json:"branchIds,omitempty"`
	Models     []string `json:"models,omitempty"` // per branch; "" = the role's
	Role       string   `json:"role,omitempty"`   // the branches' role (the decide container's image)
}

// defaultResumeIOTimeout bounds Resume's database calls, which run under e.mu
// (outcome-quality LLD §S7 #9): the upper end of the 5-10s budgets the
// executor's other detached writes use.
const defaultResumeIOTimeout = 10 * time.Second

// Constants for the executionState.PausedReason field.
const (
	PauseReasonShutdown         = "shutdown"
	PauseReasonAwaitingChildren = "awaiting_children"
	PauseReasonOperator         = "operator"
	// PauseReasonAwaitingApproval — an approval step is waiting for a
	// human (outcome-quality LLD §S7 #13). Not auto-resumable: Recover's
	// allowlist names only shutdown and retry_from_step.
	PauseReasonAwaitingApproval = "awaiting_approval"
	// PauseReasonRetryFromStep — operator clicked "Retry from
	// step…" on a FAILED execution. The retry-from-step handler
	// rewinds state.CurrentStepID + trims state.CompletedSteps to
	// the chosen step, marks downstream outcomes as superseded,
	// and parks the execution as Paused. The recover loop picks
	// the row up the same way it does PauseReasonShutdown — flips
	// to RUNNING and resumes via recoverExecution, which starts at
	// state.CurrentStepID. Added 2026.6.0 (SaaS-readiness arc).
	PauseReasonRetryFromStep = "retry_from_step"
)

// ExecutionCheckpoint represents the state stored when pausing an execution.
type ExecutionCheckpoint struct {
	TaskID        string    `json:"taskId"`
	ProjectID     string    `json:"projectId"`
	ContainerID   string    `json:"containerId,omitempty"`
	StartedAt     time.Time `json:"startedAt"`
	PausedAt      time.Time `json:"pausedAt"`
	CurrentStepID string    `json:"currentStepId,omitempty"`
}

// PauseStatus represents the paused state of an execution.
type PauseStatus struct {
	TaskID      string
	ExecutionID string
	PausedAt    time.Time
}

// ResumeStatus represents the resumed state of an execution.
type ResumeStatus struct {
	TaskID      string
	ExecutionID string
	ResumedAt   time.Time
	// TaskStatus is what the resume made of the task: RUNNING when a run went
	// on, otherwise what ResumeTask put it back to.
	TaskStatus persistence.TaskStatus
	// ApprovedStep is the approval step that this resume approved, if any.
	ApprovedStep string
}

// saveCheckpoint persists the current workflow position and state.
func (e *Executor) saveCheckpoint(ctx context.Context, execution *persistence.Execution, nextStepID string, completedSteps []string, state executionState) error {
	state.CurrentStepID = nextStepID
	state.CompletedSteps = append([]string{}, completedSteps...)
	// The step before it has run, and may not run twice (GitHub #1128, #1286, #1395).
	return e.recordFinished(ctx, func() error { return e.saveExecutionState(ctx, execution, state) })
}

// sanitizeCheckpointBytes replaces any step result that is not valid JSON with a
// diagnostic that is, and reports which slots it repaired.
//
// THE GUARD BELONGS HERE. Step results are opaque bytes the executor did not
// encode — an agent's result.json, a plan step's output, a system handler's
// envelope — stored into json.RawMessage fields and marshalled later. Invalid
// bytes therefore do not fail where they were produced; they fail at the next
// checkpoint and take the whole execution with them, several steps from the
// cause. That was fixed once at ONE producer (70aafb58, step error text) and
// went on killing executions through the pass-through sites — 7 of them in the
// 36 hours journald still held on 2026-08-22 (see stepResultJSON for the
// measurement).
// Asking at each producer means asking again for every producer added later, so
// the last thing before the marshal asks too.
//
// StepResults is a map and so is repaired in the CALLER's state as well as in
// this copy — deliberately: the workflow loop keeps interpolating
// ${outputs.<step>.<field>} from it for the rest of the run, and repairing only
// what is written would leave the live copy unusable. LastResult is a value
// field and is repaired for the write only; the loop reassigns it every step.
func sanitizeCheckpointBytes(state *executionState) []string {
	if state == nil {
		return nil
	}
	var repaired []string
	if len(state.LastResult) > 0 && !json.Valid(state.LastResult) {
		state.LastResult = stepResultJSON(state.LastResult)
		repaired = append(repaired, "lastResult")
	}
	for id, raw := range state.StepResults {
		if len(raw) == 0 || json.Valid(raw) {
			continue
		}
		state.StepResults[id] = stepResultJSON(raw)
		repaired = append(repaired, "stepResults."+id)
	}
	sort.Strings(repaired) // map order is random; the log line should not be
	return repaired
}

// saveExecutionState marshals the state and writes it to the repository.
//
// It is the single funnel every snapshot write in this package passes through,
// which is why the pause claim is applied HERE (pause_claim.go, design §5.4):
// the workflow loop holds an executionState loaded before a pause may have
// stamped its reason, and writing that copy back would erase it — leaving a
// PAUSED execution Recover() skips, stuck across a restart with nothing
// recording why.
func (e *Executor) saveExecutionState(ctx context.Context, execution *persistence.Execution, state executionState) error {
	if execution != nil {
		e.stampPauseClaim(execution.TaskID, &state)
	}
	if repaired := sanitizeCheckpointBytes(&state); len(repaired) > 0 {
		// Warn, not fail: the execution is recoverable and the alternative is
		// the fatal marshal this guard exists to prevent. Named slots so the
		// producer is identifiable without reading the snapshot.
		e.logger.Warn().
			Str("execution_id", execution.ID).
			Strs("repaired", repaired).
			Msg("workflow: step result was not valid JSON; stored it as text so the checkpoint survives")
	}
	snapshot, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("failed to marshal execution checkpoint: %w", err)
	}
	execution.CompletedSteps = append([]string{}, state.CompletedSteps...)
	if state.CurrentStepID != "" {
		execution.CurrentStepID = &state.CurrentStepID
	}
	execution.StateSnapshot = snapshot
	return e.execRepo.SaveStateSnapshot(ctx, execution.ID, snapshot, state.CurrentStepID, state.CompletedSteps)
}

// stepBaseline is the state a step started from. Its result is judged against
// it: which files the step wrote, and which commits it made.
type stepBaseline struct {
	StartedAt time.Time           `json:"startedAt"`
	Artifacts ArtifactDirSnapshot `json:"artifacts,omitempty"`
	HEAD      string              `json:"head,omitempty"`
}

// markStepInFlight records the running container + its temp root for the
// current step so a crash-recovery can adopt it (see executionState's
// InFlight* fields). Best-effort: a save failure just means recovery
// re-spawns (the safe default), so we log and continue rather than failing
// the step. Loads the current snapshot (which the workflow loop checkpointed
// with CurrentStepID=stepID just before dispatch) so the other state fields
// are preserved.
func (e *Executor) markStepInFlight(ctx context.Context, execution *persistence.Execution, stepID, containerID, tempRoot string, baseline stepBaseline) {
	if e == nil || execution == nil || containerID == "" {
		return
	}
	st := loadExecutionState(execution)
	st.InFlightStepID = stepID
	st.InFlightContainerID = containerID
	st.InFlightTempRoot = tempRoot
	st.InFlightBaseline = &baseline
	if err := e.saveExecutionState(ctx, execution, st); err != nil {
		e.logger.Warn().Err(err).Str("execution_id", execution.ID).Str("step", stepID).
			Msg("re-attach: failed to record in-flight container; a crash here would re-spawn the step")
	}
}

// reattachInFlightContainer reports whether stepID has an in-flight container
// from a prior (crashed) run that can be ADOPTED instead of re-spawned, and
// if so returns its id, the temp root whose folders it has mounted, and what
// the step is judged against (design 06 §9.9 W3). Returns
// ok=false (→ run the step fresh) on any uncertainty: no record, a record for
// a different step, or a container the runtime can no longer find (e.g. pruned
// or lost to a host reboot — in which case the temp root is gone too, so
// re-spawn is correct). This is the ONLY place re-attach changes behavior, and
// it changes it only on the recovery path; a fresh run never has a matching
// record at handler entry.
func (e *Executor) reattachInFlightContainer(ctx context.Context, execution *persistence.Execution, stepID string) (containerID, tempRoot string, baseline stepBaseline, ok bool) {
	if e == nil || execution == nil || e.runtime == nil {
		return "", "", stepBaseline{}, false
	}
	st := loadExecutionState(execution)
	if st.InFlightStepID != stepID || st.InFlightContainerID == "" || st.InFlightTempRoot == "" {
		return "", "", stepBaseline{}, false
	}
	c, err := e.runtime.InspectContainer(ctx, st.InFlightContainerID)
	if err != nil || c == nil {
		e.logger.Info().Str("execution_id", execution.ID).Str("step", stepID).
			Str("container_id", st.InFlightContainerID).
			Msg("re-attach: in-flight container not found — running the step fresh")
		return "", "", stepBaseline{}, false
	}
	if b := st.InFlightBaseline; b == nil || b.StartedAt.IsZero() || !isExecTempRoot(st.InFlightTempRoot) {
		// Without its folders, or without what it is judged against, its
		// result cannot be checked (design 06 §9.9 W3). End it, so that two
		// agents never work on the step at once.
		e.logger.Warn().Str("execution_id", execution.ID).Str("step", stepID).
			Str("container_id", st.InFlightContainerID).Str("temp_root", st.InFlightTempRoot).
			Bool("has_baseline", st.InFlightBaseline != nil).
			Msg("re-attach: the container's folders or its record are missing; running the step fresh")
		if c.TaskID != execution.TaskID {
			e.logger.Warn().Str("container_id", st.InFlightContainerID).Str("container_task", c.TaskID).
				Msg("re-attach: the recorded container is another task's; it is left alone")
		} else {
			if err := removeContainerBounded(e.runtime, st.InFlightContainerID, true); err != nil {
				e.logger.Warn().Err(err).Str("container_id", st.InFlightContainerID).Msg("re-attach: could not end the container")
			}
		}
		return "", "", stepBaseline{}, false
	}
	// Container still exists (running or exited). waitForCompletion handles
	// both: it blocks on a running one and returns immediately for an exited
	// one. result.json sits in the original run's output dir.
	e.logger.Info().Str("execution_id", execution.ID).Str("step", stepID).
		Str("container_id", st.InFlightContainerID).Str("status", string(c.Status)).
		Msg("re-attach: adopting in-flight container after recovery (not re-spawning)")
	baseline = *st.InFlightBaseline
	if baseline.Artifacts == nil {
		baseline.Artifacts = ArtifactDirSnapshot{}
	}
	return st.InFlightContainerID, st.InFlightTempRoot, baseline, true
}

// loadExecutionState reconstructs the execution state from a persisted execution record.
func loadExecutionState(execution *persistence.Execution) executionState {
	state := executionState{}
	if execution == nil {
		return state
	}
	if len(execution.StateSnapshot) > 0 {
		_ = json.Unmarshal(execution.StateSnapshot, &state)
	}
	if state.CurrentStepID == "" && execution.CurrentStepID != nil {
		state.CurrentStepID = *execution.CurrentStepID
	}
	if len(state.CompletedSteps) == 0 && len(execution.CompletedSteps) > 0 {
		state.CompletedSteps = append([]string{}, execution.CompletedSteps...)
	}
	return state
}

// Pause stops a running execution temporarily, preserving its state for
// resume. Reason is stored in the state snapshot so Recover() can tell
// shutdown-paused executions (auto-resume) from operator-paused ones
// (stay paused until explicit Resume).
func (e *Executor) Pause(taskID string) (*PauseStatus, error) {
	return e.pauseWithReason(taskID, PauseReasonOperator)
}

// pauseWithReason is the internal pause path. Pause() (operator-driven)
// and Shutdown() (daemon-stopping) share the bulk of the work; only
// the reason recorded in the state snapshot differs. Keeping it as a
// single function means future invariants (lock ordering, container
// stop strategy, error semantics) only have to be maintained once.
func (e *Executor) pauseWithReason(taskID, reason string) (*PauseStatus, error) {
	e.mu.Lock()
	handle, exists := e.activeExecutions[taskID]
	if exists {
		// Claim the pause in the SAME critical section that resolved the
		// handle, so the goroutine cannot exit between the two and leave
		// the write unauthorised (pause_claim.go). A claim already
		// standing (Shutdown got here first) keeps its reason.
		e.claimPause(taskID, reason)
	}
	e.mu.Unlock()

	if !exists {
		// Same sentinel Cancel uses: callers distinguish "nothing to act on"
		// (benign) from a real failure with errors.Is rather than by matching
		// the message.
		//
		// Shutdown does NOT come through here — it claims its handles up
		// front and calls pauseClaimedHandle directly, because for a daemon
		// that is going away "nothing is running" is a race, not an answer.
		// The operator path keeps this behaviour deliberately: see the
		// pause-write-ownership design §5.2 and the separately filed P3
		// "Pause is gated on a stale task status too".
		return nil, fmt.Errorf("%w: task %s", ErrNoActiveExecution, taskID)
	}

	return e.pauseClaimedHandle(handle, reason)
}

// pauseClaimedHandle performs a pause whose claim has already been taken. It
// never consults activeExecutions: the handle it was given IS its authority,
// which is what lets a shutdown pause an execution whose goroutine has already
// exited (design §5.2). Because the map lookup no longer implies "this
// execution has not finished", both status writes are conditional (§5.3).
func (e *Executor) pauseClaimedHandle(handle *executionHandle, reason string) (*PauseStatus, error) {
	if handle == nil {
		return nil, fmt.Errorf("%w: nil execution handle", ErrNoActiveExecution)
	}
	taskID := handle.taskID

	// Snapshot the handle's mutable fields under the lock. containerID is
	// written by the runExecution goroutine under e.mu each time a step's
	// container starts (executor.go); reading it after Unlock is a data race,
	// and a lost race reads "" and skips StopContainer, orphaning a still-
	// billing container (B1, audit 2026-07-03). Mirrors Cancel.
	e.mu.Lock()
	containerID := handle.containerID
	e.mu.Unlock()

	// Stop the container gracefully (SIGTERM), then BLOCK on its exit
	// before returning. The agent's defer hooks need a few seconds to
	// flush result.json + tool audit entries; more importantly, the
	// daemon must not exit while the container is still running and
	// holding its worktree bind-mount. If we let pause return early
	// during a daemon shutdown, the next daemon process boots with
	// orphan containers still alive — and its pruneAllWorktrees pass
	// then yanks the worktree directory out from under those orphans,
	// producing the cascading "No such file or directory" failure
	// (regression observed 2026-05-07 after a daemon rebuild).
	//
	// Timeout budget: 30s covers a normal SIGTERM-to-exit cycle (most
	// agents drain in <5s); on miss, we fall through and let the
	// caller proceed rather than stalling shutdown indefinitely.
	if containerID != "" {
		// Each stop is bounded (outcome-quality LLD §S2 C9): on
		// context.Background() a podman that does not answer held the
		// pause, and with it a daemon shutdown, indefinitely.
		stopCtx, stopCancel := containerCleanupContext()
		if err := e.runtime.StopContainer(stopCtx, containerID, false); err != nil {
			// Log but continue - container might already be stopped
			// Use force stop as fallback
			forceCtx, forceCancel := containerCleanupContext()
			_ = e.runtime.StopContainer(forceCtx, containerID, true)
			forceCancel()
		}
		stopCancel()
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if _, err := e.runtime.WaitForExit(waitCtx, containerID, 30*time.Second); err != nil {
			e.logger.Warn().
				Err(err).
				Str("task_id", taskID).
				Str("container_id", containerID).
				Msg("pause: container did not exit within 30s of SIGTERM — orphan window risk on next daemon start")
		}
		waitCancel()
	}

	// Get execution record for the execution ID
	exec, err := e.execRepo.GetByTaskID(context.Background(), taskID)
	if err != nil {
		e.releasePauseClaim(taskID)
		return nil, fmt.Errorf("failed to get execution record: %w", err)
	}

	// Stamp the pause reason into the state snapshot BEFORE marking
	// the execution PAUSED. The DB transition is what Recover() reads
	// on the next start; the state.PausedReason in the snapshot is
	// what tells Recover() how to dispatch. Writing the reason first
	// avoids a race where a daemon crash between the two writes
	// leaves the row PAUSED with no reason.
	state := loadExecutionState(exec)
	// Whether WE put the reason there. The stamp is speculative — it happens
	// before the conditional status write that decides whether the pause
	// takes — so a refused pause has to take it back (see below).
	stampedReason := false
	// Never overwrite a reason already on the row. A shutdown arriving on an
	// execution the operator paused must not re-stamp it as shutdown-paused:
	// Recover() auto-resumes that reason, so the daemon would overrule the
	// operator's intent to keep it stopped (design §5.3, review round 1 F2).
	// The same protection the conditional status write gives the status.
	if state.PausedReason == "" {
		state.PausedReason = reason
		stampedReason = true
	}
	if err := e.saveExecutionState(context.Background(), exec, state); err != nil {
		// Log but continue — the worst case is Recover() sees a
		// PAUSED execution without a reason and skips it (caller
		// can still Resume manually).
		e.logger.Warn().Err(err).Str("execution_id", exec.ID).
			Msg("pause: failed to stamp PausedReason in state snapshot")
	}

	// Update execution status to paused — conditionally. Dropping the
	// activeExecutions presence check (§5.2) also dropped the accidental
	// guarantee it carried: that the execution had not already finished. A
	// bare UpdateStatus here would reopen a row the goroutine just marked
	// COMPLETED, and Recover() would re-run a finished workflow on the next
	// start. PAUSED is absent from the `from` set on purpose — a pause must
	// not overwrite a pause.
	applied, err := e.execRepo.TransitionStatusConditional(context.Background(), exec.ID,
		[]persistence.ExecutionStatus{
			persistence.ExecutionStatusRunning,
			persistence.ExecutionStatusPending,
		}, persistence.ExecutionStatusPaused)
	if err != nil {
		e.releasePauseClaim(taskID)
		return nil, fmt.Errorf("failed to update execution status: %w", err)
	}
	if !applied {
		e.abandonRefusedPause(taskID, exec.ID, reason, stampedReason)
		handle.cancel()
		return nil, fmt.Errorf("%w: execution %s is not in a pausable state", ErrNoActiveExecution, exec.ID)
	}

	// Flip task.Status to PAUSED so the goroutine's subsequent
	// handleFailure/handleSuccess can detect "operator paused me"
	// and skip the terminal-status write. Pre-fix this was missing
	// entirely — operator-initiated pause flipped EXECUTION status
	// to PAUSED but task.Status stayed RUNNING; the in-flight
	// goroutine then finalised as FAILED/COMPLETED and overwrote
	// the operator's intent. Live evidence: T-…1c44 (2026-05-23) —
	// task paused at 17:02:33, merge step ran 24s later, FAILED
	// overwrote PAUSED. The write is conditional, so a task that
	// ended between the caller's check and here keeps its status.
	if ok, terr := e.taskRepo.TransitionConditional(context.Background(), taskID,
		[]persistence.TaskStatus{
			persistence.TaskStatusRunning,
			persistence.TaskStatusLeased,
			persistence.TaskStatusPending,
		}, persistence.TaskStatusPaused, persistence.TransitionOpts{}); terr != nil {
		// Soft failure — the execution-side PAUSED already
		// landed and handleFailure's defensive check still
		// guards against terminal overwrite. Logging is enough.
		e.logger.Warn().Err(terr).Str("task_id", taskID).
			Msg("pause: failed to flip task.Status to PAUSED; relying on handleFailure guard")
	} else if !ok {
		// The task reached a terminal (or otherwise non-pausable) status
		// while we were pausing. The execution row is PAUSED and the task
		// is not; that mismatch is the honest record of what happened and
		// Recover() reads the task status before resuming, so it will not
		// re-drive a finished task.
		e.logger.Info().Str("task_id", taskID).
			Msg("pause: task was no longer in a pausable status — left as it stands")
	}

	// Cancel the execution context. The runExecution goroutine
	// observes ctx.Done() in its loop and exits via the deferred
	// cleanupExecution, which removes the entry from
	// activeExecutions. We BLOCK here until the entry is gone (or
	// the timeout fires) so callers — primarily the pause API
	// endpoint — can rely on a clean executor state on return.
	//
	// Pre-fix, Pause() returned immediately after cancel(); the
	// goroutine's cleanup happened on a later scheduling pass. A
	// Resume that arrived in the meantime found the orphan entry
	// and the scheduler dispatch path got "task is already being
	// executed" → ReleaseLease(FAILED). Live evidence:
	// exec_8bec1d…5e89 (2026-05-10) — operator paused at 18:47:24
	// then resumed at 18:48:33; the dispatch loop's coarse
	// renewal cadence (~30s) hadn't escalated the running
	// goroutine's lease-renewal failures into a Cancel before
	// Resume tried to re-dispatch. Result: every pause/resume
	// cycle terminal-failed the task.
	handle.cancel()
	e.waitForExecutionCleanup(taskID, 30*time.Second)

	return &PauseStatus{
		TaskID:      taskID,
		ExecutionID: exec.ID,
		PausedAt:    time.Now(),
	}, nil
}

// abandonRefusedPause undoes a pause whose conditional status write was
// refused. That is a legitimate outcome of a graceful shutdown, not a failure:
// the execution reached a terminal state, was cancelled, or was already paused
// while this pause was being decided.
//
// Two things have to be undone. The claim, so no later checkpoint re-stamps a
// pause that never happened. And the reason itself, which by this point has
// already been written: the stamp goes in BEFORE the status on purpose — a
// crash between the two must leave a recoverable row rather than a PAUSED one
// Recover() skips — so a pause that then does not take has already put its
// reason on the row, and a cancelled execution reading "paused because
// shutdown" is a lie about why it ended.
//
// Order matters: the claim is released FIRST, or saveExecutionState would
// stamp the reason straight back on (pause_claim.go). Only a reason this pause
// itself wrote is cleared — one that was already there belongs to someone else.
func (e *Executor) abandonRefusedPause(taskID, executionID, reason string, stampedReason bool) {
	// Why the read-modify-write below is safe without a lock, spelled out
	// because it does not look it: a reason is only ever stamped while a claim
	// is held (pause_claim.go's invariant), a second pause cannot take a claim
	// while the first stands, and the `== reason` test means the only thing
	// this can clear is a reason this pause itself wrote. A reason belonging
	// to anyone else is left exactly where it is.
	e.releasePauseClaim(taskID)
	if stampedReason {
		cur, gerr := e.execRepo.GetByTaskID(context.Background(), taskID)
		if gerr == nil && cur != nil {
			curState := loadExecutionState(cur)
			if curState.PausedReason == reason {
				curState.PausedReason = ""
				if serr := e.saveExecutionState(context.Background(), cur, curState); serr != nil {
					e.logger.Warn().Err(serr).Str("execution_id", executionID).
						Msg("pause: could not clear the speculative pause reason on a refused pause")
				}
			}
		}
	}
	e.logger.Info().
		Str("task_id", taskID).
		Str("execution_id", executionID).
		Str("reason", reason).
		Msg("pause: execution was no longer pausable — leaving its status as it stands")
}

// resumeRefused logs and builds Resume's refusal for a task that is not (or no
// longer) in a resumable status.
func (e *Executor) resumeRefused(taskID string, current persistence.TaskStatus) error {
	e.logger.Info().Str("task_id", taskID).Str("status", string(current)).
		Msg("resume: refused — the task is no longer resumable; nothing was resumed")
	return fmt.Errorf("%w: task %s is %s", ErrResumeRefused, taskID, current)
}

// waitForExecutionCleanup blocks until activeExecutions[taskID]
// has been removed (the goroutine's deferred cleanupExecution
// fired) or the timeout expires. Polls every 25ms — the goroutine's
// next ctx.Done() observation is bounded by its own select tick,
// so a short poll catches it within one cycle without a heavy
// channel-signal apparatus.
//
// Returns true when the entry was cleared, false on timeout.
// Caller decides whether to log/escalate on timeout — most code
// paths just continue and let the scheduler's recovery sweep
// catch a stuck handle later.
func (e *Executor) waitForExecutionCleanup(taskID string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		e.mu.Lock()
		_, present := e.activeExecutions[taskID]
		e.mu.Unlock()
		if !present {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ResumeTask ends the pause of a PAUSED task. It is the one way to do that, for
// the task page, REST and vornikctl (05-scheduler §4.8, GitHub #1439). A paused
// run goes on in place; a task that was paused while it waited goes back to
// waiting; without either it is queued and starts at its first step. It never
// grants an approval: only Resume, which names the execution, does.
//
// ErrResumeRefused: nothing was changed; the message says why, and whether to
// try again. The caller wakes the scheduler when no run went on.
func (e *Executor) ResumeTask(taskID string) (*ResumeStatus, error) {
	st, err := e.resume(taskID, true, nil)
	if err == nil && st.TaskStatus == persistence.TaskStatusWaitingForChildren {
		// A subtask that ended during the pause found nobody waiting.
		ctx, cancel := context.WithTimeout(context.Background(), defaultResumeIOTimeout)
		defer cancel()
		e.unblockParentIfChildrenDone(ctx, taskID)
	}
	return st, err
}

// afterPause says what a PAUSED task becomes when it is resumed. RUNNING: its
// paused execution goes on. "": a run of it is starting or ending.
func afterPause(task *persistence.Task, exec *persistence.Execution) persistence.TaskStatus {
	if exec == nil {
		return persistence.TaskStatusQueued
	}
	switch exec.Status {
	case persistence.ExecutionStatusPaused:
		state := loadExecutionState(exec)
		switch {
		case state.ApprovalPendingStep != "":
			return persistence.TaskStatusPending
		case state.PausedReason == PauseReasonAwaitingChildren && state.CallResume == nil:
			return persistence.TaskStatusWaitingForChildren
		}
		return persistence.TaskStatusRunning
	case persistence.ExecutionStatusRunning, persistence.ExecutionStatusPending:
		return ""
	case persistence.ExecutionStatusCompleted: // it stopped to ask
		if task.OpenCheckpointID != nil && *task.OpenCheckpointID != "" {
			return persistence.TaskStatusAwaitingInput
		}
	}
	return persistence.TaskStatusQueued
}

// waitAgain ends the pause of a task that has no run to go on with. It returns
// nil, nil when the paused run goes on (afterPause); resume then does that.
func (e *Executor) waitAgain(ctx context.Context, task *persistence.Task, exec *persistence.Execution) (*ResumeStatus, error) {
	if task.Status != persistence.TaskStatusPaused {
		return nil, e.resumeRefused(task.ID, task.Status)
	}
	to := afterPause(task, exec)
	if to == persistence.TaskStatusRunning {
		return nil, nil
	}
	if to == "" {
		return nil, fmt.Errorf("%w: execution %s of task %s is %s: a run is starting or ending; try again in a moment, or cancel the task if it stays so", ErrResumeRefused, exec.ID, task.ID, exec.Status)
	}
	moved, err := e.taskRepo.TransitionConditional(ctx, task.ID, []persistence.TaskStatus{persistence.TaskStatusPaused}, to,
		persistence.TransitionOpts{ClearLease: true})
	if err != nil {
		return nil, fmt.Errorf("failed to update task status: %w", err)
	}
	if !moved {
		return nil, fmt.Errorf("%w: task %s is no longer paused", ErrResumeRefused, task.ID)
	}
	st := &ResumeStatus{TaskID: task.ID, ResumedAt: time.Now(), TaskStatus: to}
	if exec != nil {
		st.ExecutionID = exec.ID
	}
	return st, nil
}

// ErrResumeRefused reports that Resume wrote nothing because the task (or its
// execution row) is no longer in a status a resume may move: a cancel, a
// close or another writer got there first. Callers distinguish it with
// errors.Is; the wrapped message names the current status (05-scheduler §4.8,
// "Amended 2026-10-17 (GitHub #421)").
var ErrResumeRefused = errors.New("resume refused")

// resumableTaskStatuses is the set of task statuses Resume may move to
// RUNNING: the three a PAUSED execution row is written with (pauseWithReason →
// PAUSED; runApprovalStep → PENDING; pauseAwaitingChildren and the
// cross-project-call pause → WAITING_FOR_CHILDREN). Terminal statuses, and
// QUEUED/LEASED/RUNNING (the scheduler's dispatch owns those), are refused
// (GitHub #421). Returns a fresh slice.
func resumableTaskStatuses() []persistence.TaskStatus {
	return []persistence.TaskStatus{
		persistence.TaskStatusPaused,
		persistence.TaskStatusPending,
		persistence.TaskStatusWaitingForChildren,
	}
}

// Resume continues a paused execution. When the execution waits at an approval
// step, this IS the approval.
//
// Its first write is the task's conditional move to RUNNING from
// resumableTaskStatuses (GitHub #421): a resume that read the rows just before
// a cancel used to overwrite CANCELLED with a plain UpdateStatus and start the
// run. When that write does not transition, Resume writes nothing else and
// returns ErrResumeRefused naming the task's current status.
//
// It holds e.mu for its whole body, database writes included. That is
// deliberate and predates the claim work: the function decides on the strength
// of activeExecutions not containing this task and then INSERTS into it, so
// dropping the lock in between would let a concurrent Execute or Resume
// dispatch the same task twice. The cost is that e.mu is held across two
// status writes and a snapshot write; the alternative is a second dispatch of
// a live execution, which is worse.
//
// This is also why claims have their own mutex: saveExecutionState consults
// the claim registry, and it is reached from here with e.mu already held (see
// pause_claim.go's locking note).
//
// Its database calls are bounded by resumeIOTimeout (default 10s) so a
// database that stops answering cannot hold e.mu indefinitely
// (outcome-quality LLD §S7 #9).
func (e *Executor) Resume(taskID string) (*ResumeStatus, error) {
	return e.resume(taskID, false, nil)
}

// ResumeSeen is Resume for a caller that says which approval step it saw, ""
// for none. When another one waits, or none, it is refused (ErrResumeRefused):
// a repeated approval released the next approval step too (GitHub #1505). since
// is when the wait it saw began, "" when it does not say: a loop can come back
// to the step it names (GitHub #1508). Both are compared under e.mu, so they
// cannot change before the run goes on.
func (e *Executor) ResumeSeen(taskID, approvalStep, since string) (*ResumeStatus, error) {
	return e.resume(taskID, false, &seenApproval{step: approvalStep, since: since})
}

// seenApproval is the approval wait that the caller of ResumeSeen looked at.
type seenApproval struct{ step, since string }

// resume is Resume, or ResumeTask when pauseOnly is set: then it starts from
// PAUSED only, and does no more than end the pause (afterPause). seen is the
// approval wait of ResumeSeen, nil when the caller did not say.
func (e *Executor) resume(taskID string, pauseOnly bool, seen *seenApproval) (*ResumeStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.shuttingDown {
		return nil, fmt.Errorf("%w: the daemon is shutting down; resume task %s when it is back", ErrResumeRefused, taskID)
	}
	// A pause marks the task PAUSED a moment before its run has ended.
	if _, exists := e.activeExecutions[taskID]; exists {
		return nil, fmt.Errorf("%w: task %s is already being executed; if you have just paused it, try again in a moment", ErrResumeRefused, taskID)
	}

	// Every database call below runs while e.mu is held, so each is bounded
	// (outcome-quality LLD §S7 #9, GitHub #142): one call that never answered
	// used to hold e.mu, and with it every Execute, Pause and Cancel, forever.
	bound := e.resumeIOTimeout
	if bound <= 0 {
		bound = defaultResumeIOTimeout
	}
	taskCtx := e.ctx
	if taskCtx == nil {
		taskCtx = context.Background()
	}
	// One budget shared by every call, not one per call, so e.mu is held at
	// most about `bound` in all (design review 0f02 #4).
	deadline := time.Now().Add(bound)
	taskCtx, cancelTask := context.WithDeadline(taskCtx, deadline)
	defer cancelTask()
	ioCtx, cancelIO := context.WithDeadline(context.Background(), deadline)
	defer cancelIO()
	bounded := func(err error) error { return resumeError(err, bound) }

	// Get the task
	task, err := e.taskRepo.Get(taskCtx, taskID)
	if err != nil {
		return nil, fmt.Errorf("failed to get task %s: %w", taskID, bounded(err))
	}

	// Get execution record
	exec, err := e.execRepo.GetByTaskID(ioCtx, taskID)
	if err != nil && (!pauseOnly || !errors.Is(err, persistence.ErrNotFound)) {
		return nil, fmt.Errorf("failed to get execution record: %w", bounded(err))
	}

	from := resumableTaskStatuses()
	if pauseOnly {
		from = []persistence.TaskStatus{persistence.TaskStatusPaused}
		if st, err := e.waitAgain(ioCtx, task, exec); st != nil || err != nil {
			return st, bounded(err)
		}
	}

	if seen != nil {
		st := loadExecutionState(exec)
		if waits := st.ApprovalPendingStep; waits != seen.step {
			return nil, fmt.Errorf("%w: %s; look at the task again", ErrResumeRefused, approvalMoved(seen.step, waits))
		}
		if seen.since != "" && seen.since != st.ApprovalPendingSince {
			return nil, fmt.Errorf("%w: the wait you approve is over; the run waits for the approval of step %q again; look at the task again", ErrResumeRefused, seen.step)
		}
	}

	return e.goOn(ioCtx, task, exec, from, bound)
}

// approvalMoved says why a resume that named an approval step was refused.
func approvalMoved(seen, waits string) string {
	switch {
	case waits == "":
		return fmt.Sprintf("approval step %q is not waiting any more", seen)
	case seen == "":
		return fmt.Sprintf("the run now waits for the approval of step %q", waits)
	}
	return fmt.Sprintf("approval step %q is not waiting any more; the run now waits for the approval of step %q", seen, waits)
}

// resumeError says it when the shared deadline of a resume ran out.
func resumeError(err error, bound time.Duration) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("resume: the database did not answer within %s: %w", bound, err)
	}
	return err
}

// goOn moves a task and its paused execution to RUNNING and starts the run at
// its checkpoint. resume calls it with e.mu held and with its deadline in ioCtx.
func (e *Executor) goOn(ioCtx context.Context, task *persistence.Task, exec *persistence.Execution, from []persistence.TaskStatus, bound time.Duration) (*ResumeStatus, error) {
	taskID := task.ID
	bounded := func(err error) error { return resumeError(err, bound) }

	// Verify execution is paused
	if exec.Status != persistence.ExecutionStatusPaused {
		return nil, fmt.Errorf("execution is not paused (status: %s)", exec.Status)
	}

	fromStatus := task.Status
	if err := e.takeForResume(ioCtx, task, from); err != nil {
		return nil, bounded(err)
	}
	// From here on the task reads RUNNING; a failure puts it back, and only
	// while it still reads RUNNING (a cancel that has since moved it stands).
	// The put-back has its own bound, not ioCtx's: the failure it undoes may
	// be ioCtx's deadline, and a put-back on an expired context would leave
	// the task RUNNING with no goroutine (code review 2026-10-17 cf90 F1).
	undo := func() { e.undoResume(taskID, fromStatus, bound) }

	// Release the claim BEFORE any state write below: while it stands,
	// saveExecutionState re-stamps its reason onto every snapshot, which
	// would put back the very field this path clears (design §5.5).
	// Deliberately not deferred — the writes are in this function. Safe to
	// call with e.mu held: claims take claimMu, and the order is e.mu →
	// claimMu everywhere.
	e.releasePauseClaim(taskID)

	state := loadExecutionState(exec)
	approved := state.ApprovalPendingStep
	if approved != "" {
		state.ApprovalGrantedStep = state.ApprovalPendingStep
		state.ApprovalPendingStep = ""
		state.PausedReason = ""
		if err := e.saveExecutionState(ioCtx, exec, state); err != nil {
			undo()
			return nil, fmt.Errorf("failed to persist approval resume state: %w", bounded(err))
		}
	} else if state.PausedReason == PauseReasonOperator {
		state.PausedReason = ""
		if err := e.saveExecutionState(ioCtx, exec, state); err != nil {
			undo()
			return nil, fmt.Errorf("failed to clear operator pause reason: %w", bounded(err))
		}
	}

	// Initialize context if needed
	if e.ctx == nil {
		e.ctx, e.cancel = context.WithCancel(context.Background())
	}

	// Update execution status to running — conditionally, so an execution
	// row superseded since the read (the #410 cascade, the orphan-PAUSED
	// backstop) is not reopened (GitHub #421).
	execMoved, err := e.execRepo.TransitionStatusConditional(ioCtx, exec.ID,
		[]persistence.ExecutionStatus{persistence.ExecutionStatusPaused}, persistence.ExecutionStatusRunning)
	if err != nil {
		undo()
		return nil, fmt.Errorf("failed to update execution status: %w", bounded(err))
	}
	if !execMoved {
		undo()
		e.logger.Info().Str("task_id", taskID).Str("execution_id", exec.ID).
			Msg("resume: refused — the execution is no longer PAUSED; nothing was resumed")
		return nil, fmt.Errorf("%w: execution %s is no longer paused", ErrResumeRefused, exec.ID)
	}

	// Create new execution handle
	execCtx, cancel := context.WithCancel(e.ctx)
	handle := &executionHandle{
		taskID:    taskID,
		projectID: task.ProjectID,
		startedAt: time.Now(),
		cancel:    cancel,
		ctx:       execCtx,
		resumed:   true, // no leaseID: a lease found here is a dispatch's; keepRunLease takes one
		attempt:   task.Attempt,
		continues: goesOn(state),
	}
	e.activeExecutions[taskID] = handle
	e.syncActiveGaugeLocked()

	// Restart execution in background
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		go e.keepRunLease(execCtx, handle)
		e.runExecution(execCtx, task, exec)
	}()

	return &ResumeStatus{
		TaskID:      taskID,
		ExecutionID: exec.ID,
		ResumedAt:   time.Now(),
		TaskStatus:  persistence.TaskStatusRunning,

		ApprovedStep: approved,
	}, nil
}

// takeForResume is the task gate of a resume (GitHub #421): it moves the task to
// RUNNING. The snapshot check is the fast path for a clear message; the
// conditional write is the guarantee, because a cancel can land between the
// read and this write. Nothing has been written yet, so a refusal leaves the
// claim, the snapshot and the execution row exactly as they were.
func (e *Executor) takeForResume(ctx context.Context, task *persistence.Task, from []persistence.TaskStatus) error {
	if !slices.Contains(from, task.Status) {
		return e.resumeRefused(task.ID, task.Status)
	}
	moved, err := e.taskRepo.TransitionConditional(ctx, task.ID, from,
		persistence.TaskStatusRunning, persistence.TransitionOpts{})
	if err != nil {
		return fmt.Errorf("failed to update task status: %w", err)
	}
	if moved {
		return nil
	}
	current := persistence.TaskStatus("unknown")
	if cur, err := e.taskRepo.Get(ctx, task.ID); err == nil && cur != nil {
		current = cur.Status
	}
	return e.resumeRefused(task.ID, current)
}

// undoResume puts a task back to the status a failed resume found it in.
func (e *Executor) undoResume(taskID string, from persistence.TaskStatus, bound time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	ok := false
	// Repeated while SQLite is locked, which may be what failed the resume.
	if err := retryBusy(ctx, func() (err error) {
		ok, err = e.taskRepo.TransitionConditional(ctx, taskID, []persistence.TaskStatus{persistence.TaskStatusRunning}, from, persistence.TransitionOpts{})
		return err
	}); err != nil || !ok {
		e.logger.Warn().Err(err).Bool("moved", ok).Str("task_id", taskID).Str("status", string(from)).
			Msg("resume: could not put the task back after a failed resume")
	}
}

// recordStepResult makes a successful step's result readable by every later
// step through ${outputs.<step>.<field>}. ONE implementation for every type in
// registry.RecordingStepTypes (GitHub #632, F1): agent, system, plan,
// spawn_project, a2a_call. call_project is recorded by its caller's resume
// instead (applyCallResume, GitHub #636). An empty result records nothing, so a reference
// to it fails closed. The bytes are copied (stepResultJSON), never aliased to
// LastResult, which is reassigned independently.
//
// Called on success only. Entering a step cleared its entry (F2), so a step
// that fails never leaves the previous run's result behind.
//
// Design: 2026-09-03-system-step-output-reaches-the-next-agent-design.md,
// Amendment 2026-11-04.
func recordStepResult(state *executionState, stepID string, raw json.RawMessage) {
	if state == nil || len(raw) == 0 {
		return
	}
	if state.StepResults == nil {
		state.StepResults = map[string]json.RawMessage{}
	}
	state.StepResults[stepID] = stepResultJSON(raw)
}
