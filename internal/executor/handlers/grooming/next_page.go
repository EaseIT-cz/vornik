package grooming

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// AuditLister lists a run's tool-audit rows.
type AuditLister interface {
	List(ctx context.Context, filter persistence.ToolAuditFilter) ([]*persistence.ToolAuditEntry, error)
}

// NextPageHandler is the grooming.next_page system step (GitHub #1239). It
// runs before every triage visit and once after the last, and names the page
// the visit works on: the first one whose file is missing or unusable. The
// last page is known from the daemon's own record of the forge listing, never
// from the triager's word, so "done" and "skipped" cannot look alike.
type NextPageHandler struct {
	files runFiles
	audit AuditLister
}

// NewNextPageHandler returns the handler.
func NewNextPageHandler(artifacts ArtifactLister, store ArtifactOpener, audit AuditLister) *NextPageHandler {
	return &NextPageHandler{files: runFiles{artifacts, store}, audit: audit}
}

// Name is the workflow's handler name.
func (h *NextPageHandler) Name() string { return "grooming.next_page" }

const (
	// issuesPerPage is the page size the triage prompt asks for. A listing of
	// another size cuts the tracker elsewhere, so it does not count as a page.
	issuesPerPage = 30
	// maxListingRows bounds the audit read: 20 visits, a few listings each,
	// two rows a listing.
	maxListingRows = 1000
)

// listing is what the daemon recorded for one forge_list_issues call
// (internal/api forgeIssueAudit).
type listing struct {
	Filter struct {
		State     string   `json:"state"`
		Labels    []string `json:"labels"`
		Since     string   `json:"since"`
		Page      int      `json:"page"`
		PerPage   int      `json:"per_page"`
		Sort      string   `json:"sort"`
		Direction string   `json:"direction"`
	} `json:"filter"`
	Scanned          int  `json:"scanned"`
	Listed           int  `json:"listed"`
	NextPage         int  `json:"next_page"`
	PageLimitReached bool `json:"page_limit_reached"`

	ok bool
	at time.Time
}

// isPage reports whether the call listed a page of the run's tracker: open
// issues, oldest-updated first, 30 a page, nothing filtered out.
func (l listing) isPage() bool {
	f := l.Filter
	return f.State == "open" && f.PerPage == issuesPerPage && f.Page > 0 &&
		f.Sort == "updated" && f.Direction == "asc" && len(f.Labels) == 0 && f.Since == ""
}

// nextPage is the step's result.
type nextPage struct {
	// Outcome is "page" (visit Page) or "done" (every page is in).
	Outcome string `json:"outcome"`
	Page    int    `json:"page,omitempty"`
	// Pages, Examined and ListedScanned count the finished pages.
	Pages         int `json:"pages"`
	Examined      int `json:"examined"`
	ListedScanned int `json:"listed_scanned"`
	// Coverage says, when done, whether the tracker was read to its end.
	Coverage string `json:"coverage,omitempty"`
	Message  string `json:"message"`
}

