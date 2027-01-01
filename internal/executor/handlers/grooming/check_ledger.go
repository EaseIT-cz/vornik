// Package grooming holds the weekly grooming workflow's deterministic steps
// (github-app-channel design): grooming.next_page names the page each triage
// visit works on (amendment 2026-12-23 "the daemon picks each page"),
// grooming.check_ledger holds every write when the critic's work is missing
// (amendment 2026-12-19 "a failed check holds every write") and lists the
// working set candidates, and grooming.publish_report holds the report to that
// list (amendment 2026-12-25).
package grooming

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/groomingtext"
)

// CheckLedgerHandler is the grooming.check_ledger system step. It sits
// between the critic and the writers and fails the step, so the run ends
// failed before any write, when the critic's work is missing or failed.
type CheckLedgerHandler struct {
	files runFiles
}

// NewCheckLedgerHandler returns the handler.
func NewCheckLedgerHandler(artifacts ArtifactLister, store ArtifactOpener) *CheckLedgerHandler {
	return &CheckLedgerHandler{files: runFiles{artifacts, store}}
}

// Name is the workflow's handler name.
func (h *CheckLedgerHandler) Name() string { return "grooming.check_ledger" }

// ledgerLine is the part of a triage ledger line the check reads.
type ledgerLine struct {
	N           int             `json:"n"`
	Flag        string          `json:"flag"`
	ProposeMove json.RawMessage `json:"propose_move"`
	ProposeAdd  []string        `json:"propose_add"`
	// CustomerLine is a drafted customer line (#1180), which the critic
	// confirms or refutes.
	CustomerLine string `json:"customer_line"`
	// WSCandidate is the triager's working set mark. Raw, so that a value
	// other than true or false is no candidate instead of a damaged page.
	WSCandidate json.RawMessage `json:"ws_candidate"`
	// The critic's answers, on a checked page.
	Verdict             string `json:"verdict"`
	CustomerLineVerdict string `json:"customer_line_verdict"`
}

// needsCheck reports whether the critic must check the line, from the
// fields the triager wrote: a flag other than none, a line proposing P1, a
// move onto release:current (a move off it needs no evidence, so the critic
// does not check it), and a drafted customer line. Lines the critic adds
// from its own git log search are outside this check.
func (l ledgerLine) needsCheck() bool {
	return l.needsVerdict() || strings.TrimSpace(l.CustomerLine) != ""
}

// hasFlag reports a flag other than none.
func (l ledgerLine) hasFlag() bool {
	f := strings.TrimSpace(l.Flag)
	return f != "" && f != "none"
}

// needsVerdict is needsCheck without the customer line, which the critic
// answers in its own field.
func (l ledgerLine) needsVerdict() bool {
	if l.hasFlag() {
		return true
	}
	var mv struct {
		To string `json:"to"`
	}
	if json.Unmarshal(l.ProposeMove, &mv) == nil && (mv.To == "release:current" || mv.To == "release::current") { // the second is GitLab's scoped label (#1137)
		return true
	}
	for _, a := range l.ProposeAdd {
		if a == "P1" {
			return true
		}
	}
	return false
}

// isVerdict reports whether v is one of the critic's three answers.
func isVerdict(v string) bool {
	return v == "confirmed" || v == "refuted" || v == "unchecked"
}

// withoutVerdict names the ledger lines the critic had to check and did not
// answer on the checked page (GitHub #1185): "unchecked" is an answer, an
// absent line or verdict is not.
func withoutVerdict(ledger, checked []ledgerLine) []string {
	answers := map[int]ledgerLine{}
	for _, l := range checked {
		answers[l.N] = l
	}
	var missing []string
	for _, l := range ledger {
		a := answers[l.N]
		if l.needsVerdict() && !isVerdict(a.Verdict) ||
			strings.TrimSpace(l.CustomerLine) != "" && !isVerdict(a.CustomerLineVerdict) {
			missing = append(missing, fmt.Sprintf("#%d", l.N))
		}
	}
	return missing
}

// workingSet says of each issue on the run's pages whether the working set may
// name it (GitHub #1336).
type workingSet map[int]bool

