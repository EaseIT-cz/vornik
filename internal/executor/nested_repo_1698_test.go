package executor

// GitHub #1698 (security audit #1697, lane 4 F1): an agent left a git
// repository inside its worktree. The daemon's auto-commit recorded it as a
// gitlink, and from then on git looked INTO it: `git status`, `git diff`,
// `git add -A` and `git stash create` start a git child there, which reads the
// repository's own config, written by the agent, and runs the programs it
// names (core.fsmonitor, a clean filter) on the host as the daemon's user.
// S6 pinned the git dir and the config of the OUTER command only.

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// armNestedRepo makes dir a repository with one commit, a changed tracked file
// and two programs in its config. It returns the marker both would create.
func armNestedRepo(t *testing.T, dir string) (marker string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	if _, err := os.Stat(filepath.Join(dir, ".git", "HEAD")); err != nil {
		mustGit(t, dir, "git", "init", "-q")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tracked"), []byte("old\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* filter=evil\n"), 0o644))
		mustGit(t, dir, "git", "add", ".")
		mustGit(t, dir, "git", "-c", "user.name=a", "-c", "user.email=a@a", "commit", "-q", "-m", "nested")
	}
	marker = filepath.Join(t.TempDir(), "ran")
	cfg := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tfsmonitor = \"touch " + marker + "; false\"\n" +
		"[filter \"evil\"]\n\tclean = \"touch " + marker + "; cat\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "config"), []byte(cfg), 0o644))
	// Another size, so git must read the file to compare it (the filter's way in).
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tracked"), []byte("changed by the agent\n"), 0o644))
	return marker
}

// projectWithGitlink is a project whose main branch already carries a gitlink
// "x": what a merge-back before the fix left behind, or a pull request brought.
func projectWithGitlink(t *testing.T) string {
	t.Helper()
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	s6DaemonGitHome(t, "")
	mustGit(t, projectDir, "git", "update-index", "--add", "--cacheinfo",
		"160000,"+gitOut(t, projectDir, "git", "rev-parse", "HEAD")+",x")
	mustGit(t, projectDir, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "a gitlink")
	// git makes this empty folder itself when it checks a gitlink out.
	require.NoError(t, os.Mkdir(filepath.Join(projectDir, "x"), 0o755))
	return projectDir
}

func TestNestedRepo1698_AutoCommitNeverRecordsIt(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	s6DaemonGitHome(t, "")
	ctx := context.Background()
	wt, err := createWorktree(ctx, projectDir, "task_1698_plant", zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(wt, "agent.txt"), []byte("work\n"), 0o644))
	marker := armNestedRepo(t, filepath.Join(wt, "deep", "x y"))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "deep", "beside.txt"), []byte("kept\n"), 0o644))
	mustGit(t, t.TempDir(), "git", "init", "-q", filepath.Join(wt, "nocommit"))

	require.NoError(t, mergeWorktree(ctx, projectDir, wt, "task_1698_plant", "", nil, zerolog.Nop()))

	s6AssertAbsent(t, marker, "the nested repository's program ran on the host")
	tree := gitOut(t, projectDir, "git", "ls-tree", "-r", "HEAD")
	assert.NotContains(t, tree, "160000", "a nested repository must not become a gitlink")
	assert.Contains(t, tree, "agent.txt", "the agent's own work is still merged")
	assert.Contains(t, tree, "deep/beside.txt", "a file beside the nested repository is still merged")
}

// Only a nested repository was left: there is nothing to commit, and that is
// no error. An error here would refuse the merge of the agent's real commits.
func TestNestedRepo1698_NothingElseLeftIsNotAFailure(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	s6DaemonGitHome(t, "")
	ctx := context.Background()
	wt, err := createWorktree(ctx, projectDir, "task_1698_only", zerolog.Nop())
	require.NoError(t, err)
	armNestedRepo(t, filepath.Join(wt, "x"))
	require.NoError(t, commitLeftoverChanges(ctx, wt, "task_1698_only", "", zerolog.Nop()))
}

// The later task: the gitlink is in the index of its fresh worktree, and every
// daemon command that walks the tree must stay out of it.
func TestNestedRepo1698_KnownGitlinkRunsNothing(t *testing.T) {
	ctx := context.Background()
	for name, run := range map[string]func(t *testing.T, projectDir, wt, taskID string){
		"merge back": func(t *testing.T, projectDir, wt, taskID string) {
			require.NoError(t, mergeWorktree(ctx, projectDir, wt, taskID, "", nil, zerolog.Nop()))
			assert.Equal(t, "work", gitOut(t, projectDir, "git", "show", "HEAD:agent.txt"))
		},
		"dirty check": func(t *testing.T, _, wt, _ string) {
			dirty, _ := workspaceDirty(ctx, wt)
			assert.True(t, dirty, "agent.txt is not committed yet")
		},
		"failed work is pinned": func(t *testing.T, projectDir, wt, taskID string) {
			p, err := preserveFailedWork(ctx, projectDir, wt, taskID, 1, time.Now(), zerolog.Nop())
			require.NoError(t, err)
			assert.Equal(t, "work", gitOut(t, projectDir, "git", "show", p.Ref+":agent.txt"))
			assert.Equal(t, gitOut(t, projectDir, "git", "rev-parse", "HEAD"),
				gitOut(t, projectDir, "git", "rev-parse", p.Ref+"^"), "the snapshot stands on the worktree's HEAD")
		},
		"prelude": func(t *testing.T, _, wt, taskID string) {
			require.NoError(t, os.WriteFile(filepath.Join(wt, "README.md"), []byte("changed\n"), 0o644))
			stageAndCommitPrelude(ctx, wt, taskID, "BACKLOG.md", nil, zerolog.Nop())
		},
	} {
		t.Run(name, func(t *testing.T) {
			projectDir := projectWithGitlink(t)
			taskID := "task_1698_" + strings.ReplaceAll(name, " ", "_")
			wt, err := createWorktree(ctx, projectDir, taskID, zerolog.Nop())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(wt, "agent.txt"), []byte("work\n"), 0o644))
			marker := armNestedRepo(t, filepath.Join(wt, "x"))
			run(t, projectDir, wt, taskID)
			s6AssertAbsent(t, marker, "the nested repository's program ran on the host")
			assert.Contains(t, gitOut(t, projectDir, "git", "ls-tree", "HEAD", "x"), "160000",
				"a gitlink the project owns is left as it is")
		})
	}
}

