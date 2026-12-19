package gitlab

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// GitHub #1133: the GitLab push is the shared forge.PushToOrigin with the
// oauth2:<token> header. A new branch lands, a re-push is a no-op, and a
// divergent push is rejected, never forced.
func TestPushBranch_1133(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	bare, clone := filepath.Join(root, "remote.git"), filepath.Join(root, "clone")
	git(t, root, "init", "--bare", "-b", "main", bare)
	git(t, root, "clone", bare, clone)
	git(t, clone, "commit", "--allow-empty", "-m", "base")
	git(t, clone, "push", "origin", "main")
	git(t, clone, "commit", "--allow-empty", "-m", "fix")
	sha := git(t, clone, "rev-parse", "HEAD")

	p := testProvider(t)
	p.token = func() string { return "glpat-test" }
	ctx := context.Background()
	if err := p.PushBranch(ctx, clone, "acme/team/app", "fix/issue-1", sha); err != nil {
		t.Fatalf("push: %v", err)
	}
	if got := git(t, bare, "rev-parse", "refs/heads/fix/issue-1"); got != sha {
		t.Fatalf("remote branch at %s, want %s", got, sha)
	}
	if err := p.PushBranch(ctx, clone, "acme/team/app", "fix/issue-1", sha); err != nil {
		t.Fatalf("re-push must be a no-op: %v", err)
	}
	git(t, clone, "reset", "--hard", "HEAD~1")
	git(t, clone, "commit", "--allow-empty", "-m", "divergent")
	div := git(t, clone, "rev-parse", "HEAD")
	if err := p.PushBranch(ctx, clone, "acme/team/app", "fix/issue-1", div); err == nil {
		t.Fatal("a divergent push must be rejected, not forced")
	}
}
