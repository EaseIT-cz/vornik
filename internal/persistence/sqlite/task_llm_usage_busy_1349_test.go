package sqlite_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// busyDB answers its first busy writes with a real SQLITE_BUSY.
type busyDB struct {
	persistence.DBTX
	busy int
	err  error
}

func (b *busyDB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if b.busy > 0 {
		b.busy--
		return nil, b.err
	}
	return b.DBTX.ExecContext(ctx, q, args...)
}

// TestUsageSurvivesLock1349: a usage record is stored although the database
// was locked for two tries and the caller stopped waiting. GitHub #1349: 14
// records of a daemon's 85-minute run were dropped at the first lock error and
// 8 more because the agent's request ended at 5 s, so spend read too low.
func TestUsageSurvivesLock1349(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewTaskLLMUsageRepository(&busyDB{DBTX: db.DB, busy: 4, err: sqlitetest.BusyError(t)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	row := func(id string) *persistence.TaskLLMUsage {
		return &persistence.TaskLLMUsage{ID: id, ProjectID: "p", StepID: "s", Role: "r", Model: "m", PromptTokens: 7}
	}
	if err := repo.Record(ctx, row("rec")); err != nil {
		t.Errorf("Record: %v", err)
	}
	if err := repo.Upsert(ctx, row("ups")); err != nil {
		t.Errorf("Upsert: %v", err)
	}
	rows, err := repo.List(context.Background(), persistence.TaskLLMUsageFilter{PageSize: 10})
	if err != nil || len(rows) != 2 {
		t.Fatalf("stored %d usage records (%v), want 2", len(rows), err)
	}
}

// TestUsageUpsertKeepsNewest1349: two cumulative reports of one step that
// waited for the lock can be written in either order; the older one must not
// lower the total.
func TestUsageUpsertKeepsNewest1349(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewTaskLLMUsageRepository(db.DB)
	ctx, at := context.Background(), time.Now().UTC()
	for _, r := range []struct {
		tokens int64
		at     time.Time
	}{{100, at}, {60, at.Add(-time.Second)}} {
		if err := repo.Upsert(ctx, &persistence.TaskLLMUsage{ID: "tu", ProjectID: "p", StepID: "s", Role: "r", Model: "m",
			PromptTokens: r.tokens, RecordedAt: r.at}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := repo.List(ctx, persistence.TaskLLMUsageFilter{PageSize: 10})
	if err != nil || len(rows) != 1 || rows[0].PromptTokens != 100 {
		t.Fatalf("rows %+v (%v), want one with 100 tokens", rows, err)
	}
}
