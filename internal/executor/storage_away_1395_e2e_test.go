package executor

import (
	"context"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1395 (permanent-failure design, amendment 2026-12-25). Found at:
// e2e-lane (TestServicesTheDatabaseIsAway, a 20 s outage of PostgreSQL). That
// test covers the outage; these cover what it cannot place: a connection that
// breaks after the commit. The error is the one lib/pq returns.

var errAway1395 = &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}

func TestDatabaseAway1395_FinishedWorkIsWrittenNotRepeated(t *testing.T) {
	for name, c := range map[string]struct {
		checkpoints, completions int
		landed                   bool
	}{
		"checkpoint":                  {checkpoints: 2},
		"checkpoint, answer lost":     {checkpoints: 1, landed: true},
		"task COMPLETED":              {completions: 2},
		"task COMPLETED, answer lost": {completions: 1, landed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, containers, told := runLosing(t, errAway1395, c.landed, 1, 1, c.checkpoints, c.completions)
			require.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %s", strDeref(got.LastError))
			assert.Equal(t, 1, containers)
			assert.Equal(t, []bool{true}, told, "people are told once that the task is done")
		})
	}
}

// losingUsage loses the connection of its first two writes, before or after the
// row is written.
type losingUsage struct {
	landed bool
	tries  int
	rows   map[string]int64 // prompt tokens by row id
}

func (r *losingUsage) Record(context.Context, *persistence.TaskLLMUsage) error { return nil }

func (r *losingUsage) Upsert(_ context.Context, u *persistence.TaskLLMUsage) error {
	r.tries++
	if r.tries > 2 || r.landed {
		r.rows[u.ID] = u.PromptTokens
	}
	if r.tries <= 2 {
		return errAway1395
	}
	return nil
}

// The model answered the step's last call, and the database is away when the
// step's usage is written. The step is not run again, so nothing else records
// that call: the spend shown to the customer was too low, and a budget let
// more through.
func TestDatabaseAway1395_TheUsageOfAFinishedStepIsRecorded(t *testing.T) {
	for name, landed := range map[string]bool{"not written": false, "answer lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			usage := &losingUsage{landed: landed, rows: map[string]int64{}}
			e, _, _, _, _ := setup()
			e.spend = llmspend.New(usage, nil, persistence.TaskLLMUsageSourceWorkflowStep, "worker")
			e.recordLLMUsageFromResult(context.Background(), &persistence.Task{ID: "t1", ProjectID: "p1"}, &persistence.Execution{ID: "x1"},
				"work", "worker", "m", []byte(`{"usage":{"prompt_tokens":2400,"completion_tokens":600,"iterations":2,"prompt_tokens_exclude_cache":true}}`))
			assert.Equal(t, map[string]int64{llmspend.StepUsageID("t1", "x1", "work", "worker"): 2400}, usage.rows)
		})
	}
}

// losingTasks loses the answer of its first TransitionConditional, and lets something
// happen before the repeat.
type losingTasks struct {
	*MockTaskRepo
	then func()
	lost bool
}

func (r *losingTasks) TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, o persistence.TransitionOpts) (bool, error) {
	if moved, err := r.MockTaskRepo.TransitionConditional(ctx, id, from, to, o); err != nil || r.lost {
		return moved, err
	}
	r.lost = true
	r.then()
	return false, errAway1395
}

// A task parks, the answer is lost, and its last subtask wakes it. The repeat
// must not put it back to sleep, also not when the scheduler has leased it.
func TestDatabaseAway1395_ARepeatedParkDoesNotUndoAWakeUp(t *testing.T) {
	for _, woken := range []persistence.TaskStatus{persistence.TaskStatusQueued, persistence.TaskStatusLeased} {
		t.Run(string(woken), func(t *testing.T) {
			ctx := context.Background()
			e, _, er, _, tr := setup()
			tr.AddTask(&persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusRunning, CreatedAt: time.Now()})
			require.NoError(t, er.Create(ctx, &persistence.Execution{ID: "x1", TaskID: "t1", ProjectID: "p1", Status: persistence.ExecutionStatusRunning}))
			e.taskRepo = &losingTasks{MockTaskRepo: tr, then: func() { require.NoError(t, tr.UpdateStatus(ctx, "t1", woken)) }}
			require.NoError(t, e.park(ctx, &persistence.Task{ID: "t1"}, &persistence.Execution{ID: "x1"}, "s", persistence.TaskStatusWaitingForChildren))
			task, err := tr.Get(ctx, "t1")
			require.NoError(t, err)
			assert.Equal(t, woken, task.Status)
			exec, err := er.GetByTaskID(ctx, "t1")
			require.NoError(t, err)
			assert.Equal(t, persistence.ExecutionStatusPaused, exec.Status)
		})
	}
}

// A daemon that stops does not wait for the database.
func TestDatabaseAway1395_AShutdownEndsTheWait(t *testing.T) {
	e, _, _, _, _ := setup()
	e.shuttingDown = true
	calls := 0
	err := e.recordFinished(context.Background(), func() error { calls++; return errAway1395 })
	assert.ErrorIs(t, err, syscall.ECONNRESET)
	assert.Equal(t, 1, calls)
}
