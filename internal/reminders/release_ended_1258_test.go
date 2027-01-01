package reminders

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

type runRows1258 struct {
	task *persistence.Task
	exec *persistence.Execution
}

func (r runRows1258) Get(context.Context, string) (*persistence.Task, error) {
	if r.task == nil {
		return nil, persistence.ErrNotFound
	}
	return r.task, nil
}
func (r runRows1258) GetByTaskID(context.Context, string) (*persistence.Execution, error) {
	if r.exec == nil {
		return nil, persistence.ErrNotFound
	}
	return r.exec, nil
}

// The double answers an absent row as the repositories do.
func TestRunRows1258_Miss(t *testing.T) {
	repotest.AssertMiss(t, "TaskRepository.Get", func() (*persistence.Task, error) { return runRows1258{}.Get(context.Background(), "x") })
	repotest.AssertMiss(t, "ExecutionRepository.GetByTaskID", func() (*persistence.Execution, error) {
		return runRows1258{}.GetByTaskID(context.Background(), "x")
	})
}

// GitHub #1258: what a person reads when the outcome comes from the rows and
// not from the notice. A task somebody closed may have finished before; the
// text does not say that it did not.
func TestReleaseEnded1258_SaysHowTheTaskEnded(t *testing.T) {
	str := func(s string) *string { return &s }
	done := &persistence.Execution{Result: []byte(`{"message":"The report."}`)}
	ended := func(step string) *persistence.Execution {
		return &persistence.Execution{Status: persistence.ExecutionStatusCompleted, Result: done.Result, CurrentStepID: &step,
			WorkflowSnapshot: []byte(`{"ID":"wf","Terminals":{"partial":{"Status":"COMPLETED","Recovery":true,"Message":"One part is missing."},"plain":{"Status":"COMPLETED","Message":"All done."}}}`)}
	}
	partial, plain := ended("partial"), ended("plain")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		rows runRows1258
		want string
	}{
		{"completed", runRows1258{&persistence.Task{Status: persistence.TaskStatusCompleted}, done}, "The report."},
		{"completed at a recovery end (#1268)", runRows1258{&persistence.Task{Status: persistence.TaskStatusCompleted}, partial}, "One part is missing.\n\nThe report."},
		{"completed at an ordinary end (#1268)", runRows1258{&persistence.Task{Status: persistence.TaskStatusCompleted}, plain}, "digest\n\nThe report."},
		{"completed, no run row", runRows1258{&persistence.Task{Status: persistence.TaskStatusCompleted}, nil}, "Task completed successfully"},
		{"closed by the system", runRows1258{&persistence.Task{Status: persistence.TaskStatusClosed, ClosedBy: str(persistence.TaskClosedByGracePeriod)}, done}, "The report."},
		{"closed by a person", runRows1258{&persistence.Task{Status: persistence.TaskStatusClosed, ClosedBy: str("u")}, done}, "About your scheduled update \"digest\": its task was closed."},
		{"failed", runRows1258{&persistence.Task{Status: persistence.TaskStatusFailed, LastError: str("boom")}, nil}, "couldn't complete: boom"},
		{"failed by the watchdog", runRows1258{&persistence.Task{Status: persistence.TaskStatusFailed, LastError: str("watchdog: execution stuck"), LastErrorClass: str(persistence.TaskFailureClassStuckExecution)}, nil}, "couldn't complete: The run stopped making progress and was ended\n"},
		{"failed, no reason", runRows1258{&persistence.Task{Status: persistence.TaskStatusFailed}, nil}, "couldn't complete: Task failed"},
		{"cancelled", runRows1258{&persistence.Task{Status: persistence.TaskStatusCancelled}, nil}, "couldn't complete: Task cancelled"},
		{"cancelled after a failed attempt", runRows1258{&persistence.Task{Status: persistence.TaskStatusCancelled, LastError: str("boom")}, nil}, "Task cancelled; last recorded error: boom"},
		{"deleted", runRows1258{}, "About your scheduled update \"digest\": its task no longer exists."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rem := &persistence.Reminder{ID: "r", Kind: persistence.ReminderKindTask, Channel: "telegram", ChannelRef: "1", Content: "digest",
				CronExpr: "0 7 * * *", FireAt: now.Add(-48 * time.Hour), LastTaskID: "t"}
			repo := newStubRepo()
			repo.awaitingEnded, repo.claim = []*persistence.Reminder{rem}, rem
			ch := &stubChannel{}
			n := NewCompletionNotifier(repo, &stubResolver{channels: map[string]conversation.Channel{"telegram": ch}}, nil, zerolog.Nop(),
				func() time.Time { return now }, WithRunReaders(tc.rows, tc.rows),
				WithTaskTextScrubber(func(l string) (string, bool) { return l, false }))

			n.ReleaseEnded(context.Background(), now, 10)

			require.Len(t, ch.sent, 1)
			require.Contains(t, ch.sent[0], tc.want)
			require.Contains(t, ch.sent[0], "This notice is late")
			require.NotNil(t, repo.finalizedNext, "a slot in the past moves to the next one")
			require.Equal(t, time.Date(2026, 12, 25, 7, 0, 0, 0, time.UTC), repo.finalizedNext.UTC())
		})
	}
}

