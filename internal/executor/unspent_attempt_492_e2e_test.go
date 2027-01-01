package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/executor/agenthealth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/scheduler"
)

// GitHub #492 (permanent-failure design §8.8.5). Found at review (the
// 2026-10-21 operator decisions, reviews 76b0 and 95bd); observable at
// executor-e2e. A retry the open circuit fast-rejected spent an attempt
// although its call never reached a model, so a task on its last attempt
// ended FAILED on a reject. The real executor and scheduler over SQLite, the
// container runtime mocked: three tasks on their last attempt meet an open
// circuit; none spends its attempt, and once the circuit admits calls each
// runs exactly one container and completes.
func TestHeldRetries492_RejectedAttemptsKeepTheirBudget(t *testing.T) {
	ctx := context.Background()
	const cooldown = 30 * time.Second
	ids := []string{"task_492_a", "task_492_b", "task_492_c"}
	clock, tasks, execs, rt, sched := newHeld492Rig(t, cooldown, ids, nil)

	// Each task's only attempt is rejected by the open circuit. Before the
	// fix that ended it FAILED; it must be QUEUED, held, attempt unchanged.
	// Each task is recorded once it has been seen QUEUED after an attempt;
	// all three at once is not required. A held task can be leased for a
	// moment and put back (the transient LEASED below), so under load a
	// snapshot with none of three mid-lease can take longer than the bound:
	// the 2026-12-04 local gate failed here with every attempt finished.
	// The strict re-read after waitTicks checks the steady state.
	seen := map[string]bool{}
	// assert, not require: on a timeout the states are printed below before
	// the test stops (GitHub #1011, phase 1 failed under load 2026-12-04).
	firstDone := assert.Eventually(t, func() bool {
		for _, id := range ids {
			// Executions first, then the status (requeuedAfterAnAttempt,
			// GitHub #1210): the other order can mark a task seen while its
			// first attempt is still running, and seen, the map above, is
			// never unset afterwards.
			n := countExecutions(t, execs, id)
			got, err := tasks.Get(ctx, id)
			require.NoError(t, err)
			if got.Status == persistence.TaskStatusFailed {
				return true // fail fast below with the reason
			}
			if n >= 1 && got.Status == persistence.TaskStatusQueued {
				seen[id] = true
			}
		}
		return len(seen) == len(ids)
		// 60 s, as the hold wait below: under the 2026-11-18 release gate (a
		// bench and lint runs alongside) 10 s ran out with the attempts still
		// in flight; alone the test takes about 0.35 s.
	}, 60*time.Second, 2*time.Millisecond, "the first attempts never finished")
	if !firstDone {
		logTaskStates1011(t, tasks, execs, ids, seen)
		t.FailNow()
	}
	// A poll whose exclusion list was read before a task's hold was taken can
	// lease that task and put it straight back QUEUED (scheduler leaseNext,
	// permanent-failure design §8.8 D3): a transient LEASED, by design. Wait
	// two full scheduler ticks so any such poll has finished before the
	// strict re-read (GitHub #725, shape 1).
	waitTicks(t, sched, 2)
	for _, id := range ids {
		got, err := tasks.Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, persistence.TaskStatusQueued, got.Status,
			"%s: a reject that reached no model spent its only attempt: %s", id, strDeref(got.LastError))
		assert.Equal(t, 1, got.Attempt, "%s: the attempt must not be spent by a reject", id)
	}
	assert.Equal(t, 0, rt.StartCalls(), "the open circuit admits no container")

	// The circuit admits calls again; let it through as often as the
	// half-open probe and its follow-ups need, a cooldown at a time. Advance
	// until every task is done rather than a fixed number of times: a task
	// re-held behind a half-open probe waits for the next advance, and how
	// many it needs depends on scheduling under load (GitHub #725). Bounded
	// by a wall-clock deadline, not an advance count.
	deadline := time.Now().Add(60 * time.Second)
	for !allTerminal(t, tasks, ids) {
		if !time.Now().Before(deadline) {
			// GitHub #1011: say which case this is, load or a stall.
			logTaskStates1011(t, tasks, execs, ids, nil)
			t.Fatal("the held tasks never ran after the circuit could admit them")
		}
		clock.Advance(cooldown + time.Second)
		waitTicks(t, sched, 3)
	}
	for _, id := range ids {
		got, err := tasks.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, persistence.TaskStatusCompleted, got.Status, "%s: %s", id, strDeref(got.LastError))
		assert.Equal(t, 1, got.Attempt, fmt.Sprintf("%s: no reject may spend the only attempt", id))
	}
	assert.Equal(t, len(ids), rt.StartCalls(), "each task ran exactly one container; the rejects ran none")
}

