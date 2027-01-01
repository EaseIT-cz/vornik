//go:build integration

package integration_test

// GitHub #1250: a scheduled task that was cancelled or closed while it waited
// (or while it was queued) never reported its end. ClaimDelivery is a
// reminder's only way out of awaiting_task, so a recurring one stayed there
// and never fired again. Task-kind reminders exist on Postgres only.

import (
	"context"
	"fmt"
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
	"vornik.io/vornik/internal/reminders"
	"vornik.io/vornik/internal/taskcancel"
)

type reminderChannel1250 struct {
	conversation.Channel
	mu   sync.Mutex
	sent []string
}

func (c *reminderChannel1250) Name() string                               { return "telegram" }
func (c *reminderChannel1250) ResolveChannel(string) conversation.Channel { return c }
func (c *reminderChannel1250) Send(_ context.Context, m conversation.ChannelMessage) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, m.Text)
	return "1", nil
}

func (c *reminderChannel1250) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.sent, "\n")
}

func TestReminder1250_AnEndedTaskReleasesIt(t *testing.T) {
	ctx := context.Background()
	db := connectDB(t)
	t.Cleanup(func() { _ = db.Close() })
	tasks, rems := postgres.NewTaskRepository(db), postgres.NewReminderRepository(db)

	for _, tc := range []struct {
		name  string
		from  persistence.TaskStatus
		close bool
		says  string
	}{
		{"cancelled while it waits", persistence.TaskStatusAwaitingInput, false, "Task cancelled"},
		{"cancelled in the queue", persistence.TaskStatusQueued, false, "Task cancelled"},
		{"closed while it waits", persistence.TaskStatusAwaitingInput, true, "Task closed before it finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := &reminderChannel1250{}
			e := executor.NewWithOptions(nil, postgres.NewExecutionRepository(db), postgres.NewArtifactRepository(db), tasks, nil,
				executor.WithCompletionNotifier(reminders.NewCompletionNotifier(rems, ch, nil, zerolog.Nop(), time.Now,
					reminders.WithTaskTextScrubber(func(l string) (string, bool) { return l, false }))))
			t.Cleanup(func() { _ = e.Stop(ctx) })

			id := fmt.Sprintf("rem1250-%d", time.Now().UnixNano())
			now := time.Now().UTC()
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: id, ProjectID: "sched-" + id, Status: tc.from, Attempt: 1, MaxAttempts: 1,
				CreationSource: persistence.TaskCreationSourceScheduled, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
			rem := &persistence.Reminder{OperatorID: "telegram:1", Channel: "telegram", ChannelRef: "1", ProjectID: "sched-" + id,
				FireAt: now.Add(-time.Minute), Content: "digest", Kind: persistence.ReminderKindTask, CronExpr: "0 7 * * *"}
			require.NoError(t, rems.Insert(ctx, rem))
			t.Cleanup(func() {
				_, _ = db.ExecContext(ctx, `DELETE FROM dispatcher_reminders WHERE id = $1`, rem.ID)
				_, _ = db.ExecContext(ctx, `DELETE FROM tasks WHERE id = $1`, id)
			})
			_, err := rems.LeaseDue(ctx, time.Now(), 1_000_000)
			require.NoError(t, err)
			next := now.Add(24 * time.Hour)
			require.NoError(t, rems.MarkTaskSpawned(ctx, rem.ID, id, &next))

			var ended bool
			if tc.close {
				ended, err = taskcancel.Close(ctx, tasks, e, id, []persistence.TaskStatus{tc.from}, persistence.TransitionOpts{SetClosedAtNow: true})
			} else {
				var out taskcancel.Outcome
				out, err = taskcancel.Cancel(ctx, tasks, e, id, persistence.ClientCancellableTaskStatuses())
				ended = out.Transitioned
			}
			require.NoError(t, err)
			require.True(t, ended)

			require.Eventually(t, func() bool {
				got, err := rems.Get(ctx, rem.ID)
				return err == nil && got.Status == persistence.ReminderStatusPending
			}, 20*time.Second, 20*time.Millisecond, "the reminder still waits for a task that ended")
			require.Contains(t, ch.text(), tc.says)
		})
	}
}
