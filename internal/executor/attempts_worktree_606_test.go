package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #606 (collaborative-steps design §2.2a), with real git and the real
// executor loop: an `attempts` child starts at the fan-out's base commit and
// is discarded, not merged; any other task still merges.

func runOneStepTask(t *testing.T, root, taskID string, payload map[string]any, write func(wt string)) *persistence.Task {
	t.Helper()
	e, rt, _, _, tr := setup()
	e.config.ProjectWorkspacePath = root
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(s6OneStepResolver())
	rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
	rt.mu.Lock()
	rt.onStart = func(c *runtime.ContainerConfig) { write(c.ProjectDir) }
	rt.mu.Unlock()
	t.Cleanup(func() { _ = e.Stop(context.Background()) })
	raw, _ := json.Marshal(payload)
	tr.AddTask(&persistence.Task{ID: taskID, ProjectID: "p1", Status: persistence.TaskStatusLeased,
		Attempt: 1, MaxAttempts: 1, Payload: raw, CreatedAt: time.Now()})
	require.NoError(t, e.Execute(taskID))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)
	got, _ := tr.Get(context.Background(), taskID)
	require.NotNil(t, got)
	return got
}

func TestAttemptChild_StartsAtBaseAndIsNotMerged_606(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	projectDir := filepath.Join(root, "p1")
	commitIn(t, projectDir, "calc.txt", "base\n")
	base := gitIn(t, projectDir, "rev-parse", "HEAD")
	commitIn(t, projectDir, "later.txt", "HEAD moved after the fan-out\n")

	var sawLater bool
	got := runOneStepTask(t, root, "t-attempt", map[string]any{"context": map[string]any{
		"prompt": "fix", noMergeBackKey: true, baseCommitKey: base}}, func(wt string) {
		_, err := os.Stat(filepath.Join(wt, "later.txt"))
		sawLater = err == nil
		require.NoError(t, os.WriteFile(filepath.Join(wt, "new.txt"), []byte("attempt's change\n"), 0o644))
	})
	assert.Equal(t, persistence.TaskStatusCompleted, got.Status, "an attempt child still completes")
	assert.False(t, sawLater, "the attempt's worktree starts at the base commit, not at the moved HEAD")
	_, err := os.Stat(filepath.Join(projectDir, "new.txt"))
	assert.True(t, os.IsNotExist(err), "an attempt's change must not reach the project")
	assert.NotContains(t, gitIn(t, projectDir, "log", "--oneline", "-5"), "t-attempt", "no merge of the attempt")
	_, err = os.Stat(worktreePath(projectDir, "t-attempt"))
	assert.True(t, os.IsNotExist(err), "the attempt's worktree is removed")
	assert.Empty(t, gitIn(t, projectDir, "status", "--porcelain"))
}

func TestOrdinaryChild_StillMerges_606(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	projectDir := filepath.Join(root, "p1")
	commitIn(t, projectDir, "calc.txt", "base\n")
	got := runOneStepTask(t, root, "t-plain", map[string]any{"context": map[string]any{"prompt": "fix"}}, func(wt string) {
		require.NoError(t, os.WriteFile(filepath.Join(wt, "new.txt"), []byte("work\n"), 0o644))
	})
	assert.Equal(t, persistence.TaskStatusCompleted, got.Status)
	_, err := os.Stat(filepath.Join(projectDir, "new.txt"))
	assert.NoError(t, err, "an ordinary task's work merges back as before")
}
