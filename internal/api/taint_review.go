package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/outputguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/writejudge"
)

// Taint-lineage write gate (taint-lineage-tracking-design.md §4.4). Mirrors the
// agent_writes resolve-then-decide shape: resolveTaintReview resolves the
// task-lineage taint rollup under the effective enforcement mode ONCE up front;
// the query_api handler then refuses (enforce + requiresReview) or flags
// (advisory). The forge surface parks instead (executor.parkForTaintReview) —
// query_api is refuse-only in v1 (D5), no park/latch.

// taintResolution is the per-write taint decision + its audit fields.
type taintResolution struct {
	mode           taintlineage.Mode
	tainted        bool
	requiresReview bool // High present, OR (enforce) Unknown, OR (enforce) walk incomplete
	walkComplete   bool
	park           bool // enforce && park formula (used by the forge surface; query_api treats park as refuse)
	sourceSetHash  string
	sourceCount    int
}

// effectiveTaintMode resolves the effective mode for a project: a non-empty
// project override wins; otherwise the daemon default. Never LLM-settable.
func (s *Server) effectiveTaintMode(projectID string) taintlineage.Mode {
	var own taintlineage.Setting
	if s.projectRegistry != nil && projectID != "" {
		if p := s.projectRegistry.GetProject(projectID); p != nil {
			own = taintlineage.Setting{Mode: p.TaintLineage.Mode, JudgeModel: p.TaintLineage.JudgeModel}
		}
	}
	mode, _ := taintlineage.Effective(own, taintlineage.Setting{Mode: s.taintDefaultMode, JudgeModel: s.taintJudgeModel})
	return mode
}

// resolveTaintReview computes the taint decision for a task-originated write.
// off → returns early with no query (parity with agent_writes off; cheap). In
// advisory/enforce it walks the request-root lineage once, batch-queries the
// tainted steps (I7), rolls them up, reads the D7 latch, and applies the
// canonical D8 formula (in taintlineage.Decide). A repo error fails CLOSED under
// enforce (D6 — requiresReview+park), non-blocking under advisory.
func (s *Server) resolveTaintReview(ctx context.Context, projectID, taskID string) taintResolution {
	mode := s.effectiveTaintMode(projectID)
	if mode == taintlineage.ModeOff {
		return taintResolution{mode: taintlineage.ModeOff, walkComplete: true}
	}
	if s.stepOutcomeRepo == nil || s.taskRepo == nil || taskID == "" {
		return s.taintFailClosed(mode)
	}

	lineageIDs, outcome, err := persistence.ResolveLineageWithCompleteness(
		ctx, s.taskRepo, taskID, persistence.MaxRequestRootWalkDepth)
	if err != nil {
		return s.taintFailClosed(mode)
	}
	walkComplete := outcome == persistence.WalkOutcomeCleanRoot
	if len(lineageIDs) == 0 {
		lineageIDs = []string{taskID}
	}

	rows, err := s.stepOutcomeRepo.TaintedStepsForTasks(ctx, lineageIDs)
	if err != nil {
		return s.taintFailClosed(mode)
	}

	var own, ancestor []taintlineage.StepTaint
	for _, r := range rows {
		st := taintlineage.StepTaintFromBlob(r.UntrustedSources, r.RequiresReview)
		if r.TaskID == taskID {
			own = append(own, st)
		} else {
			ancestor = append(ancestor, st)
		}
	}
	// What the running step has read is in no step row yet (GitHub #1289).
	if s.observedSources == nil {
		return s.taintFailClosed(mode)
	}
	observed, err := s.observedSources.ForTask(ctx, taskID)
	if err != nil {
		return s.taintFailClosed(mode)
	}
	for _, blob := range observed {
		own = append(own, taintlineage.StepTaintFromBlob(blob, false))
	}
	roll := taintlineage.Rollup(own, ancestor, walkComplete)

	dec := taintlineage.Decide(mode, roll, taintlineage.ReadLatchHashes(ctx, s.taskMessageRepo, taskID))
	return taintResolution{
		mode:           mode,
		tainted:        dec.Tainted,
		requiresReview: dec.RequiresReview,
		walkComplete:   dec.WalkComplete,
		park:           dec.Park,
		sourceSetHash:  dec.SourceSetHash,
		sourceCount:    dec.SourceCount,
	}
}

// writeGuarder says of an MCP tool whether it may change something and whether
// its server guards its own writes. An executor that cannot say is asked about
// as one whose tools all write.
type writeGuarder interface {
	WriteGuard(projectID, qualifiedName string) (mayWrite, guarded bool)
}

