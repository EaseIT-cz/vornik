package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/configlock"
)

// GitHub #1425 (found at review; operations-api-contract design §6.10): three
// writers of the config tree waited for the write lock but never asked whether
// this daemon holds the config_writer lease, so a second daemon could write.
func TestConfigWriterFence1425_RegistryPatchesRefuse(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "projects", "p1.yaml")
	swarm := filepath.Join(dir, "swarms", "s1.md")
	const projectBody = "projectId: p1\nautonomy:\n  enabled: false\n"
	const swarmBody = "---\nswarmId: s1\nroles:\n  - name: worker\n    runtime:\n      image: \"x:1\"\n---\n"
	for path, body := range map[string]string{project: projectBody, swarm: swarmBody} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configlock.SetWriterCheck(func(context.Context) (bool, string) { return false, "lease held by node-b" })
	t.Cleanup(func() { configlock.SetWriterCheck(nil) })

	r := New()
	r.configDir = dir
	r.projects = map[string]*Project{"p1": {ID: "p1"}}
	for name, call := range map[string]func() error{
		"autonomy": func() error { return r.SetProjectAutonomyEnabled("p1", true) },
		"mcp subscription": func() error {
			_, err := SubscribeProjectToMCPServer(dir, "p1", "scraper", []string{"fetch"})
			return err
		},
		"dispatcher role": func() error { return PatchSwarmAddDispatcherRole(swarm, "m") },
	} {
		if err := call(); !errors.Is(err, configlock.ErrNotConfigWriter) {
			t.Errorf("%s: err = %v, want ErrNotConfigWriter", name, err)
		}
	}
	for path, want := range map[string]string{project: projectBody, swarm: swarmBody} {
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("a refused write changed %s:\n%s", path, got)
		}
	}
	if r.GetProject("p1").Autonomy.Enabled {
		t.Error("a refused switch-on still switched autonomy on in memory")
	}

	// Switching off is the safe direction, and the circuit breaker relies on
	// it: this daemon pauses, and the caller learns that nothing was saved.
	r.projects["p1"].Autonomy.Enabled = true
	if err := r.SetProjectAutonomyEnabled("p1", false); !errors.Is(err, configlock.ErrNotConfigWriter) {
		t.Errorf("switch-off: err = %v, want ErrNotConfigWriter", err)
	}
	if r.GetProject("p1").Autonomy.Enabled {
		t.Error("switch-off did not pause autonomy in this daemon")
	}
}
