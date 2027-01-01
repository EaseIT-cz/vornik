package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/writejudge"
)

// TaintReviewState is the sentinel `state` value the forge taint gate sets in a
// system-step result to request an untrusted-review PARK before an autonomous
// forge write proceeds (taint-lineage-tracking §4.5). Distinct from
// SystemStepBlockedState (a push rejection) — this park is driven by the
// task-lineage taint rollup under enforce mode, and resumes by RE-RUNNING the
// task, with a source-set latch (D7) governing whether the re-run re-parks.
const TaintReviewState = "taint_review_awaiting_operator"

// TaintReviewSignal is the courier the forge handler returns (as a system-step
// result) when a tainted forge write must park. The executor's workflow loop
// detects it via AsTaintReview and drives parkForTaintReview. It carries the
// already-resolved checkpoint payload so the park does not re-query.
type TaintReviewSignal struct {
	State         string                `json:"state"`           // must equal TaintReviewState
	SourceSetHash string                `json:"source_set_hash"` // the key an approval records
	SourceCount   int                   `json:"source_count"`    // FULL pre-cap distinct count (F-cap)
	ShownCount    int                   `json:"shown_count"`     // len(Sources) — surfaced truncation
	Sources       []taintlineage.Source `json:"sources,omitempty"`
	Mode          string                `json:"mode,omitempty"`
	// LineageUnavailable marks a fail-closed park: enforce mode is active but
	// the lineage repositories or the task identity were missing, so NO source
	// walk happened. The counts and hash are therefore zero/empty and must not
	// be presented to the operator as "0 external sources" — that reads as
	// "nothing untrusted was found", the opposite of what happened.
	LineageUnavailable bool `json:"lineage_unavailable,omitempty"`
	// JudgeUnsure says that the judge of mode judge left it to a person. Its
	// words are not here: an agent can read this record and the question.
	JudgeUnsure bool `json:"judge_unsure,omitempty"`
	// Reapproval says that the task was approved before: allowing now covers the
	// sources whatever they answer next (GitHub #1292).
	Reapproval bool `json:"reapproval,omitempty"`
	// ChangedSources gave more than one text, as writejudge.SourceKey writes them.
	ChangedSources []string `json:"changed_sources,omitempty"`
	// DraftTitle and DraftText are what the held change request would say
	// (GitHub #1295): whoever allows it has to see them.
	DraftTitle string `json:"draft_title,omitempty"`
	DraftText  string `json:"draft_text,omitempty"`
}

// AsTaintReview reports whether a system-step result requests the untrusted-
// review park, returning the parsed signal when so.
func AsTaintReview(result json.RawMessage) (*TaintReviewSignal, bool) {
	if len(result) == 0 {
		return nil, false
	}
	var s TaintReviewSignal
	if err := json.Unmarshal(result, &s); err != nil || s.State != TaintReviewState {
		return nil, false
	}
	return &s, true
}

// TaintReviewer resolves the task-lineage taint rollup for a forge write and,
// under enforce mode, decides whether the write must park for operator review.
// It is a standalone struct (NOT the Executor) so it can be constructed BEFORE
// the executor and injected into the forge system handler without a wiring-order
// cycle. It shares the pure decision logic (Rollup/Decide/latch) with the api
// query_api gate (internal/api/taint_review.go) via internal/taintlineage.
type TaintReviewer struct {
	outcomeRepo persistence.ExecutionStepOutcomeRepository
	taskLister  persistence.TaskLister
	msgRepo     persistence.TaskMessageRepository
	// modeFn resolves the effective enforcement mode for a project (project
	// override → daemon default). Nil ⇒ feature off.
	modeFn func(projectID string) taintlineage.Mode
	// recordOutcome is an optional metric hook: mode, outcome ∈ {flagged,parked}.
	recordOutcome func(mode taintlineage.Mode, outcome string)
	judge         WriteJudge
	texts         TextHashes
}

// TextHashes says which texts a lineage has read (persistence.WriteJudgments).
type TextHashes interface {
	TextHashes(ctx context.Context, taskIDs []string) ([]persistence.OutsideText, error)
	// TextHashesBelow is what subtasks read whose sources these tasks took over.
	TextHashesBelow(ctx context.Context, taskIDs []string) ([]persistence.OutsideText, error)
}

// WriteJudge decides a held write in mode judge (writejudge.Judge).
type WriteJudge interface {
	Decide(ctx context.Context, a writejudge.Action) writejudge.Verdict
}

// WithJudge sets the judge of mode judge. Without one, judge parks as enforce.
func (tr *TaintReviewer) WithJudge(j WriteJudge) *TaintReviewer {
	tr.judge = j
	return tr
}

