package executor

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// GitHub #1344; missions design 10.24: a round starts at the draft's head, and
// only while that is the commit its creation read.
func TestStartCommit_ARound(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	root := t.TempDir()
	origin := seedRepo(t, root, "origin")
	mustGit(t, origin, "git", "branch", "-M", "main")
	mustGit(t, root, "git", "clone", "-q", origin, filepath.Join(root, "proj"))
	clone := filepath.Join(root, "proj")
	mustGit(t, origin, "git", "checkout", "-q", "-b", "mission/issue-7-x")
	mustGit(t, origin, "git", "commit", "-q", "--allow-empty", "-m", "the draft")
	head := gitOut(t, origin, "git", "rev-parse", "HEAD")
	e := &Executor{config: &Config{ProjectWorkspacePath: root}, logger: zerolog.Nop()}
	task := missionTask("task_round", `{"context":{"forge_job":{"kind":"mission","repo":"o/r","number":41,"is_change_request":true,"default_branch":"main","branch":"mission/issue-7-x","head_sha":"`+head+`"}}}`)

	base, err := e.startCommit(ctx, clone, task)
	require.NoError(t, err)
	require.Equal(t, head, base)
	require.Equal(t, head, taskBaseBranch(task), "the draft's own change is not this round's")
	require.Equal(t, "main", e.earlierWorkNotOn(ctx, clone, base, task))

	mustGit(t, origin, "git", "commit", "-q", "--allow-empty", "-m", "theirs")
	_, err = e.startCommit(ctx, clone, task)
	require.ErrorContains(t, err, "somebody pushed to mission/issue-7-x")
	mustGit(t, origin, "git", "reset", "-q", "--hard", "HEAD~2")
	_, err = e.startCommit(ctx, clone, task)
	require.ErrorContains(t, err, "somebody pushed", "commits taken away count too")
}
