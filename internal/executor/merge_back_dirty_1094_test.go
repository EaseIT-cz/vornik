package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1094 (executor design §9.8): when the leftover auto-commit fails, a
// pre-commit hook refusing it, mergeWorktree merged only the committed work,
// the cleanup removed the worktree with the uncommitted work in it, and the
// task ended COMPLETED. Since #606 a decide step's winner reaches the project
// only through that auto-commit.
//
// Found at: review (companion review 007a F7 of #606 batch 36; a user would
// observe it in production as a COMPLETED task whose change never landed).
// Regression test at: executor-e2e TestExecutor_RefusedLeftoverCommitFailsAndPinsTheWork_1094.
// Lower because: production observation is not testable; the executor-e2e test
// drives the real executor loop, real git and a real refusing hook.

func refusingHook(t *testing.T, repo string) {
	t.Helper()
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	require.NoError(t, os.MkdirAll(filepath.Dir(hook), 0o755))
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho refused by policy >&2\nexit 1\n"), 0o755))
}

func TestExecutor_RefusedLeftoverCommitFailsAndPinsTheWork_1094(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	projectDir := filepath.Join(root, "p1")
	wt := worktreePath(projectDir, resumeTaskID)

	h := newResumeHarness(t,
		[]string{`{"status":"COMPLETED","message":"researched"}`, `{"status":"COMPLETED","message":"wrote"}`},
		nil)
	h.e.config.ProjectWorkspacePath = root
	starts := 0
	h.rt.mu.Lock()
	h.rt.onStart = func(_ *runtime.ContainerConfig) {
		starts++
		if starts != 2 {
			return
		}
		// The write step leaves a new file uncommitted (as the decider does),
		// and the project's pre-commit hook refuses every commit.
		_ = os.WriteFile(filepath.Join(wt, "NEW_WORK.md"), []byte("the step's work\n"), 0o644)
		refusingHook(t, projectDir)
	}
	h.rt.mu.Unlock()

	h.run(t)
	execs := h.executions(t)
	require.Len(t, execs, 1)
	require.NotNil(t, execs[0].ErrorCode, "a refused leftover commit must not end the task COMPLETED")
	assert.Equal(t, persistence.TaskFailureClassMergeFailed, *execs[0].ErrorCode)
	listed, err := ListPreservedWork(projectDir)
	require.NoError(t, err)
	require.Len(t, listed, 1, "the uncommitted work must be pinned")
	assert.Equal(t, "the step's work", gitOut(t, projectDir, "git", "show", listed[0].Ref+":NEW_WORK.md"))
	_, statErr := os.Stat(filepath.Join(projectDir, "NEW_WORK.md"))
	assert.True(t, os.IsNotExist(statErr), "the refused work must not reach the default branch")
}

func TestAutoCommitLeftoverChanges_ReportsARefusedCommit_1094(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	repo := seedRepo(t, t.TempDir(), "proj")
	wt, err := createWorktree(ctx, repo, "task_1094_unit", zerolog.Nop())
	require.NoError(t, err)

	require.NoError(t, autoCommitLeftoverChanges(ctx, wt, "task_1094_unit", zerolog.Nop()), "a clean tree is not an error")
	require.NoError(t, os.WriteFile(filepath.Join(wt, "a.txt"), []byte("a\n"), 0o644))
	require.NoError(t, autoCommitLeftoverChanges(ctx, wt, "task_1094_unit", zerolog.Nop()), "a commit that lands is not an error")

	refusingHook(t, repo)
	require.NoError(t, os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644))
	err = autoCommitLeftoverChanges(ctx, wt, "task_1094_unit", zerolog.Nop())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused by policy")
}

func TestPreserveFailedWork_PinsUncommittedWork_1094(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	repo := seedRepo(t, t.TempDir(), "proj")
	taskID := "task_1094_pin"
	wt, err := createWorktree(ctx, repo, taskID, zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(wt, "NEW.md"), []byte("uncommitted\n"), 0o644))

	pw, err := preserveFailedWork(ctx, repo, wt, taskID, 1, time.Now(), zerolog.Nop())
	require.NoError(t, err)
	require.NotEmpty(t, pw.Ref, "uncommitted work is recoverable work")
	assert.Equal(t, "uncommitted", gitOut(t, repo, "git", "show", pw.Ref+":NEW.md"))
}

func TestPreserveFailedWork_ASnapshotThatFailsPinsNothing_1094(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	repo := seedRepo(t, t.TempDir(), "proj")
	taskID := "task_1094_nopin"
	wt, err := createWorktree(ctx, repo, taskID, zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(wt, "NEW.md"), []byte("uncommitted\n"), 0o644))
	objects := filepath.Join(repo, ".git", "objects")
	require.NoError(t, os.Chmod(objects, 0o555))
	t.Cleanup(func() { _ = os.Chmod(objects, 0o755) })

	pw, err := preserveFailedWork(ctx, repo, wt, taskID, 1, time.Now(), zerolog.Nop())
	require.Error(t, err, "a snapshot that cannot be written is pin_failed")
	assert.Empty(t, pw.Ref, "never a ref to HEAD, which holds none of the uncommitted work")
	listed, lerr := ListPreservedWork(repo)
	require.NoError(t, lerr)
	assert.Empty(t, listed)
}

// Review 9c4f: a tree workspaceDirty reports dirty but the snapshot finds
// clean (a failed git status on a clean tree) pins HEAD as before, not
// pin_failed. Driven directly: snapshotUncommitted on a clean worktree.
func TestSnapshotUncommitted_ACleanTreeKeepsHead_1094(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	repo := seedRepo(t, t.TempDir(), "proj")
	wt, err := createWorktree(ctx, repo, "task_1094_clean", zerolog.Nop())
	require.NoError(t, err)
	head := gitOut(t, wt, "git", "rev-parse", "HEAD")
	got, err := snapshotUncommitted(ctx, wt, "task_1094_clean", head, zerolog.Nop())
	require.NoError(t, err)
	assert.Equal(t, head, got)
}
