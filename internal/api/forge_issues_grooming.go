package api

// GitHub #965 (github-app-channel design, "Phase 2b: unattended weekly
// grooming", slice 3): the forge issue gate's grooming writes. Each bound is
// the daemon's: the label lists, the evidence check, the per-run caps, the
// comment's marker, scan, cap, @ escape and Art 50 notice, and dry_run.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/groomingtext"
	"vornik.io/vornik/internal/outputguard"
	"vornik.io/vornik/internal/registry"
)

var forgeGroomingWrites = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "vornik", Name: "forge_grooming_writes_total",
	Help: "Grooming writes through the forge issue gate, by project and kind (GitHub #965, #1180): label_added, label_moved, comment, customer_line, close_proposed, refused, dry_run, error (the provider call failed; the write may or may not have landed).",
}, []string{"project", "kind"})

// groomingCommentReserve is the room the daemon's marker line and the Art 50
// notice take, so a body at the request limit still fits the provider's cap.
const groomingCommentReserve = 1024

// groomingPolicyRefusal is the static half of the gate for the grooming
// operations: everything decided from the project and the request alone.
func groomingPolicyRefusal(iss registry.ProjectForgeIssues, req forgeIssueRequest) string {
	switch req.Operation {
	case "add_comment":
		if !iss.CommentsEnabled {
			return "grooming comments are disabled for this project (forge.issues.comments_enabled)"
		}
		b := strings.TrimSpace(req.Body)
		if b == "" || len(req.Body) > forge.MaxIssueTextBytes-groomingCommentReserve || !utf8.ValidString(req.Body) {
			return "invalid comment body: empty, not UTF-8, or over the size cap"
		}
		if outputguard.ScanWithProvenance(req.Body, outputguard.ProvenanceThirdParty).HasFinding() {
			return "comment body failed the output safety scan"
		}
	case "set_customer_line":
		if !iss.CustomerLinesEnabled {
			return "customer lines are disabled for this project (forge.issues.customer_lines_enabled)"
		}
		if err := forge.ValidateCustomerLine(req.Line); err != nil {
			return err.Error()
		}
		if outputguard.ScanWithProvenance(req.Line, outputguard.ProvenanceThirdParty).HasFinding() {
			return "the customer line failed the output safety scan"
		}
	case "move_label":
		if !iss.LabelsEnabled {
			return "label writes are disabled for this project"
		}
		if req.From == req.To {
			return "a label move needs two different labels"
		}
		if !iss.LabelRemovable(req.From) {
			return fmt.Sprintf("label %q is not in forge.issues.removable_labels; a move may take off only those", req.From)
		}
		if !iss.LabelsAllowed([]string{req.To}) {
			return fmt.Sprintf("label %q is outside the project's allowed_labels", req.To)
		}
	}
	for _, l := range groomingAddedLabels(req) {
		if iss.NeedsEvidence(l) && strings.TrimSpace(req.Sha) == "" {
			return fmt.Sprintf("label %q needs a commit sha on the default branch that cites the issue", l)
		}
	}
	return ""
}

// groomingAddedLabels are the labels a write would add.
func groomingAddedLabels(req forgeIssueRequest) []string {
	switch req.Operation {
	case "add_labels", "set_labels":
		return req.Labels
	case "move_label":
		return []string{req.To}
	}
	return nil
}

// groomingEvidenceRefusal checks, through the forge, the commit an evidence label
// cites: on the default branch, and naming the issue. Asked whatever tool adds
// the label.
func groomingEvidenceRefusal(ctx context.Context, provider forge.ForgeProvider, iss registry.ProjectForgeIssues, req forgeIssueRequest) string {
	need := false
	for _, l := range groomingAddedLabels(req) {
		if iss.NeedsEvidence(l) {
			need = true
		}
	}
	if !need {
		return ""
	}
	g, ok := provider.(forge.IssueGroomer)
	if !ok {
		return "evidence labels need a provider that can read commits"
	}
	ev, err := g.CompareCommit(ctx, req.Repo, req.Sha)
	if err != nil {
		return "the evidence commit could not be read from the forge"
	}
	if !ev.OnDefaultBranch() {
		return fmt.Sprintf("commit %s is not on the default branch (%s)", req.Sha, ev.DefaultBranch)
	}
	if !ev.Cites(req.Number) {
		return fmt.Sprintf("commit %s does not cite #%d in its message", req.Sha, req.Number)
	}
	return ""
}

// groomingCapTools are the audit identities each cap counts.
var (
	groomingCommentTools      = []string{"forge_add_comment"}
	groomingCustomerLineTools = []string{"forge_set_customer_line"}
	groomingLabelTools        = []string{"forge_add_labels", "forge_set_labels", "forge_move_label"}
)

