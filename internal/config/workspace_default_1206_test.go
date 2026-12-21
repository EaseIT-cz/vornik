package config

import (
	"os"
	"path/filepath"
	"testing"
)

// GitHub #1206 (found at production, 2026-12-20: a customer's system install
// showed "Error 503 Project workspace path not configured" on the Artifacts
// page while its tasks ran). The unit sets VORNIK_DATA_DIR=/var/lib/vornik
// and gen-config writes no runtime.project_workspace_path. The executor
// resolves the path (RuntimeConfig.ProjectWorkspaceDir: the key, else
// $VORNIK_DATA_DIR/workspaces), but about twenty other readers, the Artifacts
// page among them, read the raw key and saw it empty. The loader now fills
// the key with that one resolution, recorded as derived, so every reader
// sees the path the executor uses. Lower because: the production
// observation was a page; the defect is the loaded value, which this test
// reads through the same loader the daemon and vornikctl use.
func TestLoad1206_WorkspacePathDerivedFromTheDataDir(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("VORNIK_DATA_DIR", dataDir)
	t.Setenv("VORNIK_PROJECT_WORKSPACE_PATH", "")
	cfgPath := filepath.Join(t.TempDir(), "vornik.yaml")
	if err := os.WriteFile(cfgPath, []byte("api:\n  auth_enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, prov, err := LoadFromPathWithProvenance(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dataDir, "workspaces")
	if got := cfg.Runtime.ProjectWorkspacePath; got != want {
		t.Fatalf("runtime.project_workspace_path = %q, want %q (the executor's own resolution)", got, want)
	}
	if got := cfg.Runtime.ProjectWorkspaceDir(); got != want {
		t.Fatalf("ProjectWorkspaceDir = %q, want %q", got, want)
	}
	if o := prov.Values["runtime.project_workspace_path"]; o.Origin != OriginDerived {
		t.Errorf("provenance = %+v, want derived (so config show says where it came from)", o)
	}
}

func TestLoad1206_ExplicitWorkspacePathWins(t *testing.T) {
	t.Setenv("VORNIK_DATA_DIR", t.TempDir())
	t.Setenv("VORNIK_PROJECT_WORKSPACE_PATH", "")
	cfgPath := filepath.Join(t.TempDir(), "vornik.yaml")
	if err := os.WriteFile(cfgPath, []byte("api:\n  auth_enabled: false\nruntime:\n  project_workspace_path: /srv/ws\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromPath(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.ProjectWorkspacePath; got != "/srv/ws" {
		t.Fatalf("runtime.project_workspace_path = %q, want the configured /srv/ws", got)
	}
}

func TestLoad1206_NoDataDirLeavesItUnset(t *testing.T) {
	t.Setenv("VORNIK_DATA_DIR", "")
	t.Setenv("VORNIK_PROJECT_WORKSPACE_PATH", "")
	cfgPath := filepath.Join(t.TempDir(), "vornik.yaml")
	if err := os.WriteFile(cfgPath, []byte("api:\n  auth_enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromPath(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.ProjectWorkspacePath; got != "" {
		t.Fatalf("runtime.project_workspace_path = %q, want empty: nothing to derive it from", got)
	}
}
