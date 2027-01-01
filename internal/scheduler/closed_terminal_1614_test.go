package scheduler

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"vornik.io/vornik/internal/persistence"
)

// Issue #1614: an interrupted dispatch of a task that was closed meanwhile has
// nothing to release. A closed row holds no lease, so the release matched no
// row and the log named an error where there was none.
func TestReleaseExecutorLease_InterruptedSkipsClosed(t *testing.T) {
	repo := NewMockTaskRepository()
	task := w2LeasedTask("t1")
	task.Status = persistence.TaskStatusClosed
	repo.AddTask(task)
	s := New(repo, &Config{LeaseDurationSeconds: 30})
	s.runningCount = 1

	err := s.releaseExecutorLease(task, dispatchInterrupted, "shutdown")
	require.NoError(t, err)
	assert.Equal(t, 0, s.runningCount)
	repo.mu.Lock()
	defer repo.mu.Unlock()
	assert.Equal(t, persistence.TaskStatusClosed, repo.tasks["t1"].Status)
	assert.Equal(t, 0, repo.releaseLeaseCalls, "closed interrupted task must not be re-released")
}
