package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/outputguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/untrusted"
)

// ForgeIssueResolver retains all installation credentials on the daemon.
type ForgeIssueResolver interface {
	ForgeProvider(context.Context, string) (forge.ForgeProvider, error)
}

// WithForgeIssueResolver wires the project-bound provider resolver.
func WithForgeIssueResolver(r ForgeIssueResolver) ServerOption {
	return func(s *Server) { s.forgeIssueResolver = r }
}

type forgeIssueRequest struct {
	Operation   string            `json:"operation"`
	Repo        string            `json:"repo"`
	Number      int               `json:"number"`
	Filter      forge.IssueFilter `json:"filter"`
	Labels      []string          `json:"labels"`
	DuplicateOf int               `json:"duplicate_of"`
	Explanation string            `json:"explanation"`
	// The grooming writes (#965): a comment's body, a move's from and to,
	// and the commit sha an evidence label needs.
	Body string `json:"body"`
	From string `json:"from"`
	To   string `json:"to"`
	Sha  string `json:"sha"`
	// Line is the customer line forge_set_customer_line writes (#1180).
	Line string `json:"line"`
}

var forgeIssueOperations = map[string]bool{"list_issues": false, "get_issue": false, "list_labels": false, "add_labels": true, "set_labels": true, "close_issue": true, "add_comment": true, "move_label": true, "set_customer_line": true, forgeRunCountsOp: false}

type forgeIssueAudit struct {
	Operation       string   `json:"operation"`
	Repo            string   `json:"repo"`
	Number          int      `json:"number,omitempty"`
	Labels          []string `json:"labels,omitempty"`
	DuplicateOf     int      `json:"duplicate_of,omitempty"`
	ExplanationHash string   `json:"explanation_hash,omitempty"`
	From            string   `json:"from,omitempty"`
	To              string   `json:"to,omitempty"`
	Sha             string   `json:"sha,omitempty"`
	BodyHash        string   `json:"body_hash,omitempty"`
	Bytes           int      `json:"bytes,omitempty"`
	// A listing's filter as resolved and, once the provider answered, how
	// many items it scanned and listed and what follows the page. The
	// grooming.next_page step reads these to know the tracker's last page
	// (GitHub #1239).
	Filter           *forge.IssueFilter `json:"filter,omitempty"`
	Scanned          int                `json:"scanned,omitempty"`
	Listed           int                `json:"listed,omitempty"`
	NextPage         int                `json:"next_page,omitempty"`
	PageLimitReached bool               `json:"page_limit_reached,omitempty"`
	// BudgetSkipped records, at write time, that a grooming cap counted this
	// call instead of the read budget (#981), so a restart re-derives the
	// spend from what happened, not from today's config.
	BudgetSkipped bool `json:"budget_skipped,omitempty"`
	// ClaimsRemoved counts the sentences claiming that nothing shipped that
	// the daemon took out of a comment (GitHub #1336).
	ClaimsRemoved int `json:"claims_removed,omitempty"`
}

