package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// endNotices1520 is a daemon's notifier over a real database and a Slack
// thread. A second call with the same database is the next daemon.
func endNotices1520(db *sqlite.DB, ch *captureChannel) *endNotices {
	store := persistence.NewTaskEndNotices(db.DB)
	chat := notifierFor(ch, map[string]*persistence.ChatAuditEntry{
		"turn-1": {ID: "turn-1", ChatID: "slack:C1|1.1", UserID: "slack:U1"},
	})
	chat.ends = store
	return &endNotices{
		tellers: []executor.CompletionNotifier{chat},
		store:   store, tasks: sqlite.NewTaskRepository(db.DB),
		told: map[string]bool{}, log: zerolog.Nop(),
	}
}

func runningTask1520(t *testing.T, db *sqlite.DB) *sqlite.TaskRepository {
	t.Helper()
	turn := "turn-1"
	tasks := sqlite.NewTaskRepository(db.DB)
	if err := tasks.Create(context.Background(), &persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusRunning, ChatTurnID: &turn}); err != nil {
		t.Fatal(err)
	}
	return tasks
}

// GitHub #1520. The watchdog, the scheduler and the check for a changed
// workflow fail a task with a write to its row and tell nobody. The person who
// asked on Slack never heard that the job had died.
func TestEndNotices1520_ATaskTheWatchdogFailedIsTold(t *testing.T) {
	ctx, db, ch := context.Background(), sqlitetest.File(t, "ends.db"), &captureChannel{name: "slack"}
	tasks := runningTask1520(t, db)
	why, class := "no progress for 30 minutes", persistence.TaskFailureClassStuckExecution
	if ok, err := tasks.TransitionConditional(ctx, "t1", []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusFailed, persistence.TransitionOpts{LastError: &why, LastErrorClass: &class}); err != nil || !ok {
		t.Fatalf("fail the task: %v, %v", ok, err)
	}
	n := endNotices1520(db, ch)

	n.tellMissed(ctx, time.Now().Add(time.Minute))
	if got := ch.snapshot(); len(got) != 0 {
		t.Fatalf("an end of a minute ago can have its notice on the way; sent %d", len(got))
	}
	n.tellMissed(ctx, time.Now().Add(6*time.Minute))
	got := ch.snapshot()
	if len(got) != 1 {
		t.Fatalf("sent %d messages, want 1", len(got))
	}
	for _, want := range []string{"did not finish", "t1", "*Error:*"} {
		if !strings.Contains(got[0].Text, want) {
			t.Errorf("the notice lacks %q: %s", want, got[0].Text)
		}
	}
	// Neither this daemon nor the next one says it again.
	n.tellMissed(ctx, time.Now().Add(9*time.Minute))
	endNotices1520(db, ch).tellMissed(ctx, time.Now().Add(9*time.Minute))
	if got := ch.snapshot(); len(got) != 1 {
		t.Fatalf("sent %d messages in all, want 1", len(got))
	}
}

func TestEndNotices1520_AnEndThatWasToldIsNotRepeated(t *testing.T) {
	ctx, db, ch := context.Background(), sqlitetest.File(t, "ends.db"), &captureChannel{name: "slack"}
	tasks := runningTask1520(t, db)
	if err := tasks.UpdateStatus(ctx, "t1", persistence.TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	task, err := tasks.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	endNotices1520(db, ch).NotifyTaskCompleted(ctx, task, true, "done")
	endNotices1520(db, ch).tellMissed(ctx, time.Now().Add(time.Hour)) // the next daemon
	if got := ch.snapshot(); len(got) != 1 {
		t.Fatalf("sent %d messages, want 1", len(got))
	}
}

func TestEndNotices1520_AnOldEndIsNoNews(t *testing.T) {
	ctx, db, ch := context.Background(), sqlitetest.File(t, "ends.db"), &captureChannel{name: "slack"}
	tasks := runningTask1520(t, db)
	if err := tasks.UpdateStatus(ctx, "t1", persistence.TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	n := endNotices1520(db, ch)
	n.tellMissed(ctx, time.Now().Add(25*time.Hour))
	if ids, err := n.store.Untold(ctx); err != nil || len(ids) != 0 || len(ch.snapshot()) != 0 {
		t.Fatalf("untold %v (%v), sent %d; want none and none", ids, err, len(ch.snapshot()))
	}
}

// A chat that cannot be reached is tried once, not every three minutes.
func TestEndNotices1520_AFailedSendIsNotRepeated(t *testing.T) {
	ctx, db, ch := context.Background(), sqlitetest.File(t, "ends.db"), &captureChannel{name: "slack", err: errors.New("no route")}
	if err := runningTask1520(t, db).UpdateStatus(ctx, "t1", persistence.TaskStatusFailed); err != nil {
		t.Fatal(err)
	}
	n := endNotices1520(db, ch)
	n.tellMissed(ctx, time.Now().Add(6*time.Minute))
	ch.mu.Lock()
	ch.err = nil
	ch.mu.Unlock()
	n.tellMissed(ctx, time.Now().Add(9*time.Minute))
	if got := ch.snapshot(); len(got) != 0 {
		t.Fatalf("sent %d messages, want none", len(got))
	}
}

// A retry that ends within ten minutes of the first end was taken for the
// executor's second call about the first one, and nobody heard of it.
func TestEndNotices1520_AQuickRetryIsToldToo(t *testing.T) {
	ctx, db, ch := context.Background(), sqlitetest.File(t, "ends.db"), &captureChannel{name: "slack"}
	tasks, n := runningTask1520(t, db), endNotices1520(db, ch)
	end := func(s persistence.TaskStatus) *persistence.Task {
		t.Helper()
		if err := tasks.UpdateStatus(ctx, "t1", s); err != nil {
			t.Fatal(err)
		}
		task, err := tasks.Get(ctx, "t1")
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	first := end(persistence.TaskStatusFailed)
	n.NotifyTaskCompleted(ctx, first, false, "no")
	n.NotifyTaskCompleted(ctx, first, false, "no") // the executor's second call
	if got := len(ch.snapshot()); got != 1 {
		t.Fatalf("sent %d messages for one end, want 1", got)
	}
	time.Sleep(5 * time.Millisecond)
	if ok, err := tasks.RequeueTerminalTask(ctx, "t1", 1, 3); err != nil || !ok {
		t.Fatalf("retry: %v, %v", ok, err)
	}
	n.NotifyTaskCompleted(ctx, end(persistence.TaskStatusCompleted), true, "done")
	if got := len(ch.snapshot()); got != 2 {
		t.Fatalf("sent %d messages in all, want the retry's end too", got)
	}
}
