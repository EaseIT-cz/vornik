//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1062 B item 2 on the Postgres driver: tool-error steps are recorded
// once, counted per window, pruned past two windows, and fed to the scorer.
func TestIntegrationToolErrorStepsBaseRate_1062(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	clear := func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM instinct_tool_error_steps WHERE project_id = 'p1062b'`)
		_, _ = db.ExecContext(ctx, `DELETE FROM instincts WHERE project_id = 'p1062b'`)
	}
	clear()
	t.Cleanup(clear)
	repo := NewInstinctRepository(db)
	// The real time: RecomputeConfidence reads the clock itself, so a fixed date
	// failed once it was a BaseRateWindow old (2026-12-23, every CI run).
	now := time.Now().UTC().Truncate(time.Second)
	w := persistence.BaseRateWindow
	n := 0
	step := func(swapped string, ok bool, at time.Time) persistence.ToolErrorStep {
		n++
		return persistence.ToolErrorStep{ExecutionID: fmt.Sprintf("p1062b-x%d", n), StepID: "implement", ProjectID: "p1062b", Role: "coder", SwappedTool: swapped, Succeeded: ok, RecordedAt: at}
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
	c, err := repo.BaseRateCounts(ctx, "p1062b", "coder", "implement", "file_edit", now)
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
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM instinct_tool_error_steps WHERE project_id = 'p1062b'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != len(steps)-1 {
		t.Fatalf("%d rows after prune, want %d (only the row older than 2W deleted)", left, len(steps)-1)
	}
	// RecomputeConfidence hands a swap lesson's counts to the scorer.
	id, err := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1062b", Domain: persistence.InstinctDomainWorkflow,
		TriggerKey: "tk-swap-1062-pg", Trigger: []byte(`{"role":"coder","step_id":"implement"}`), Action: persistence.SwapAction("file_edit"), Source: "observer", Status: persistence.InstinctStatusCandidate})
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
	retry, _ := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1062b", Domain: persistence.InstinctDomainRecovery,
		TriggerKey: "tk-retry-1062b-pg", Action: persistence.RetryResolvedAction("timeout"), Source: "observer", Status: persistence.InstinctStatusCandidate})
	if err := repo.RecomputeConfidence(ctx, retry, sc); err != nil {
		t.Fatal(err)
	}
	if sc.last.BaseRate != nil {
		t.Fatal("a non-swap lesson was given base-rate counts")
	}
}
