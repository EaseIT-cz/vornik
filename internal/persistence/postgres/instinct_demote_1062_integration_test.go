//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1062 B on the Postgres driver: Demote moves only an active or
// promoted instinct to candidate, and RecomputeConfidence flags exactly the
// retry-resolved lessons to the scorer.

type recordingScorer1062 struct {
	last persistence.InstinctScoreInput
}

func (r *recordingScorer1062) Score(in persistence.InstinctScoreInput) (float64, string) {
	r.last = in
	return 0.5, in.CurrentStatus
}

func TestIntegrationInstinctDemoteAndRetryFlag_1062(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	clear := func() {
		if _, err := db.ExecContext(ctx, `DELETE FROM instincts WHERE project_id = 'p1062'`); err != nil {
			t.Fatal(err)
		}
	}
	clear()
	t.Cleanup(clear)
	repo := NewInstinctRepository(db)
	mk := func(action, status string) string {
		id, err := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1062", Domain: persistence.InstinctDomainRecovery,
			TriggerKey: "tk1062-" + action + status, Action: action, Source: "observer", Status: status})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	active := mk(persistence.RetryResolvedAction("output_cap"), persistence.InstinctStatusActive)
	retired := mk(persistence.RetryResolvedAction("timeout"), persistence.InstinctStatusRetired)
	if err := repo.Demote(ctx, active); err != nil {
		t.Fatalf("demote active: %v", err)
	}
	if got, _ := repo.Get(ctx, active); got.Status != persistence.InstinctStatusCandidate {
		t.Fatalf("after demote: %q, want candidate", got.Status)
	}
	if err := repo.Demote(ctx, retired); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("demote retired: %v, want ErrNotFound", err)
	}
	sc := &recordingScorer1062{}
	if err := repo.RecomputeConfidence(ctx, mk(persistence.RetryResolvedAction("iteration_cap"), persistence.InstinctStatusCandidate), sc); err != nil {
		t.Fatal(err)
	}
	if !sc.last.RetryResolved {
		t.Fatal("a retry-resolved lesson was scored without RetryResolved")
	}
	if err := repo.RecomputeConfidence(ctx, mk("swapping off tool file_edit resolved the step", persistence.InstinctStatusCandidate), sc); err != nil {
		t.Fatal(err)
	}
	if sc.last.RetryResolved {
		t.Fatal("a swap lesson was scored as retry-resolved")
	}
}