// Execute walks the pages from 1 and stops at the first one still owed.
func (h *NextPageHandler) Execute(ctx context.Context, in executor.SystemStepInput) (executor.SystemStepResult, error) {
	if h == nil || h.files.artifacts == nil || h.files.store == nil || h.audit == nil {
		return executor.SystemStepResult{}, errors.New("grooming.next_page: missing dependencies")
	}
	if in.Execution == nil {
		return executor.SystemStepResult{}, errors.New("grooming.next_page: execution is nil")
	}
	files, err := h.files.latestByName(ctx, in.Execution.ID)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.next_page: %w", err)
	}
	listings, err := h.listings(ctx, in.Execution.ID)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.next_page: %w", err)
	}
	var out nextPage
	for p := 1; ; p++ {
		l, listed := listings[p]
		file, written := files[fmt.Sprintf("triage-ledger-p%d.jsonl", p)]
		if listed && !l.ok {
			// The forge refused the page and is not asked again (GitHub #1050).
			// The triager may or may not have written its header-only file.
			if written {
				out.Pages = p
			}
			if out.Pages == 0 {
				return executor.SystemStepResult{}, errors.New("grooming.next_page: the forge refused the first page; nothing was read")
			}
			return out.done(fmt.Sprintf("incomplete: the forge refused page %d; the issues from there on were not reached", p))
		}
		if !written {
			why := ""
			if listed {
				why = "it was listed, but its file was not written"
			}
			return out.owed(p, why)
		}
		lines, why, err := h.readLedger(ctx, file, p)
		if err != nil {
			return executor.SystemStepResult{}, fmt.Errorf("grooming.next_page: %w", err)
		}
		switch {
		case why != "":
			return out.owed(p, why)
		case !listed:
			return out.owed(p, "its file was written, but the page was not listed with the call the prompt gives")
		case lines == 0 && l.Listed > 0:
			return out.owed(p, fmt.Sprintf("its file has no issue lines, but the listing held %d", l.Listed))
		}
		out.Pages, out.Examined, out.ListedScanned = p, out.Examined+lines, out.ListedScanned+l.Scanned
		if l.PageLimitReached {
			return out.done(fmt.Sprintf("incomplete: the page limit was reached at page %d; the issues after it were not reached", p))
		}
		if l.NextPage == 0 {
			return out.done("complete: every open issue was listed")
		}
	}
}

// owed asks for page p; why is empty on its first request.
func (n nextPage) owed(p int, why string) (executor.SystemStepResult, error) {
	n.Outcome, n.Page = "page", p
	n.Message = fmt.Sprintf("Your page is %d. %d page(s) are finished, %d issue(s) examined.", p, n.Pages, n.Examined)
	if why != "" {
		n.Message += fmt.Sprintf(" Page %d is asked for again: %s.", p, why)
	}
	return n.result()
}

func (n nextPage) done(coverage string) (executor.SystemStepResult, error) {
	n.Outcome, n.Coverage = "done", coverage
	n.Message = fmt.Sprintf("Triage is finished: %d page(s), %d issue(s) examined. Coverage %s.", n.Pages, n.Examined, coverage)
	return n.result()
}

func (n nextPage) result() (executor.SystemStepResult, error) {
	raw, err := json.Marshal(n)
	return executor.SystemStepResult{Result: raw}, err
}

// readLedger counts page p's issue lines; why says what makes the file
// unusable. An error is the store's, not the file's.
func (h *NextPageHandler) readLedger(ctx context.Context, a *persistence.Artifact, p int) (lines int, why string, err error) {
	body, err := h.files.read(ctx, a)
	if err != nil {
		return 0, "", err
	}
	pg, perr := parsePage(body)
	if perr != nil {
		return 0, "its file is damaged: " + perr.Error(), nil
	}
	if pg.pagesDone != p {
		return 0, fmt.Sprintf("its file's header must say pages_done %d", p), nil
	}
	return len(pg.lines), "", nil
}

// listings maps each page to its newest completed listing, or to its refusal
// when none completed. Only the daemon's own rows count: the agent runtime
// writes a row under the same tool name, with a step id (GitHub #985).
func (h *NextPageHandler) listings(ctx context.Context, executionID string) (map[int]listing, error) {
	tool := "forge_list_issues"
	rows, err := h.audit.List(ctx, persistence.ToolAuditFilter{ExecutionID: &executionID, ToolName: &tool, PageSize: maxListingRows})
	if err != nil {
		return nil, fmt.Errorf("list the forge listings: %w", err)
	}
	if len(rows) >= maxListingRows {
		return nil, fmt.Errorf("over %d forge listing rows in one run", maxListingRows)
	}
	out := map[int]listing{}
	for _, r := range rows {
		if r.StepID != "" {
			continue
		}
		var l listing
		if err := json.Unmarshal([]byte(r.ToolInput), &l); err != nil {
			return nil, fmt.Errorf("a forge listing row does not parse: %w", err)
		}
		if !l.isPage() {
			continue
		}
		l.ok, l.at = r.Outcome == "ok", r.CreatedAt
		prev, seen := out[l.Filter.Page]
		if !seen || l.ok && !prev.ok || l.ok == prev.ok && l.at.After(prev.at) {
			out[l.Filter.Page] = l
		}
	}
	return out, nil
}
