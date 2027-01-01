package executor

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/scheduler"
	"vornik.io/vornik/internal/taskanswer"
)

// GitHub #1418 (05-scheduler, amendment 2026-12-25). A run that a restart
// resumed and that then stopped to wait was read as a failed attempt: its task
// ran again from the first step, or FAILED on the last attempt. Found by review;
// these tests run the real Recover, executor and scheduler over SQLite.

// leaseFirst1418 holds the resumed run's RUNNING mark until the scheduler has
// leased the task, or never when wait is nil.
type leaseFirst1418 struct {
	*sqlite.TaskRepository
	wait chan struct{}
	once sync.Once
}

func (r *leaseFirst1418) LeaseTask(ctx context.Context, opts persistence.LeaseOptions) (*persistence.Task, error) {
	task, err := r.TaskRepository.LeaseTask(ctx, opts)
	if task != nil && r.wait != nil {
		r.once.Do(func() { close(r.wait) })
	}
	return task, err
}

func (r *leaseFirst1418) TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error) {
	if to == persistence.TaskStatusRunning && r.wait != nil {
		<-r.wait
	}
	return r.TaskRepository.TransitionConditional(ctx, id, from, to, opts)
}

// answers1418 answers the task's first question while it is being sent, and
// goes on when the scheduler has leased the task again.
type answers1418 struct {
	t     *testing.T
	h     *resumed1418
	calls atomic.Int32
}

func (a *answers1418) NotifySteeringRequired(ctx context.Context, task *persistence.Task, _ string) {
	if a.calls.Add(1) > 1 {
		return
	}
	ok, err := taskanswer.Resume(ctx, a.h.tasks, task.ID)
	assert.NoError(a.t, err)
	assert.True(a.t, ok)
	assert.Eventually(a.t, func() bool { return a.h.task(a.t).Status == persistence.TaskStatusLeased }, 30*time.Second, time.Millisecond)
}

type resumed1418 struct {
	tasks *leaseFirst1418
	execs *sqlite.ExecutionRepository
	rt    *MockRuntime
	msgs  persistence.TaskMessageRepository
	opts  []Option
	wf    map[string]*registry.Workflow
}

// executor starts a daemon's executor over the database.
func (h *resumed1418) executor(t *testing.T) *Executor {
	e := NewWithOptions(h.rt, h.execs, &stubArtifactRepo{}, h.tasks, nil,
		append([]Option{WithConversationalLifecycle(h.msgs, nil, h.tasks)}, h.opts...)...)
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "worker", Model: "m1", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: h.wf,
	})
	t.Cleanup(func() { _ = e.Stop(context.Background()) })
	return e
}

func (h *resumed1418) schedule(t *testing.T, e *Executor) {
	s := scheduler.NewWithOptions(h.tasks, &scheduler.Config{PollInterval: 25 * time.Millisecond, LeaseDurationSeconds: 60},
		scheduler.WithExecutor(e), scheduler.WithExecutionRepository(h.execs))
	require.NoError(t, s.Start())
	t.Cleanup(func() { _ = s.Stop() })
}

func (h *resumed1418) task(t *testing.T) *persistence.Task {
	task, err := h.tasks.Get(context.Background(), "t1")
	require.NoError(t, err)
	return task
}

func (h *resumed1418) executions(t *testing.T) []*persistence.Execution {
	id := "t1"
	list, err := h.execs.List(context.Background(), persistence.ExecutionFilter{TaskID: &id})
	require.NoError(t, err)
	return list
}

