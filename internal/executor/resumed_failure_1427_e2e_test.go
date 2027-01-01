package executor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taskanswer"
)

// GitHub #1427 (05-scheduler, amendment 2026-12-26). A run that went on after an
// approval or an operator's pause had nobody to release its task: when it failed
// with attempts left, the task was never tried again and never failed. Found by
// review; these tests run the real executor and scheduler over SQLite, for every
// way back into a run.

func (h *resumed1418) output(s string) {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	h.rt.outputJSON = s
}

// waits returns when the task has stopped in status and no dispatch has it.
func (h *resumed1418) waits(t *testing.T, e *Executor, id string, status persistence.TaskStatus) {
	var task *persistence.Task
	stopped := func() bool {
		got, err := h.tasks.Get(context.Background(), id)
		task = got
		return err == nil && got.Status == status && got.LeaseID == nil && !e.IsExecuting(id)
	}
	for end := time.Now().Add(60 * time.Second); !stopped(); time.Sleep(5 * time.Millisecond) {
		if time.Now().Before(end) {
			continue
		}
		execs, _ := h.execs.List(context.Background(), persistence.ExecutionFilter{TaskID: &id})
		for _, x := range execs {
			t.Logf("execution %s: %s, %s", x.ID, x.Status, strDeref(x.ErrorMessage))
		}
		t.Fatalf("the task does not stop as %s: %s, attempt %d, lease %q, running %v, %s",
			status, task.Status, task.Attempt, strDeref(task.LeaseID), e.IsExecuting(id), strDeref(task.LastError))
	}
}

