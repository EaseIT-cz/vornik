package executor

// GitHub #951: the tester checks the task kept the public API it started
// with, so every agent step is told the task's starting commit, the fork point
// of its worktree branch from the project's HEAD branch.
// Design: https://docs.vornik.io

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestTaskBaseCommit951_IsTheForkPointEvenAfterBothBranchesMove(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	base := gitFirstCommit(t, projectDir)
	taskID := "task_951_base"
	wt, err := createWorktree(context.Background(), projectDir, taskID, zerolog.Nop())
	if err != nil {
		t.Fatalf("createWorktree: %v", err)
	}
	commit := func(dir, msg string) {
		t.Helper()
		out, err := exec.Command("git", "-C", dir, "-c", "user.email=t@x", "-c", "user.name=t",
			"commit", "--allow-empty", "-m", msg).CombinedOutput()
		if err != nil {
			t.Fatalf("commit in %s: %v\n%s", dir, err, out)
		}
	}
	commit(wt, "task work 1")
	commit(wt, "task work 2")
	commit(projectDir, "another task merged into the project branch")

	if got, err := taskBaseCommit(context.Background(), projectDir, taskID, "HEAD"); err != nil || got != base {
		t.Errorf("taskBaseCommit = %q, %v; want the fork point %q", got, err, base)
	}
}

func TestTaskBaseCommit951_NoWorktreeGivesNothing(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	if got, err := taskBaseCommit(context.Background(), projectDir, "task_without_worktree", "HEAD"); got != "" || err != nil {
		t.Errorf("taskBaseCommit without a worktree branch = %q, %v; want empty and no error (not applicable)", got, err)
	}
	// Review 03cd F4: the caller has a worktree, so a project root that is
	// not a repository is broken state, an error, not "not applicable".
	if got, err := taskBaseCommit(context.Background(), t.TempDir(), "task_x", "HEAD"); got != "" || err == nil {
		t.Errorf("taskBaseCommit outside a git repo = %q, %v; want an error", got, err)
	}
}

// Review 6449 F3: a git failure on a task that HAS a worktree is an error, so
// the caller can log it, not a silent "not applicable".
func TestTaskBaseCommit951_AGitFailureIsAnError(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	taskID := "task_951_err"
	if _, err := createWorktree(context.Background(), projectDir, taskID, zerolog.Nop()); err != nil {
		t.Fatalf("createWorktree: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := taskBaseCommit(ctx, projectDir, taskID, "HEAD"); err == nil || got != "" {
		t.Errorf("taskBaseCommit with a cancelled context = %q, %v; want an error", got, err)
	}
}

// A task that has not committed yet: its base is the branch tip, the commit it
// was created at.
func TestTaskBaseCommit951_BeforeTheTaskCommits(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	base := gitFirstCommit(t, projectDir)
	if _, err := createWorktree(context.Background(), projectDir, "task_951_fresh", zerolog.Nop()); err != nil {
		t.Fatalf("createWorktree: %v", err)
	}
	if got, err := taskBaseCommit(context.Background(), projectDir, "task_951_fresh", "HEAD"); err != nil || got != base {
		t.Errorf("taskBaseCommit = %q, %v; want %q", got, err, base)
	}
}

// Review 03cd F1: the task merged the project tip in. Both the original fork
// point and that tip are boundary commits; the merge base, what git merge-base
// returns, is the tip: the task's changes are measured against the newest
// project state it integrated, so another task's merged change is not charged
// to this one. (git happened to list the tip first in every arrangement tried,
// including a skewed clock, so this pins the answer, not a difference from the
// first-boundary rule it replaced, which relied on that order.)
func TestTaskBaseCommit951_AfterTheTaskMergesTheProjectTip(t *testing.T) {
	projectDir := t.TempDir()
	initGitRepo(t, projectDir)
	taskID := "task_951_merge"
	wt, err := createWorktree(context.Background(), projectDir, taskID, zerolog.Nop())
	if err != nil {
		t.Fatalf("createWorktree: %v", err)
	}
	git := func(dir string, args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@x", "-c", "user.name=t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}
	git(wt, "commit", "--allow-empty", "-m", "task work")
	git(projectDir, "commit", "--allow-empty", "-m", "another task merged")
	tip := gitFirstCommit(t, projectDir)
	git(wt, "merge", "--no-edit", tip)
	git(wt, "commit", "--allow-empty", "-m", "more task work")
	want, err := exec.Command("git", "-C", projectDir, "merge-base", worktreeBranch(taskID), "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := taskBaseCommit(context.Background(), projectDir, taskID, "HEAD"); err != nil || got != strings.TrimSpace(string(want)) || got != tip {
		t.Errorf("taskBaseCommit = %q, %v; want git merge-base's %q (the merged tip %q)", got, err, strings.TrimSpace(string(want)), tip)
	}
}
