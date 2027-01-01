//go:build e2e

package e2e_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/sandboxtool"
)

// GitHub #1569: a doctor that is cut off left its stopped container in Podman's
// storage for ever. The filters are Podman's, so this asks the real one.
func TestSweepStopped1569_RemovesOldStoppedRunsAndNoOther(t *testing.T) {
	image := buildAgentImage(t)
	r, err := sandboxtool.New(sandboxtool.Config{Image: image, ScratchRoot: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pod := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("podman", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("podman %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	stopped, running := "vornik-sbx-stopped-"+r.Scope(), "vornik-sbx-running-"+r.Scope()
	t.Cleanup(func() { _ = exec.Command("podman", "rm", "-f", "--ignore", "-t", "0", stopped, running).Run() })
	pod("run", "--name", stopped, "--label", sandboxtool.RunLabel+"="+r.Scope(), "--network", "none", "--entrypoint", "true", image)
	pod("run", "-d", "--name", running, "--label", sandboxtool.RunLabel+"="+r.Scope(), "--network", "none", "--entrypoint", "sleep", image, "60")

	if n, err := r.SweepStopped(context.Background(), time.Hour); err != nil || n != 0 {
		t.Fatalf("a run that just stopped may be another doctor's: removed %d (%v)", n, err)
	}
	time.Sleep(2 * time.Second)
	if n, err := r.SweepStopped(context.Background(), time.Second); err != nil || n != 1 {
		t.Fatalf("removed %d (%v), want the stopped one", n, err)
	}
	if left := pod("ps", "-a", "--filter", "label="+sandboxtool.RunLabel+"="+r.Scope(), "--format", "{{.Names}}"); left != running {
		t.Fatalf("left: %q, want only the running one", left)
	}
}
