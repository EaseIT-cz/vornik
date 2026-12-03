package sqlite_test

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #990 (GDPR design §4.28.2 item 3). Found at review (the design's
// as-built read), observable at integration: the dispatcher put a profile
// linked to a restricted subject into its model's prompt every turn, and its
// update tool would merge onto it. Through the decorator over real SQLite.
func TestRestrictedOperatorProfiles990_ARestrictedProfileIsNeitherReadNorWritten(t *testing.T) {
	db := sqlitetest.Memory(t)
	ctx := context.Background()
	inner := sqlite.NewOperatorProfileRepository(db.DB)
	for _, id := range []string{"op-restricted", "op-plain"} {
		if err := inner.Upsert(ctx, &persistence.OperatorProfile{OperatorID: id, Notes: "notes of " + id}); err != nil {
			t.Fatal(err)
		}
	}
	lift := sqlitetest.RestrictRow(t, db.DB, "operator_profile", "op-restricted", "p")
	repo := persistence.NewRestrictedOperatorProfiles(inner, db.DB)

	if _, err := repo.Get(ctx, "op-restricted"); !errors.Is(err, persistence.ErrRowRestricted) {
		t.Fatalf("Get of a restricted profile = %v, want ErrRowRestricted", err)
	}
	if err := repo.Upsert(ctx, &persistence.OperatorProfile{OperatorID: "op-restricted", Notes: "overwrite"}); !errors.Is(err, persistence.ErrRowRestricted) {
		t.Fatalf("Upsert over a restricted profile = %v, want ErrRowRestricted", err)
	}
	if p, err := inner.Get(ctx, "op-restricted"); err != nil || p.Notes != "notes of op-restricted" {
		t.Fatalf("the stored profile changed: %+v, %v", p, err)
	}
	if p, err := repo.Get(ctx, "op-plain"); err != nil || p.Notes != "notes of op-plain" {
		t.Fatalf("an unrestricted profile reads: %+v, %v", p, err)
	}
	list, err := repo.List(ctx, 10)
	if err != nil || len(list) != 1 || list[0].OperatorID != "op-plain" {
		t.Fatalf("List = %d rows, %v", len(list), err)
	}
	lift()
	if _, err := repo.Get(ctx, "op-restricted"); err != nil {
		t.Fatalf("after the lift the profile reads: %v", err)
	}

	// A failed check refuses: no database behind the screen (review 433a F5).
	blind := persistence.NewRestrictedOperatorProfiles(inner, nil)
	if _, err := blind.Get(ctx, "op-plain"); err == nil {
		t.Fatal("Get with a failed check read the profile")
	}
	if err := blind.Upsert(ctx, &persistence.OperatorProfile{OperatorID: "op-plain", Notes: "x"}); err == nil {
		t.Fatal("Upsert with a failed check wrote")
	}
	if list, err := blind.List(ctx, 10); err == nil || list != nil {
		t.Fatalf("List with a failed check = %d rows, %v", len(list), err)
	}
}