// newResumed1418 leaves the task as a killed daemon does: its execution RUNNING
// at the step "work", after "first".
func newResumed1418(t *testing.T, work registry.WorkflowStep, output string, attempts int, leased bool) *resumed1418 {
	ctx := context.Background()
	db := sqlitetest.File(t, "resumed1418.db")
	h := &resumed1418{tasks: &leaseFirst1418{TaskRepository: sqlite.NewTaskRepository(db.DB)},
		execs: sqlite.NewExecutionRepository(db.DB), msgs: sqlite.NewTaskMessageRepository(db.DB), rt: NewMockRuntime()}
	h.rt.outputJSON = output
	step := registry.WorkflowStep{Type: "agent", Role: "worker"}
	first, last := step, step
	first.OnSuccess, last.OnSuccess = "work", "done"
	h.wf = map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "first",
		Steps: map[string]registry.WorkflowStep{"first": first, "work": work, "last": last,
			"ask": {Type: "approval", OnSuccess: "last"}},
		Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}},
		// A subtask that never starts.
		"idle": {ID: "idle", Entrypoint: "ask", Steps: map[string]registry.WorkflowStep{"ask": {Type: "approval", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}}
	now := time.Now().UTC()
	task := &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusQueued, Attempt: 1, MaxAttempts: attempts,
		Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now}
	require.NoError(t, h.tasks.Create(ctx, task))
	if leased {
		lease, by, until := "old-lease", "old-daemon", now.Add(time.Minute)
		task.Status, task.LeaseID, task.LeasedBy, task.LeasedAt, task.LeaseExpiresAt = persistence.TaskStatusRunning, &lease, &by, &now, &until
		require.NoError(t, h.tasks.Update(ctx, task))
	}
	require.NoError(t, h.execs.Create(ctx, &persistence.Execution{ID: "exec_a", TaskID: "t1", ProjectID: "p1", WorkflowID: "wf1",
		WorkflowRevision: "v1", Status: persistence.ExecutionStatusRunning}))
	require.NoError(t, h.execs.SaveStateSnapshot(ctx, "exec_a", []byte(`{"currentStepId":"work","completedSteps":["first"]}`), "work", []string{"first"}))
	return h
}

func TestResumedWait1418_ATaskThatWaitsAfterARestartKeepsWaiting(t *testing.T) {
	agent := registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "ask"}
	plan := registry.WorkflowStep{Type: "plan", Role: "worker", OnSuccess: "last"}
	const done = `{"status":"COMPLETED","message":"done"}`
	for name, c := range map[string]struct {
		work   registry.WorkflowStep
		output string
		want   persistence.TaskStatus
	}{
		"approval": {agent, done, persistence.TaskStatusPending},
		"subtasks": {agent, `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"part","role":"worker","workflow":"idle"}]}`,
			persistence.TaskStatusWaitingForChildren},
		"question": {plan, `{"outcome":"checkpoint","checkpoint":{"kind":"decision","question":"Which one?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}}`,
			persistence.TaskStatusAwaitingInput},
		"outside event": {plan, `{"outcome":"external_wait","external_wait":{"expected_by":"2099-01-01T00:00:00Z","reason":"vendor reply"}}`,
			persistence.TaskStatusAwaitingExternal},
		"operator's pause": {agent, done, persistence.TaskStatusPaused},
	} {
		for order, seed := range map[string]struct{ leased, leaseFirst bool }{
			"with its lease": {leased: true}, "queued": {}, "queued and leased first": {leaseFirst: true},
		} {
			for budget, attempts := range map[string]int{"last attempt": 1, "attempts left": 3} {
				t.Run(name+", "+order+", "+budget, func(t *testing.T) {
					t.Parallel()
					h := newResumed1418(t, c.work, c.output, attempts, seed.leased)
					if seed.leaseFirst {
						h.tasks.wait = make(chan struct{})
					}
					paused := c.want == persistence.TaskStatusPaused
					works := make(chan struct{})
					if paused {
						h.rt.waitGate, h.rt.stopReleasesWaitGate, h.rt.waitEntered = make(chan struct{}), true, works
					}
					e := h.executor(t)
					require.NoError(t, e.Recover(context.Background()))
					h.schedule(t, e)
					if paused {
						<-works
						_, err := e.Pause("t1")
						require.NoError(t, err)
					}
					require.Eventually(t, func() bool { return h.task(t).Status == c.want && !e.IsExecuting("t1") },
						30*time.Second, time.Millisecond, "the task does not wait")
					time.Sleep(300 * time.Millisecond) // the scheduler polls all the while
					got := h.task(t)
					assert.Equal(t, c.want, got.Status, "last error %s", strDeref(got.LastError))
					assert.Equal(t, 1, got.Attempt)
					assert.Equal(t, 1, h.rt.StartCalls(), "no step runs while the task waits")
					assert.Len(t, h.executions(t), 1)
					if name != "approval" {
						return
					}
					_, err := e.Resume("t1")
					require.NoError(t, err)
					require.Eventually(t, func() bool { return h.task(t).Status == persistence.TaskStatusCompleted }, 30*time.Second, time.Millisecond)
					assert.Equal(t, 2, h.rt.StartCalls(), "only the step behind the approval is left")
				})
			}
		}
	}
}

