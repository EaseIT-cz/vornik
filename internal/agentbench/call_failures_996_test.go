package agentbench

import (
	"context"
	"database/sql"
	"testing"
)

// GitHub #996 (agent-quality benchmark design §12.46.6): a run's failed
// model calls are read per execution and split into upstream (re-run) and
// other (reported only).

func seedCallFailures996(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE llm_call_failures (id TEXT, execution_id TEXT, step_id TEXT, error_code TEXT, recorded_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i, r := range [][2]string{{"e1", "PROVIDER_ERROR"}, {"e1", "PROVIDER_ERROR"}, {"e1", "CONTEXT_OVERFLOW"}, {"e2", "MODEL_UNHEALTHY"}, {"e3", "UPSTREAM_RATE_LIMITED"}} {
		if _, err := db.Exec(`INSERT INTO llm_call_failures VALUES (?, ?, 's', ?, '2026-12-03')`, i, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCallFailuresPerExecution996(t *testing.T) {
	db := newLedgerDB(t)
	seedCallFailures996(t, db)
	store := &SQLTraceStore{DB: db, Dialect: SQLite}
	got, err := store.CallFailures(context.Background(), []string{"e1", "e2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["PROVIDER_ERROR"] != 2 || got["CONTEXT_OVERFLOW"] != 1 || got["MODEL_UNHEALTHY"] != 1 {
		t.Fatalf("counts = %v: e3's rate limit must not be charged to e1 and e2's run", got)
	}
	up, other := ClassifyCallFailures(got)
	if len(up) != 2 || up["PROVIDER_ERROR"] != 2 || up["MODEL_UNHEALTHY"] != 1 {
		t.Errorf("upstream = %v", up)
	}
	if len(other) != 1 || other["CONTEXT_OVERFLOW"] != 1 {
		t.Errorf("other = %v", other)
	}
}

func TestCallFailuresWithoutTheTableIsAnError996(t *testing.T) {
	store := &SQLTraceStore{DB: newLedgerDB(t), Dialect: SQLite}
	if _, err := store.CallFailures(context.Background(), []string{"e1"}); err == nil {
		t.Fatal("a daemon without llm_call_failures must read as not examined, never as no failures")
	}
}

func TestClassifyCallFailures996(t *testing.T) {
	up, other := ClassifyCallFailures(map[string]int{"UPSTREAM_RATE_LIMITED": 1, "ROUTE_OVERFLOW": 2, "STREAM_X": 1})
	if up["UPSTREAM_RATE_LIMITED"] != 1 || len(up) != 1 {
		t.Errorf("upstream = %v", up)
	}
	if other["ROUTE_OVERFLOW"] != 2 || other["STREAM_X"] != 1 {
		t.Errorf("other = %v: an unknown code is reported, never silently dropped", other)
	}
	if up, other := ClassifyCallFailures(nil); up != nil || other != nil {
		t.Errorf("no failures = %v %v, want nil maps (omitted from the journal)", up, other)
	}
}

// A merged arm was examined only if every batch was (AGENTS.md §4).
func TestMergeKeepsCallFailuresExaminedOnlyWhenAllWere996(t *testing.T) {
	a, b := chunkJournal("r-c0", 1, "t1"), chunkJournal("r-c1", 2, "t1")
	a.Manifest.CallFailuresExamined, b.Manifest.CallFailuresExamined = true, false
	m, err := MergeJournals(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if m.Manifest.CallFailuresExamined {
		t.Fatal("one unexamined batch makes the merged arm unexamined")
	}
	b.Manifest.CallFailuresExamined = true
	if m, _ := MergeJournals(a, b); !m.Manifest.CallFailuresExamined {
		t.Fatal("all batches examined: the merge must say so")
	}
}
