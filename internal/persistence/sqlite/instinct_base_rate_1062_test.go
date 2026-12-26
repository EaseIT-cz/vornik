package sqlite_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1062 B item 2 on the SQLite driver: tool-error steps are recorded
// once, counted per window, pruned past two windows, and fed to the scorer.
func TestToolErrorStepsBaseRate_1062(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	repo := sqlite.NewInstinctRepository(db.DB)
	// The real time: RecomputeConfidence reads the clock itself, so a fixed date
	// failed once it was a BaseRateWindow old (2026-12-23, every CI run).
	now := time.Now().UTC().Truncate(time.Second)
	w := persistence.BaseRateWindow
	n := 0
	step := func(swapped string, ok bool, at time.Time) persistence.ToolErrorStep {
		n++
		return persistence.ToolErrorStep{ExecutionID: fmt.Sprintf("x%d", n), StepID: "implement", ProjectID: "p1", Role: "coder", SwappedTool: swapped, Succeeded: ok, RecordedAt: at}
	}
	var steps []persistence.ToolErrorStep
	for i := 0; i < 3; i++ {
		steps = append(steps, step("file_edit", i < 2, now.Add(-time.Hour))) // lesson: 2 of 3 ok
		steps = append(steps, step("", i == 0, now.Add(-w-time.Hour)))       // base: 1 of 3 ok
	}
	steps = append(steps,
		step("file_read", true, now.Add(-time.Hour)),   // a third tool: neither side
		step("", true, now.Add(-time.Hour)),            // unswapped but in the lesson window: neither side
		step("file_edit", true, now.Add(-w-time.Hour)), // swapped but 20 days old: outside the lesson window
		step("", true, now.Add(-2*w)),                  // exactly 2W old: counted in the base
		step("", true, now.Add(-2*w-time.Second)),      // older: outside, and pruned
	)
	if err := repo.RecordToolErrorSteps(ctx, steps); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordToolErrorSteps(ctx, steps[:2]); err != nil { // an overlapping tick
		t.Fatal(err)
	}
	c, err := repo.BaseRateCounts(ctx, "p1", "coder", "implement", "file_edit", now)
	if err != nil {
		t.Fatal(err)
	}
	want := persistence.BaseRateCounts{LessonOK: 2, LessonN: 3, BaseOK: 2, BaseN: 4}
	if c != want {
		t.Fatalf("counts %+v, want %+v", c, want)
	}
	if err := repo.PruneToolErrorSteps(ctx, now.Add(-2*w)); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM instinct_tool_error_steps`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != len(steps)-1 {
		t.Fatalf("%d rows after prune, want %d (only the row older than 2W deleted)", left, len(steps)-1)
	}
	// RecomputeConfidence hands a swap lesson's counts to the scorer.
	id, err := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1", Domain: persistence.InstinctDomainWorkflow,
		TriggerKey: "tk-swap-1062", Trigger: []byte(`{"role":"coder","step_id":"implement"}`), Action: persistence.SwapAction("file_edit"), Source: "observer", Status: persistence.InstinctStatusCandidate})
	if err != nil {
		t.Fatal(err)
	}
	sc := &recordingScorer1062{}
	if err := repo.RecomputeConfidence(ctx, id, sc); err != nil {
		t.Fatal(err)
	}
	if sc.last.BaseRate == nil || sc.last.BaseRate.LessonN == 0 {
		t.Fatalf("a swap lesson was scored without base-rate counts: %+v", sc.last.BaseRate)
	}
	retry, _ := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1", Domain: persistence.InstinctDomainRecovery,
		TriggerKey: "tk-retry-1062b", Action: persistence.RetryResolvedAction("timeout"), Source: "observer", Status: persistence.InstinctStatusCandidate})
	if err := repo.RecomputeConfidence(ctx, retry, sc); err != nil {
		t.Fatal(err)
	}
	if sc.last.BaseRate != nil {
		t.Fatal("a non-swap lesson was given base-rate counts")
	}
}
