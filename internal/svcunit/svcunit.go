// Package svcunit names the systemd unit this daemon runs under, so the
// commands an operator is shown restart and read the right one (GitHub
// #1162): the Enterprise system unit (`sudo systemctl restart
// vornik-enterprise`) or the Community user unit (`systemctl --user
// restart vornik`).
package svcunit

import (
	"os"
	"regexp"
	"strings"
)

// Commands is what an operator runs to restart this daemon and to read its
// log.
type Commands struct {
	Unit    string // e.g. "vornik-enterprise"
	System  bool   // a system unit, not a user unit
	Restart string
	Logs    string
}

// fallbackUnit is the Community user unit, the commands shown before
// #1162 and still the answer when the daemon is not under a unit.
const fallbackUnit = "vornik"

// Detect reads /proc/self/cgroup.
func Detect() Commands {
	b, _ := os.ReadFile("/proc/self/cgroup")
	return FromCgroup(string(b))
}

// shownUnit is the unit names a command may carry: systemd's charset for unit
// names, less the backslash, which a shell would eat, and a leading "-",
// which systemctl would read as an option. The operator pastes the command
// into a shell, so any other name is refused, never escaped (GitHub #1176
// D3-F3). The length is systemd's 255 less ".service".
var shownUnit = regexp.MustCompile(`^[A-Za-z0-9:_.@][A-Za-z0-9:_.@-]{0,246}$`)

// FromCgroup derives the commands from a /proc/self/cgroup body (v1 or v2):
// the last path element ending in .service is the unit, and a path through
// a user manager (user@<uid>.service) makes it a user unit. A unit name
// shownUnit refuses gives the fallback commands, as no unit does.
func FromCgroup(cgroup string) Commands {
	for _, line := range strings.Split(cgroup, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		path := parts[2]
		elems := strings.Split(path, "/")
		for i := len(elems) - 1; i >= 0; i-- {
			unit, ok := strings.CutSuffix(elems[i], ".service")
			if !ok || unit == "" || strings.HasPrefix(elems[i], "user@") {
				continue
			}
			if !shownUnit.MatchString(unit) {
				return commands(fallbackUnit, false)
			}
			return commands(unit, !strings.Contains(path, "/user@"))
		}
	}
	return commands(fallbackUnit, false)
}

func commands(unit string, system bool) Commands {
	if system {
		return Commands{Unit: unit, System: true,
			Restart: "sudo systemctl restart " + unit, Logs: "journalctl -u " + unit + " -e"}
	}
	return Commands{Unit: unit,
		Restart: "systemctl --user restart " + unit, Logs: "journalctl --user -u " + unit + " -e"}
}

// Supervised reports whether a supervisor will start the daemon again
// after it exits, so the daemon may restart itself to apply settings
// (POST /api/v1/setup/apply, #758): systemd's INVOCATION_ID plus the
// unit's own declaration, VORNIK_RESTART_ON_EXIT=1, beside
// Restart=on-failure. getenv is os.Getenv outside tests.
func Supervised(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	return getenv("INVOCATION_ID") != "" && getenv("VORNIK_RESTART_ON_EXIT") == "1"
}
