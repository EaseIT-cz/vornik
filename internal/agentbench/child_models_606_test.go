package agentbench

import (
	"context"
	"testing"
)

// GitHub #606 arm D (pilot 6, 2026-12-12): an attempts fan-out runs every
// model call in the parent's CHILD tasks; the parent itself runs only the
// no-model decider. ObservedModels reads the parent's executions, found no
// model, and left the arm key PARTIAL, so the arm's batches could not merge.
//
// Found at: e2e-lane (the arm D bench pilot 6: "journal ... has a PARTIAL arm key").
// Regression test at: unit (the store over the ledger rows of such a run).
// Lower because: the e2e-lane needs a model; the defect is which ledger rows are read.
func TestChildModels_AttemptChildrenAreObserved_606(t *testing.T) {
	db := newLedgerDB(t)
	for _, q := range []string{
		`CREATE TABLE tasks (id TEXT, parent_task_id TEXT)`,
		`CREATE TABLE executions (id TEXT, task_id TEXT)`,
		`INSERT INTO executions VALUES ('eparent', 'parent')`,
		`INSERT INTO tasks VALUES ('parent', NULL), ('a1', 'parent'), ('a2', 'parent'), ('other', 'elsewhere')`,
		`INSERT INTO task_llm_usage VALUES ('a1','ea1','implement','coder','local/qwen4',100,10,0)`,
		`INSERT INTO task_llm_usage VALUES ('a2','ea2','test','tester','local/qwen4',100,10,0)`,
		`INSERT INTO task_llm_usage VALUES ('other','eo','implement','coder','another-model',100,10,0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	store := &SQLTraceStore{DB: db, Dialect: SQLite}
	got, err := store.ChildModelsOfExecutions(context.Background(), []string{"eparent"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["coder"] != "local/qwen4" || got["tester"] != "local/qwen4" {
		t.Fatalf("the attempts' roles and models, and no other task's: %+v", got)
	}
}