// AgentForgeIssues is task-only and fails closed on every role-resolution gap.
func (s *Server) AgentForgeIssues(w http.ResponseWriter, r *http.Request) {
	project, actx, req, ok := s.forgeIssuePreflight(w, r)
	if !ok {
		return
	}
	// One task's forge calls run one at a time, so the one-repo check below
	// and its close see every earlier call's audit row (review 59d1 F3).
	lock := s.forgeIssueTaskLock(actx.taskID)
	lock.Lock()
	defer lock.Unlock()
	if req.Operation == forgeRunCountsOp {
		s.serveForgeRunCounts(w, r, project, actx, req) // #986: no GitHub call
		return
	}
	isWrite := forgeIssueOperations[req.Operation]
	tool := "forge_" + req.Operation
	if isWrite {
		// Before any check and the record, so they see the name the forge gets.
		p := s.projectRegistry.GetProject(project)
		req.From, req.To = p.IssueLabelName(req.From), p.IssueLabelName(req.To)
		for i, l := range req.Labels {
			req.Labels[i] = p.IssueLabelName(l)
		}
	}
	audit := forgeIssueAudit{Operation: req.Operation, Repo: req.Repo, Number: req.Number, Labels: req.Labels, DuplicateOf: req.DuplicateOf}
	if req.Explanation != "" {
		audit.ExplanationHash = fmt.Sprintf("%x", sha256.Sum256([]byte(req.Explanation)))
	}
	audit.From, audit.To, audit.Sha = req.From, req.To, req.Sha
	if req.Operation == "list_issues" {
		if f, ferr := req.Filter.Resolve(); ferr == nil {
			audit.Filter = &f
		}
	}
	commentRefusal := ""
	if req.Operation == "add_comment" {
		req.Body, audit.ClaimsRemoved, commentRefusal = s.groomingComment(r.Context(), actx.taskID, req.Body)
	}
	// The hash names the text the operation writes: a request may carry both
	// fields, and only one of them reaches the forge (GitHub #1185).
	text := req.Body
	if req.Operation == "set_customer_line" {
		text = req.Line
	}
	if text != "" {
		audit.BodyHash = fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	}
	answered := false
	defer func() {
		if !answered {
			s.observeRefusal(r.Context(), project, actx.taskID, tool, "")
		}
	}()
	refuse := func(reason string) {
		_ = s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "refused")
		if isGroomingOp(req.Operation) {
			forgeGroomingWrites.WithLabelValues(project, "refused").Inc()
		}
		respondJSON(w, 200, AgentQueryResponse{Refusal: reason})
	}
	p, reason := s.forgeIssuePolicy(project, req, isWrite)
	if reason == "" {
		reason = commentRefusal
	}
	// A close, a grooming comment and a customer line all post agent-written
	// text publicly (audit 2026-10-12 finding C; #965; #1180), so each needs a
	// one-repo history.
	if reason == "" && (req.Operation == "close_issue" || req.Operation == "add_comment" || req.Operation == "set_customer_line") {
		reason = s.forgeIssueCrossRepoRefusal(r.Context(), actx.taskID, req.Repo, req.Operation, p.Forge.Issues)
	}
	if reason != "" {
		refuse(reason)
		return
	}
	// GitHub #981: a write bounded by a positive grooming cap is counted by
	// that cap (groomingCapRefusal, below, before the provider is called), not
	// by the read budget; reads, closes and uncapped writes spend it.
	if groomingCapped(p.Forge.Issues, req.Operation) {
		audit.BudgetSkipped = true
	} else {
		iss := p.Forge.Issues
		limit := forgeReadLimit(iss)
		if why, ok := s.forgeIssueBudget.reserveCallUpTo(actx.taskID, limit, "this task's forge read budget", "; forge.issues.max_reads_per_run raises it", func() (apiTaskSpend, error) { return s.deriveForgeIssueSpend(r.Context(), actx.taskID, iss) }); !ok {
			refuse(why)
			return
		}
	}
	provider, err := s.forgeIssueResolver.ForgeProvider(r.Context(), project)
	if err != nil {
		refuse("Forge provider unavailable")
		return
	}
	reader, ok := provider.(forge.IssueReader)
	if !ok {
		refuse("Forge issue reads unsupported by provider")
		return
	}
	if isWrite {
		iss := p.Forge.Issues
		if why := groomingEvidenceRefusal(r.Context(), provider, iss, req); why != "" {
			refuse(why)
			return
		}
		if why := s.groomingCapRefusal(r.Context(), actx.taskID, iss, req.Operation); why != "" {
			refuse(why)
			return
		}
		if iss.DryRun {
			// dry_run (#965): nothing reaches the forge; the row counts
			// toward the caps, so a dry run shows where a run would stop.
			_ = s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "dry_run")
			if isGroomingOp(req.Operation) {
				forgeGroomingWrites.WithLabelValues(project, "dry_run").Inc()
			}
			// The reply says what would have been done; the budget stamp is the
			// daemon's own accounting, and an agent read it as a refusal (#981).
			would := audit
			would.BudgetSkipped = false
			raw, _ := json.Marshal(map[string]any{"dry_run": true, "would": would})
			respondJSON(w, 200, AgentQueryResponse{Body: string(raw), Provenance: "daemon", Bytes: len(raw)})
			return
		}
	}
	if isWrite {
		if err = s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "pending"); err != nil {
			s.logForgeIssueAuditUnavailable(actx, audit, err, "pending")
			respondJSON(w, 200, AgentQueryResponse{Refusal: forgeIssueAuditUnavailableRefusal()})
			return
		}
	}
	result, err := applyForgeIssue(r.Context(), provider, reader, p.Forge.Issues, req, s.forgePublicationNotice())
	if errors.Is(err, forge.ErrCustomerLinePresent) {
		// Nothing was written: the issue has a line, which the run never
		// replaces (#1180). A refusal, not an unknown outcome.
		refuse("the issue already has a customer line; the grooming run adds one only where there is none")
		return
	}
	if errors.Is(err, forge.ErrLabelScope) {
		refuse(forge.ErrLabelScope.Error())
		return
	}
	if isWrite && isGroomingOp(req.Operation) {
		kind := groomingKind(req.Operation)
		if err != nil {
			kind = "error" // the outcome is unknown: it may have landed (review 0573 F1)
		}
		forgeGroomingWrites.WithLabelValues(project, kind).Inc()
	}
	if err != nil {
		_ = s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "error")
		respondJSON(w, 200, AgentQueryResponse{Refusal: "Forge issue operation failed; check daemon audit and App permissions"})
		return
	}
	if audit.ClaimsRemoved > 0 {
		result = map[string]any{"applied": true, "claims_removed": audit.ClaimsRemoved, "note": claimsRemovedNote}
	}
	if list, ok := result.(forge.IssueList); ok {
		audit.Scanned, audit.Listed, audit.NextPage, audit.PageLimitReached = list.Scanned, len(list.Issues), list.NextPage, list.PageLimitReached
	}
	answered = s.respondForgeIssueApplied(w, r, project, actx, tool, audit, isWrite, result)
}

