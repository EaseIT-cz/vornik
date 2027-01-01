package watchdog

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1499. Each scan read the 500 newest rows, and the row it looks for is
// the oldest: behind 500 newer ones an approval never timed out and a stuck run
// was never reported, on no tick. Found at: review. The real repositories.
func TestWatchdog1499_TheOldestRowIsFoundBehind500Newer(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "watchdog1499.db")
	tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
	now := time.Now().UTC()
	add := func(id string, at time.Time) {
		require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "ask-" + id, ProjectID: "p1", Status: persistence.TaskStatusAwaitingApproval,
			Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: at, UpdatedAt: at}))
		require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "run-" + id, ProjectID: "p1", Status: persistence.TaskStatusRunning,
			Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: at, UpdatedAt: at}))
		require.NoError(t, execs.Create(ctx, &persistence.Execution{ID: "exec-" + id, TaskID: "run-" + id, ProjectID: "p1", WorkflowID: "wf",
			WorkflowRevision: "v1", Status: persistence.ExecutionStatusRunning, CreatedAt: at, UpdatedAt: at}))
	}
	add("oldest", now.Add(-100*time.Hour))
	for i := 0; i < 501; i++ {
		add(fmt.Sprintf("new%d", i), now)
	}

	cfg := DefaultConfig()
	cfg.ApprovalTimeout = 96 * time.Hour
	cfg.Action = ActionFail
	w := New(cfg, execs, tasks, zerolog.Nop(), nil)
	w.ctx = ctx
	w.scanOnce()

	asked, err := tasks.Get(ctx, "ask-oldest")
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusCancelled, asked.Status, "its approval timed out")
	stuck, err := execs.Get(ctx, "exec-oldest")
	require.NoError(t, err)
	assert.Equal(t, persistence.ExecutionStatusFailed, stuck.Status, "its run is stuck")
	fresh, err := tasks.Get(ctx, "ask-new0")
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusAwaitingApproval, fresh.Status)
}
