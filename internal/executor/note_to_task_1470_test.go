package executor

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1470, companion review: a daemon that stops ends the run's context;
// what the customer must know is stored all the same.
func TestNoteToTask1470_IsStoredWhenTheRunIsCancelled(t *testing.T) {
	db := sqlitetest.File(t, "note.db")
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, sqlite.NewTaskRepository(db.DB).Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusRunning, MaxAttempts: 1}))
	msgs := sqlite.NewTaskMessageRepository(db.DB)
	e := &Executor{taskMessageRepo: msgs, logger: zerolog.Nop()}
	cancel()
	e.noteToTask(ctx, "t1", "", "the work is kept")
	got, err := msgs.List(context.Background(), persistence.TaskMessageFilter{TaskID: "t1"})
	require.NoError(t, err)
	require.Len(t, got, 1)
}