// respondForgeIssueApplied audits and returns a call the provider completed:
// for a write, GitHub holds the change. No path here may audit it "refused"
// or leave it only "pending" (audit 2026-10-12, applied-write audit). It
// reports whether the agent was given the forge's text.
func (s *Server) respondForgeIssueApplied(w http.ResponseWriter, r *http.Request, project string, actx agentAPIContext, tool string, audit forgeIssueAudit, isWrite bool, result any) bool {
	marshal := json.Marshal
	if s.forgeIssueMarshalForTest != nil {
		marshal = s.forgeIssueMarshalForTest
	}
	raw, err := marshal(result)
	if err != nil {
		// Deliberately a call with zero bytes: nothing is returned, and the
		// row's zero byte figure matches the in-memory tracker.
		if aerr := s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, forgeIssueStatusAppliedUnencoded); aerr != nil {
			s.logForgeIssueResultAuditFailure(actx, audit, isWrite, aerr)
		}
		respondJSON(w, 200, AgentQueryResponse{Refusal: forgeIssuePostCallReply(isWrite, "its result could not be encoded", "forge_result_unencoded")})
		return false
	}
	safe := s.redactAgentAPIBody(string(raw), outputguard.ProvenanceThirdParty)
	capped, trunc := capToolResultBytes(safe, s.toolResultMaxBytes())
	body := untrusted.WrapLabeled("forge_issues", capped)
	audit.Bytes = len(body)
	s.forgeIssueBudget.addBytes(actx.taskID, int64(len(body)))
	if err = s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "ok"); err != nil {
		s.logForgeIssueResultAuditFailure(actx, audit, isWrite, err)
		respondJSON(w, 200, AgentQueryResponse{Refusal: forgeIssuePostCallReply(isWrite, "the daemon could not record its result audit", "forge_result_audit_failed")})
		return false
	}
	// What an issue says comes from outside (GitHub #1296). The answer of a
	// write is a source only for the judge, as with query_api.
	observe := !isWrite || s.effectiveTaintMode(project) == taintlineage.ModeJudge
	if observe && !s.observeSource(r.Context(), project, actx.taskID, tool, "", outsideAnswer{text: capped}) {
		respondJSON(w, 200, AgentQueryResponse{Refusal: forgeIssuePostCallReply(isWrite, "this project holds writes that follow outside text, and this text could not be recorded", "forge_source_unrecorded")})
		return false
	}
	respondJSON(w, 200, AgentQueryResponse{Body: body, Provenance: "third_party", Bytes: len(body), Truncated: trunc})
	return true
}

// forgeIssueStatusAppliedUnencoded audits a call the provider completed whose
// result could not be encoded for the agent: the call happened (outcome ok).
const forgeIssueStatusAppliedUnencoded = "applied_unencoded"

