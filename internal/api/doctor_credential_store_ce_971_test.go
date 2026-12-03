package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #971 (operator decision 2026-12-03: the operator credential store
// is an Enterprise Edition feature). Found at production (operator, CE
// 2026.12.0): doctor told a Community operator to run import-env, which the
// edition refuses, and to store a credential to enable AI output marking,
// which Community cannot do. Lower because: the advice is these checks' own
// text; a CE daemon adds only the wiring, pinned by the service test.
func TestDoctor971_CommunityDoesNotAdviseTheEnterpriseStore(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("chat:\n  api_key: \"${FILE_ONLY_971}\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets", "a.env"), []byte("FILE_ONLY_971=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &DoctorHandlers{}
	h.SetConfigPath(cfg)

	// Enterprise (the default): unchanged advice.
	if c := h.checkCredentialsInEnvFiles(context.Background()); c.Status != "WARNING" {
		t.Fatalf("enterprise: %s %s", c.Status, c.Message)
	}

	h.SetCredentialStoreAvailable(false)
	c := h.checkCredentialsInEnvFiles(context.Background())
	if c.Status != "SKIPPED" || !strings.Contains(c.Message, "Enterprise Edition") || strings.Contains(c.Message, "import-env") {
		t.Fatalf("community credentials check: %s %q", c.Status, c.Message)
	}
}
