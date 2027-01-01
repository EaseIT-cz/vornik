package autonomy

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1553: the failure circuit never closed. No task ran, so the tasks it
// is judged on never changed, and an outage of a few hours stopped a project
// for good. Found at: review.

var noon1553 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// row1553 is an autonomous task that ran for a minute up to its end.
func row1553(id string, status persistence.TaskStatus, created, ended time.Time) *persistence.Task {
	task := &persistence.Task{ID: id, ProjectID: "p1", CreationSource: persistence.TaskCreationSourceAutonomous, Status: status,
		CreatedAt: created, UpdatedAt: ended, Payload: []byte(`{"taskType":"feature","context":{"prompt":"x"}}`)}
	if status == persistence.TaskStatusFailed {
		task.FailedAt = &ended
		task.UpdatedAt = ended.Add(100 * time.Hour) // written again later: says nothing about the end
	}
	return task
}

// outage1553 is ten hourly failures, the last at noon.
func outage1553() []*persistence.Task {
	var tasks []*persistence.Task
	for i := range 10 {
		end := noon1553.Add(-time.Duration(i) * time.Hour)
		tasks = append(tasks, row1553(fmt.Sprintf("f%d", i), persistence.TaskStatusFailed, end.Add(-time.Minute), end))
	}
	return tasks
}

func TestCircuit1553_ATrialAfterTheWaitClosesOrKeepsIt(t *testing.T) {
	hourly := &registry.Project{ID: "p1", Autonomy: registry.ProjectAutonomy{PollInterval: "1h"}}
	daily := &registry.Project{ID: "p1", Autonomy: registry.ProjectAutonomy{PollInterval: "24h"}}
	trial := noon1553.Add(7 * time.Hour)
	for _, tc := range []struct {
		name    string
		project *registry.Project
		more    []*persistence.Task
		at      time.Time
		open    bool
		reason  string
	}{
		{"right after the failures", hourly, nil, noon1553.Add(time.Minute), true, "one trial task may start after 2026-12-20 18:00 UTC"},
		{"just before the wait ends", hourly, nil, noon1553.Add(6*time.Hour - time.Second), true, "after 2026-12-20 18:00 UTC"},
		{"after the wait", hourly, nil, noon1553.Add(6 * time.Hour), false, ""},
		{"a slow project waits two intervals", daily, nil, noon1553.Add(47 * time.Hour), true, "after 2026-12-22 12:00 UTC"},
		{"a slow project after two intervals", daily, nil, noon1553.Add(48 * time.Hour), false, ""},
		{"one trial at a time", hourly, []*persistence.Task{row1553("t", persistence.TaskStatusRunning, trial, trial)}, trial.Add(time.Hour), true, "when task t (RUNNING) has ended"},
		{"a trial that failed", hourly, []*persistence.Task{row1553("t", persistence.TaskStatusFailed, trial, trial.Add(time.Minute))}, trial.Add(time.Hour), true, "after 2026-12-21 01:01 UTC"},
		{"the next trial", hourly, []*persistence.Task{row1553("t", persistence.TaskStatusFailed, trial, trial.Add(time.Minute))}, trial.Add(6*time.Hour + time.Minute), false, ""},
		{"a trial that completed", hourly, []*persistence.Task{row1553("t", persistence.TaskStatusCompleted, trial, trial.Add(time.Minute))}, trial.Add(2 * time.Minute), false, ""},
		{"one failure after a good trial", hourly, []*persistence.Task{
			row1553("t", persistence.TaskStatusCompleted, trial, trial.Add(time.Minute)),
			row1553("u", persistence.TaskStatusFailed, trial.Add(time.Hour), trial.Add(2*time.Hour)),
		}, trial.Add(3 * time.Hour), false, ""},
		{"a success that is no trial", hourly, []*persistence.Task{row1553("t", persistence.TaskStatusCompleted, noon1553.Add(-30*time.Minute), noon1553.Add(time.Hour))}, noon1553.Add(2 * time.Hour), true, "10 failed, 0 cancelled with a cause, 1 completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, open := CircuitOpen(tc.project, append(tc.more, outage1553()...), tc.at)
			require.Equal(t, tc.open, open, reason)
			require.Contains(t, reason, tc.reason)
		})
	}
}