// groomingCapRefusal counts this task's applied and dry-run writes of the
// kind and refuses at the cap. A task is one grooming run. A history that
// cannot be read in full refuses (fail closed).
func (s *Server) groomingCapRefusal(ctx context.Context, taskID string, iss registry.ProjectForgeIssues, op string) string {
	tools, limit, key := groomingLabelTools, iss.MaxLabelWritesPerRun, "max_label_writes_per_run"
	switch op {
	case "add_comment":
		tools, limit, key = groomingCommentTools, iss.MaxCommentsPerRun, "max_comments_per_run"
	case "set_customer_line":
		tools, limit, key = groomingCustomerLineTools, iss.MaxCustomerLinesPerRun, "max_customer_lines_per_run"
	case "add_labels", "set_labels", "move_label":
	default:
		return ""
	}
	if limit == 0 {
		// max_label_writes_per_run 0 keeps the meaning it had before grooming:
		// label writes uncapped. validateGrooming requires it above 0 once
		// removable_labels is set, and comments need their cap to be enabled.
		return ""
	}
	rows, complete, err := s.taskToolAuditRows(ctx, taskID, tools, 3*registry.MaxGroomingCap+16)
	if err != nil || !complete {
		return "this run's write count could not be read; refusing (fail closed)"
	}
	n := 0
	for _, row := range rows {
		// Only the daemon's own rows count, and the daemon writes them with
		// no step id; the agent runtime's per-call rows carry their step
		// (#985; https://docs.vornik.io, "the cap
		// check counts only the daemon's rows"). Every row without a step
		// id must decode, so nothing unexpected is skipped.
		if row.StepID != "" {
			continue
		}
		var out struct {
			Status string `json:"status"`
		}
		// A daemon row that does not decode refuses rather than undercount, as
		// the cross-repo check does: rows can arrive through the tool-audit
		// route (review 0573 F2).
		if json.Unmarshal([]byte(row.ToolOutput), &out) != nil {
			return "this run's write count could not be read; refusing (fail closed)"
		}
		if out.Status == "ok" || out.Status == forgeIssueStatusAppliedUnencoded || out.Status == "dry_run" {
			n++
		}
	}
	if n >= limit {
		return fmt.Sprintf("this run reached forge.issues.%s (%d)", key, limit)
	}
	return ""
}

// groomingCommentBody is the posted comment: the daemon's marker line, the
// body with @ escaped so it notifies no one, and the Art 50 notice.
func groomingCommentBody(body string, now time.Time, notice aidisclosure.Notice) string {
	if notice.Text == "" {
		notice = (*aidisclosure.Service)(nil).PublicationNotice()
	}
	escaped := strings.ReplaceAll(body, "@", "@\u200b")
	return aidisclosure.WithFooter("Vornik weekly grooming, "+now.UTC().Format("2006-01-02")+":\n\n"+escaped, notice)
}

const claimsRemovedNote = "the daemon took out the sentences that claim nothing shipped: an unchecked line is no evidence of that. State only what the ledger records"

// groomingComment holds a comment of a grooming run to the rules the reporter's
// prompt states and a model broke (GitHub #1336). A grooming run is one whose
// check step listed the working set candidates: the comments of any other
// workflow are the operator's own and lose only a second heading. It returns
// the body to post, the number of sentences taken out, and why the comment is
// refused, if it is.
func (s *Server) groomingComment(ctx context.Context, taskID, body string) (string, int, string) {
	body = groomingtext.DropHeading(body)
	exec, err := s.executionRepo.GetByTaskID(ctx, taskID)
	if err != nil || exec == nil {
		return body, 0, "the run's working set candidates could not be read; refusing (fail closed)"
	}
	var state struct {
		StepResults map[string]json.RawMessage `json:"stepResults"`
	}
	if len(exec.StateSnapshot) > 0 && json.Unmarshal(exec.StateSnapshot, &state) != nil {
		return body, 0, "the run's working set candidates could not be read; refusing (fail closed)"
	}
	allowed, listed := groomingtext.Candidates(state.StepResults)
	if !listed {
		return body, 0, ""
	}
	clean, removed := groomingtext.DropNothingShipped(body)
	if removed > 0 && clean == "" {
		return body, removed, "every sentence of this comment claims that nothing shipped, which an unchecked line does not show; write what the ledger records about the issue, or skip it"
	}
	if _, wrong := groomingtext.FilterWorkingSet(clean, allowed); len(wrong) > 0 {
		return clean, removed, fmt.Sprintf("the working set in this comment names %s, which the daemon's check did not list as a candidate (somebody has it, or it is done). Send the comment again without it", groomingtext.IssueList(wrong))
	}
	return clean, removed, ""
}

// groomingKind is the metric kind of an applied write.
func groomingKind(op string) string {
	switch op {
	case "add_comment":
		return "comment"
	case "move_label":
		return "label_moved"
	case "add_labels", "set_labels":
		return "label_added"
	case "set_customer_line":
		return "customer_line"
	}
	return ""
}

// isGroomingOp reports whether the operation is counted by the grooming metric.
func isGroomingOp(op string) bool { return groomingKind(op) != "" }