// An outcome that could not be sent is not counted as a release; the row stays
// firing with its error, and the stuck-firing sweep arms it again.
func TestReleaseEnded1258_AFailedSendIsNotARelease(t *testing.T) {
	rem := &persistence.Reminder{ID: "r", Kind: persistence.ReminderKindTask, Channel: "telegram", CronExpr: "0 7 * * *", LastTaskID: "t"}
	repo := newStubRepo()
	repo.awaitingEnded, repo.claim = []*persistence.Reminder{rem}, rem
	rows := runRows1258{task: &persistence.Task{ID: "t", Status: persistence.TaskStatusFailed}}
	n := NewCompletionNotifier(repo, &stubResolver{channels: map[string]conversation.Channel{"telegram": &stubChannel{err: errors.New("down")}}},
		nil, zerolog.Nop(), time.Now, WithRunReaders(rows, rows))
	before := testutil.ToFloat64(metricAwaitingReleased)
	n.ReleaseEnded(context.Background(), time.Now(), 10)
	require.Equal(t, before, testutil.ToFloat64(metricAwaitingReleased))
	require.Equal(t, "down", repo.errored["r"])
	require.False(t, repo.finalized)
}

type hangingChannel1258 struct{ stubChannel }

func (*hangingChannel1258) Send(ctx context.Context, _ conversation.ChannelMessage) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// A channel that never answers holds the heartbeat for one send's limit, not
// for good; the failure is recorded.
func TestReleaseEnded1258_AHangingChannelIsLeft(t *testing.T) {
	rem := &persistence.Reminder{ID: "r", Kind: persistence.ReminderKindTask, Channel: "telegram", CronExpr: "0 7 * * *", LastTaskID: "t"}
	repo := newStubRepo()
	repo.awaitingEnded, repo.claim = []*persistence.Reminder{rem}, rem
	rows := runRows1258{task: &persistence.Task{ID: "t", Status: persistence.TaskStatusFailed}}
	n := NewCompletionNotifier(repo, &stubResolver{channels: map[string]conversation.Channel{"telegram": &hangingChannel1258{}}},
		nil, zerolog.Nop(), time.Now, WithRunReaders(rows, rows))
	require.Equal(t, time.Minute, n.lateSendTimeout)
	n.lateSendTimeout = 20 * time.Millisecond
	done := make(chan struct{})
	go func() { defer close(done); n.ReleaseEnded(context.Background(), time.Now(), 10) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep hangs with the channel")
	}
	require.Contains(t, repo.errored["r"], "deadline exceeded")
}

// A notice that came by itself keeps the slot stored when the task started.
func TestReleaseEnded1258_AnOrdinaryNoticeKeepsTheSlot(t *testing.T) {
	repo := newStubRepo()
	repo.claim = &persistence.Reminder{ID: "r", Kind: persistence.ReminderKindTask, Channel: "telegram", CronExpr: "0 7 * * *", FireAt: time.Now().Add(-time.Hour)}
	ch := &stubChannel{}
	n := NewCompletionNotifier(repo, &stubResolver{channels: map[string]conversation.Channel{"telegram": ch}}, nil, zerolog.Nop(), time.Now)
	n.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t"}, true, "ok")
	require.True(t, repo.finalized)
	require.Nil(t, repo.finalizedNext)
	require.NotContains(t, ch.sent[0], "late")
}
