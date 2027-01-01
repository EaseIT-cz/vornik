package service

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/reminders"
	"vornik.io/vornik/internal/storage"
)

type idleReminders1258 struct {
	persistence.ReminderRepository
	asked chan struct{}
}

func (idleReminders1258) LeaseDue(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	return nil, nil
}
func (idleReminders1258) ReclaimStuckFiring(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	return nil, nil
}
func (r idleReminders1258) ListAwaitingEnded(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	select {
	case r.asked <- struct{}{}:
	default:
	}
	return nil, nil
}

type noTasks1258 struct{ persistence.TaskRepository }
type noExecutions1258 struct {
	persistence.ExecutionRepository
}

// GitHub #1258: the daemon's own wiring runs the check for reminders whose
// task ended without a notice; without it the runner skips the check.
func TestRemindersSubsystem1258_ChecksForEndedTasks(t *testing.T) {
	repo := idleReminders1258{asked: make(chan struct{}, 1)}
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{},
		repos: &storage.Repositories{Reminders: repo, Tasks: noTasks1258{}, Executions: noExecutions1258{}}}
	c.Config.Database.Driver = "postgres"
	s := &RemindersSubsystem{logger: zerolog.Nop(),
		runner: reminders.New(reminders.Config{Repo: repo, Logger: zerolog.Nop(), TickInterval: time.Millisecond})}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxContainerKey{}, c))
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repo.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("the heartbeat never looked for reminders whose task ended")
	}
}
