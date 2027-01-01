package grooming

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1239 (found at production, task_20261223185749_e820e92e1ad04310):
// three attempts of one weekly run failed because one triage visit wrote no
// page file and nothing noticed until every page was done.

type fakeAudit struct{ rows []*persistence.ToolAuditEntry }

func (f *fakeAudit) List(context.Context, persistence.ToolAuditFilter) ([]*persistence.ToolAuditEntry, error) {
	return f.rows, nil
}

// list records a listing of page p as the daemon audits it.
func (f *fakeAudit) list(p, next int, extra string) {
	f.row("", "ok", fmt.Sprintf(`{"operation":"list_issues","repo":"o/r","filter":{"state":"open","page":%d,"per_page":30,"sort":"updated","direction":"asc"},"scanned":30,"listed":2,"next_page":%d%s}`, p, next, extra))
}

func (f *fakeAudit) row(step, outcome, input string) {
	f.rows = append(f.rows, &persistence.ToolAuditEntry{StepID: step, Outcome: outcome, ToolInput: input, CreatedAt: time.Unix(int64(len(f.rows)), 0)})
}

func page(p int, lines string) string {
	return fmt.Sprintf(`{"_ledger": {"pages_done": %d}}`, p) + "\n" + lines
}

func next(t *testing.T, f *fakeRun, a *fakeAudit) nextPage {
	t.Helper()
	res, err := NewNextPageHandler(f, f, a).Execute(context.Background(), executor.SystemStepInput{Execution: &persistence.Execution{ID: "exec_x"}})
	if err != nil {
		t.Fatal(err)
	}
	var n nextPage
	if err := json.Unmarshal(res.Result, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNextPage_1239(t *testing.T) {
	two := plain + flagged
	for name, tc := range map[string]struct {
		build    func(*fakeRun, *fakeAudit)
		outcome  string
		page     int // the page asked for, or the pages finished when done
		says     string
		examined int
	}{
		"an empty run starts at page 1": {func(*fakeRun, *fakeAudit) {}, "page", 1, "Your page is 1", 0},
		"a finished page leads to the next": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "page", 2, "1 page(s) are finished", 2},
		// Done and skipped both leave no file for the next page. Only the
		// daemon's record of the listing tells them apart.
		"done: the last listing had no next page": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			a.list(2, 0, "")
			f.add("triage-ledger-p1.jsonl", page(1, two))
			f.add("triage-ledger-p2.jsonl", page(2, plain))
		}, "done", 2, "complete: every open issue was listed", 3},
		"skipped: the page was listed and its file not written (attempt 1)": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			a.list(2, 0, "")
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "page", 2, "its file was not written", 2},
		"skipped: pages 1 to 3 absent when page 4 was written (attempt 3)": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			a.list(4, 5, "")
			f.add("triage-ledger-p4.jsonl", page(4, two))
		}, "page", 1, "its file was not written", 0},
		"an empty tracker is done": {func(f *fakeRun, a *fakeAudit) {
			a.row("", "ok", `{"filter":{"state":"open","page":1,"per_page":30,"sort":"updated","direction":"asc"}}`)
			f.add("triage-ledger-p1.jsonl", page(1, ""))
		}, "done", 1, "complete", 0},
		"a header with no lines for a page that held issues": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 0, "")
			f.add("triage-ledger-p1.jsonl", page(1, ""))
		}, "page", 1, "the listing held 2", 0},
		"a file for a page that was never listed": {func(f *fakeRun, _ *fakeAudit) {
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "page", 1, "was not listed", 0},
		"another page's content under this name": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			f.add("triage-ledger-p1.jsonl", page(2, two))
		}, "page", 1, "pages_done 1", 0},
		"a damaged file": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			f.add("triage-ledger-p1.jsonl", page(1, `{"n": 7, "fl`))
		}, "page", 1, "damaged", 0},
		"the rewritten file wins": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 0, "")
			f.files = map[string]string{"triage-ledger-p1-20261223-aaaa.jsonl": page(1, ""), "triage-ledger-p1-20261223-bbbb.jsonl": page(1, two)}
			f.order = []string{"triage-ledger-p1-20261223-aaaa.jsonl", "triage-ledger-p1-20261223-bbbb.jsonl"}
		}, "done", 1, "complete", 2},
		"the page limit is not the tracker's end": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 0, `,"page_limit_reached":true`)
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "done", 1, "incomplete: the page limit", 2},
		"a refused page ends paging and says so (#1050)": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 2, "")
			f.add("triage-ledger-p1.jsonl", page(1, two))
			a.row("", "error", `{"filter":{"state":"open","page":2,"per_page":30,"sort":"updated","direction":"asc"}}`)
		}, "done", 1, "incomplete: the forge refused page 2", 2},
		"a listing that worked after a refusal counts": {func(f *fakeRun, a *fakeAudit) {
			a.list(1, 0, "")
			a.row("", "error", `{"filter":{"state":"open","page":1,"per_page":30,"sort":"updated","direction":"asc"}}`)
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "done", 1, "complete", 2},
		"a narrower listing is not the page": {func(f *fakeRun, a *fakeAudit) {
			a.row("", "ok", `{"filter":{"state":"open","labels":["bug"],"page":1,"per_page":30,"sort":"updated","direction":"asc"}}`)
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "page", 1, "was not listed", 0},
		"the agent runtime's own row is not the daemon's": {func(f *fakeRun, a *fakeAudit) {
			a.row("triage", "ok", `not json`)
			a.list(1, 0, "")
			f.add("triage-ledger-p1.jsonl", page(1, two))
		}, "done", 1, "complete", 2},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := &fakeRun{}, &fakeAudit{}
			tc.build(f, a)
			n := next(t, f, a)
			got := n.Page
			if n.Outcome == "done" {
				got = n.Pages
			}
			if n.Outcome != tc.outcome || got != tc.page || n.Examined != tc.examined || !strings.Contains(n.Message, tc.says) {
				t.Fatalf("got %+v, want %s %d, %d examined, saying %q", n, tc.outcome, tc.page, tc.examined, tc.says)
			}
		})
	}
}

func TestNextPage_FailsClosed_1239(t *testing.T) {
	in := executor.SystemStepInput{Execution: &persistence.Execution{ID: "exec_x"}}
	refused := &fakeAudit{}
	refused.row("", "error", `{"filter":{"state":"open","page":1,"per_page":30,"sort":"updated","direction":"asc"}}`)
	garbled := &fakeAudit{}
	garbled.row("", "ok", `{`)
	for name, h := range map[string]*NextPageHandler{
		"no dependencies":            NewNextPageHandler(nil, nil, nil),
		"the first page was refused": NewNextPageHandler(&fakeRun{}, &fakeRun{}, refused),
		"a daemon row that is torn":  NewNextPageHandler(&fakeRun{}, &fakeRun{}, garbled),
	} {
		if _, err := h.Execute(context.Background(), in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := NewNextPageHandler(&fakeRun{}, &fakeRun{}, refused).Execute(context.Background(), executor.SystemStepInput{}); err == nil {
		t.Error("no execution: want an error")
	}
}
