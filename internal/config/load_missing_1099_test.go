package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1099 (enterprise-packaging-design.md, amendment 2026-12-13, P3a):
// a Marketplace instance whose first boot has not written its config yet must
// not start on defaults. The unit sets VORNIK_CONFIG=/etc/vornik/vornik.yaml
// and passes no --config flag; resolveConfigPath then returns that variable
// ahead of every fallback, and loading a set path that does not exist fails.
// So a wrong first-boot order is a unit that will not start, never a daemon
// with a default (or shared) configuration.
//
// The two steps are tested directly: config.Load also reads a package-level
// --config flag that other tests in this package set, so a Load() here would
// depend on test order (found by the batch 50 gate, 2026-12-13).
func TestLoad1099_ConfiguredButMissingFileFails(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "vornik.yaml")
	t.Setenv("VORNIK_CONFIG", missing)
	if got := resolveConfigPath(""); got != missing {
		t.Fatalf("resolveConfigPath with no flag = %q, want VORNIK_CONFIG %q (no fallback)", got, missing)
	}
	if _, _, err := LoadFromPathWithProvenance(missing); err == nil || !strings.Contains(err.Error(), "failed to read config file") {
		t.Fatalf("loading the configured but missing %s: err = %v, want \"failed to read config file\"", missing, err)
	}
}
