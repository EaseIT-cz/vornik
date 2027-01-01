package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/spawn"
)

// GitHub #1324, observed at production on 2026-12-24: a mission's tasks start
// from origin/main and failed with "not installed", while `deps install` read
// the older checkout and answered "already installed".
func TestDepsInstall1324_InstallsForTheBranchThatTasksStartFrom(t *testing.T) {
	in := depsFixture(t)
	if err := spawn.RegisterWorkspaceRoot(filepath.Dir(in.ProjectRoot)); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", in.ProjectRoot, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	lock := filepath.Join(in.ProjectRoot, "requirements.lock")
	git("init", "-q", "-b", "main")
	git("add", ".")
	git("commit", "-q", "-m", "old")
	if err := os.WriteFile(lock, []byte(strings.Replace(depsLock, "==", "==9.", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-a", "-m", "new")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("reset", "-q", "--hard", "HEAD~1")

	run := func(do func(*bytes.Buffer) error) string {
		t.Helper()
		var out bytes.Buffer
		if err := do(&out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return out.String()
	}
	install := func(b *bytes.Buffer) error { return runDepsInstall(context.Background(), in, goodRunner().run, b) }
	status := func(b *bytes.Buffer) error {
		return runDepsStatus(context.Background(), []depsInstallInput{in}, goodRunner().run, b)
	}
	if out := run(install); strings.Contains(out, "origin/") {
		t.Fatalf("a project whose tasks start from the checkout reads only that:\n%s", out)
	}
	in.Upstream = projectdeps.Upstream{Tracked: true}
	if out := run(status); !strings.Contains(out, "not installed") || !strings.Contains(out, "for origin/main at ") {
		t.Fatalf("status must report the branch's missing tree:\n%s", out)
	}
	if out := run(install); !strings.Contains(out, "already installed") || strings.Count(out, "for origin/main at ") != 1 {
		t.Fatalf("install must add the branch's tree:\n%s", out)
	}
	if out := run(status); strings.Contains(out, "not installed") {
		t.Fatalf("both are installed now:\n%s", out)
	}

	git("reset", "-q", "--hard", "origin/main")
	if out := run(install); strings.Count(out, "installed") != 1 || !strings.Contains(out, "the checkout and origin/main at ") {
		t.Fatalf("one tree serves both:\n%s", out)
	}
	in.Upstream.Branch = "gone"
	if out := run(install); !strings.Contains(out, "only the checkout was read") || !strings.Contains(out, "origin/gone") || !strings.Contains(out, "for the checkout\n") {
		t.Fatalf("a branch the checkout lacks is named, and the checkout still served:\n%s", out)
	}

	in.Upstream.Branch = "main"
	git("rm", "-q", "requirements.lock")
	git("commit", "-q", "-m", "gone")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("reset", "-q", "--hard", "HEAD~1")
	if err := install(&bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "origin/main at ") {
		t.Fatalf("a branch without the lock file fails its tasks, so the install says it, got %v", err)
	}
}
