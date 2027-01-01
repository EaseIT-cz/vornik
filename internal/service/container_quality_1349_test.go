package service

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// TestQualityRepository1349_SQLite: the container reads the quality aggregates
// through the SQLite repository on a SQLite database. GitHub #1349: it built
// the Postgres one, whose SQL failed on every 30-second tick.
func TestQualityRepository1349_SQLite(t *testing.T) {
	db := sqlitetest.Memory(t)
	c := &Container{DB: db.DB, backend: storage.NewSQLiteBackend(db)}
	repo, ctx, since := c.qualityRepository(), context.Background(), time.Now().Add(-time.Hour)
	if _, err := repo.RoleQualityAggregates(ctx, since); err != nil {
		t.Error(err)
	}
	if _, err := repo.TaskQualityAggregates(ctx, since); err != nil {
		t.Error(err)
	}
	if _, err := repo.RolePercentiles(ctx, since, nil, nil); err != nil {
		t.Error(err)
	}
}
