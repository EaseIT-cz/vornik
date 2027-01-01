package executor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/scheduler"
)

// GitHub #1540: sub-tasks one after the other, and the first ends without the
// executor: the scheduler fails it (its run never started, or its lease ran out
// after a crash), or the daemon dies right after the write. Nobody then cancelled
// the ones behind it. They could never start, so the parent waited for ever; the
// sweep that repeats lost wake-ups saw unfinished children and left it. Found at:
// review.
func TestBlockedDependents1540_TheSweepEndsThem(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "blocked1540.db")
	tasks := sqlite.NewTaskRepository(db.DB)
	execs := &busyCreateExecs{ExecutionRepository: sqlite.NewExecutionRepository(db.DB), failures: 1 << 30}
	e := NewWithOptions(NewMockRuntime(), execs, &stubArtifactRepo{}, tasks, nil, WithConversationalLifecycle(nil, nil, tasks))
	t.Cleanup(func() { _ = e.Stop(context.Background()) })

	parent, now := "parent", time.Now().UTC()
	add := func(id string, status persistence.TaskStatus, of *string, after ...string) {
		require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: id, ProjectID: "p1", ParentTaskID: of, Dependencies: after,
			Status: status, Attempt: 1, MaxAttempts: 1, CreatedAt: now, UpdatedAt: now}))
	}
	status := func(id string) persistence.TaskStatus {
		got, err := tasks.Get(ctx, id)
		require.NoError(t, err)
		return got.Status
	}
	add(parent, persistence.TaskStatusWaitingForChildren, nil)
	add("first", persistence.TaskStatusQueued, &parent)
	add("second", persistence.TaskStatusQueued, &parent, "first")
	add("third", persistence.TaskStatusQueued, &parent, "second")

	sched := scheduler.NewWithOptions(tasks, &scheduler.Config{PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs))
	require.NoError(t, sched.Start())
	t.Cleanup(func() { _ = sched.Stop() })
	require.Eventually(t, func() bool { return status("first") == persistence.TaskStatusFailed }, time.Minute, time.Millisecond)

	e.SweepStuckWaitingForChildren(ctx) // the watchdog's, every minute

	require.Equal(t, persistence.TaskStatusCancelled, status("second"))
	require.Equal(t, persistence.TaskStatusCancelled, status("third"))
	require.Equal(t, persistence.TaskStatusFailed, status(parent), "it has no attempt left")
}
