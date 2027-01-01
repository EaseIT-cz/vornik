//go:build integration

package integration_test

// GitHub #1258: a recurring task reminder left awaiting_task only when its
// task's end notice came. None comes when the watchdog fails the run, or when
// the daemon stops between the end of the task and the notice, so the reminder
// never fired again and nothing was logged. The heartbeat now releases it.
// Task-kind reminders exist on Postgres only.

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/reminders"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/watchdog"
)

// ownReminders1258 hides the rows other tests left in the shared database, so
// the heartbeat under test touches only this test's.
type ownReminders1258 struct {
	persistence.ReminderRepository
	ids []string
}

func (r *ownReminders1258) LeaseDue(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	return nil, nil
}
func (r *ownReminders1258) ReclaimStuckFiring(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	return nil, nil
}
func (r *ownReminders1258) ListAwaitingEnded(ctx context.Context, before time.Time, _ int) ([]*persistence.Reminder, error) {
	rows, err := r.ReminderRepository.ListAwaitingEnded(ctx, before, 1_000_000)
	return slices.DeleteFunc(rows, func(x *persistence.Reminder) bool { return !slices.Contains(r.ids, x.ID) }), err
}

// ownExecutions1258 does the same for the watchdog's scan.
type ownExecutions1258 struct {
	*postgres.ExecutionRepository
	id string
}

func (r ownExecutions1258) List(ctx context.Context, f persistence.ExecutionFilter) ([]*persistence.Execution, error) {
	ex, err := r.Get(ctx, r.id)
	if err != nil || ex.Status != persistence.ExecutionStatusRunning {
		return nil, err
	}
	return []*persistence.Execution{ex}, nil
}
func (r ownExecutions1258) SupersedeOrphanPausedExecutions(context.Context) (int64, error) {
	return 0, nil
}

type syncBuffer1258 struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer1258) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer1258) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fixture1258 struct {
	t     *testing.T
	tasks *postgres.TaskRepository
	execs *postgres.ExecutionRepository
	rems  *ownReminders1258
	ch    *reminderChannel1250
	log   *syncBuffer1258
}

func newFixture1258(t *testing.T) *fixture1258 {
	db := connectDB(t)
	f := &fixture1258{t: t, tasks: postgres.NewTaskRepository(db), execs: postgres.NewExecutionRepository(db),
		rems: &ownReminders1258{ReminderRepository: postgres.NewReminderRepository(db)},
		ch:   &reminderChannel1250{}, log: &syncBuffer1258{}}
	t.Cleanup(func() {
		for _, id := range f.rems.ids {
			_, _ = db.Exec(`DELETE FROM executions WHERE task_id = $1`, "task-"+id)
			_, _ = db.Exec(`DELETE FROM tasks WHERE id = $1`, "task-"+id)
			_, _ = db.Exec(`DELETE FROM dispatcher_reminders WHERE id = $1`, id)
		}
		_ = db.Close()
	})
	return f
}