// The answer comes while the question is sent, and the scheduler has the task
// again when the run that asked ends. That is no failed attempt.
func TestResumedWait1418_AnEarlyAnswerSpendsNoAttempt(t *testing.T) {
	h := newResumed1418(t, registry.WorkflowStep{Type: "plan", Role: "worker", OnSuccess: "last"},
		`{"outcome":"checkpoint","checkpoint":{"kind":"decision","question":"Which one?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}}`, 1, true)
	h.wf["wf1"].Entrypoint = "work"
	answer := &answers1418{t: t, h: h}
	h.opts = []Option{WithSteeringNotifier(answer)}
	e := h.executor(t)
	require.NoError(t, e.Recover(context.Background()))
	h.schedule(t, e)
	require.Eventually(t, func() bool { return answer.calls.Load() == 2 && !e.IsExecuting("t1") }, 30*time.Second, time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	got := h.task(t)
	assert.Equal(t, persistence.TaskStatusAwaitingInput, got.Status, "last error %s", strDeref(got.LastError))
	assert.Equal(t, 1, got.Attempt)
	assert.Len(t, h.executions(t), 2, "the run that asked, and the one that has the answer")
}

// A second restart, before the resumed step has ended. The run can end before or
// after the shutdown has written its pause.
func TestResumedWait1418_ASecondRestartSpendsNoAttempt(t *testing.T) {
	for budget, attempts := range map[string]int{"last attempt": 1, "attempts left": 3} {
		for order, endsFirst := range map[string]bool{"paused first": false, "the run ends first": true} {
			t.Run(order+", "+budget, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				h := newResumed1418(t, registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "last"},
					`{"status":"COMPLETED","message":"done"}`, attempts, true)
				works, gate := make(chan struct{}), make(chan struct{})
				h.rt.waitGate, h.rt.waitEntered = gate, works
				e := h.executor(t)
				if endsFirst {
					e.testHookAfterShutdownSnapshot = func() {
						h.rt.mu.Lock()
						h.rt.waitErr = errors.New("the container was stopped")
						h.rt.mu.Unlock()
						close(gate)
						require.Eventually(t, func() bool { return !e.IsExecuting("t1") }, 30*time.Second, time.Millisecond)
					}
				}
				require.NoError(t, e.Recover(ctx))
				<-works
				require.NoError(t, e.Shutdown(ctx))
				h.rt.mu.Lock()
				h.rt.waitErr = nil
				h.rt.waitGate = nil // the step's container runs to its end this time
				h.rt.mu.Unlock()

				e = h.executor(t)
				require.NoError(t, e.Recover(ctx))
				h.schedule(t, e)
				require.Eventually(t, func() bool {
					s := h.task(t).Status
					return s == persistence.TaskStatusCompleted || s == persistence.TaskStatusFailed
				}, 30*time.Second, time.Millisecond)
				got := h.task(t)
				assert.Equal(t, persistence.TaskStatusCompleted, got.Status, "last error %s", strDeref(got.LastError))
				assert.Equal(t, 1, got.Attempt)
				assert.LessOrEqual(t, h.rt.StartCalls(), 3, "the interrupted step again at most, then the last one")
				assert.Len(t, h.executions(t), 1)
			})
		}
	}
}

// The control: a resumed run that fails does spend its attempt, also when its
// task was QUEUED at the start.
func TestResumedWait1418_AFailedRunIsStillRetried(t *testing.T) {
	for name, seed := range map[string]struct{ leased, leaseFirst bool }{
		"with its lease": {leased: true}, "queued": {}, "queued and leased first": {leaseFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newResumed1418(t, registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "last"}, `{"status":"FAILED","message":"no"}`, 2, seed.leased)
			if seed.leaseFirst {
				h.tasks.wait = make(chan struct{})
			}
			e := h.executor(t)
			require.NoError(t, e.Recover(context.Background()))
			h.schedule(t, e)
			require.Eventually(t, func() bool { return h.task(t).Status == persistence.TaskStatusFailed }, 30*time.Second, time.Millisecond)
			assert.Equal(t, 2, h.task(t).Attempt)
			assert.Len(t, h.executions(t), 2)
		})
	}
}
