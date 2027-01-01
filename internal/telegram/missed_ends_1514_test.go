package telegram

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/taskcancel"
)

// At a start only an end that is recent and older than the start is told, and
// what was told or is too old is not told again (GitHub #1514). The kill on a
// real daemon is TestKilledWhileATaskEndGoesOut.
func TestTellMissedEnds_1514(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	start := time.Now()
	reason := "the disk is full"
	tasks := map[string]*persistence.Task{
		"task_done":      {Status: persistence.TaskStatusCompleted, UpdatedAt: start.Add(-time.Second)},
		"task_closed":    {Status: persistence.TaskStatusClosed, UpdatedAt: start.Add(-time.Hour)},
		"task_failed":    {Status: persistence.TaskStatusFailed, LastError: &reason, UpdatedAt: start.Add(-time.Minute)},
		"task_running":   {Status: persistence.TaskStatusRunning, UpdatedAt: start.Add(-time.Minute)},
		"task_just_now":  {Status: persistence.TaskStatusCompleted, UpdatedAt: start.Add(time.Second)},
		"task_last_july": {Status: persistence.TaskStatusClosed, UpdatedAt: start.Add(-150 * 24 * time.Hour)},
	}
	watchers := &memWatcherRepo{byTask: map[string]map[int64]struct{}{}}
	for id, task := range tasks {
		task.ID, task.ProjectID = id, "p1"
		_ = watchers.Watch(context.Background(), id, 111)
	}
	_ = watchers.Watch(context.Background(), "task_deleted", 111)
	bot.watcherRepo = watchers
	bot.taskRepo = &mocks.MockTaskRepository{
		GetFunc:  func(_ context.Context, id string) (*persistence.Task, error) { return tasks[id], nil },
		ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
	}
	bot.mu.Lock()
	bot.verbosity[111] = "full"
	bot.mu.Unlock()

	bot.tellMissedEnds(context.Background(), start, map[string]bool{})

	var all strings.Builder
	for _, c := range *calls {
		all.WriteString(c.Body)
	}
	for _, want := range []string{"task_done", "task_closed", "task_failed", reason, taskcancel.ClosedNotice, "before it could tell you"} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("not told: %q", want)
		}
	}
	for _, wantNot := range []string{"task_running", "task_just_now", "task_last_july"} {
		if strings.Contains(all.String(), wantNot) {
			t.Errorf("told although it must not be: %s", wantNot)
		}
	}
	// Closed while it waited: it must not read as completed.
	for _, c := range *calls {
		if strings.Contains(c.Body, "task_closed") && strings.Contains(c.Body, "ompleted") {
			t.Errorf("a closed task is told as completed: %s", c.Body)
		}
	}
	left, _ := watchers.WatchedTasks(context.Background())
	if want := []string{"task_deleted", "task_just_now", "task_running"}; !slices.Equal(left, want) {
		t.Errorf("still watched: %v, want %v", left, want)
	}
}
