package sqlite_test

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1062 B on the SQLite driver: Demote moves only an active or
// promoted instinct to candidate, and RecomputeConfidence tells the scorer
// which lesson is retry-resolved (the scorer's rule is tested in the
// instinct engine; persistence does not import it).

type recordingScorer1062 struct {
	last persistence.InstinctScoreInput
}

func (r *recordingScorer1062) Score(in persistence.InstinctScoreInput) (float64, string) {
	r.last = in
	return 0.5, in.CurrentStatus
}
func TestInstinctDemoteAndRetryCap_1062(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	repo := sqlite.NewInstinctRepository(db.DB)
	mk := func(action, status string) string {
		id, err := repo.Upsert(ctx, &persistence.Instinct{Scope: "project", ProjectID: "p1", Domain: persistence.InstinctDomainRecovery,
			TriggerKey: "tk-" + action + status, Action: action, Source: "observer", Status: status})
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
		t.Fatalf("demote retired: %v, want ErrNotFound (left alone)", err)
	}
	// The driver flags a retry lesson, and only a retry lesson.
	sc := &recordingScorer1062{}
	cand := mk(persistence.RetryResolvedAction("iteration_cap"), persistence.InstinctStatusCandidate)
	if err := repo.RecomputeConfidence(ctx, cand, sc); err != nil {
		t.Fatal(err)
	}
	if !sc.last.RetryResolved {
		t.Fatal("a retry-resolved lesson was scored without RetryResolved")
	}
	swap := mk("swapping off tool file_edit resolved the step", persistence.InstinctStatusCandidate)
	if err := repo.RecomputeConfidence(ctx, swap, sc); err != nil {
		t.Fatal(err)
	}
	if sc.last.RetryResolved {
		t.Fatal("a swap lesson was scored as retry-resolved")
	}
}
