package repotest

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// InsertJudgeVerdictRaw inserts one task_judge_verdicts row by raw SQL,
// past TaskJudgeVerdictRepository.Record, so the schema alone decides
// whether it lands. It returns persistence.ErrDuplicateKey only for the
// driver's unique violation on task_judge_verdicts.task_id, and any other
// error unchanged, so the suite tells that refusal from any other failure.
type InsertJudgeVerdictRaw func(ctx context.Context, id, taskID, projectID string) error

// RunTaskJudgeVerdictSchemaSuite asserts the schema, not Record, holds a
// task to one verdict (GitHub #1090, hallucination-detection-design
// amendment 2026-12-16). SQLite's task_id was UNIQUE; Postgres had a plain
// index, so a writer that lost Record's pre-check race inserted a second
// row on Postgres only. The raw insert is that losing writer, made
// deterministic.
func RunTaskJudgeVerdictSchemaSuite(t *testing.T, taskRepo persistence.TaskRepository, insert InsertJudgeVerdictRaw) {
	t.Helper()
	ctx := context.Background()
	taskID := seedTaskRow(t, ctx, taskRepo)
	project := uniqueID("proj")

	if err := insert(ctx, uniqueID("jv"), taskID, project); err != nil {
		t.Fatalf("first raw insert: %v", err)
	}
	err := insert(ctx, uniqueID("jv"), taskID, project)
	if err == nil {
		t.Fatal("a second verdict row for one task was accepted; the schema must refuse it (GitHub #1090)")
	}
	if !errors.Is(err, persistence.ErrDuplicateKey) {
		t.Fatalf("second raw insert failed, but not on the task_id unique constraint: %v", err)
	}
	// A different task still takes its own verdict.
	if err := insert(ctx, uniqueID("jv"), seedTaskRow(t, ctx, taskRepo), project); err != nil {
		t.Fatalf("raw insert for a second task: %v", err)
	}
}
