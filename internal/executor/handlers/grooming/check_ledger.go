// Package grooming holds the weekly grooming workflow's deterministic step
// (GitHub #1113; github-app-channel design, amendment 2026-12-19 "a failed
// check holds every write").
package grooming

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	"strings"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// ArtifactLister lists a run's artifacts.
type ArtifactLister interface {
	List(ctx context.Context, filter persistence.ArtifactFilter) ([]*persistence.Artifact, error)
}

// ArtifactOpener reads an artifact's body.
type ArtifactOpener interface {
	Open(ctx context.Context, artifactID string) (io.ReadCloser, error)
}

// CheckLedgerHandler is the grooming.check_ledger system step. It sits
// between the critic and the writers and fails the step, so the run ends
// failed before any write, when the critic's work is missing or failed.
type CheckLedgerHandler struct {
	artifacts ArtifactLister
	store     ArtifactOpener
}

// NewCheckLedgerHandler returns the handler.
func NewCheckLedgerHandler(artifacts ArtifactLister, store ArtifactOpener) *CheckLedgerHandler {
	return &CheckLedgerHandler{artifacts: artifacts, store: store}
}

// Name is the workflow's handler name.
func (h *CheckLedgerHandler) Name() string { return "grooming.check_ledger" }

// maxPageBytes bounds one page file read; a page holds at most 30 lines.
const maxPageBytes = 1 << 20

var pageName = regexp.MustCompile(`^triage-(ledger|checked)-p([0-9]+)\.jsonl$`)

// ledgerLine is the part of a triage ledger line the check reads.
type ledgerLine struct {
	N           int             `json:"n"`
	Flag        string          `json:"flag"`
	ProposeMove json.RawMessage `json:"propose_move"`
	ProposeAdd  []string        `json:"propose_add"`
	// CustomerLine is a drafted customer line (#1180), which the critic
	// confirms or refutes.
	CustomerLine string `json:"customer_line"`
}

// needsCheck reports whether the critic must check the line, from the
// fields the triager wrote: a flag other than none, a line proposing P1, a
// move onto release:current (a move off it needs no evidence, so the critic
// does not check it), and a drafted customer line. Lines the critic adds
// from its own git log search are outside this check.
func (l ledgerLine) needsCheck() bool {
	if f := strings.TrimSpace(l.Flag); f != "" && f != "none" {
		return true
	}
	var mv struct {
		To string `json:"to"`
	}
	if json.Unmarshal(l.ProposeMove, &mv) == nil && mv.To == "release:current" {
		return true
	}
	for _, a := range l.ProposeAdd {
		if a == "P1" {
			return true
		}
	}
	return strings.TrimSpace(l.CustomerLine) != ""
}

// Execute fails when the run cannot be trusted to write.
func (h *CheckLedgerHandler) Execute(ctx context.Context, in executor.SystemStepInput) (executor.SystemStepResult, error) {
	if h == nil || h.artifacts == nil || h.store == nil {
		return executor.SystemStepResult{}, errors.New("grooming.check_ledger: missing artifact dependencies")
	}
	if in.Execution == nil {
		return executor.SystemStepResult{}, errors.New("grooming.check_ledger: execution is nil")
	}
	files, err := h.latestByName(ctx, in.Execution.ID)
	if err != nil {
		return executor.SystemStepResult{}, err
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
	body, err := h.read(ctx, raw)
	if err != nil {
		return executor.SystemStepResult{}, err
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
	for p := 1; p <= meta.Pages; p++ {
		ledger, hasLedger := files[fmt.Sprintf("triage-ledger-p%d.jsonl", p)]
		_, hasChecked := files[fmt.Sprintf("triage-checked-p%d.jsonl", p)]
		if hasChecked {
			checked++
		}
		if !hasLedger && !hasChecked {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: page %d of %d has neither a ledger nor a checked file; holding every write", p, meta.Pages)
		}
		if !hasLedger {
			continue
		}
		body, err := h.read(ctx, ledger)
		if err != nil {
			return executor.SystemStepResult{}, err
		}
		n, err := countNeedingCheck(body)
		if err != nil {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: page %d: %v; holding every write", p, err)
		}
		needing += n
		if n > 0 && !hasChecked {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.check_ledger: page %d has %d line(s) the critic must check and no checked file; holding every write", p, n)
		}
	}
	out, _ := json.Marshal(map[string]any{
		"message":          fmt.Sprintf("ledger complete: %d page(s), %d line(s) needing a check, %d page(s) checked", meta.Pages, needing, checked),
		"pages":            meta.Pages,
		"lines_need_check": needing,
		"pages_checked":    checked,
	})
	return executor.SystemStepResult{Result: out}, nil
}

// latestByName maps each logical artifact name of the run to its newest
// artifact (a page may be written more than once).
func (h *CheckLedgerHandler) latestByName(ctx context.Context, executionID string) (map[string]*persistence.Artifact, error) {
	arts, err := h.artifacts.List(ctx, persistence.ArtifactFilter{ExecutionID: &executionID, PageSize: 1000})
	if err != nil {
		return nil, fmt.Errorf("grooming.check_ledger: list artifacts: %w", err)
	}
	out := map[string]*persistence.Artifact{}
	for _, a := range arts {
		name := executor.OriginalArtifactName(a.Name)
		if name != "triage-meta.json" && !pageName.MatchString(name) {
			continue
		}
		if prev, ok := out[name]; !ok || a.CreatedAt.After(prev.CreatedAt) {
			out[name] = a
		}
	}
	return out, nil
}

func (h *CheckLedgerHandler) read(ctx context.Context, a *persistence.Artifact) ([]byte, error) {
	rc, err := h.store.Open(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("grooming.check_ledger: open %s: %w", a.Name, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxPageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("grooming.check_ledger: read %s: %w", a.Name, err)
	}
	if len(b) > maxPageBytes {
		return nil, fmt.Errorf("grooming.check_ledger: %s is over %d bytes", a.Name, maxPageBytes)
	}
	return b, nil
}

// countNeedingCheck counts a ledger page's lines that need the critic. A
// blank line and the header line (no "n") are skipped. A line that does not
// parse fails the page: a garbled flag must not pass as "nothing to check".
func countNeedingCheck(body []byte) (int, error) {
	n, line := 0, 0
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	sc.Buffer(make([]byte, 0, 64<<10), maxPageBytes)
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var l ledgerLine
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			return 0, fmt.Errorf("line %d does not parse", line)
		}
		if l.N == 0 {
			continue
		}
		if l.needsCheck() {
			n++
		}
	}
	return n, sc.Err()
}
