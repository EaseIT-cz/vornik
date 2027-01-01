package service

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1362 removed the warm pool. An installation that had it on, with a
// warm role, still loads both files; the daemon warns once about the setting.
func TestWarmPoolRemoved_OldFilesStillLoad_1362(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("configs/swarms/s.md", "---\nswarmId: s1\nroles:\n  - name: lead\n    runtimePolicy: warm\n    runtime:\n      image: \"x:latest\"\n---\n")
	reg := registry.New()
	if err := reg.Load(filepath.Join(dir, "configs")); err != nil {
		t.Fatalf("a swarm with a warm role: %v", err)
	}
	if s := reg.GetSwarm("s1"); s == nil || s.Roles[0].RuntimePolicy != "ephemeral" {
		t.Fatalf("swarm = %+v, want its warm role loaded as ephemeral", s)
	}
	for name, tc := range map[string]struct {
		yaml  string
		warns int
	}{
		"on":  {"runtime:\n  warm_pool:\n    enabled: true\n    idle_timeout: 10m\n    max_per_role: 2\n", 1},
		"off": {"runtime:\n  warm_pool:\n    enabled: false\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := config.LoadFromPath(write(name+".yaml", "api:\n  auth_enabled: false\n"+tc.yaml))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			var log bytes.Buffer
			cfg.Node.Profile = "ui" // a start without podman
			cfg.Storage = config.StorageConfig{Backend: "filesystem", ArtifactsPath: t.TempDir()}
			c := &Container{Config: cfg, Logger: zerolog.New(&log), repos: &storage.Repositories{}}
			if err := c.initScheduler(); err != nil {
				t.Fatalf("start: %v", err)
			}
			if got := strings.Count(log.String(), "runtime.warm_pool has no effect"); got != tc.warns {
				t.Errorf("%d warnings, want %d: %s", got, tc.warns, log.String())
			}
		})
	}
}