// waiting makes a daily reminder that waits for task-<id>, which is running.
func (f *fixture1258) waiting(name string, nextSlot time.Time) (id string) {
	f.t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	id = fmt.Sprintf("rem1258-%s-%d", name, now.UnixNano())
	f.rems.ids = append(f.rems.ids, id)
	require.NoError(f.t, f.tasks.Create(ctx, &persistence.Task{ID: "task-" + id, ProjectID: "p1258", Status: persistence.TaskStatusRunning,
		Attempt: 1, MaxAttempts: 1, CreationSource: persistence.TaskCreationSourceScheduled, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(f.t, f.execs.Create(ctx, &persistence.Execution{ID: "exec-" + id, TaskID: "task-" + id, ProjectID: "p1258", WorkflowID: "w",
		Status: persistence.ExecutionStatusRunning, CreatedAt: now, UpdatedAt: now}))
	require.NoError(f.t, f.rems.Insert(ctx, &persistence.Reminder{ID: id, OperatorID: "telegram:1", Channel: "telegram", ChannelRef: "1",
		ProjectID: "p1258", FireAt: now.Add(-time.Minute), Content: "digest " + name, Kind: persistence.ReminderKindTask, CronExpr: "0 7 * * *"}))
	_, err := f.rems.ReminderRepository.LeaseDue(ctx, time.Now(), 1_000_000)
	require.NoError(f.t, err)
	require.NoError(f.t, f.rems.MarkTaskSpawned(ctx, id, "task-"+id, &nextSlot))
	return id
}

// heartbeat runs one node's real reminder loop until the test ends. sweeps
// come every ten ticks; the grace is short but real.
func (f *fixture1258) heartbeat() {
	logger := zerolog.New(f.log)
	n := reminders.NewCompletionNotifier(f.rems, f.ch, nil, logger, time.Now,
		reminders.WithTaskTextScrubber(func(l string) (string, bool) { return l, false }),
		reminders.WithRunReaders(f.tasks, f.execs))
	r := reminders.New(reminders.Config{Repo: f.rems, Resolver: f.ch, Logger: logger, Releaser: n,
		TickInterval: 5 * time.Millisecond, FiringGrace: 200 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	f.t.Cleanup(func() { cancel(); <-done })
}

func (f *fixture1258) released(id string) *persistence.Reminder {
	f.t.Helper()
	var got *persistence.Reminder
	require.Eventually(f.t, func() bool {
		var err error
		got, err = f.rems.Get(context.Background(), id)
		return err == nil && got.Status == persistence.ReminderStatusPending
	}, 20*time.Second, 20*time.Millisecond, "the reminder still waits for a task that ended")
	return got
}

func TestReminder1258_ATaskThatEndedWithoutANoticeReleasesIt(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, f *fixture1258, id string)
		says string
	}{
		{"the watchdog failed it", func(t *testing.T, f *fixture1258, id string) {
			e := executor.NewWithOptions(nil, f.execs, nil, f.tasks, nil)
			t.Cleanup(func() { _ = e.Stop(ctx) })
			cfg := watchdog.DefaultConfig()
			cfg.StuckThreshold = time.Millisecond
			cfg.Interval = 20 * time.Millisecond
			wd := watchdog.New(cfg, ownExecutions1258{f.execs, "exec-" + id}, f.tasks, zerolog.Nop(), nil).WithTaskTeardown(e)
			require.NoError(t, wd.Start())
			defer func() { _ = wd.Stop() }()
			require.Eventually(t, func() bool {
				task, err := f.tasks.Get(ctx, "task-"+id)
				return err == nil && task.Status == persistence.TaskStatusFailed
			}, 20*time.Second, 20*time.Millisecond, "the watchdog did not fail the run")
		}, "The run stopped making progress and was ended"},
		// The daemon stopped after the write and before the notice: the rows
		// say how the task ended, and no process will ever tell.
		{"the daemon stopped after a cancel", func(t *testing.T, f *fixture1258, id string) {
			out, err := taskcancel.Cancel(ctx, f.tasks, nil, "task-"+id, persistence.ClientCancellableTaskStatuses())
			require.NoError(t, err)
			require.True(t, out.Transitioned)
		}, "Task cancelled"},
		{"the daemon stopped after a success", func(t *testing.T, f *fixture1258, id string) {
			require.NoError(t, f.execs.RecordCompletion(ctx, "exec-"+id, []byte(`{"message":"Three new papers."}`)))
			require.NoError(t, f.tasks.UpdateStatus(ctx, "task-"+id, persistence.TaskStatusCompleted))
		}, "Three new papers."},
		{"its task was deleted", func(t *testing.T, f *fixture1258, id string) {
			require.NoError(t, f.tasks.Delete(ctx, "task-"+id))
		}, "no longer exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture1258(t)
			slot := time.Now().UTC().Add(5 * time.Hour).Truncate(time.Second)
			id := f.waiting("x", slot)
			tc.end(t, f, id)
			f.heartbeat()

			got := f.released(id)
			require.True(t, got.FireAt.Equal(slot), "a slot still ahead stays as it was: %s, want %s", got.FireAt, slot)
			require.Contains(t, f.ch.text(), tc.says)
			require.Contains(t, f.ch.text(), "This notice is late")
			require.Eventually(t, func() bool { return strings.Contains(f.log.String(), "the reminder was released") },
				5*time.Second, 10*time.Millisecond, "the release is logged")
		})
	}
}

// Reminders stuck in an existing installation start again after the upgrade:
// one late notice each, on two nodes, and the next fire at the next slot, not
// at once. One cancelled on purpose stays cancelled and says nothing.
func TestReminder1258_StuckBeforeTheUpgrade(t *testing.T) {
	ctx := context.Background()
	f := newFixture1258(t)
	longAgo := time.Now().UTC().Add(-21 * 24 * time.Hour)
	cancelled := f.waiting("cancelled", longAgo)
	running := f.waiting("running", longAgo)
	stuck := []string{f.waiting("a", longAgo), f.waiting("b", longAgo), f.waiting("c", longAgo)}
	require.NoError(t, f.rems.Cancel(ctx, cancelled))
	for _, id := range append([]string{cancelled}, stuck...) {
		require.NoError(t, f.tasks.UpdateStatus(ctx, "task-"+id, persistence.TaskStatusFailed))
	}
	f.heartbeat()
	f.heartbeat()

	for _, id := range stuck {
		require.True(t, f.released(id).FireAt.After(time.Now()), "a missed slot is not fired on release")
	}
	time.Sleep(300 * time.Millisecond) // several more checks on both nodes
	f.ch.mu.Lock()
	sent := slices.Clone(f.ch.sent)
	f.ch.mu.Unlock()
	require.Len(t, sent, len(stuck), "one notice for each stuck reminder: %q", sent)
	got, err := f.rems.Get(ctx, cancelled)
	require.NoError(t, err)
	require.Equal(t, persistence.ReminderStatusCancelled, got.Status)
	got, err = f.rems.Get(ctx, running)
	require.NoError(t, err)
	require.Equal(t, persistence.ReminderStatusAwaitingTask, got.Status, "its task still runs")
}

// retryDuringSend1258 retries another task while the first message is sent.
type retryDuringSend1258 struct {
	*reminderChannel1250
	retry func()
	once  sync.Once
}

func (c *retryDuringSend1258) ResolveChannel(string) conversation.Channel { return c }
func (c *retryDuringSend1258) Send(ctx context.Context, m conversation.ChannelMessage) (string, error) {
	c.once.Do(c.retry)
	return c.reminderChannel1250.Send(ctx, m)
}

// The sweep reads a batch and sends one by one. A task retried after the read
// is running again: its person is not told that it failed, and its reminder
// waits for it, so the next slot does not start a second run. Once before its
// task is read (b), once between that read and the claim (c).
func TestReminder1258_ATaskRetriedDuringTheSweepIsNotReported(t *testing.T) {
	ctx := context.Background()
	f := newFixture1258(t)
	slot := time.Now().Add(time.Hour)
	a, b, c := f.waiting("a", slot), f.waiting("b", slot), f.waiting("c", slot)
	for _, id := range []string{a, b, c} {
		require.NoError(t, f.tasks.UpdateStatus(ctx, "task-"+id, persistence.TaskStatusFailed))
	}
	ch := &retryDuringSend1258{reminderChannel1250: f.ch, retry: func() {
		require.NoError(t, f.tasks.UpdateStatus(ctx, "task-"+b, persistence.TaskStatusRunning))
	}}
	tasks := retryAfterGet1258{f.tasks, "task-" + c}
	repotest.AssertMissRepo(t, "TaskRepository.Get", tasks.Get)
	n := reminders.NewCompletionNotifier(f.rems, ch, nil, zerolog.Nop(), time.Now, reminders.WithRunReaders(tasks, f.execs))
	n.ReleaseEnded(ctx, time.Now().Add(time.Hour), 100)

	require.Len(t, f.ch.sent, 1)
	require.Contains(t, f.ch.sent[0], "digest a")
	for id, want := range map[string]persistence.ReminderStatus{a: persistence.ReminderStatusPending,
		b: persistence.ReminderStatusAwaitingTask, c: persistence.ReminderStatusAwaitingTask} {
		got, err := f.rems.Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, want, got.Status, id)
	}
}

// retryAfterGet1258 retries one task right after it was read; it has failed
// again before the claim, so only the row's time tells the two ends apart.
type retryAfterGet1258 struct {
	*postgres.TaskRepository
	id string
}

func (r retryAfterGet1258) Get(ctx context.Context, id string) (*persistence.Task, error) {
	task, err := r.TaskRepository.Get(ctx, id)
	if err == nil && id == r.id {
		for _, s := range []persistence.TaskStatus{persistence.TaskStatusRunning, persistence.TaskStatusFailed} {
			if err := r.UpdateStatus(ctx, id, s); err != nil {
				return nil, err
			}
		}
	}
	return task, err
}

// A task that ended a moment ago still gets its own notice, and one the
// scheduler queued again has not ended.
func TestReminder1258_TheGraceAndARetry(t *testing.T) {
	ctx := context.Background()
	f := newFixture1258(t)
	id := f.waiting("fresh", time.Now().Add(time.Hour))
	list := func(before time.Time) int {
		rows, err := f.rems.ListAwaitingEnded(ctx, before, 0)
		require.NoError(t, err)
		return len(rows)
	}
	require.NoError(t, f.tasks.UpdateStatus(ctx, "task-"+id, persistence.TaskStatusFailed))
	require.Equal(t, 0, list(time.Now().Add(-10*time.Minute)), "inside the grace")
	require.Equal(t, 1, list(time.Now().Add(10*time.Minute)), "past the grace")
	require.NoError(t, f.tasks.UpdateStatus(ctx, "task-"+id, persistence.TaskStatusQueued))
	require.Equal(t, 0, list(time.Now().Add(10*time.Minute)), "queued again")
}
