package schema

import (
	"os"
	"strings"
	"testing"
)

func readSchema(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("001_initial.sql")
	if err != nil {
		t.Fatalf("failed to read schema file: %v", err)
	}
	return string(data)
}

func TestInitialSchemaCreatesMigrationTable(t *testing.T) {
	sql := readSchema(t)
	if !strings.Contains(sql, "CREATE TABLE IF NOT EXISTS migrations") {
		t.Fatal("expected initial schema to create migrations")
	}
	if !strings.Contains(sql, "COMMENT ON TABLE migrations") {
		t.Fatal("expected initial schema to document migrations")
	}
}

func TestSchemaExecReconcileColumns(t *testing.T) {
	sql := readSchema(t) // existing helper that slurps 001_initial.sql
	for _, want := range []string{
		"ADD COLUMN filled_qty",
		"trading_fills",
		"ADD COLUMN exec_id",
		"ADD COLUMN account_id",
		"ADD COLUMN source_detail",
		"idx_trading_fills_exec",
		"idx_trading_fills_filled_at",
		"CREATE TABLE IF NOT EXISTS trading_fills_shadow",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("schema missing %q", want)
		}
	}
}

// GitHub #1090: the bootstrap schema matches what migrations 18 and 278
// leave behind, a unique index on task_judge_verdicts(task_id), so a
// database built from this file alone holds a task to one verdict and
// Record's ON CONFLICT (task_id) has an index to conflict against.
func TestSchemaJudgeVerdictsUniqueTask_1090(t *testing.T) {
	sql := readSchema(t)
	if !strings.Contains(sql, "CREATE UNIQUE INDEX IF NOT EXISTS uq_task_judge_verdicts_task ON task_judge_verdicts(task_id)") {
		t.Error("001_initial.sql lacks the unique index uq_task_judge_verdicts_task")
	}
	if strings.Contains(sql, "idx_task_judge_verdicts_task ON") {
		t.Error("001_initial.sql still creates the plain index migration 278 drops")
	}
}
