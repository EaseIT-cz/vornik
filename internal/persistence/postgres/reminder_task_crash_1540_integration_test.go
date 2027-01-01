//go:build integration

package postgres_test // reminders imports this package

// GitHub #1540, scheduled-reminders design §16: a reminder that starts a task
// was lost when the daemon stopped, or was killed, at the moment it was due. A
// one-shot one expired and a repeating one skipped the occurrence, although no
// task had been made. Found at: review. As in reminder_crash_1354: the real
// heartbeat over the real table, and a crash is a write that never happens.

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/reminders"
)

// creator1540 makes one task per key, as the task creator does, and runs
// before at the start of each call.
type creator1540 struct {
	tasks  map[string]string
	before func()
}

func (c *creator1540) CreateScheduledTask(ctx context.Context, p reminders.ScheduledTaskParams) (string, error) {
	if c.before != nil {
		c.before()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.tasks[p.IdempotencyKey] == "" {
		c.tasks[p.IdempotencyKey] = persistence.GenerateID("task")
	}
	return c.tasks[p.IdempotencyKey], nil
}

type repo1540 struct {
	*repo1354
	spawnLost bool // the write after the task's creation does not happen
}

func (r *repo1540) MarkTaskSpawned(ctx context.Context, id, taskID string, next *time.Time) error {
	if r.spawnLost {
		return errDead1354
	}
	return r.ReminderRepository.MarkTaskSpawned(ctx, id, taskID, next)
}

func TestReminderTaskCrash_1540(t *testing.T) {
	db := postgres.NewIntegrationDB(t)
	bg := context.Background()
	start := func(t *testing.T, cron string) (*repo1540, *creator1540) {
		repo := &repo1540{repo1354: &repo1354{ReminderRepository: postgres.NewReminderRepository(db), db: db}}
		rem := &persistence.Reminder{OperatorID: "op-1540", Channel: "telegram", ChannelRef: "1", Content: "x", ProjectID: "p",
			Kind: persistence.ReminderKindTask, FireAt: time.Now().Add(-time.Minute), CronExpr: cron}
		if err := repo.Insert(bg, rem); err != nil {
			t.Fatal(err)
		}
		repo.id = rem.ID
		t.Cleanup(func() { _, _ = db.ExecContext(bg, `DELETE FROM dispatcher_reminders WHERE id = $1`, rem.ID) })
		return repo, &creator1540{tasks: map[string]string{}}
	}
	runner := func(repo *repo1540, c *creator1540) *reminders.Runner {
		return reminders.New(reminders.Config{Repo: repo, Creator: c, Logger: zerolog.Nop(), TickInterval: time.Millisecond})
	}
	get := func(t *testing.T, repo *repo1540) *persistence.Reminder {
		rem, err := repo.Get(bg, repo.id)
		if err != nil {
			t.Fatal(err)
		}
		return rem
	}
	// restarted runs a new heartbeat until the sweep has dealt with the row.
	restarted := func(t *testing.T, repo *repo1540, c *creator1540) *persistence.Reminder {
		ctx, cancel := context.WithCancel(bg)
		stopped := make(chan struct{})
		go func() { defer close(stopped); runner(repo, c).Run(ctx) }()
		for get(t, repo).Status == persistence.ReminderStatusFiring {
			time.Sleep(time.Millisecond)
		}
		cancel()
		<-stopped
		return get(t, repo)
	}
	oneTask := func(t *testing.T, rem *persistence.Reminder, c *creator1540) {
		t.Helper()
		if rem.Status != persistence.ReminderStatusAwaitingTask || rem.LastTaskID == "" || len(c.tasks) != 1 {
			t.Fatalf("status %s, task %q, error %q, %d tasks made; want one task and a reminder that waits for it",
				rem.Status, rem.LastTaskID, rem.LastError, len(c.tasks))
		}
	}
	firing := func(t *testing.T, repo *repo1540, set string) {
		if _, err := db.ExecContext(bg, `UPDATE dispatcher_reminders SET status = 'firing', fired_at = NOW()`+set+` WHERE id = $1`, repo.id); err != nil {
			t.Fatal(err)
		}
	}

	for name, cron := range map[string]string{"once": "", "repeating": "0 7 * * *"} {
		t.Run(name+", stopped before the task is made", func(t *testing.T) {
			repo, c := start(t, cron)
			ctx, stop := context.WithCancel(bg)
			c.before = stop
			runner(repo, c).Run(ctx)
			c.before = nil
			oneTask(t, restarted(t, repo, c), c)
		})
		t.Run(name+", stopped when the task was just made", func(t *testing.T) {
			repo, c := start(t, cron)
			ctx, stop := context.WithCancel(bg)
			defer stop()
			made := &stopAfter1540{creator1540: c, stop: stop}
			reminders.New(reminders.Config{Repo: repo, Creator: made, Logger: zerolog.Nop()}).Run(ctx)
			oneTask(t, get(t, repo), c)
		})
		t.Run(name+", killed before the task is made", func(t *testing.T) {
			repo, c := start(t, cron)
			firing(t, repo, "")
			oneTask(t, restarted(t, repo, c), c)
		})
		t.Run(name+", killed after the task is made", func(t *testing.T) {
			repo, c := start(t, cron)
			repo.spawnLost = true
			ctx, stop := context.WithCancel(bg)
			c.before = nil
			made := &stopAfter1540{creator1540: c, stop: stop}
			reminders.New(reminders.Config{Repo: repo, Creator: made, Logger: zerolog.Nop()}).Run(ctx)
			repo.spawnLost = false
			oneTask(t, restarted(t, repo, c), c)
		})
		t.Run(name+", killed while the result goes out", func(t *testing.T) {
			// The task ran. Another one would be work done twice.
			repo, c := start(t, cron)
			firing(t, repo, ", last_task_id = 'task_done'")
			if rem := restarted(t, repo, c); len(c.tasks) != 0 || rem.LastTaskID != "task_done" {
				t.Fatalf("%d tasks made, last task %q", len(c.tasks), rem.LastTaskID)
			}
		})
	}
}

// stopAfter1540 asks the daemon to stop once the task exists.
type stopAfter1540 struct {
	*creator1540
	stop func()
}

func (c *stopAfter1540) CreateScheduledTask(ctx context.Context, p reminders.ScheduledTaskParams) (string, error) {
	defer c.stop()
	return c.creator1540.CreateScheduledTask(ctx, p)
}