func TestResumedFailure1427_IsRetriedThenTold(t *testing.T) {
	const failed = `{"status":"FAILED","message":"no"}`
	agent := registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "ask"}
	plan := registry.WorkflowStep{Type: "plan", Role: "worker", OnSuccess: "last"}
	resume := func(t *testing.T, _ *resumed1418, e *Executor) {
		_, err := e.Resume("t1")
		require.NoError(t, err)
	}
	for way, c := range map[string]struct {
		work   registry.WorkflowStep
		output string
		parks  persistence.TaskStatus
		back   func(*testing.T, *resumed1418, *Executor)
	}{
		"approval":         {agent, `{"status":"COMPLETED","message":"done"}`, persistence.TaskStatusPending, resume},
		"operator's pause": {agent, `{"status":"COMPLETED","message":"done"}`, persistence.TaskStatusPaused, resume},
		"answer": {plan, `{"outcome":"checkpoint","checkpoint":{"kind":"decision","question":"Which one?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}}`,
			persistence.TaskStatusAwaitingInput, func(t *testing.T, h *resumed1418, _ *Executor) {
				ok, err := taskanswer.Resume(context.Background(), h.tasks, "t1")
				require.NoError(t, err)
				require.True(t, ok)
			}},
		"subtasks": {agent, `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"part","role":"worker","workflow":"idle"}]}`,
			persistence.TaskStatusWaitingForChildren, func(t *testing.T, h *resumed1418, e *Executor) {
				children, err := h.tasks.GetChildren(context.Background(), "t1")
				require.NoError(t, err)
				require.Len(t, children, 1)
				h.waits(t, e, children[0].ID, persistence.TaskStatusPending)
				_, err = e.Resume(children[0].ID)
				require.NoError(t, err)
			}},
	} {
		for start, restarted := range map[string]bool{"after a restart": true, "without one": false} {
			for budget, attempts := range map[string]int{"last attempt": 1, "one attempt left": 2} {
				t.Run(way+", "+start+", "+budget, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					h := newResumed1418(t, c.work, c.output, attempts, restarted)
					h.wf["wf1"].Entrypoint = "work"
					if !restarted {
						_, err := h.execs.TransitionStatusConditional(ctx, "exec_a",
							[]persistence.ExecutionStatus{persistence.ExecutionStatusRunning}, persistence.ExecutionStatusCancelled)
						require.NoError(t, err)
					}
					// Something waits for the job, as a mission does.
					now := time.Now().UTC()
					require.NoError(t, h.tasks.Create(ctx, &persistence.Task{ID: "above", ProjectID: "p1", Status: persistence.TaskStatusWaitingForChildren,
						Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
					job, above := h.task(t), "above"
					job.ParentTaskID = &above
					require.NoError(t, h.tasks.Update(ctx, job))
					told := &recordingNotifier{}
					h.opts = []Option{WithCompletionNotifier(told)}
					works := make(chan struct{})
					paused := c.parks == persistence.TaskStatusPaused
					if paused {
						h.rt.waitGate, h.rt.waitEntered = make(chan struct{}), works
					}
					e := h.executor(t)
					require.NoError(t, e.Recover(ctx))
					h.schedule(t, e)
					if paused {
						<-works
						_, err := e.Pause("t1")
						require.NoError(t, err)
					}
					h.waits(t, e, "t1", c.parks)
					require.Equal(t, 1, h.task(t).Attempt)
					h.rt.mu.Lock()
					h.rt.waitGate = nil
					h.rt.mu.Unlock()
					before := h.rt.StartCalls()
					h.output(failed)
					hold := 700 * time.Millisecond
					e.holdRetry("t1", time.Now().Add(hold), "test", "the test says so")
					begin := time.Now()
					c.back(t, h, e)

					h.waits(t, e, "t1", persistence.TaskStatusFailed)
					assert.Equal(t, attempts, h.task(t).Attempt)
					assert.Equal(t, before+attempts, h.rt.StartCalls(), "one failing step for each attempt")
					if attempts > 1 {
						assert.GreaterOrEqual(t, time.Since(begin), hold, "the retry did not wait")
					}
					require.Eventually(t, func() bool {
						parent, err := h.tasks.Get(ctx, "above")
						return err == nil && parent.Status != persistence.TaskStatusWaitingForChildren
					}, 30*time.Second, 5*time.Millisecond, "what waits for the job does not learn of its end")
					var ends []notifyCall
					for _, call := range told.snapshot() {
						if call.taskID == "t1" {
							ends = append(ends, call)
						}
					}
					if assert.Len(t, ends, 1, "people are told once") {
						assert.False(t, ends[0].success)
					}
				})
			}
		}
	}
}

// A task that was stranded by an earlier version is found at the start. One that
// waits is left alone.
func TestResumedFailure1427_AStrandedTaskIsFoundAtTheStart(t *testing.T) {
	for name, c := range map[string]struct {
		status persistence.TaskStatus
		exec   persistence.ExecutionStatus
		want   persistence.TaskStatus
	}{
		"failed after an approval":     {persistence.TaskStatusPending, persistence.ExecutionStatusFailed, persistence.TaskStatusCompleted},
		"stopped before the release":   {persistence.TaskStatusRunning, persistence.ExecutionStatusFailed, persistence.TaskStatusCompleted},
		"waits for an approval":        {persistence.TaskStatusPending, persistence.ExecutionStatusPaused, persistence.TaskStatusPending},
		"paused between two attempts":  {persistence.TaskStatusPaused, persistence.ExecutionStatusFailed, persistence.TaskStatusPaused},
		"its work was already written": {persistence.TaskStatusPending, persistence.ExecutionStatusCompleted, persistence.TaskStatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h := newResumed1418(t, registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "last"},
				`{"status":"COMPLETED","message":"done"}`, 3, false)
			require.NoError(t, h.tasks.UpdateStatus(ctx, "t1", c.status))
			require.NoError(t, h.execs.UpdateStatus(ctx, "exec_a", c.exec))
			e := h.executor(t)
			require.NoError(t, e.Recover(ctx))
			h.schedule(t, e)
			if c.want == c.status {
				time.Sleep(300 * time.Millisecond)
			}
			h.waits(t, e, "t1", c.want)
			attempt := 1
			if c.want == persistence.TaskStatusCompleted {
				attempt = 2
			}
			assert.Equal(t, attempt, h.task(t).Attempt)
		})
	}
}
