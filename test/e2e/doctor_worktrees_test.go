//go:build e2e_http
// +build e2e_http

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/testutil/testenv"
)

// GitHub #1523, found at review: `vornikctl doctor --fix` deleted every
// worktree whose task its own database did not know. A second daemon on the
// same workspace root lost its running work that way; the start-up clean-up
// was fixed for the same reason (GitHub #357). And a .worktrees that is a link
// led it into the folder of another project, where every folder is "unknown".
func TestDoctorFixKeepsWorkItDoesNotKnow(t *testing.T) {
	seed := func(parts ...string) string {
		t.Helper()
		p := filepath.Join(append([]string{workspaceRoot}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("work"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	foreign := seed("e2e-doctor-a", ".worktrees", "task_of_another_daemon", "work.txt")
	other := seed("e2e-doctor-b", "src", "work.txt")
	db := openDaemonDB1474(t)
	if _, err := db.Exec(`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at)
		VALUES ('task_e2e_doctor_done', 'e2e-doctor-a', 'FAILED', '{}', $1, $1)`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	done := seed("e2e-doctor-a", ".worktrees", "task_e2e_doctor_done", "work.txt")
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "e2e-doctor-c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../e2e-doctor-b", filepath.Join(workspaceRoot, "e2e-doctor-c", ".worktrees")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, p := range []string{"a", "b", "c"} {
			_ = os.RemoveAll(filepath.Join(workspaceRoot, "e2e-doctor-"+p))
		}
	})

	cmd := exec.Command(buildVornikctl(t), "doctor", "--fix")
	cmd.Env = testenv.Clean("VORNIK_API_URL="+httpBase, "VORNIK_CONFIG="+e2eConfigFile, "VORNIK_CONFIGS_DIR="+e2eConfigsTree)
	raw, _ := cmd.CombinedOutput() // exit 1: other checks have findings here
	out := string(raw)

	for name, path := range map[string]string{"another daemon's worktree": foreign, "another project's folder": other} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("doctor --fix deleted %s: %v", name, err)
		}
	}
	if _, err := os.Stat(done); !os.IsNotExist(err) {
		t.Errorf("doctor --fix kept the worktree of a failed task: %v", err)
	}
	for _, want := range []string{"e2e-doctor-a/.worktrees/task_of_another_daemon", "e2e-doctor-c/.worktrees", "not removed"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor --fix does not say %q", want)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
}
