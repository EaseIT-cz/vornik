package grooming

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/groomingtext"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1336, found at production (task_20261224224808_dba0fc2ff09452ed):
// the triage marked #1275, #1291 and #1294 as somebody's, and the report
// proposed all three.
func TestCheckLedger_WorkingSet_1336(t *testing.T) {
	const (
		free     = `{"n": 20, "flag": "none", "ws_candidate": true}` + "\n"
		assigned = `{"n": 1275, "flag": "none", "ws_candidate": false, "reason": "somebody has it"}` + "\n"
	)
	for name, tc := range map[string]struct {
		files map[string]string
		want  []int
	}{
		"an assigned issue is no candidate": {map[string]string{"triage-ledger-p1.jsonl": header + assigned + free}, []int{20}},
		"every page counts, in number order": {map[string]string{
			"triage-ledger-p1.jsonl": header + free,
			"triage-ledger-p2.jsonl": header + `{"n": 3, "ws_candidate": true}`}, []int{3, 20}},
		"no mark, null or text is no candidate": {map[string]string{"triage-ledger-p1.jsonl": header +
			`{"n": 1}` + "\n" + `{"n": 2, "ws_candidate": null}` + "\n" + `{"n": 3, "ws_candidate": "true"}` + "\n"}, []int{}},
		"the critic's copy cannot free an issue": {map[string]string{
			"triage-ledger-p1.jsonl":  header + assigned + flagged,
			"triage-checked-p1.jsonl": `{"n": 1275, "ws_candidate": true}` + "\n" + checkedFlagged}, []int{}},
		"a confirmed flag rules an issue out, a refuted one does not": {map[string]string{
			"triage-ledger-p1.jsonl": header + `{"n": 4, "flag": "shipped?", "ws_candidate": true}` + "\n" +
				`{"n": 5, "flag": "obsolete?", "ws_candidate": true}` + "\n" + `{"n": 6, "propose_add": ["P1"], "flag": "none", "ws_candidate": true}`,
			"triage-checked-p1.jsonl": `{"n": 4, "flag": "shipped?", "verdict": "confirmed"}` + "\n" +
				`{"n": 5, "flag": "obsolete?", "verdict": "refuted"}` + "\n" + `{"n": 6, "flag": "none", "verdict": "confirmed"}`}, []int{5, 6}},
		"the triager's flag counts when the critic leaves it out": {map[string]string{
			"triage-ledger-p1.jsonl":  header + `{"n": 4, "flag": "shipped?", "ws_candidate": true}` + "\n" + free,
			"triage-checked-p1.jsonl": `{"n": 4, "verdict": "confirmed"}`}, []int{20}},
		"listed twice, the stricter line wins": {map[string]string{
			"triage-ledger-p1.jsonl": header + `{"n": 7, "ws_candidate": false}`,
			"triage-ledger-p2.jsonl": header + `{"n": 7, "ws_candidate": true}`}, []int{}},
		"a checked page stands in": {map[string]string{"triage-checked-p1.jsonl": free + assigned}, []int{20}},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRun{}
			pages := 1
			for n, body := range tc.files {
				f.add(n, body)
				if strings.Contains(n, "-p2") {
					pages = 2
				}
			}
			f.add("triage-meta.json", `{"pages": `+string(rune('0'+pages))+`}`)
			res, err := NewCheckLedgerHandler(f, f).Execute(context.Background(), executor.SystemStepInput{Execution: &persistence.Execution{ID: "x"}})
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Outcome    string `json:"outcome"`
				Candidates []int  `json:"working_set_candidates"`
				Text       string `json:"working_set"`
			}
			if err := json.Unmarshal(res.Result, &out); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out.Candidates, tc.want) || out.Outcome != "checked" || out.Text != groomingtext.IssueList(tc.want) {
				t.Fatalf("got %s, want %v", res.Result, tc.want)
			}
		})
	}
}

func TestPublishReport_1336(t *testing.T) {
	list := map[string]json.RawMessage{"check": json.RawMessage(`{"working_set_candidates": [20]}`)}
	const draft = "# Report\n## Close candidates\n- #1291 abc1234\n## Proposed working set\n1. #1275 P1\n2. #20 P2\n"
	for name, tc := range map[string]struct {
		draft    string
		results  map[string]json.RawMessage
		storeErr error
		want     string // the report, or the error's text
		failed   bool
	}{
		"an assigned issue the report names anyway": {draft, list, nil,
			"# Report\n## Close candidates\n- #1291 abc1234\n## Proposed working set\n2. #20 P2\n\nWorking set: the daemon took out #1275, which the triage does not list as free to take.\n", false},
		"nothing to take out": {"## Working set\n- #20", list, nil, "## Working set\n- #20\n\nWorking set: every entry is a candidate the daemon listed.\n", false},
		"an empty list allows none": {"## Working set\n- #20", map[string]json.RawMessage{"check": json.RawMessage(`{"working_set_candidates": []}`)}, nil,
			"## Working set\n\nWorking set: the daemon took out #20, which the triage does not list as free to take.\n", false},
		"no draft":            {"", list, nil, "wrote no triage-report-draft.md", true},
		"no list":             {draft, nil, nil, "no working set candidates", true},
		"the store is closed": {draft, list, errors.New("disk full"), "disk full", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRun{storeErr: tc.storeErr}
			if tc.draft != "" {
				f.add("triage-report-draft.md", tc.draft)
			}
			_, err := NewPublishReportHandler(f, f).Execute(context.Background(), executor.SystemStepInput{
				Task: &persistence.Task{ID: "t"}, Execution: &persistence.Execution{ID: "x"}, StepResults: tc.results})
			if tc.failed {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %q, got %v", tc.want, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := f.files["triage-report-20261213-9666.md"]; got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}
