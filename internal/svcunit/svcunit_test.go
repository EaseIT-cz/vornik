package svcunit

import (
	"strings"
	"testing"
)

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

// GitHub #1176 D3-F3 (found at review, the 2026.12.5 audit): the unit name goes
// from /proc/self/cgroup into a command an operator pastes into a shell, some
// of them under sudo. A name that is not a plain systemd unit name is refused.
func TestFromCgroup_RefusesAUnitNameAShellWouldRead_1176(t *testing.T) {
	const fallback = "systemctl --user restart vornik"
	for _, unit := range []string{
		"x; id", "x$(id)", "x`id`", "x|id", "x&id", "x>f", "x y", "x'y", "x\ty", `x\x2dy`, "-H", "--force", "v\u00f6rnik",
		strings.Repeat("a", 248),
	} {
		if got := FromCgroup("0::/system.slice/" + unit + ".service\n"); got.Restart != fallback || got.Unit != "vornik" {
			t.Errorf("unit %q: %+v, want the fallback commands", unit, got)
		}
	}
	for _, unit := range []string{"vornik-enterprise", "vornik@blue", "a.b:c_d", strings.Repeat("a", 247)} {
		if got := FromCgroup("0::/system.slice/" + unit + ".service\n"); got.Restart != "sudo systemctl restart "+unit {
			t.Errorf("unit %q: %+v, want its own command", unit, got)
		}
	}
}
