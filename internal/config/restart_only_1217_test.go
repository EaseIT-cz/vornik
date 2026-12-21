package config

import "testing"

// GitHub #1217 (onboarding-hardening design D7; found at production,
// 2026-12-21): `vornikctl config reload` reported success after
// runtime.run_as_user changed, and the next container still ran with the old
// --user. The runtime manager reads these four fields once, when the daemon
// builds it (internal/service/container_scheduler.go), so a change to any of
// them must be reported as needing a restart.
// Lower because: the reload's verdict is this list; the daemon-level reload
// test (TestConfigReloader_WarnsWhenARestartOnlyFieldChanged) drives it.
func TestRestartOnly1217_TheRuntimeManagersFields(t *testing.T) {
	was := &Config{}
	now := &Config{}
	now.Runtime.RunAsUser = "989:989"
	now.Runtime.UserNSMode = "keep-id"
	now.Runtime.AllowHostUserns = true
	now.Runtime.DefaultNetwork = "daemon-only"
	got := map[string]bool{}
	for _, c := range DiffRestartOnly(RestartOnlySnapshotOf(was), RestartOnlySnapshotOf(now)) {
		got[c.Path] = true
	}
	for _, p := range []string{"runtime.run_as_user", "runtime.userns_mode", "runtime.allow_host_userns", "runtime.default_network"} {
		if !got[p] {
			t.Errorf("a change to %s is not reported as needing a restart", p)
		}
	}
}
