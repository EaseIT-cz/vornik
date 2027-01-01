package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/testenv"
)

// GitHub #1381, journey 4. Found at: e2e-lane, and tested there by
// test/e2e/journeys TestBackupRestoredOnAnEmptyMachine: after a restore into
// another folder a task that had waited for an approval failed with "a branch
// named worktree/<task> already exists". This is the part that lane has no
// example of: a pointer an agent changed is not made valid.
func TestMoveWorktrees1381(t *testing.T) {
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Env = testenv.Clean()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return string(out)
	}
	root := t.TempDir()
	first := filepath.Join(root, "first", "shop")
	if err := os.MkdirAll(first, 0o700); err != nil {
		t.Fatal(err)
	}
	git(first, "init", "-q")
	git(first, "commit", "-q", "--allow-empty", "-m", "x")
	for _, task := range []string{"waits", "changed"} {
		git(first, "worktree", "add", "-q", "-b", "worktree/"+task, filepath.Join(first, ".worktrees", task))
	}
	forged := "gitdir: " + filepath.Join(root, "elsewhere", ".git", "worktrees", "changed") + "\n"
	if err := os.WriteFile(filepath.Join(first, ".worktrees", "changed", ".git"), []byte(forged), 0o600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(root, "second")
	if err := os.Rename(filepath.Join(root, "first"), second); err != nil {
		t.Fatal(err)
	}
	if err := moveWorktrees(second, second); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(git(filepath.Join(second, "shop", ".worktrees", "waits"), "branch", "--show-current")); got != "worktree/waits" {
		t.Errorf("the waiting task's worktree is on %q", got)
	}
	if list := git(filepath.Join(second, "shop"), "worktree", "list"); !strings.Contains(list, filepath.Join(second, "shop", ".worktrees", "waits")) {
		t.Errorf("the project does not know its worktree:\n%s", list)
	}
	if b, _ := os.ReadFile(filepath.Join(second, "shop", ".worktrees", "changed", ".git")); string(b) != forged {
		t.Errorf("the changed pointer became %q", b)
	}
}
