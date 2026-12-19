package svcunit

import "testing"

// GitHub #1162: the commands an operator is shown must name the unit the
// daemon runs under. A fresh Enterprise install told its admin to run the
// Community user unit's `systemctl --user restart vornik`.
func TestFromCgroup_1162(t *testing.T) {
	for name, c := range map[string]struct {
		cgroup, restart, logs string
	}{
		"enterprise system unit": {"0::/system.slice/vornik-enterprise.service\n",
			"sudo systemctl restart vornik-enterprise", "journalctl -u vornik-enterprise -e"},
		"community user unit": {"0::/user.slice/user-1000.slice/user@1000.service/app.slice/vornik.service\n",
			"systemctl --user restart vornik", "journalctl --user -u vornik -e"},
		"not under a service (a shell)": {"0::/user.slice/user-1001.slice/session-131.scope\n",
			"systemctl --user restart vornik", "journalctl --user -u vornik -e"},
		"cgroup v1": {"12:pids:/system.slice/vornik-enterprise.service\n1:name=systemd:/system.slice/vornik-enterprise.service\n",
			"sudo systemctl restart vornik-enterprise", "journalctl -u vornik-enterprise -e"},
		"empty": {"", "systemctl --user restart vornik", "journalctl --user -u vornik -e"},
	} {
		got := FromCgroup(c.cgroup)
		if got.Restart != c.restart || got.Logs != c.logs {
			t.Errorf("%s: %+v, want %q / %q", name, got, c.restart, c.logs)
		}
	}
}

func TestSupervised_1162(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if !Supervised(env(map[string]string{"INVOCATION_ID": "x", "VORNIK_RESTART_ON_EXIT": "1"})) {
		t.Error("a unit that declares the restart is supervised")
	}
	for _, m := range []map[string]string{{"INVOCATION_ID": "x"}, {"VORNIK_RESTART_ON_EXIT": "1"}, {}} {
		if Supervised(env(m)) {
			t.Errorf("%v must not count as supervised", m)
		}
	}
}
