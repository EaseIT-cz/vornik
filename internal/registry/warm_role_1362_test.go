package registry

import (
	"os"
	"path/filepath"
	"testing"
)

// GitHub #1362: no container serves two tasks, so `runtimePolicy: warm` loads
// as ephemeral, without a warning. A trading project was refused for it
// (#1347), because a warm step ran again after a crash; it is adopted now.
func TestLoad_WarmMeansEphemeral_1362(t *testing.T) {
	for name, trading := range map[string]string{"plain": "", "trading": "trading:\n  mode: paper\n"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, body := range map[string]string{
				"swarms/s.md":     "---\nswarmId: s1\nroles:\n  - name: lead\n    runtimePolicy: warm\n    runtime:\n      image: \"x:latest\"\n---\n",
				"workflows/w.md":  "---\nworkflowId: w1\nentrypoint: plan\nsteps:\n  plan:\n    type: agent\n    role: lead\n    prompt: plan\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
				"projects/p.yaml": "projectId: p1\nswarmId: s1\ndefaultWorkflowId: w1\n" + trading,
			} {
				path := filepath.Join(dir, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			reg := New()
			if err := reg.Load(dir); err != nil {
				t.Errorf("load: %v", err)
			}
			if reg.GetProject("p1") == nil {
				t.Fatal("the project did not load")
			}
			if got := reg.GetSwarm("s1").Roles[0].RuntimePolicy; got != "ephemeral" {
				t.Errorf("runtimePolicy = %q, want ephemeral", got)
			}
		})
	}
}