// ForgeWrite is one change request about to be opened. Describe returns all of
// it as text, and false when it cannot be shown whole; only the judge calls it.
type ForgeWrite struct {
	ProjectID, TaskID, ExecutionID string
	Describe                       func() (text string, whole bool)
}

// WriteDeniedError is the judge's deny. It fails the step; an agent sees only
// the fixed sentence of the cause.
type WriteDeniedError struct{ Sentence string }

func (e *WriteDeniedError) Error() string {
	return "the judge of this project refused the change request: " + e.Sentence
}

// NewTaintReviewer builds a reviewer. A nil modeFn leaves the feature inert;
// once mode resolution is wired, missing repositories park in enforce mode.
func NewTaintReviewer(
	outcomeRepo persistence.ExecutionStepOutcomeRepository,
	taskLister persistence.TaskLister,
	msgRepo persistence.TaskMessageRepository,
	texts TextHashes,
	modeFn func(projectID string) taintlineage.Mode,
	recordOutcome func(mode taintlineage.Mode, outcome string),
) *TaintReviewer {
	return &TaintReviewer{
		outcomeRepo:   outcomeRepo,
		taskLister:    taskLister,
		msgRepo:       msgRepo,
		texts:         texts,
		modeFn:        modeFn,
		recordOutcome: recordOutcome,
	}
}

// ReviewForgeWrite resolves taint for an autonomous forge write and returns a
// non-nil TaintReviewSignal when the write must PARK (enforce mode only). It
// returns (nil, nil) when the write may proceed (off/advisory, or enforce with
// no tainted lineage / a matching latch). Errors are folded into a fail-closed
// park under enforce (D6) rather than returned — a resolution failure must not
// silently let a tainted write through.
//
// Implements forge.TaintGate.
func (tr *TaintReviewer) ReviewForgeWrite(ctx context.Context, w ForgeWrite) (*TaintReviewSignal, error) {
	if tr == nil || tr.modeFn == nil {
		return nil, nil
	}
	projectID, taskID := w.ProjectID, w.TaskID
	mode := tr.modeFn(projectID)
	if mode == taintlineage.ModeOff {
		return nil, nil
	}
	if tr.outcomeRepo == nil || tr.taskLister == nil || taskID == "" || (mode.Holds() && tr.texts == nil) {
		if !mode.Holds() {
			return nil, nil
		}
		return &TaintReviewSignal{
			State:              TaintReviewState,
			Mode:               string(mode),
			LineageUnavailable: true,
		}, nil
	}

	dec, changed, err := tr.resolveTaintDecision(ctx, mode, taskID)
	if err != nil {
		// enforce fails closed on a resolution error (D6); advisory never parks.
		if !mode.Holds() {
			return nil, nil
		}
		dec = taintlineage.Decision{Mode: mode, Park: true, RequiresReview: true, WalkComplete: false}
	}

	if mode == taintlineage.ModeAdvisory {
		outcome := "permitted" // untainted: the §14 calibration denominator (M6)
		if dec.Tainted {
			outcome = "flagged"
		}
		tr.record(mode, outcome)
		return nil, nil
	}
	// enforce and judge
	if !dec.Park {
		// Allowed under enforce (untainted / matching latch) → permitted (M6).
		tr.record(mode, "permitted")
		return nil, nil
	}
	unsure := false
	if mode == taintlineage.ModeJudge && err == nil && tr.judge != nil && w.Describe != nil {
		text, whole := w.Describe()
		v := tr.judge.Decide(ctx, writejudge.Action{ProjectID: projectID, TaskID: taskID, ExecutionID: w.ExecutionID,
			Surface: "forge", Text: text, TooLong: !whole})
		switch v.Answer {
		case writejudge.Allow, writejudge.Deny:
			tr.record(mode, v.Answer.Outcome())
			if v.Answer == writejudge.Deny {
				return nil, &WriteDeniedError{Sentence: v.Sentence}
			}
			return nil, nil
		}
		unsure = true
	}
	tr.record(mode, "parked")
	return &TaintReviewSignal{
		State:         TaintReviewState,
		SourceSetHash: dec.SourceSetHash,
		SourceCount:   dec.SourceCount,
		ShownCount:    dec.ShownCount,
		Sources:       dec.Sources,
		Mode:          string(mode),
		JudgeUnsure:   unsure,

		// The hash is empty then, and the counts are no counts.
		LineageUnavailable: err != nil,
		Reapproval:         dec.Reapproval,
		ChangedSources:     changed,
	}, nil
}

// record counts one outcome, when somebody counts.
func (tr *TaintReviewer) record(mode taintlineage.Mode, outcome string) {
	if tr.recordOutcome != nil {
		tr.recordOutcome(mode, outcome)
	}
}

