package executor

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1499. The sweeps at the start read the 500 newest tasks. A stranded
// task behind 500 others that rightly wait was not found: at no later start and,
// for a parent, at no later pass either, because the same 500 came first again.
// Found at: review. The real executor over SQLite.
func TestSweeps1499_ATaskBehind500OthersIsFound(t *testing.T) {
	ctx := context.Background()
	h := newResumed1418(t, registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "last"},
		`{"status":"COMPLETED","message":"done"}`, 3, false)
	require.NoError(t, h.tasks.UpdateStatus(ctx, "t1", persistence.TaskStatusPending))
	require.NoError(t, h.execs.UpdateStatus(ctx, "exec_a", persistence.ExecutionStatusFailed))

	create := func(id string, status persistence.TaskStatus, parent *string, at time.Time) {
		require.NoError(t, h.tasks.Create(ctx, &persistence.Task{ID: id, ProjectID: "p1", Status: status, ParentTaskID: parent,
			Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: at, UpdatedAt: at}))
	}
	old, now := time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour)
	stranded := "stranded"
	create(stranded, persistence.TaskStatusWaitingForChildren, nil, old)
	create("stranded-child", persistence.TaskStatusCompleted, &stranded, old)
	for i := 0; i < 501; i++ {
		id := fmt.Sprintf("parent%d", i)
		create(id, persistence.TaskStatusWaitingForChildren, nil, now)
		create(id+"-child", persistence.TaskStatusPending, &id, now)
	}

	require.NoError(t, h.executor(t).Recover(ctx))
	parent, err := h.tasks.Get(ctx, stranded)
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusQueued, parent.Status, "its children are done")
	assert.Equal(t, persistence.TaskStatusQueued, h.task(t).Status, "its run failed and nothing had it")
}