// forgeIssuePostCallReply is the reply for a call the provider completed
// whose result cannot be returned. A write says applied and do not repeat,
// so the agent does not re-send a non-idempotent close; a read may be
// retried. The class token is stable for callers that key off it.
func forgeIssuePostCallReply(isWrite bool, why, class string) string {
	if isWrite {
		return "Forge write applied, but " + why + "; do not repeat it (" + class + ")"
	}
	return "Forge read completed, but " + why + "; the result is withheld and the read may be retried (" + class + ")"
}

// forgeIssueAuditUnavailableRefusal is the plain-words reply when a call is
// refused because the durable audit cannot be written: no DB error text, and
// a same-input retry cannot help until recording works again.
func forgeIssueAuditUnavailableRefusal() string {
	return "The daemon could not record this call, so nothing was changed. A retry with the same input will not help until the daemon can record again."
}

// logForgeIssueAuditUnavailable records a refusal made because the durable
// audit row could not be written (issue #1360).
func (s *Server) logForgeIssueAuditUnavailable(a agentAPIContext, p forgeIssueAudit, err error, status string) {
	s.logger.Error().Err(err).
		Str("task_id", a.taskID).Str("execution_id", a.executionID).
		Str("operation", p.Operation).Str("repo", p.Repo).Int("issue", p.Number).
		Str("status", status).
		Msg("forge issue: durable audit unavailable; call refused before any forge change")
}

// logForgeIssueResultAuditFailure is the reconciliation record when the
// result row of a completed call cannot be written: for a write the pending
// row is then the only durable row, so the error log names the GitHub object
// it changed; for a read (no pending row) the log is the only trace.
func (s *Server) logForgeIssueResultAuditFailure(a agentAPIContext, p forgeIssueAudit, isWrite bool, err error) {
	s.logger.Error().Err(err).
		Str("task_id", a.taskID).Str("execution_id", a.executionID).
		Str("operation", p.Operation).Str("repo", p.Repo).Int("issue", p.Number).
		Strs("labels", p.Labels).Int("duplicate_of", p.DuplicateOf).Bool("write", isWrite).
		Msg("forge issue: operation applied on the forge but its result audit failed; reconcile the pending audit row against this object")
}
func (s *Server) logForgeIssueAudit(ctx context.Context, project string, a agentAPIContext, tool string, p forgeIssueAudit, status string) error {
	if s.toolAuditRepo == nil {
		return fmt.Errorf("audit unavailable")
	}
	input, _ := json.Marshal(p)
	out, _ := json.Marshal(map[string]string{"status": status, "role": a.role})
	outcome := ""
	if status == "ok" || status == forgeIssueStatusAppliedUnencoded {
		outcome = "ok"
	}
	if status == "error" || status == "refused" {
		outcome = "error"
	}
	return s.toolAuditRepo.Log(ctx, &persistence.ToolAuditEntry{ProjectID: project, TaskID: a.taskID, ExecutionID: a.executionID, ToolName: tool, ToolInput: string(input), ToolOutput: string(out), Outcome: outcome, CreatedAt: time.Now()})
}

// deriveForgeIssueSpend rebuilds a task's forge budget from its audit rows.
// It reads each forge tool name separately, so other tools' rows of the same
// task cannot crowd forge rows off the page (audit 2026-10-12: one unfiltered
// page undercounted). A full page means the count cannot be established from
// one page; the budget is then treated as exhausted (fail closed). Only the
// daemon's own rows count (a top-level JSON status other than pending); the
// entrypoint's per-call row is not a second call. Each counted row comes with
// at most one pending and one entrypoint row, so a full page of legitimate
// rows already holds more than forgeReadLimit counted rows; rows
// injected through the tool-audit route can only raise the count.
func (s *Server) deriveForgeIssueSpend(ctx context.Context, task string, iss registry.ProjectForgeIssues) (apiTaskSpend, error) {
	rows, complete, err := s.taskToolAuditRows(ctx, task, forgeIssueToolNames, forgeIssuePageSize(iss))
	if err != nil {
		return apiTaskSpend{}, err
	}
	if !complete {
		// Exactly exhausted: forgeIssueBudget is an apiBudgetTracker, whose
		// reserveCall enforces these same two ceilings.
		return apiTaskSpend{calls: forgeReadLimit(iss), bytes: maxAgentAPIBytesPerTask}, nil
	}
	var out apiTaskSpend
	for _, row := range rows {
		var o struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(row.ToolOutput), &o) != nil || o.Status == "" || o.Status == "pending" {
			continue
		}
		var p forgeIssueAudit
		decoded := json.Unmarshal([]byte(row.ToolInput), &p) == nil
		if decoded && p.Bytes > 0 {
			out.bytes += int64(p.Bytes)
		}
		// A capped grooming write was counted by its cap when it ran (#981);
		// the stamp, not today's config, decides.
		if decoded && p.BudgetSkipped {
			continue
		}
		out.calls++
	}
	return out, nil
}