// add takes one page: marks are the triager's lines, verdicts the critic's,
// whose confirmed flag (shipped, obsolete, duplicate) rules an issue out. The
// flag counts from either line, because the critic may leave it off its copy.
// An issue that any line rules out stays out.
func (w workingSet) add(marks, verdicts []ledgerLine) {
	rule := func(n int, ok bool) {
		if prev, seen := w[n]; !seen || prev {
			w[n] = ok
		}
	}
	flagged := map[int]bool{}
	for _, l := range marks {
		rule(l.N, string(l.WSCandidate) == "true")
		flagged[l.N] = flagged[l.N] || l.hasFlag()
	}
	for _, l := range verdicts {
		if l.Verdict == "confirmed" && (l.hasFlag() || flagged[l.N]) {
			rule(l.N, false)
		}
	}
}

// candidates are the issues left, in number order.
func (w workingSet) candidates() []int {
	out := []int{}
	for n, ok := range w {
		if ok {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// Execute fails when the run cannot be trusted to write.
func (h *CheckLedgerHandler) Execute(ctx context.Context, in executor.SystemStepInput) (executor.SystemStepResult, error) {
	if h == nil || h.files.artifacts == nil || h.files.store == nil {
		return executor.SystemStepResult{}, errors.New("grooming.check_ledger: missing artifact dependencies")
	}
	if in.Execution == nil {
		return executor.SystemStepResult{}, errors.New("grooming.check_ledger: execution is nil")
	}
	files, err := h.files.latestByName(ctx, in.Execution.ID)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: %w", err)
	}
	var meta struct {
		Pages  int    `json:"pages"`
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	raw, ok := files["triage-meta.json"]
	if !ok {
		return executor.SystemStepResult{}, errors.New("grooming.check_ledger: no triage-meta.json: the critic did not finish; holding every write")
	}
	body, err := h.files.read(ctx, raw)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: %w", err)
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: triage-meta.json does not parse (%v); holding every write", err)
	}
	if strings.EqualFold(meta.Status, "failed") {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: the critic reported failed (%s); holding every write", meta.Reason)
	}
	if meta.Pages < 1 {
		return executor.SystemStepResult{}, errors.New("grooming.check_ledger: triage-meta.json names no pages; holding every write")
	}
	for name := range files {
		if m := pageName.FindStringSubmatch(name); m != nil {
			if n, _ := strconv.Atoi(m[2]); n > meta.Pages {
				return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: %s is past the %d page(s) the meta names; holding every write", name, meta.Pages)
			}
		}
	}
	needing, checked := 0, 0
	set := workingSet{}
	for p := 1; p <= meta.Pages; p++ {
		ledger, hasLedger := files[fmt.Sprintf("triage-ledger-p%d.jsonl", p)]
		checkedFile, hasChecked := files[fmt.Sprintf("triage-checked-p%d.jsonl", p)]
		if !hasLedger && !hasChecked {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: page %d of %d has neither a ledger nor a checked file; holding every write", p, meta.Pages)
		}
		var verdicts []ledgerLine
		var verdictsErr error
		if hasChecked {
			checked++
			verdicts, verdictsErr = h.files.readLines(ctx, checkedFile)
		}
		if !hasLedger {
			// The checked page stands in. A damaged one adds no candidate.
			set.add(verdicts, verdicts)
			continue
		}
		lines, err := h.files.readLines(ctx, ledger)
		if err != nil {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: page %d: %w; holding every write", p, err)
		}
		set.add(lines, verdicts)
		n := 0
		for _, l := range lines {
			if l.needsCheck() {
				n++
			}
		}
		needing += n
		if n == 0 {
			continue
		}
		if !hasChecked {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: page %d has %d line(s) the critic must check and no checked file; holding every write", p, n)
		}
		if verdictsErr != nil {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: checked page %d: %w; holding every write", p, verdictsErr)
		}
		if missing := withoutVerdict(lines, verdicts); len(missing) > 0 {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: checked page %d has no verdict for %s; holding every write", p, strings.Join(missing, ", "))
		}
	}
	candidates := set.candidates()
	out, _ := json.Marshal(map[string]any{
		"message": fmt.Sprintf("ledger complete: %d page(s), %d line(s) needing a check, %d page(s) checked; %d of %d issue(s) are working set candidates",
			meta.Pages, needing, checked, len(candidates), len(set)),
		// Workflow 2.9.0 writes only on this outcome, so a daemon that lists no
		// candidates stops it before any write.
		"outcome":                  "checked",
		"pages":                    meta.Pages,
		"lines_need_check":         needing,
		"pages_checked":            checked,
		groomingtext.CandidatesKey: candidates,
		"working_set":              groomingtext.IssueList(candidates),
	})
	return executor.SystemStepResult{Result: out}, nil
}
