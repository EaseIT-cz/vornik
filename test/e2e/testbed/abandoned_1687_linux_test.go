//go:build e2e_http

package testbed

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"

	"vornik.io/vornik/internal/testutil/testenv"
)

// GitHub #1687, 2026-12-30: a cancelled CI job killed a cluster journey while a
// node was frozen. The daemon stayed, frozen, in the process group of the CI
// runner. When that group was orphaned, Linux sent SIGHUP to all of it, which
// ended the runner in the middle of another job.
func TestAFrozenDaemonEndsWithItsTest1687(t *testing.T) {
	const abandon = "VORNIK_E2E_ABANDON_1687"
	if os.Getenv(abandon) != "" {
		w, err := New(Options{})
		if err != nil {
			t.Fatal(err)
		}
		w.Freeze()
		fmt.Printf("daemon=%d\n", w.cmd.Process.Pid)
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL) // no cleanup runs, as in a cancelled job
		select {}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = testenv.Clean("TMPDIR="+t.TempDir(), abandon+"=1")
	out, _ := cmd.CombinedOutput() // it always ends by the signal
	m := regexp.MustCompile(`daemon=(\d+)`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("the abandoned test started no daemon:\n%s", out)
	}
	pid, _ := strconv.Atoi(string(m[1]))
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if os.IsNotExist(err) || bytes.Contains(stat, []byte(") Z ")) { // Z: dead, not yet reaped
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("daemon %d still ran 10 s after its test was killed", pid)
}
