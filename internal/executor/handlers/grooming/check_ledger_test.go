package grooming

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1113 (found at production, the 2026-12-13 grooming run): the
// triager never wrote ledger page 1; the critic reported "failed" in
// triage-meta.json, but the critique step only required that file to exist,
// so the run went on to post 11 comments from unchecked lines.

type fakeRun struct {
	files map[string]string // stored (disambiguated) name -> body
	order []string

	storeErr error
}

func (f *fakeRun) add(logical, body string) {
	stem, ext := logical, ""
	if i := strings.LastIndex(logical, "."); i > 0 {
		stem, ext = logical[:i], logical[i:]
	}
	name := fmt.Sprintf("%s-20261213-9666%s", stem, ext)
	if f.files == nil {
		f.files = map[string]string{}
	}
	f.files[name] = body
	f.order = append(f.order, name)
}

func (f *fakeRun) List(_ context.Context, _ persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
	var out []*persistence.Artifact
	for i, n := range f.order {
		out = append(out, &persistence.Artifact{ID: n, Name: n, CreatedAt: time.Unix(int64(i), 0)})
	}
	return out, nil
}

func (f *fakeRun) Open(_ context.Context, id string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.files[id])), nil
}

func (f *fakeRun) Store(_ context.Context, _, _, _, name, path string) (*persistence.Artifact, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f.add(name, string(b))
	return &persistence.Artifact{Name: name}, f.storeErr
}

func run(t *testing.T, f *fakeRun) error {
	t.Helper()
	h := NewCheckLedgerHandler(f, f)
	_, err := h.Execute(context.Background(), executor.SystemStepInput{Execution: &persistence.Execution{ID: "exec_x"}})
	return err
}

const (
	header         = `{"_ledger": {"pages_done": 1}}` + "\n"
	plain          = `{"n": 7, "flag": "none", "propose_move": null, "propose_add": ["P3"]}` + "\n"
	flagged        = `{"n": 8, "flag": "shipped?", "propose_move": null}` + "\n"
	moving         = `{"n": 9, "flag": "none", "propose_move": {"from": "release:next", "to": "release:current"}}` + "\n"
	moveOff        = `{"n": 11, "flag": "none", "propose_move": {"from": "release:current", "to": "release:next"}}` + "\n"
	checkedFlagged = `{"n": 8, "flag": "shipped?", "propose_move": null, "verdict": "refuted"}` + "\n"
	p1             = `{"n": 10, "flag": "none", "propose_add": ["P1"]}` + "\n"
)

func TestCheckLedger_The20261213RunFails_1113(t *testing.T) {
	f := &fakeRun{}
	for p := 2; p <= 10; p++ {
		f.add(fmt.Sprintf("triage-ledger-p%d.jsonl", p), header+plain)
	}
	f.add("triage-meta.json", `{"pages": 10, "status": "failed", "reason": "Missing page: artifacts/out/triage-ledger-p1.jsonl"}`)
	if err := run(t, f); err == nil || !strings.Contains(err.Error(), "critic reported failed") {
		t.Fatalf("the 2026-12-13 run must be held: %v", err)
	}
	// The same run without the critic's status: the missing page alone holds it.
	f.files["triage-meta-20261213-9666.json"] = `{"pages": 10}`
	if err := run(t, f); err == nil || !strings.Contains(err.Error(), "page 1 of 10") {
		t.Fatalf("a missing page must hold the run: %v", err)
	}
}

func TestCheckLedger_Cases_1113(t *testing.T) {
	for name, tc := range map[string]struct {
		build func(*fakeRun)
		want  string // "" passes
	}{
		"complete, flagged page checked": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain+flagged)
			f.add("triage-ledger-p2.jsonl", header+plain)
			f.add("triage-checked-p1.jsonl", checkedFlagged)
			f.add("triage-meta.json", `{"pages": 2}`)
		}, ""},
		"nothing flagged needs no checked file": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, ""},
		"a flagged page without a checked file": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain+flagged)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no checked file"},
		"a release move counts as needing a check": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+moving)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no checked file"},
		"a move onto GitLab's scoped release::current counts as needing a check (GitHub #1137)": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+strings.ReplaceAll(moving, "release:", "release::"))
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no checked file"},
		"a move off release:current needs no check (the critic does not check it)": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+moveOff)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, ""},
		"a page past the meta's count": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain)
			f.add("triage-ledger-p2.jsonl", header+plain)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "past the 1 page"},
		"a drafted customer line counts as needing a check": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+`{"n": 12, "flag": "none", "customer_line": "You get X."}`+"\n")
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no checked file"},
		"a ledger line that does not parse fails the page": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+`{"n": 13, "flag": "shipp`+"\n")
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "does not parse"},
		"a proposed P1 counts as needing a check": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+p1)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no checked file"},
		"a checked page stands in for a missing ledger page": {func(f *fakeRun) {
			f.add("triage-checked-p1.jsonl", checkedFlagged)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, ""},
		// GitHub #1185 (found at review): the checked file existed, so a page
		// passed whatever was in it.
		"a checked page without the flagged line's verdict": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain+flagged)
			f.add("triage-checked-p1.jsonl", plain+flagged)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no verdict for #8"},
		"a checked page that leaves the flagged line out": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain+flagged)
			f.add("triage-checked-p1.jsonl", plain)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no verdict for #8"},
		"a verdict outside the three answers": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+flagged)
			f.add("triage-checked-p1.jsonl", `{"n": 8, "flag": "shipped?", "verdict": "maybe"}`)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no verdict for #8"},
		"unchecked is an answer": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+flagged)
			f.add("triage-checked-p1.jsonl", `{"n": 8, "flag": "shipped?", "verdict": "unchecked"}`)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, ""},
		"a customer line needs its own verdict": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+`{"n": 12, "flag": "none", "customer_line": "You get X."}`)
			f.add("triage-checked-p1.jsonl", `{"n": 12, "flag": "none", "customer_line": "You get X.", "verdict": "confirmed"}`)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "no verdict for #12"},
		"a customer line with its verdict": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+`{"n": 12, "flag": "none", "customer_line": "You get X."}`)
			f.add("triage-checked-p1.jsonl", `{"n": 12, "flag": "none", "customer_line": "You get X.", "customer_line_verdict": "confirmed"}`)
			f.add("triage-meta.json", `{"pages": 1}`)
		}, ""},
		"a line without an issue number is not a header": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+`{"flag": "shipped?"}`+"\n")
			f.add("triage-meta.json", `{"pages": 1}`)
		}, "names no issue"},
		"no meta": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+plain)
		}, "no triage-meta.json"},
		"meta does not parse": {func(f *fakeRun) {
			f.add("triage-meta.json", `{not json`)
		}, "does not parse"},
		"meta names no pages": {func(f *fakeRun) {
			f.add("triage-meta.json", `{"pages": 0}`)
		}, "names no pages"},
		"the newest write of a page wins": {func(f *fakeRun) {
			f.add("triage-ledger-p1.jsonl", header+flagged)
			f.add("triage-checked-p1.jsonl", checkedFlagged)
			f.add("triage-meta.json", `{"pages": 1, "status": "failed"}`)
			f.order = append(f.order, "triage-meta-20261213-9666.json")
			f.files["triage-meta-20261213-9666.json"] = `{"pages": 1}`
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRun{}
			tc.build(f)
			err := run(t, f)
			if tc.want == "" && err != nil {
				t.Fatalf("want a pass, got %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