// newHeld492Rig is the #492 executor-e2e rig: the real executor and
// scheduler over SQLite, the container runtime mocked, model m1's circuit
// open, and one QUEUED task on its last attempt per id. wrap, when given,
// wraps the repository the scheduler (only) writes through: the seam that
// makes a scheduler write fail on cue (GitHub #1055).
func newHeld492Rig(t *testing.T, cooldown time.Duration, ids []string,
	wrap func(*sqlite.TaskRepository) scheduler.TaskRepository,
) (*stepClock, *sqlite.TaskRepository, *sqlite.ExecutionRepository, *MockRuntime, *scheduler.Scheduler) {
	t.Helper()
	ctx := context.Background()
	clock := &stepClock{t: time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)}

	reg := agenthealth.NewRegistry(agenthealth.Config{
		Health:  chat.HealthConfig{Window: time.Minute, MinSamples: 3, FailureRate: 0.5, OpenCooldown: cooldown},
		Enabled: true,
		Now:     clock.Now,
	})
	for i := 0; i < 3; i++ {
		reg.Record("m1", false, errors.New("PROVIDER_ERROR: upstream provider returned an error"))
	}
	permitted, _, _ := reg.Gate("m1")
	require.False(t, permitted, "setup: the model's circuit must be open")

	db := sqlitetest.File(t, "unspent492.db")
	tasks := sqlite.NewTaskRepository(db.DB)
	execs := sqlite.NewExecutionRepository(db.DB)

	rt := NewMockRuntime()
	rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
	// Warnings go to t.Log, so a failure names its path: the put-back
	// warning, or its absence (GitHub #1055).
	testLog := zerolog.New(zerolog.NewTestWriter(t)).Level(zerolog.WarnLevel)
	e := NewWithOptions(rt, execs, &stubArtifactRepo{}, tasks, nil, WithAgentHealth(reg), WithLogger(testLog))
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "worker", Model: "m1", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"wf1": {
			ID: "wf1", Entrypoint: "work",
			Steps:     map[string]registry.WorkflowStep{"work": {Type: "agent", Role: "worker", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}},
		}},
	})
	t.Cleanup(func() { _ = e.Stop(context.Background()) })

	now := time.Now().UTC()
	for _, id := range ids {
		require.NoError(t, tasks.Create(ctx, &persistence.Task{
			ID: id, ProjectID: "p1", Status: persistence.TaskStatusQueued, Attempt: 1, MaxAttempts: 1,
			Payload: []byte(`{"context":{"prompt":"do the thing"}}`), CreatedAt: now, UpdatedAt: now,
		}))
	}

	var schedRepo scheduler.TaskRepository = tasks
	if wrap != nil {
		schedRepo = wrap(tasks)
	}
	sched := scheduler.NewWithOptions(schedRepo, &scheduler.Config{
		PollInterval: 5 * time.Millisecond, LeaseDurationSeconds: 60,
	}, scheduler.WithExecutor(e), scheduler.WithExecutionRepository(execs), scheduler.WithClock(clock.Now), scheduler.WithLogger(testLog))
	require.NoError(t, sched.Start())
	t.Cleanup(func() { _ = sched.Stop() })
	return clock, tasks, execs, rt, sched
}

// busyReleaseRepo is the scheduler's repository with one seam: the first
// `fails` releases of failTaskID to QUEUED return SQLite's busy error, the
// write error the batch-16 gate's load produced (GitHub #1055).
type busyReleaseRepo struct {
	*sqlite.TaskRepository
	failTaskID string
	fails      int

	mu     sync.Mutex
	failed int
}

func (r *busyReleaseRepo) ReleaseLease(ctx context.Context, taskID, leaseID string, st persistence.TaskStatus, opts persistence.ReleaseOptions) error {
	r.mu.Lock()
	fail := taskID == r.failTaskID && st == persistence.TaskStatusQueued && r.failed < r.fails
	if fail {
		r.failed++
	}
	r.mu.Unlock()
	if fail {
		return errors.New("database is locked (5) (SQLITE_BUSY)")
	}
	return r.TaskRepository.ReleaseLease(ctx, taskID, leaseID, st, opts)
}

