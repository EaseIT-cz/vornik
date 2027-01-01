package executor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1338. The last child's end wakes a waiting parent. When the database
// was locked at that moment the error was dropped without a log line, and the
// parent waited for the watchdog's next sweep. Found by reading, while looking
// for the lost wake-up of
// TestMissionCall_GivingBackTheLeaseKeepsTheWakeUp_1338.

// busyWakeTasks is busy for each statement that wakes a parent, in turn.
type busyWakeTasks struct {
	*sqlite.TaskRepository
	get, children, move *busyWrites
}

func (r *busyWakeTasks) Get(ctx context.Context, id string) (*persistence.Task, error) {
	if err := r.get.next(); err != nil {
		return nil, err
	}
	return r.TaskRepository.Get(ctx, id)
}

func (r *busyWakeTasks) GetChildren(ctx context.Context, id string) ([]*persistence.Task, error) {
	if err := r.children.next(); err != nil {
		return nil, err
	}
	return r.TaskRepository.GetChildren(ctx, id)
}

func (r *busyWakeTasks) TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error) {
	if err := r.move.next(); err != nil {
		return false, err
	}
	return r.TaskRepository.TransitionConditional(ctx, id, from, to, opts)
}

func TestParentWake1338_ALockedDatabaseDoesNotLoseIt(t *testing.T) {
	busy := sqlitetest.BusyError(t)
	for _, tc := range []struct {
		name                string
		get, children, move int
		child               persistence.TaskStatus
		attempts            int
		want                persistence.TaskStatus
	}{
		{"parent read", 2, 0, 0, persistence.TaskStatusCompleted, 1, persistence.TaskStatusQueued},
		{"children read", 0, 2, 0, persistence.TaskStatusCompleted, 1, persistence.TaskStatusQueued},
		{"re-queue", 0, 0, 2, persistence.TaskStatusCompleted, 1, persistence.TaskStatusQueued},
		{"retry after a failed child", 0, 0, 2, persistence.TaskStatusFailed, 2, persistence.TaskStatusQueued},
		{"end after a failed child", 0, 0, 2, persistence.TaskStatusFailed, 1, persistence.TaskStatusFailed},
		{"end after a cancelled child", 0, 0, 2, persistence.TaskStatusCancelled, 1, persistence.TaskStatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := sqlitetest.File(t, "wake1338.db")
			repo := sqlite.NewTaskRepository(db.DB)
			parent, now := "parent", time.Now().UTC()
			require.NoError(t, repo.Create(ctx, &persistence.Task{ID: parent, ProjectID: "p1", Attempt: 1, MaxAttempts: tc.attempts,
				Status: persistence.TaskStatusWaitingForChildren, CreatedAt: now, UpdatedAt: now}))
			require.NoError(t, repo.Create(ctx, &persistence.Task{ID: "child", ProjectID: "p1", ParentTaskID: &parent, Attempt: 1, MaxAttempts: 1,
				Status: tc.child, CreatedAt: now, UpdatedAt: now}))
			tasks := &busyWakeTasks{repo, &busyWrites{n: tc.get, busy: busy}, &busyWrites{n: tc.children, busy: busy}, &busyWrites{n: tc.move, busy: busy}}
			e := NewWithOptions(NewMockRuntime(), sqlite.NewExecutionRepository(db.DB), &stubArtifactRepo{}, tasks, nil)
			t.Cleanup(func() { _ = e.Stop(ctx) })

			e.checkParentUnblock(ctx, &persistence.Task{ID: "child", ParentTaskID: &parent, Status: persistence.TaskStatusCompleted})

			got, err := repo.Get(ctx, parent)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Status)
		})
	}
}
