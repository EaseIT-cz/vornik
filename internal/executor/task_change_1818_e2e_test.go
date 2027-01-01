package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1818: what the chat's adjust_task promises. A change stored while a
// step runs is in the input of the next step's container, and not in the one
// that runs; the run row names the step that the promise is made from.
func TestTaskChange1818_TheNextStepReadsIt(t *testing.T) {
	const taskID, change = "t-1818", "also check flights from Vienna"
	e, rt, _, er := twoStepExecutor(t, taskID, persistence.TaskStatusRunning)
	hints := sqlite.NewExecutionHintRepository(sqlitetest.Memory(t).DB)
	e.hintRepo = hints
	var inputs, at []string
	rt.onStart = func(cfg *runtime.ContainerConfig) {
		raw, err := os.ReadFile(filepath.Join(cfg.InputDir, "task.json"))
		require.NoError(t, err)
		inputs = append(inputs, string(raw))
		run, err := er.GetByTaskID(context.Background(), taskID)
		require.NoError(t, err)
		step := ""
		if run.CurrentStepID != nil {
			step = *run.CurrentStepID
		}
		at = append(at, step)
		if len(inputs) == 1 {
			require.NoError(t, hints.Insert(context.Background(), &persistence.ExecutionHint{ID: "h1", TaskID: taskID, Content: change, CreatedBy: "telegram"}))
		}
	}
	require.NoError(t, e.Execute(taskID))
	waitIdle(t, e, taskID)

	require.Len(t, inputs, 2)
	require.NotContains(t, inputs[0], change)
	require.Contains(t, inputs[1], change)
	require.Contains(t, []string{"", "curate"}, at[0], "empty is the entrypoint")
	require.Equal(t, "recommend", at[1])
	left, err := hints.ListPendingForTask(context.Background(), taskID)
	require.NoError(t, err)
	require.Empty(t, left)
}

// A step that resumes after its sub-tasks runs no model. It used to take the
// change with it, so the promise "the next step gets it" was lost in silence.
func TestTaskChange1818_AResumedStepLeavesItToTheNext(t *testing.T) {
	const taskID, change = "t-1818", "also check flights from Vienna"
	e, rt, tr, _ := twoStepExecutor(t, taskID, persistence.TaskStatusRunning)
	wf := e.workflows.(*MockWorkflowResolver).workflows["wf1"]
	wf.ResumeAfterChildren = true
	parent := taskID
	tr.AddTask(&persistence.Task{ID: "c1", ProjectID: "p1", ParentTaskID: &parent, Status: persistence.TaskStatusCompleted})
	hints := sqlite.NewExecutionHintRepository(sqlitetest.Memory(t).DB)
	e.hintRepo = hints
	require.NoError(t, hints.Insert(t.Context(), &persistence.ExecutionHint{ID: "h1", TaskID: taskID, Content: change}))
	var inputs []string
	rt.onStart = func(cfg *runtime.ContainerConfig) {
		raw, err := os.ReadFile(filepath.Join(cfg.InputDir, "task.json"))
		require.NoError(t, err)
		inputs = append(inputs, string(raw))
	}
	require.NoError(t, e.Execute(taskID))
	waitIdle(t, e, taskID)
	require.Len(t, inputs, 1, "only the second step runs a model")
	require.Contains(t, inputs[0], change)
}
