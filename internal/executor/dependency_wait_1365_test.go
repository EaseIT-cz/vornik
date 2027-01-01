package executor

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectdeps"
)

// GitHub #1365: which refusals wait. The whole path is tested on the real
// executor and scheduler in internal/missions (TestMissionTask1365_*).
func TestDependencyWait1365_OnlyBeforeAnyWorkAndBounded(t *testing.T) {
	ctx := context.Background()
	missing := fmt.Errorf("step run: %w", &containerNotStartedError{err: fmt.Errorf("project dependencies: %w: go.sum", projectdeps.ErrNotInstalled)})
	otherImage := &containerNotStartedError{err: fmt.Errorf("project dependencies: %w", projectdeps.ErrInstalledForOtherImage)}
	for _, err := range []error{missing, otherImage} {
		assert.Equal(t, persistence.TaskFailureClassDependenciesMissing, ClassifyExecutionFailure(err, err.Error()))
	}

	runs := NewMockExecRepo()
	e := NewWithOptions(NewMockRuntime(), runs, NewMockArtifactRepo(), NewMockTaskRepo(), nil)
	task := &persistence.Task{ID: "t1", Attempt: 1, MaxAttempts: 3}
	assert.True(t, e.waitsForDependencies(ctx, task, &persistence.Execution{}, missing))
	assert.False(t, e.waitsForDependencies(ctx, task, &persistence.Execution{CompletedSteps: []string{"code"}}, missing),
		"after a completed step the task's own work may have changed the lock file, and a new run repeats paid work")
	assert.False(t, e.waitsForDependencies(ctx, task, &persistence.Execution{}, otherImage), "the timer does not replace a tree")

	class := persistence.TaskFailureClassDependenciesMissing
	for i := 0; i < maxDependencyWaits; i++ {
		assert.True(t, e.waitsForDependencies(ctx, task, &persistence.Execution{}, missing), "wait %d", i+1)
		require.NoError(t, runs.Create(ctx, &persistence.Execution{ID: fmt.Sprint("e", i), TaskID: "t1", ErrorCode: &class}))
	}
	assert.False(t, e.waitsForDependencies(ctx, task, &persistence.Execution{}, missing), "the wait is bounded")
}