func (s *Server) forgeIssuePreflight(w http.ResponseWriter, r *http.Request) (string, agentAPIContext, forgeIssueRequest, bool) {
	if r.Method != http.MethodPost {
		respondError(w, 405, "METHOD_NOT_ALLOWED", "only POST supported")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	project := extractProjectID(r)
	if project == "" || !requestAllowsProject(r, project) {
		respondError(w, 403, "FORBIDDEN", "project not allowed")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	actx, why, ok := s.resolveAgentAPIContext(r)
	if !ok {
		respondError(w, 403, "FORBIDDEN", why)
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	// Existing API binding tolerates missing execution for older tools; this
	// privileged surface requires a current task/project/execution binding.
	if actx.executionID == "" || s.executionRepo == nil || s.taskRepo == nil || s.projectRegistry == nil {
		respondError(w, 403, "FORBIDDEN", "current task execution required")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	task, err := s.taskRepo.Get(r.Context(), actx.taskID)
	if err != nil || task == nil || task.ProjectID != project || task.Status != persistence.TaskStatusRunning {
		respondError(w, 403, "FORBIDDEN", "task is not running in this project")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	exec, err := s.executionRepo.GetByTaskID(r.Context(), actx.taskID)
	if err != nil || exec == nil || exec.ID != actx.executionID || exec.ProjectID != project || exec.TaskID != actx.taskID {
		respondError(w, 403, "FORBIDDEN", "execution is not current in this project")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	var req forgeIssueRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&req); err != nil {
		respondError(w, 400, "VALIDATION_ERROR", "invalid bounded Forge request")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	if err = decoder.Decode(&struct{}{}); err != io.EOF {
		respondError(w, 400, "VALIDATION_ERROR", "trailing Forge request data")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	_, known := forgeIssueOperations[req.Operation]
	if !known {
		respondError(w, 400, "VALIDATION_ERROR", "unknown Forge issue operation")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	tool := "forge_" + req.Operation
	allowed, _ := s.callerAllowlist(r.Context(), actx.taskID)
	if len(allowed.Role) == 0 || !allowed.Admits(tool) {
		respondError(w, 403, "FORBIDDEN", "Forge tool is not in the calling role allowlist, or not in its project's permissions.allowedTools")
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	if why, agent := s.agentToolRefusal(r.Context(), project, actx.taskID, tool); agent && why != "" {
		respondError(w, 403, "FORBIDDEN", why)
		return "", agentAPIContext{}, forgeIssueRequest{}, false
	}
	return project, actx, req, true
}

func (s *Server) forgeIssuePolicy(project string, req forgeIssueRequest, isWrite bool) (*registry.Project, string) {
	p := s.projectRegistry.GetProject(project)
	if p == nil || !p.ForgeIssueRepoAllowed(req.Repo) {
		return nil, "Forge repo is outside project configured repos"
	}
	if _, configured := p.ResolveForge(); !configured || s.forgeIssueResolver == nil {
		return nil, "Forge provider not configured"
	}
	if req.Operation == "get_issue" || isWrite {
		if req.Number < 1 {
			return nil, "issue number must be positive"
		}
	}
	// Writes are decided from untrusted issue text and have no human
	// approval yet (audit 2026-10-12, finding C; design open question
	// Q-FI1). They need the operator's explicit acceptance.
	// see LLD § https://docs.vornik.io "Issue triage writes: prompt injection and approval (2026-10-12)"
	if isWrite && !p.Forge.Issues.WritesWithoutApproval {
		return nil, "Forge issue writes have no human approval yet; the operator must set forge.issues.writes_without_approval: true to accept writes steered by untrusted issue text"
	}
	if req.Operation == "list_issues" {
		if _, err := req.Filter.Resolve(); err != nil {
			return nil, err.Error()
		}
	}
	if req.Operation == "add_labels" || req.Operation == "set_labels" {
		if !p.Forge.Issues.LabelsAllowed(req.Labels) {
			return nil, "label writes disabled or requested label outside allowlist"
		}
	}
	if why := groomingPolicyRefusal(p.Forge.Issues, req); why != "" {
		return nil, why
	}
	if req.Operation == "close_issue" {
		if !p.Forge.Issues.CloseEnabled {
			return nil, "duplicate closing is disabled for this project"
		}
		if req.DuplicateOf < 1 || req.DuplicateOf == req.Number || strings.TrimSpace(req.Explanation) == "" || len(req.Explanation) > forge.MaxIssueTextBytes || !utf8.ValidString(req.Explanation) {
			return nil, "invalid duplicate reference or explanation"
		}
		if outputguard.ScanWithProvenance(req.Explanation, outputguard.ProvenanceThirdParty).HasFinding() {
			return nil, "duplicate explanation failed output safety scan"
		}
	}
	return p, ""
}

// forgeIssueLockStripes bounds the per-task lock memory. Unrelated tasks that
// share a stripe wait for each other; forge issue calls are rare and short.
const forgeIssueLockStripes = 64

// forgeIssueTaskLock is the stripe that serialises one task's forge calls.
func (s *Server) forgeIssueTaskLock(taskID string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(taskID))
	return &s.forgeIssueTaskLocks[h.Sum32()%forgeIssueLockStripes]
}

// forgeCrossRepoPageSize bounds each per-tool audit read of the one-repo
// check. One forge call writes at most three rows under its tool name (the
// daemon's pending and result rows, and the entrypoint's tool-call row), and
// the per-task budget allows maxAgentAPICallsPerTask calls, so a page this
// size holds every legitimate row; a full page means rows were injected and
// the check fails closed (review 59d1 F7).
const forgeCrossRepoPageSize = 3*maxAgentAPICallsPerTask + 16

// forgeIssuePageSize is that page for a project whose grooming caps may let
// one write tool run more often than the read budget allows (#981): three
// rows a call for the largest of the budget and the caps.
func forgeIssuePageSize(iss registry.ProjectForgeIssues) int {
	n := max(forgeReadLimit(iss), iss.MaxLabelWritesPerRun, iss.MaxCommentsPerRun)
	return 3*n + 16
}

// forgeReadLimit is the forge read budget's call ceiling for one task: 100,
// or forge.issues.max_reads_per_run when that is larger (GitHub #1050). A
// grooming run reads up to 10 listing pages and 8 issues a page. The byte
// ceiling (maxAgentAPIBytesPerTask) is unchanged.
func forgeReadLimit(iss registry.ProjectForgeIssues) int {
	return max(maxAgentAPICallsPerTask, iss.MaxReadsPerRun)
}

// forgeIssueToolNames are the audit identities of every forge issue tool; the
// daemon's own rows and the entrypoint's tool-call rows both use them.
// groomingCapped reports whether a positive grooming cap bounds op (#981):
// label writes under max_label_writes_per_run, comments under
// max_comments_per_run, the caps groomingCapRefusal enforces.
func groomingCapped(iss registry.ProjectForgeIssues, op string) bool {
	switch op {
	case "add_labels", "set_labels", "move_label":
		return iss.MaxLabelWritesPerRun > 0
	case "add_comment":
		return iss.MaxCommentsPerRun > 0
	case "set_customer_line":
		return iss.MaxCustomerLinesPerRun > 0
	}
	return false
}

var forgeIssueToolNames = []string{"forge_list_issues", "forge_get_issue", "forge_list_labels", "forge_add_labels", "forge_set_labels", "forge_close_issue", "forge_add_comment", "forge_move_label", "forge_set_customer_line"}

// forgeIssueCrossRepoRefusal keeps a close inside one repo for the whole
// task: a close posts agent-written text publicly, and reads can span private
// allowlisted repos (audit 2026-10-12, finding C). Any forge tool-audit row of
// this task that names another repo, or no repo, refuses the close, whatever
// its status.
// Fails closed on a missing store, a query error, a full page, or a row whose
// input does not decode.
func (s *Server) forgeIssueCrossRepoRefusal(ctx context.Context, taskID, repo, op string, iss registry.ProjectForgeIssues) string {
	what := "duplicate close"
	switch op {
	case "add_comment":
		what = "comment"
	case "set_customer_line":
		what = "customer line"
	}
	unchecked := what + " refused: this task's forge history could not be checked for another repo"
	if s.toolAuditRepo == nil || taskID == "" {
		return unchecked
	}
	rows, complete, err := s.taskToolAuditRows(ctx, taskID, forgeIssueToolNames, forgeIssuePageSize(iss))
	if err != nil || !complete {
		return unchecked
	}
	for _, row := range rows {
		var in struct {
			Repo string `json:"repo"`
		}
		if json.Unmarshal([]byte(row.ToolInput), &in) != nil {
			return unchecked
		}
		// An absent or empty repo refuses too (review 59d1 F2).
		if !strings.EqualFold(in.Repo, repo) {
			return what + " refused: this task has used the forge tools on another repo; do this in a task that touches only " + repo
		}
	}
	return ""
}

// forgePublicationNotice is the Art 50 notice a forge comment the daemon posts
// for an agent carries (GitHub #342). Unwired → the zero Notice, which the
// provider resolves to the compiled default: still disclosed, never silent.
func (s *Server) forgePublicationNotice() aidisclosure.Notice {
	if s == nil || s.aiDisclosure == nil {
		return aidisclosure.Notice{}
	}
	return s.aiDisclosure.PublicationNotice()
}

func applyForgeIssue(ctx context.Context, provider forge.ForgeProvider, reader forge.IssueReader, policy registry.ProjectForgeIssues, req forgeIssueRequest, notice aidisclosure.Notice) (any, error) {
	var result any
	var err error
	switch req.Operation {
	case "list_issues":
		var list forge.IssueList
		// body_chars clips once, for every provider (GitHub #982). The GitHub
		// provider's ListIssues runs IssueFilter.Resolve, which refuses a value
		// outside 0 to 16384; on any other path an out-of-range value clips
		// nothing (ClipListBodies ignores n <= 0, and a larger n than a body).
		if list, err = reader.ListIssues(ctx, req.Repo, req.Filter); err == nil {
			list = forge.ClipListBodies(list, req.Filter.BodyChars)
		}
		result = list
	case "get_issue":
		result, err = reader.GetIssue(ctx, req.Repo, req.Number)
	case "list_labels":
		result, err = reader.ListLabels(ctx, req.Repo)
	default:
		writer, supported := provider.(forge.IssueWriter)
		if !supported {
			err = fmt.Errorf("issue writes unsupported")
			break
		}
		switch req.Operation {
		case "add_labels":
			err = writer.AddLabels(ctx, req.Repo, req.Number, req.Labels)
		case "set_labels":
			var issue forge.Issue
			issue, err = reader.GetIssue(ctx, req.Repo, req.Number)
			if err == nil {
				err = writer.SetLabels(ctx, req.Repo, req.Number, policy.ManagedLabels(issue.Labels, req.Labels))
			}
		case "close_issue":
			err = writer.CloseIssue(ctx, req.Repo, req.Number, forge.CloseIssueSpec{DuplicateOf: req.DuplicateOf, Explanation: req.Explanation, Notice: notice})
		case "add_comment":
			c, ok := provider.(forge.IssueCommenter)
			if !ok {
				err = fmt.Errorf("issue comments unsupported")
				break
			}
			err = c.AddComment(ctx, req.Repo, req.Number, groomingCommentBody(req.Body, time.Now(), notice))
		case "move_label":
			g, ok := provider.(forge.IssueGroomer)
			if !ok {
				err = fmt.Errorf("grooming writes unsupported")
				break
			}
			err = g.MoveLabel(ctx, req.Repo, req.Number, req.From, req.To)
		case "set_customer_line":
			c, ok := provider.(forge.CustomerLiner)
			if !ok {
				err = fmt.Errorf("customer lines unsupported")
				break
			}
			// The line is AI-drafted and published on the issue: it carries
			// the publication notice inline (Art 50; #1180), as a grooming
			// comment carries it as a footer.
			n := notice
			if n.Text == "" {
				n = (*aidisclosure.Service)(nil).PublicationNotice()
			}
			err = c.PrependCustomerLine(ctx, req.Repo, req.Number, req.Line, n.Text)
		}
		result = map[string]bool{"applied": err == nil}
	}
	return result, err
}