// resolveTaintDecision walks the lineage, rolls up what its steps have read and decides
// (taintlineage.Decide). It also returns the sources that gave more than one
// text. The gate inside a step has its own reader (api.resolveTaintReview). An
// error is a repository's; the caller fails open in advisory and closed where
// the mode holds writes (D6).
func (tr *TaintReviewer) resolveTaintDecision(ctx context.Context, mode taintlineage.Mode, taskID string) (taintlineage.Decision, []string, error) {
	// 1. Walk the request-root lineage → full task-ID set + completeness.
	lineageIDs, outcome, err := persistence.ResolveLineageWithCompleteness(
		ctx, tr.taskLister, taskID, persistence.MaxRequestRootWalkDepth)
	if err != nil {
		return taintlineage.Decision{}, nil, err
	}
	walkComplete := outcome == persistence.WalkOutcomeCleanRoot
	if len(lineageIDs) == 0 {
		lineageIDs = []string{taskID}
	}

	// 2. One batched tainted-steps query over the whole lineage (I7).
	rows, err := tr.outcomeRepo.TaintedStepsForTasks(ctx, lineageIDs)
	if err != nil {
		return taintlineage.Decision{}, nil, err
	}

	// 3. Fold rows into own vs ancestor step taints.
	var own, ancestor []taintlineage.StepTaint
	for _, r := range rows {
		st := taintlineage.StepTaintFromBlob(r.UntrustedSources, r.RequiresReview)
		if r.TaskID == taskID {
			own = append(own, st)
		} else {
			ancestor = append(ancestor, st)
		}
	}
	roll := taintlineage.Rollup(own, ancestor, walkComplete)

	// 4. The texts behind the sources (GitHub #1292).
	var changed []string
	if mode.Holds() {
		texts, err := tr.texts.TextHashes(ctx, lineageIDs)
		if err != nil {
			return taintlineage.Decision{}, nil, err
		}
		below, err := tr.texts.TextHashesBelow(ctx, []string{taskID})
		if err != nil {
			return taintlineage.Decision{}, nil, err
		}
		roll.TextHashes, changed = foldTexts(append(texts, below...))
	}

	// 5. Read recorded latches for THIS task and decide.
	latches := taintlineage.ReadLatchHashes(ctx, tr.msgRepo, taskID)
	return taintlineage.Decide(mode, roll, latches), changed, nil
}

// foldTexts returns every hash, and the sources that have more than one.
func foldTexts(texts []persistence.OutsideText) (hashes, changed []string) {
	of := map[string]map[string]bool{}
	for _, t := range texts {
		h := t.Hash()
		hashes = append(hashes, h)
		if of[t.Source] == nil {
			of[t.Source] = map[string]bool{}
		}
		of[t.Source][h] = true
	}
	for source, seen := range of {
		if len(seen) > 1 {
			changed = append(changed, source)
		}
	}
	sort.Strings(changed)
	return hashes, changed
}

// sourceList is the block the task page shows under the question. The question
// itself has no address in it: an agent can read it, and an attacker can choose
// an address.
func (sig *TaintReviewSignal) sourceList() string {
	changed := map[string]bool{}
	for _, key := range sig.ChangedSources {
		changed[key] = true
	}
	var b strings.Builder
	for _, s := range sig.Sources {
		key := writejudge.SourceKey(s)
		b.WriteString(key)
		if changed[key] {
			b.WriteString("  (gave more than one text)")
			delete(changed, key)
		}
		b.WriteString("\n")
	}
	for _, key := range sig.ChangedSources {
		if changed[key] { // not among the sources shown
			b.WriteString(key + "  (gave more than one text)\n")
		}
	}
	if more := sig.SourceCount - sig.ShownCount; more > 0 {
		fmt.Fprintf(&b, "and %d more\n", more)
	}
	return b.String()
}

