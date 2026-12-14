package cli

// GitHub #606, arm D (2026-12-13): every arm D journal had an empty
// manifest.arm.models, so its arm key was PARTIAL, every resume re-ran the
// arm from batch 0 and the closing merge would refuse it. The attempts'
// models run in child tasks; stampObservedModels looked the children up by
// the record's TaskID, which is the benchmark task's name (runner.go,
// rec.TaskID = spec.ID), never a daemon task id.
//
// Found at: e2e-lane (the arm D measure run, deviations 2 and 3).
// Regression test at: integration (stampObservedModels over a ledger shaped like the bench daemon's).
// Lower because: the e2e-lane needs the model; the defect is which ledger rows the stamp reads.

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

func attemptsLedger(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{
		`CREATE TABLE tasks (id TEXT, parent_task_id TEXT)`,
		`CREATE TABLE executions (id TEXT, task_id TEXT)`,
		`CREATE TABLE task_llm_usage (task_id TEXT, execution_id TEXT, step_id TEXT, role TEXT, model TEXT)`,
		// The parent ran the no-model decider; its two attempts ran the models.
		`INSERT INTO tasks VALUES ('task_parent', NULL), ('task_a1', 'task_parent'), ('task_a2', 'task_parent'), ('task_other', 'task_elsewhere')`,
		`INSERT INTO executions VALUES ('exec_parent', 'task_parent'), ('exec_a1', 'task_a1'), ('exec_a2', 'task_a2')`,
		`INSERT INTO task_llm_usage VALUES ('task_a1', 'exec_a1', 'implement', 'coder', 'local/qwen4-35b')`,
		`INSERT INTO task_llm_usage VALUES ('task_a2', 'exec_a2', 'test', 'tester', 'local/qwen4-35b')`,
		`INSERT INTO task_llm_usage VALUES ('task_other', 'exec_o', 'implement', 'coder', 'another-model')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return db
}

func TestStampObservedModels_AttemptsJournal_606(t *testing.T) {
	store := &agentbench.SQLTraceStore{DB: attemptsLedger(t), Dialect: agentbench.SQLite}
	journal := agentbench.Journal{Records: []agentbench.ExecutionRecord{
		// As the runner writes it: TaskID is the benchmark task's name.
		{TaskID: "pg-go-all-your-base", ExecutionID: "exec_parent"},
	}}
	stampObservedModels(context.Background(), store, &journal)
	got := journal.Manifest.Arm.Models
	if len(got) != 2 || got["coder"] != "local/qwen4-35b" || got["tester"] != "local/qwen4-35b" {
		t.Fatalf("the attempts' roles and models, and no other task's; got %+v", got)
	}
	if journal.Manifest.ArmKey == "" {
		t.Error("the arm key was not recomputed after stamping the models")
	}
}

// stamp-models fills the models of a journal written without them and
// changes nothing else.
func TestStampModelsFile_KeepsScoresAndBuild_606(t *testing.T) {
	store := &agentbench.SQLTraceStore{DB: attemptsLedger(t), Dialect: agentbench.SQLite}
	dir := t.TempDir()
	in, out := dir+"/batch.json", dir+"/batch.stamped.json"
	j := agentbench.Journal{Records: []agentbench.ExecutionRecord{{TaskID: "pg-go-all-your-base", ExecutionID: "exec_parent", Succeeded: true, CostUSD: 0.5}}}
	j.Manifest.HarnessBuild = "e9112b7f31f5"
	blob, _ := json.Marshal(j)
	if err := os.WriteFile(in, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stampModelsFile(context.Background(), store, in, in, io.Discard); err == nil {
		t.Fatal("writing over the input must be refused")
	}
	if err := stampModelsFile(context.Background(), store, in, out, io.Discard); err != nil {
		t.Fatal(err)
	}
	got, err := loadJournal(out)
	if err != nil {
		t.Fatal(err)
	}
	if got.Manifest.Arm.Models["coder"] != "local/qwen4-35b" {
		t.Errorf("models not stamped: %+v", got.Manifest.Arm.Models)
	}
	if got.Manifest.HarnessBuild != "e9112b7f31f5" || len(got.Records) != 1 || !got.Records[0].Succeeded || got.Records[0].CostUSD != 0.5 {
		t.Errorf("stamping changed what the run recorded: build %q, records %+v", got.Manifest.HarnessBuild, got.Records)
	}
	if err := stampModelsFile(context.Background(), store, out, dir+"/again.json", io.Discard); err == nil {
		t.Error("a journal that already records models must not be stamped again")
	}
}
