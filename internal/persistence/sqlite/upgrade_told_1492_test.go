package sqlite

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// An upgrade says what it does, and a start with nothing to upgrade is silent.
func TestUpgradeIsTold_1492(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	olderDatabase(t, path)
	db, err := Connect(context.Background(), FixtureConfig(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var told []string
	ctx := persistence.WithUpgradeObserver(context.Background(), persistence.UpgradeObserver{
		Notify: func(e persistence.UpgradeEvent) { told = append(told, e.Message) }})
	for range 2 {
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(told, []string{"started", "finished"}) {
		t.Errorf("an upgrade and a second start told %q", told)
	}
}