// mcpTaintRefusal judges an MCP call that may change something, as the
// query_api gate judges a write (GitHub #1289; design 17.3). "" lets it go. An
// agent-namespace project is not asked: its writes are proposals. A call with
// no task is an operator's own.
func (s *Server) mcpTaintRefusal(ctx context.Context, projectID, taskID, executionID, tool, args string) string {
	if _, agent := agentns.FromID(projectID); agent || taskID == "" {
		return ""
	}
	mode := s.effectiveTaintMode(projectID)
	if mode == taintlineage.ModeOff {
		return ""
	}
	if g, ok := s.mcpExecutor.(writeGuarder); ok {
		mayWrite, guarded := g.WriteGuard(projectID, tool)
		if !mayWrite {
			return ""
		}
		if guarded {
			s.recordTaintWrite(mode, "mcp", "guarded")
			return ""
		}
	}
	taint := s.resolveTaintReview(ctx, projectID, taskID)
	switch {
	case taint.mode == taintlineage.ModeJudge && taint.requiresReview:
		return s.judgeWrite(ctx, writejudge.Action{ProjectID: projectID, TaskID: taskID, ExecutionID: executionID, Surface: "mcp", Text: tool + "\n" + args})
	case taint.mode == taintlineage.ModeEnforce && taint.requiresReview:
		s.recordTaintWrite(taint.mode, "mcp", "refused")
		return "this call was refused: the task has read text from outside, this project enforces taint-lineage review, and the tool may change something. " +
			"If the tool only reads, or its server approves or limits each write, an operator can say so on the server (broker_read_only or guarded_writes)"
	case taint.tainted:
		s.recordTaintWrite(taint.mode, "mcp", "flagged")
	default:
		s.recordTaintWrite(taint.mode, "mcp", "permitted")
	}
	return ""
}

// writeJudge decides a held write in mode judge (writejudge.Judge).
type writeJudge interface {
	Decide(ctx context.Context, a writejudge.Action) writejudge.Verdict
}

// outsideTexts keeps what mode judge shows the judge, and in enforce the hash of
// each text, which an approval covers (GitHub #1292).
type outsideTexts interface {
	AddText(ctx context.Context, t persistence.OutsideText) error
	ForMission(ctx context.Context, missionID string, limit int) ([]persistence.WriteDecision, error)
}

// judgeWrite lets a held write go ("") or returns the refusal for the agent.
// The judge's own words are not in it: it has read the outside text.
func (s *Server) judgeWrite(ctx context.Context, a writejudge.Action) string {
	v := writejudge.Verdict{Answer: writejudge.Unsure}
	if s.writeJudge != nil {
		v = s.writeJudge.Decide(ctx, a)
	}
	switch v.Answer {
	case writejudge.Allow:
		s.recordTaintWrite(taintlineage.ModeJudge, a.Surface, v.Answer.Outcome())
		return ""
	case writejudge.Deny:
		s.recordTaintWrite(taintlineage.ModeJudge, a.Surface, v.Answer.Outcome())
		return "this write was refused by the project's judge: " + v.Sentence + ". The same write stays refused in this task; another way to reach the goal is judged by itself"
	}
	s.recordTaintWrite(taintlineage.ModeJudge, a.Surface, "refused")
	return "this write was refused: the task has read text from outside, and the project's judge could not decide whether the write serves the goal. Do not repeat it; say in your result what is left for the operator to do"
}

// outsideAnswer is the text of one answer. partial says that the agent gets
// something the text does not show, such as a picture.
type outsideAnswer struct {
	text    string
	partial bool
}

// observeRefusal stores for the judge that a call never went out. The step's
// record names the tool all the same, and a source without a text is unsure.
func (s *Server) observeRefusal(ctx context.Context, projectID, taskID, tool, input string) {
	if taskID == "" || s.effectiveTaintMode(projectID) != taintlineage.ModeJudge {
		return
	}
	s.observeSource(context.WithoutCancel(ctx), projectID, taskID, tool, input, outsideAnswer{text: "(Vornik refused this call; nothing was read)"})
}

// observeSource stores the outside text a running step is about to be given.
// It reports false when the text must be withheld: the mode holds writes, and
// it was not stored.
func (s *Server) observeSource(ctx context.Context, projectID, taskID, tool, input string, answer outsideAnswer) bool {
	if _, agent := agentns.FromID(projectID); agent || taskID == "" {
		return true
	}
	mode := s.effectiveTaintMode(projectID)
	if mode == taintlineage.ModeOff {
		return true
	}
	st := taintlineage.Classify([]taintlineage.ToolCall{{Tool: tool, Input: input}})
	if !st.Used {
		return true
	}
	for i := range st.Sources { // a URL can carry a credential
		st.Sources[i].Ref = s.redactAgentAPIBody(st.Sources[i].Ref, outputguard.ProvenanceThirdParty)
	}
	st.FullHash = taintlineage.HashSources(st.Sources)
	blob, err := json.Marshal(taintlineage.NewSourcesBlob(st))
	if err == nil {
		if s.observedSources == nil {
			err = errors.New("the store is not wired")
		} else {
			err = s.observedSources.Add(ctx, taskID, st.FullHash, blob)
		}
	}
	if err == nil && mode.Holds() {
		if s.outsideTexts == nil {
			err = errors.New("the store of outside texts is not wired")
		} else {
			t := writejudge.Text(taskID, writejudge.SourceKey(st.Sources[0]), s.redactAgentAPIBody(answer.text, outputguard.ProvenanceThirdParty))
			t.Cut = t.Cut || answer.partial
			if mode != taintlineage.ModeJudge {
				t = t.WithoutBody()
			}
			err = s.outsideTexts.AddText(ctx, t)
		}
	}
	if err == nil {
		return true
	}
	s.logger.Warn().Err(err).Str("task_id", taskID).Str("tool", tool).Str("mode", string(mode)).
		Msg("taint: an outside source was not stored; a write in this step may not be recognised as following it")
	return !mode.Holds()
}