// parkForTaintReview writes an `untrusted_review` decision checkpoint task_message
// and transitions the task RUNNING/LEASED → AWAITING_INPUT, reusing parkForBudget's
// exact seam incl. the guarded conditional-update + steering notify + paused
// event (I6). A sibling of parkForBudget, not a fresh branch. The sources are
// lineage-scoped (I4) and the shown list may be truncated — source_count is the
// FULL pre-cap TotalSources so the operator knows when they haven't seen the
// whole set (F-cap). The latch key (source_set_hash) is over the full pre-cap
// set, so an overflow source still re-parks on a later run.
func (e *Executor) parkForTaintReview(ctx context.Context, task *persistence.Task, execution *persistence.Execution, sig *TaintReviewSignal) error {
	if sig == nil {
		return fmt.Errorf("parkForTaintReview: nil signal")
	}
	if e.taskMessageRepo == nil || e.persistTaskRepo == nil {
		return fmt.Errorf("cannot park for taint review: conversational repos not wired")
	}

	// The fail-closed park has no source walk behind it, so the source-count
	// wording would claim "0 external source(s)" — indistinguishable from a
	// clean result. Say what actually happened instead.
	question := fmt.Sprintf(
		"This task attempted an autonomous forge write derived from untrusted content (%d external source(s); showing the first %d). Review the sources, then resume to allow the write or cancel to block it. Resuming RE-RUNS the task from the start. It will pause again if it then reads a new source, or a text that has changed.",
		sig.SourceCount, sig.ShownCount,
	)
	allow := "Reviewed — resume & allow"
	if sig.Reapproval {
		question = fmt.Sprintf(
			"This task was approved before. Since then it has read a new source, or another text from a source it already had, or the record of what it has read is not whole (%d external source(s); showing the first %d). It wants to open a change request, and resuming RE-RUNS it from the start. Allowing now covers the listed sources for the rest of this task, whatever they answer next. Allow only if you accept that; cancel to block the write.",
			sig.SourceCount, sig.ShownCount,
		)
		allow = "Reviewed — allow these sources for this task, also if they change"
	}
	if isMissionJob(task) {
		// Only the publishing step runs again (GitHub #1297).
		publishes := "opens the draft with the work as it is now"
		if missionJob(task).IsRound() {
			publishes = "adds the work as it is now to its draft and leaves one comment there"
		}
		question = fmt.Sprintf("This task's change request follows text from outside (%d source(s); showing the first %d). Allowing it %s. Only if the workflow or that work has changed meanwhile does the task run again from its first step. Cancel to block it. To have the work changed, send the task a directive instead.",
			sig.SourceCount, sig.ShownCount, publishes)
		if sig.Reapproval {
			question += " The task was approved before, and what it has read has changed since. Allowing now covers the listed sources for the rest of this task, whatever they answer next."
		}
	}
	if sig.JudgeUnsure {
		question += " The project's judge model did not decide; the task page and vornikctl mission show say why."
	}
	reason := "tainted_write"
	if sig.LineageUnavailable {
		question = "This task attempted an autonomous forge write, but its untrusted-source lineage could NOT be determined (enforce mode is active and the lineage repositories or task identity are unavailable). The write is held rather than allowed unreviewed. Resume only if you are satisfied the write is safe; cancel to block it. If this recurs, the daemon's taint-lineage wiring needs attention."
		reason = "lineage_unavailable"
	}

	meta, _ := json.Marshal(map[string]any{
		"kind": "decision",
		"decision": map[string]any{
			"kind":                taintlineage.CheckpointDecisionKind,
			"reason":              reason,
			"write_surface":       "forge",
			"source_count":        sig.SourceCount,
			"shown_count":         sig.ShownCount,
			"source_set_hash":     sig.SourceSetHash,
			"sources":             sig.Sources,
			"lineage_unavailable": sig.LineageUnavailable,
		},
		"question": question,
		"draft":    sig.sourceList(),
		"options": []map[string]any{
			{"id": "allow", "label": allow},
			{"id": "cancel", "label": "Block (cancel)"},
		},
	})

	msg := &persistence.TaskMessage{
		TaskID:      task.ID,
		ExecutionID: &execution.ID,
		AuthorKind:  persistence.TaskMessageAuthorLead,
		MessageKind: persistence.TaskMessageKindCheckpoint,
		Content:     question,
		Metadata:    meta,
		CreatedAt:   time.Now().UTC(),
	}
	if err := e.taskMessageRepo.Insert(ctx, msg); err != nil {
		return fmt.Errorf("insert taint-review checkpoint: %w", err)
	}

	ok, err := e.persistTaskRepo.TransitionConditional(ctx, task.ID,
		[]persistence.TaskStatus{persistence.TaskStatusRunning, persistence.TaskStatusLeased},
		persistence.TaskStatusAwaitingInput,
		persistence.TransitionOpts{ClearLease: true},
	)
	if err != nil {
		return fmt.Errorf("transition to AWAITING_INPUT for taint review: %w", err)
	}
	if !ok {
		// Task drifted (cancel race) — the checkpoint is written and visible.
		e.logger.Warn().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Msg("taint-review checkpoint emitted but task drifted out of RUNNING — transition no-op")
		return nil
	}
	task.Status = persistence.TaskStatusAwaitingInput
	e.notifySteering(ctx, task, string(persistence.TaskStatusAwaitingInput))
	e.emitPaused(ctx, execution.ID, "awaiting_input")
	return nil
}
