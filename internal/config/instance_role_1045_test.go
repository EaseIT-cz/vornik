package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1045 (found 2026-12-06 at production): models guessed the
// instance's role from its database name. instance_role states it; a value
// outside the three is refused at boot, since a mistyped role reported or
// dropped would mislead the same reader.
func TestValidate_InstanceRole_1045(t *testing.T) {
	for _, role := range []string{"", "production", "test", "dev"} {
		c := minimalValidConfig()
		c.InstanceRole = role
		if err := c.Validate(); err != nil {
			t.Errorf("instance_role %q must load, got %v", role, err)
		}
	}
	for _, role := range []string{"staging", "Production", "prod"} {
		c := minimalValidConfig()
		c.InstanceRole = role
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "instance_role") {
			t.Errorf("instance_role %q must be refused naming the key, got %v", role, err)
		}
	}
}

func TestInstanceRole_ParsesFromYAML_1045(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte("instance_role: production\n"), &c); err != nil {
		t.Fatal(err)
	}
	if c.InstanceRole != "production" {
		t.Errorf("got %q", c.InstanceRole)
	}
}

// Review of #1045 (2026-12-16): whoami reads the boot-time config, which a
// reload never swaps, so an edited instance_role takes a restart. Without a
// restart-only entry the reload reported plain success and whoami kept the
// old role. The reload must name the key as waiting for a restart.
func TestInstanceRole_ReloadNamesItRestartOnly_1045(t *testing.T) {
	was, now := minimalValidConfig(), minimalValidConfig()
	was.InstanceRole = "test"
	now.InstanceRole = "production"
	changed := DiffRestartOnly(RestartOnlySnapshotOf(was), RestartOnlySnapshotOf(now))
	if len(changed) != 1 || changed[0].Path != "instance_role" ||
		changed[0].Was != "test" || changed[0].Now != "production" {
		t.Fatalf("changed = %+v, want exactly instance_role test -> production", changed)
	}
}

// The same, one layer up: the reloader's drift check (run by every reload
// cycle before it declares success, watcher.go runCycle) records a warning
// that names instance_role, and setup/status lists it as pending.
func TestInstanceRole_ReloaderWarnsRestartRequired_1045(t *testing.T) {
	live := minimalValidConfig()
	live.InstanceRole = "test"
	r := &ConfigReloader{}
	r.SetRestartOnlyProbe(func() map[string]string { return RestartOnlySnapshotOf(live) }) // baseline
	edited := minimalValidConfig()
	edited.InstanceRole = "production"
	live = edited // what the next reload parsed from disk
	r.checkRestartOnlyDrift()
	warnings := r.Status().Warnings
	if len(warnings) != 1 || !strings.Contains(warnings[0], "instance_role") ||
		!strings.Contains(strings.ToLower(warnings[0]), "restart") {
		t.Fatalf("reload warnings = %q, want one naming instance_role and a restart", warnings)
	}
	if got := r.PendingRestartOnlyPaths(); len(got) != 1 || got[0] != "instance_role" {
		t.Fatalf("pending = %v, want [instance_role]", got)
	}
}
