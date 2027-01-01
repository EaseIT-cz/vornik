package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// Production log, 2026-12-26 07:53: a task cancelled on 2026-11-10 while git
// was still adding its worktree left the "initializing" lock. Prune skips a
// locked entry, so its branch could not be deleted at any daemon start since.
func TestRemoveWorktree_AHalfMadeWorktreeDoesNotKeepItsBranch(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := gitExec.combined(context.Background(), append([]string{"-C", dir}, args...)...)
		require.NoError(t, err, string(out))
		return string(out)
	}
	git("init", "-q")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	wt := filepath.Join(dir, ".worktrees", "t1")
	git("worktree", "add", "-q", "-b", worktreeBranch("t1"), wt)
	require.NoError(t, os.WriteFile(filepath.Join(worktreeAdminDir(dir, "t1"), "locked"), []byte("initializing"), 0o600))
	require.NoError(t, os.RemoveAll(wt))

	removeWorktree(context.Background(), dir, wt, "t1", zerolog.Nop())

	require.Empty(t, git("branch", "--list", worktreeBranch("t1")))
	require.NoDirExists(t, worktreeAdminDir(dir, "t1"))
}