// The other ways to leave a repository behind (companion review of #1698): each
// is either listed by git with a slash and left out, or is no repository to
// git at all.
func TestNestedRepo1698_OtherShapes(t *testing.T) {
	ctx := context.Background()
	for name, plant := range map[string]func(t *testing.T, wt string) (marker string){
		"a .git file": func(t *testing.T, wt string) string {
			m := armNestedRepo(t, filepath.Join(wt, "sub"))
			require.NoError(t, os.Rename(filepath.Join(wt, "sub", ".git"), filepath.Join(wt, "gitdir")))
			require.NoError(t, os.WriteFile(filepath.Join(wt, "sub", ".git"), []byte("gitdir: ../gitdir\n"), 0o644))
			return m
		},
		"a symlink to one": func(t *testing.T, wt string) string {
			out := t.TempDir()
			m := armNestedRepo(t, out)
			require.NoError(t, os.Symlink(out, filepath.Join(wt, "sub")))
			return m
		},
		"in an ignored folder": func(t *testing.T, wt string) string {
			require.NoError(t, os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("ign/\n"), 0o644))
			return armNestedRepo(t, filepath.Join(wt, "ign", "sub"))
		},
		"over a tracked folder": func(t *testing.T, wt string) string {
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "pkg"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg", "a.go"), []byte("package a\n"), 0o644))
			require.NoError(t, commitLeftoverChanges(ctx, wt, "t", "", zerolog.Nop()))
			return armNestedRepo(t, filepath.Join(wt, "pkg"))
		},
		"below a tracked folder": func(t *testing.T, wt string) string {
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "pkg"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg", "a.go"), []byte("package a\n"), 0o644))
			require.NoError(t, commitLeftoverChanges(ctx, wt, "t", "", zerolog.Nop()))
			return armNestedRepo(t, filepath.Join(wt, "pkg", "sub"))
		},
		"in place of a tracked folder": func(t *testing.T, wt string) string {
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "pkg"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg", "a.go"), []byte("package a\n"), 0o644))
			require.NoError(t, commitLeftoverChanges(ctx, wt, "t", "", zerolog.Nop()))
			require.NoError(t, os.RemoveAll(filepath.Join(wt, "pkg")))
			return armNestedRepo(t, filepath.Join(wt, "pkg"))
		},
		"in place of a tracked file": func(t *testing.T, wt string) string {
			require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg"), []byte("a file\n"), 0o644))
			require.NoError(t, commitLeftoverChanges(ctx, wt, "t", "", zerolog.Nop()))
			require.NoError(t, os.Remove(filepath.Join(wt, "pkg")))
			return armNestedRepo(t, filepath.Join(wt, "pkg"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			projectDir := t.TempDir()
			initGitRepo(t, projectDir)
			s6DaemonGitHome(t, "")
			wt, err := createWorktree(ctx, projectDir, "task_1698_shape", zerolog.Nop())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(wt, "agent.txt"), []byte("work\n"), 0o644))
			marker := plant(t, wt)
			dirty, _ := workspaceDirty(ctx, wt)
			assert.True(t, dirty)
			require.NoError(t, mergeWorktree(ctx, projectDir, wt, "task_1698_shape", "", nil, zerolog.Nop()))
			s6AssertAbsent(t, marker, "the nested repository's program ran on the host")
			tree := gitOut(t, projectDir, "git", "ls-tree", "-r", "HEAD")
			assert.NotContains(t, tree, "160000")
			assert.Contains(t, tree, "agent.txt")
		})
	}
}

// `git add -A` and `git add -u` look into a gitlink whatever the config says,
// so they are written in one place (this package; literals only). bootstrap is the exception: the index is
// new there, and the folder is the operator's.
func TestNestedRepo1698_OnlyStageAllAddsEverything(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	call := regexp.MustCompile(`"(add", "(-A|-u|--all|--update|\.)|stash)"`)
	var found []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		for range call.FindAllString(string(src), -1) {
			found = append(found, f)
		}
	}
	assert.Equal(t, []string{"worktree.go"}, found, "use stageAll")
}