// sourceNotStored is sent after the call went out, so it must not invite an
// agent to repeat a write (review of GitHub #1289).
const sourceNotStored = "the call was made, but its answer is withheld: this project enforces taint-lineage review and the source could not be recorded. " +
	"Repeat the call only if it does nothing but read"

// taintFailClosed is the enforce fail-closed result for a resolution error
// (D6): treat as requires-review + park. advisory/off never blocks.
func (s *Server) taintFailClosed(mode taintlineage.Mode) taintResolution {
	if mode.Holds() {
		return taintResolution{mode: mode, tainted: true, requiresReview: true, walkComplete: false, park: true}
	}
	return taintResolution{mode: mode, walkComplete: false}
}

// IsTaintReviewCheckpoint reports whether a checkpoint message's metadata is an
// untrusted-review decision (decision.kind == "untrusted_review"), so the answer
// handlers (API + UI) branch onto the admin-class allow/cancel path. Sibling of
// IsBudgetCheckpoint. Exported so the ui package shares one definition.
func IsTaintReviewCheckpoint(meta []byte) bool {
	return taintlineage.IsTaintReviewCheckpointMeta(meta)
}

// recordTaintReviewLatch writes the D7 latch marker for a reviewed source set:
// a system task_message carrying the source-set hash the admin operator was
// shown. resolveTaintReview reads it back via taintlineage.ReadLatchHashes on the re-run.
// Best-effort — a latch write failure is logged; the resume still proceeds (the
// re-run simply re-parks, the safe direction).
func (s *Server) recordTaintReviewLatch(ctx context.Context, taskID, executionID, sourceSetHash string) {
	if s.taskMessageRepo == nil || taskID == "" || sourceSetHash == "" {
		return
	}
	marker := &persistence.TaskMessage{
		TaskID:      taskID,
		AuthorKind:  persistence.TaskMessageAuthorSystem,
		MessageKind: persistence.TaskMessageKindSystem,
		Content:     "untrusted-content review cleared for the reviewed source set",
		Metadata:    taintlineage.LatchMarkerMetadata(sourceSetHash),
	}
	if executionID != "" {
		marker.ExecutionID = &executionID
	}
	if err := s.taskMessageRepo.Insert(ctx, marker); err != nil {
		s.logger.Warn().Err(err).Str("taskId", taskID).Msg("taint: failed to record review latch")
	}
}

// TaintWriteMetrics counts tainted-write outcomes (§8):
// vornik_taint_writes_total{mode,write_surface,outcome}. outcome ∈
// {permitted, flagged, parked, refused, guarded, judge_allowed, judge_denied}.
type TaintWriteMetrics struct {
	WritesTotal *prometheus.CounterVec
}

// NewTaintWriteMetrics registers the tainted-write counter. Same shared-registry
// + nil-defaults contract as the other api metrics constructors.
func NewTaintWriteMetrics(registerer prometheus.Registerer) *TaintWriteMetrics {
	if registerer == nil {
		registerer = prometheus.DefaultRegisterer
	}
	return &TaintWriteMetrics{
		WritesTotal: promauto.With(registerer).NewCounterVec(
			prometheus.CounterOpts{
				Namespace: "vornik",
				Name:      "taint_writes_total",
				Help:      "Autonomous write attempts gated by taint-lineage, by {mode, write_surface, outcome}. mode = effective enforcement mode; write_surface = query_api|mcp|forge; outcome = permitted (allowed, untainted) | flagged (advisory tainted, allowed) | parked (forge enforce park) | refused (query_api or mcp enforce refusal) | guarded (mcp, not asked: the server is declared guarded_writes or broker_read_only) | judge_allowed, judge_denied (mode judge: the model decided; what it left open counts as parked or refused).",
			},
			[]string{"mode", "write_surface", "outcome"},
		),
	}
}

// recordTaintWrite increments the tainted-write counter for one resolved
// write inside a step (surface query_api or mcp). No-op when metrics are
// unwired. The forge surface records its own outcomes through the service container's recordForgeTaintWrite, which
// targets the SAME vornik_taint_writes_total counter (single registration).
func (s *Server) recordTaintWrite(mode taintlineage.Mode, surface, outcome string) {
	if s.taintWriteMetrics == nil || s.taintWriteMetrics.WritesTotal == nil {
		return
	}
	s.taintWriteMetrics.WritesTotal.WithLabelValues(string(mode), surface, outcome).Inc()
}
