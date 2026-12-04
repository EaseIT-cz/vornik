package cli

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #996 (agent-quality benchmark design §12.46.6): each task run gets
// its own executions' failed calls, split into upstream and other, and the
// manifest says whether the record was read at all.
func TestStampCallFailures996(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := &agentbench.SQLTraceStore{DB: db, Dialect: agentbench.SQLite}
	newJournal := func() agentbench.Journal {
		return agentbench.Journal{TaskRuns: []agentbench.TaskRun{
			{TaskID: "a", ExecutionIDs: []string{"e1"}},
			{TaskID: "b", ExecutionIDs: []string{"e2"}},
		}}
	}

	// A daemon without the record: not examined, no fields.
	j := newJournal()
	stampCallFailures(context.Background(), store, &j)
	if j.Manifest.CallFailuresExamined || j.TaskRuns[0].UpstreamErrors != nil {
		t.Fatalf("a missing record must read as not examined: %+v", j.Manifest)
	}

	if _, err := db.Exec(`CREATE TABLE llm_call_failures (id TEXT, execution_id TEXT, step_id TEXT, error_code TEXT, recorded_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO llm_call_failures VALUES ('1','e1','s','PROVIDER_ERROR','x'), ('2','e1','s','CONTEXT_OVERFLOW','x')`); err != nil {
		t.Fatal(err)
	}
	j = newJournal()
	stampCallFailures(context.Background(), store, &j)
	if !j.Manifest.CallFailuresExamined {
		t.Fatal("the record was read: the manifest must say so")
	}
	a, b := j.TaskRuns[0], j.TaskRuns[1]
	if a.UpstreamErrors["PROVIDER_ERROR"] != 1 || a.OtherCallErrors["CONTEXT_OVERFLOW"] != 1 {
		t.Errorf("task a = %+v %+v", a.UpstreamErrors, a.OtherCallErrors)
	}
	if b.UpstreamErrors != nil || b.OtherCallErrors != nil {
		t.Errorf("task b had no failures, got %+v %+v: e1's were charged to it", b.UpstreamErrors, b.OtherCallErrors)
	}
}

func TestCallFailuresLine996(t *testing.T) {
	notRead := agentbench.Journal{TaskRuns: []agentbench.TaskRun{{TaskID: "a"}}}
	if got := callFailuresLine(notRead); got != "not examined (the bench daemon has no failed-call record)" {
		t.Errorf("not examined: %q", got)
	}
	clean := agentbench.Journal{Manifest: agentbench.RunManifest{CallFailuresExamined: true}, TaskRuns: []agentbench.TaskRun{{TaskID: "a"}, {TaskID: "b"}}}
	if got := callFailuresLine(clean); got != "none in 2 task runs" {
		t.Errorf("clean: %q", got)
	}
	hit := agentbench.Journal{Manifest: agentbench.RunManifest{CallFailuresExamined: true}, TaskRuns: []agentbench.TaskRun{
		{TaskID: "a", UpstreamErrors: map[string]int{"PROVIDER_ERROR": 2, "UPSTREAM_RATE_LIMITED": 1}},
		{TaskID: "b", OtherCallErrors: map[string]int{"CONTEXT_OVERFLOW": 1}},
		{TaskID: "c"},
	}}
	want := "1 of 3 task runs hit upstream errors (PROVIDER_ERROR 2, UPSTREAM_RATE_LIMITED 1); other call errors: CONTEXT_OVERFLOW 1"
	if got := callFailuresLine(hit); got != want {
		t.Errorf("hit:\n got %q\nwant %q", got, want)
	}
}
