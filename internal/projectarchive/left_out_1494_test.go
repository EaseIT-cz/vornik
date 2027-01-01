package projectarchive

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1494: the loader left out an archived project whose swarm or workflow
// was gone, the sweeper reads the loaded projects, and so the project's data
// was never deleted. An active project with the same fault is still left out.
func TestSweeper1494_DeletesAnArchivedProjectWhoseSwarmIsGone(t *testing.T) {
	configDir := t.TempDir()
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	for name, body := range map[string]string{
		"projects/doomed.yaml": "projectId: doomed\nswarmId: gone\ndefaultWorkflowId: gone\nlifecycle:\n  status: archived\n  archivedAt: \"" + past + "\"\n  scheduledDeleteAt: \"" + past + "\"\n",
		"projects/active.yaml": "projectId: active\nswarmId: gone\ndefaultWorkflowId: gone\n",
	} {
		path := filepath.Join(configDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.New()
	warnings, err := reg.LoadUsable(configDir)
	if err != nil || len(warnings) != 1 || reg.GetProject("active") != nil {
		t.Fatalf("load: %v, warnings %v, active %v; want the active project left out with one warning", err, warnings, reg.GetProject("active"))
	}

	deleter := &stubDeleter{}
	NewSweeper(Config{Registry: reg, DataDeleter: deleter, ConfigDir: configDir,
		ArtifactBasePath: t.TempDir(), AuditRepo: &stubAudit{},
		Reload: func(context.Context) error { return nil }, Logger: zerolog.Nop()}).sweepOnce(context.Background())
	if len(deleter.called) != 1 || deleter.called[0] != "doomed" {
		t.Errorf("deleted %v, want [doomed]", deleter.called)
	}
	if _, err := os.Stat(filepath.Join(configDir, "projects", "doomed.yaml")); !os.IsNotExist(err) {
		t.Errorf("the project's file is still there: %v", err)
	}
}
