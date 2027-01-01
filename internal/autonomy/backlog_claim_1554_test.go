package autonomy

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1554: the tick created the task and marked the item afterwards. A
// daemon killed between the two, or a file it could not write, left the item
// open, and it was started again when the duplicate window had passed. The mark
// comes first now, with the id the task will have.

func backlogProject1554(t *testing.T) (*registry.Registry, *registry.Project) {
	t.Helper()
	reg := registryWithProject(t, "p1", `autonomy:
  enabled: true
  mode: "backlog"
  pollInterval: "1h"
`)
	return reg, reg.GetProject("p1")
}

func readFile1554(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func TestBacklogItemIsMarkedBeforeItsTaskExists_1554(t *testing.T) {
	reg, project := backlogProject1554(t)
	m, repo, _, abs := seedBacklogTick(t, reg, "- [ ] add the report\n")
	var atCreate, id string
	repo.createF = func(_ context.Context, task *persistence.Task) error {
		id, atCreate = task.ID, readFile1554(t, abs)
		return nil
	}
	require.NoError(t, m.tickBacklog(context.Background(), project, time.Now()))
	require.NotEmpty(t, id, "no task was created")
	want := "- [~] add the report (task: " + id + ")\n"
	assert.Equal(t, want, atCreate, "a kill at this moment must find the item marked")
	assert.Equal(t, want, readFile1554(t, abs))
}

func TestBacklogItemThatCannotBeMarkedStartsNothing_1554(t *testing.T) {
	reg, project := backlogProject1554(t)
	for name, spoil := range map[string]func(t *testing.T, abs string){
		"the file cannot be read or written": func(t *testing.T, abs string) {
			require.NoError(t, os.Remove(abs))
			require.NoError(t, os.Mkdir(abs, 0o755))
		},
		"a person changed the line meanwhile": func(t *testing.T, abs string) {
			require.NoError(t, os.WriteFile(abs, []byte("- [ ] add another report\n"), 0o644))
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, repo, evals, abs := seedBacklogTick(t, reg, "- [ ] add the report\n")
			m.taskRepo = &spoilingRepo1554{mockTaskRepo: repo, spoil: func() { spoil(t, abs) }}
			_ = m.tickBacklog(context.Background(), project, time.Now())
			assert.Empty(t, repo.createdTasks(), "a task was started for an item that carries no mark")
			assert.NotEmpty(t, evals.snapshot(), "the tick must say why it started nothing")
		})
	}
}

func TestBacklogItemAfterAFailedCreate_1554(t *testing.T) {
	reg, project := backlogProject1554(t)
	t.Run("no task: the item is open again", func(t *testing.T) {
		m, repo, _, abs := seedBacklogTick(t, reg, "- [ ] add the report\n")
		repo.createF = func(context.Context, *persistence.Task) error { return errors.New("db is away") }
		require.Error(t, m.tickBacklog(context.Background(), project, time.Now()))
		assert.Equal(t, "- [ ] add the report\n", readFile1554(t, abs))
	})
	// The answer to the insert can be lost after the row was written.
	t.Run("the task exists: the item keeps its mark", func(t *testing.T) {
		m, repo, _, abs := seedBacklogTick(t, reg, "- [ ] add the report\n")
		var id string
		repo.createF = func(_ context.Context, task *persistence.Task) error {
			id = task.ID
			repo.tasks = append(repo.tasks, task)
			return errors.New("connection lost")
		}
		require.Error(t, m.tickBacklog(context.Background(), project, time.Now()))
		assert.Equal(t, "- [~] add the report (task: "+id+")\n", readFile1554(t, abs))
	})
}

// spoilingRepo1554 changes the file between the read of the item and its mark.
type spoilingRepo1554 struct {
	*mockTaskRepo
	spoil func()
}

func (r *spoilingRepo1554) List(ctx context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
	r.spoil()
	return r.mockTaskRepo.List(ctx, f)
}
