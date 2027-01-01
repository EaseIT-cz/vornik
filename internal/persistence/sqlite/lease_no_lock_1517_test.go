package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1517, CI run 52030428975 (2026-12-27): every scheduler poll took the
// write lock, also with nothing to lease. SQLite does not queue its waiting
// writers, so on a slow disk or CPU the polls kept the lock from the runs' own
// writes for many seconds. While another connection holds the lock, a poll
// that finds nothing answers from a read; one that finds work still waits.
func TestLeaseTask_APollThatFindsNothingTakesNoWriteLock(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "lease1517.db")
	repo := sqlite.NewTaskRepository(db.DB)
	opts := persistence.LeaseOptions{LeaseHolder: "h", LeaseDurationSeconds: 60, ProjectConcurrencyLimits: map[string]int{"p1": 1}}
	now := time.Now().UTC()
	require.NoError(t, repo.Create(ctx, &persistence.Task{ID: "running", ProjectID: "p1", Status: persistence.TaskStatusRunning, CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, repo.Create(ctx, &persistence.Task{ID: "over_cap", ProjectID: "p1", Status: persistence.TaskStatusQueued, CreatedAt: now, UpdatedAt: now}))

	holder, err := db.Conn(ctx)
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, "BEGIN IMMEDIATE")
	require.NoError(t, err)
	_, err = repo.LeaseTask(ctx, opts)
	require.ErrorIs(t, err, persistence.ErrNoTasksAvailable, "the poll waited for the write lock")
	_, err = holder.ExecContext(ctx, "ROLLBACK")
	require.NoError(t, err)
	require.NoError(t, holder.Close())

	opts.ProjectConcurrencyLimits = nil
	got, err := repo.LeaseTask(ctx, opts)
	require.NoError(t, err)
	require.Equal(t, "over_cap", got.ID)
}
