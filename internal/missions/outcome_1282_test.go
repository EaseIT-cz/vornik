package missions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"

	"github.com/stretchr/testify/require"
)

// unreadableTasks fails the read that only the end message needs.
type unreadableTasks struct{ persistence.TaskRepository }

func (unreadableTasks) Get(context.Context, string) (*persistence.Task, error) {
	return nil, errors.New("database is locked")
}

// #1282: a mission read a completion on a recovery end as a complete one,
// because only the end's message says what is missing.
func TestOutcomeSaysHowACompletedTaskEnded1282(t *testing.T) {
	const missing = "The review finished without its readability report."
	const secret = "AKIA" + "QWERTYUIOPASDFGH" // made up, in the form the scrubber knows
	w := newWorld(t)
	readable := w.svc.Tasks
	for i, tc := range []struct {
		name       string
		task       persistence.TaskStatus
		run        persistence.ExecutionStatus
		message    string
		unreadable bool
		wantCount  int // how often the end's message is in the outcome
	}{
		{"completed on a recovery end", persistence.TaskStatusCompleted, persistence.ExecutionStatusCompleted, "partial work", false, 1},
		{"closed afterwards", persistence.TaskStatusClosed, persistence.ExecutionStatusCompleted, "partial work", false, 1},
		{"the result repeats the end's message", persistence.TaskStatusCompleted, persistence.ExecutionStatusCompleted, missing + " " + secret, false, 1},
		{"the task runs again", persistence.TaskStatusRunning, persistence.ExecutionStatusCompleted, "partial work", false, 0},
		{"the run failed", persistence.TaskStatusCompleted, persistence.ExecutionStatusFailed, "partial work", false, 0},
		{"the task cannot be read", persistence.TaskStatusCompleted, persistence.ExecutionStatusCompleted, "partial work", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, step := fmt.Sprintf("task-1282-%d", i), "checkpoint"
			require.NoError(t, w.tasks.Create(w.ctx, &persistence.Task{ID: id, ProjectID: "proj-1", Status: tc.task}))
			require.NoError(t, sqlite.NewExecutionRepository(w.db.DB).Create(w.ctx, &persistence.Execution{
				ID: "exec-" + id, TaskID: id, Status: tc.run, CurrentStepID: &step,
				Result: []byte(fmt.Sprintf(`{"message":%q}`, tc.message)),
				WorkflowSnapshot: []byte(fmt.Sprintf(`{"terminals":{"checkpoint":{"status":"COMPLETED","recovery":true,"message":%q}}}`,
					missing+" "+secret)),
			}))
			w.svc.Tasks = readable
			if tc.unreadable {
				w.svc.Tasks = unreadableTasks{readable}
			}
			defer func() { w.svc.Tasks = readable }()

			got, err := (&turn{s: w.svc, m: &persistence.Mission{ProjectID: "proj-1"}}).outcome(w.ctx, id)
			require.NoError(t, err)
			require.Equal(t, tc.wantCount, strings.Count(got, missing), "outcome: %s", got)
			if !strings.HasPrefix(tc.message, missing) {
				require.Contains(t, got, tc.message, "the result message stays")
			}
			require.NotContains(t, got, secret)
		})
	}
}

// The world's tasks answer an unknown id as the real store does; only
// unreadableTasks fails.
func TestWorldTasksMissContract(t *testing.T) {
	w := newWorld(t)
	repotest.AssertMiss(t, "TaskRepository.Get", func() (*persistence.Task, error) {
		return w.tasks.Get(w.ctx, "no-such-task")
	})
}