// GitHub #1055, lead 2. Found at executor-e2e: batch 16's make test
// (2026-12-07, under load) left task_492_a LEASED for the whole 60 s lease,
// attempt 1, one execution, its error the bare MODEL_UNHEALTHY text. That
// text is what the executor's handleFailure writes; the "step work:" prefix
// b and c had is added only by the scheduler's release of the failed attempt
// (taskFailed, via nonTerminalDetail). So a's release never landed: one write
// error there left the lease in place, logged nowhere, until lease recovery.
// The seam fails that release once, deterministically; the task must be back
// QUEUED, prefixed, attempt unspent, well inside the lease.
func TestHeldRetries492_FailedAttemptReleaseRetried_1055(t *testing.T) {
	ctx := context.Background()
	ids := []string{"task_492_a"}
	busy := &busyReleaseRepo{failTaskID: "task_492_a", fails: 1}
	_, tasks, execs, rt, _ := newHeld492Rig(t, 30*time.Second, ids, func(r *sqlite.TaskRepository) scheduler.TaskRepository {
		busy.TaskRepository = r
		return busy
	})

	// 40 s against a 60 s lease: without the retry only lease recovery could
	// requeue the task, and not before the lease ends. It was 10 s until a busy
	// CI machine needed 5.6 s for the run alone (GitHub #1517).
	released := assert.Eventually(t, func() bool {
		return requeuedAfterAnAttempt(
			func() int { return countExecutions(t, execs, "task_492_a") },
			func() persistence.TaskStatus {
				got, err := tasks.Get(ctx, "task_492_a")
				require.NoError(t, err)
				return got.Status
			})
	}, 40*time.Second, 2*time.Millisecond, "the failed attempt's release never landed")
	if !released {
		logTaskStates1011(t, tasks, execs, ids, nil)
		t.FailNow()
	}
	got, err := tasks.Get(ctx, "task_492_a")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(strDeref(got.LastError), "step work: MODEL_UNHEALTHY"),
		"the stored error is the scheduler release's, not handleFailure's: %q", strDeref(got.LastError))
	assert.Equal(t, 1, got.Attempt, "the reject must not spend the only attempt")
	busy.mu.Lock()
	assert.Equal(t, 1, busy.failed, "the seam must have failed the release once")
	busy.mu.Unlock()
	assert.Equal(t, 0, rt.StartCalls(), "the open circuit admits no container")
}

// requeuedAfterAnAttempt reports a task back in QUEUED after at least one
// execution. It reads the executions BEFORE the status (GitHub #1210): a task
// is created QUEUED, so reading the status first could see that initial
// QUEUED, and the count, read later, the execution the attempt then created:
// "requeued" while the task was still LEASED. Read in this order, a QUEUED
// status is a write after the lease (the lease precedes the execution row,
// 04-queue-manager §6): in the 1055 test, within 10 s of a 60 s lease, only
// the failed attempt's release.
func requeuedAfterAnAttempt(executions func() int, status func() persistence.TaskStatus) bool {
	if executions() < 1 {
		return false
	}
	return status() == persistence.TaskStatusQueued
}

func allTerminal(t *testing.T, tasks *sqlite.TaskRepository, ids []string) bool {
	t.Helper()
	for _, id := range ids {
		got, err := tasks.Get(context.Background(), id)
		require.NoError(t, err)
		if got.Status != persistence.TaskStatusCompleted && got.Status != persistence.TaskStatusFailed {
			return false
		}
	}
	return true
}

// logTaskStates1011 prints what each task was left in when a wait timed out,
// so a failure says whether load stretched the run or a task stalled (GitHub
// #1011). seen, when given, marks the tasks phase 1 already counted.
func logTaskStates1011(t *testing.T, tasks *sqlite.TaskRepository, execs *sqlite.ExecutionRepository, ids []string, seen map[string]bool) {
	t.Helper()
	for _, id := range ids {
		got, err := tasks.Get(context.Background(), id)
		if err != nil {
			t.Logf("%s: unreadable: %v", id, err)
			continue
		}
		t.Logf("%s: status %s, attempt %d, executions %d, seen %v, last error %q",
			id, got.Status, got.Attempt, countExecutions(t, execs, id), seen[id], strDeref(got.LastError))
	}
}