// Another outage after a good trial opens it again, and that is a new opening.
func TestCircuit1553_SinceIsTheFailureThatOpenedIt(t *testing.T) {
	// The newest eight open it, and so do the older ones: it is open since the
	// eighth failure.
	_, since, open := autonomyCircuitOpen(nil, outage1553(), noon1553.Add(time.Minute))
	require.True(t, open)
	require.Equal(t, noon1553.Add(-2*time.Hour), since)
}

// The rows of a real database: a person retries a failed task and it completes.
// It counts as completed, and its end is now, although it is the oldest.
func TestCircuit1553_ARetriedTaskCountsAsItEnded(t *testing.T) {
	ctx := context.Background()
	repo := sqlite.NewTaskRepository(sqlitetest.Memory(t).DB)
	for _, task := range outage1553()[:8] {
		require.NoError(t, repo.Create(ctx, &persistence.Task{ID: task.ID, ProjectID: "p1", CreationSource: task.CreationSource,
			Status: persistence.TaskStatusRunning, MaxAttempts: 1, CreatedAt: task.CreatedAt, UpdatedAt: task.CreatedAt}))
		require.NoError(t, repo.UpdateStatus(ctx, task.ID, persistence.TaskStatusFailed))
	}
	read := func() (string, bool) {
		project := "p1"
		tasks, err := repo.List(ctx, persistence.TaskFilter{ProjectID: &project, PageSize: 50})
		require.NoError(t, err)
		return CircuitOpen(nil, tasks, time.Now())
	}
	reason, open := read()
	require.True(t, open)
	require.Contains(t, reason, "8 failed, 0 cancelled with a cause, 0 completed")

	require.NoError(t, repo.UpdateStatus(ctx, "f7", persistence.TaskStatusQueued))
	require.NoError(t, repo.UpdateStatus(ctx, "f7", persistence.TaskStatusCompleted))
	project := "p1"
	tasks, err := repo.List(ctx, persistence.TaskFilter{ProjectID: &project, PageSize: 50})
	require.NoError(t, err)
	for _, task := range tasks {
		if task.ID == "f7" {
			require.WithinDuration(t, time.Now(), summarizeAutonomyTask(task).endedAt, time.Minute)
		}
	}
	reason, open = read()
	require.True(t, open)
	require.Contains(t, reason, "7 failed, 0 cancelled with a cause, 1 completed")
}

// Through the path of a tick: refused, one warning for the opening however many
// ticks meet it, then a trial task, and no second one beside it.
func TestCircuit1553_ATickWarnsOnceAndThenStartsOneTrial(t *testing.T) {
	ctx := context.Background()
	tasks := outage1553()
	move := func(d time.Duration) {
		for _, task := range tasks {
			end := task.FailedAt.Add(d)
			task.CreatedAt, task.FailedAt = task.CreatedAt.Add(d), &end
		}
	}
	move(time.Since(noon1553) - time.Minute) // the last failure was a minute ago
	repo, evals := &mockTaskRepo{tasks: tasks}, &listingEvalRepo{}
	var log bytes.Buffer
	m := New(nil, &registry.Registry{}, repo, nil, WithEvaluationRepository(evals), WithLogger(zerolog.New(&log)))
	project := &registry.Project{ID: "p1"}
	tick := func(prompt string) {
		require.NoError(t, m.createTaskErr(ctx, project, fmt.Sprintf(`{"prompt":%q,"type":"feature"}`, prompt), time.Now()))
	}
	warnings := func() int {
		n := 0
		for _, line := range strings.Split(log.String(), "\n") {
			if strings.Contains(line, `"level":"warn"`) && strings.Contains(line, "too many tasks failed") {
				n++
			}
		}
		return n
	}

	tick("water the garden")
	tick("water the garden")
	require.Len(t, repo.createdTasks(), 10)
	require.Equal(t, 1, warnings(), log.String())
	require.Len(t, evals.rows, 2)
	require.Equal(t, persistence.AutonomyOutcomeCircuitOpen, evals.rows[1].Outcome)
	require.Contains(t, evals.rows[1].Reason, "one trial task may start after")

	move(-6 * time.Hour)
	tick("water the garden")
	require.Len(t, repo.createdTasks(), 11, "the trial")
	tick("sweep the yard")
	require.Len(t, repo.createdTasks(), 11, "a second task beside the trial")
}
