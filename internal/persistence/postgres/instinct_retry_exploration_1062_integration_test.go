//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1062 A on the Postgres driver: the twin of the SQLite test
// TestRetryExplorationRows_1062.
func TestIntegrationRetryExplorationRows_1062(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	clear := func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM instinct_applications WHERE instinct_id IN (SELECT id FROM instincts WHERE project_id = 'p1062a')`)
		_, _ = db.ExecContext(ctx, `DELETE FROM instincts WHERE project_id = 'p1062a'`)
	}
	clear()
	t.Cleanup(clear)
	repo := NewInstinctRepository(db)
	id, err := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1062a", Domain: persistence.InstinctDomainRecovery,
		TriggerKey: "tk-explore-pg", Trigger: []byte(`{"role":"reviewer","error_class":"verify_claims_failed"}`),
		Action: "Only cite commit hashes you retrieved", Source: "observer", Status: persistence.InstinctStatusCandidate, DistillModel: "m"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	n := 0
	rec := func(result string, at time.Time) string {
		n++
		a := &persistence.InstinctApplication{InstinctID: id, TaskID: "t", Surface: persistence.InstinctSurfaceStepRetry, Result: result,
			ExecutionID: fmt.Sprintf("p1062a-e%d", n), StepID: "review_shape_retry", AppliedAt: at}
		if err := repo.RecordApplication(ctx, a); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	shown := rec(persistence.InstinctResultIgnored, now.Add(-time.Hour))
	held := rec(persistence.InstinctResultWithheld, now.Add(-time.Hour))
	pending, err := repo.ListPendingRecoveryApplications(ctx, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	mine := 0
	for _, p := range pending {
		if p.ID == shown || p.ID == held {
			mine++
		}
	}
	if mine != 2 {
		t.Fatalf("pending step_retry rows: %d, want both arms", mine)
	}
	if err := repo.ResolveApplication(ctx, shown, persistence.InstinctResultSucceeded); err != nil {
		t.Fatal(err)
	}
	if err := repo.ResolveApplication(ctx, held, persistence.InstinctResultWithheldFailed); err != nil {
		t.Fatalf("a withheld row must resolve: %v", err)
	}
	for i := 0; i < 3; i++ {
		_ = rec(persistence.InstinctResultSucceeded, now.Add(-time.Hour))
		_ = rec(persistence.InstinctResultWithheldSucceeded, now.Add(-time.Hour))
	}
	_ = rec(persistence.InstinctResultFailed, now.Add(-time.Hour))
	_ = rec(persistence.InstinctResultSucceeded, now.Add(-persistence.BaseRateWindow-time.Hour))         // outside the window
	_ = rec(persistence.InstinctResultWithheldSucceeded, now.Add(-persistence.BaseRateWindow-time.Hour)) // outside the window
	if err := repo.RecordApplication(ctx, &persistence.InstinctApplication{InstinctID: id, Surface: persistence.InstinctSurfaceLeadRecovery,
		Result: persistence.InstinctResultFailed, ExecutionID: "lr", StepID: "review", AppliedAt: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}

	sc := &recordingScorer1062{}
	if err := repo.RecomputeConfidence(ctx, id, sc); err != nil {
		t.Fatal(err)
	}
	br := sc.last.BaseRate
	want := persistence.BaseRateCounts{LessonOK: 4, LessonN: 5, BaseOK: 3, BaseN: 4, Demotes: true}
	if br == nil || *br != want {
		t.Fatalf("BaseRate %+v, want %+v (step_retry only, in the window)", br, want)
	}
	// All-surface sums: 5 succeeded (4 in window + 1 old), 2 failed (one
	// step_retry, one lead_recovery); the withheld literals count nowhere.
	if sc.last.AppSucceeded != 5 || sc.last.AppFailed != 2 || sc.last.AppIgnored != 0 {
		t.Fatalf("application sums %d/%d/%d, want 5/2/0", sc.last.AppSucceeded, sc.last.AppFailed, sc.last.AppIgnored)
	}

	// A recovery lesson never explored gets no BaseRate.
	other, _ := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1062a", Domain: persistence.InstinctDomainRecovery,
		TriggerKey: "tk-plain-pg", Action: "x", Source: "observer", Status: persistence.InstinctStatusCandidate})
	if err := repo.RecomputeConfidence(ctx, other, sc); err != nil {
		t.Fatal(err)
	}
	if sc.last.BaseRate != nil {
		t.Fatalf("unexplored lesson got BaseRate %+v", sc.last.BaseRate)
	}
}
