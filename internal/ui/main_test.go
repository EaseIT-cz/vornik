package ui

import (
	"os"
	"testing"

	"vornik.io/vornik/internal/svcunit"
)

// userUnitCgroup is the cgroup of a daemon run as the quickstart's systemd
// user unit, the audience most page tests describe.
const userUnitCgroup = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/vornik.service\n"

// TestMain pins the unit the pages name (GitHub #1162). The 2026.12.5 full CI
// run failed TestSetupPage_RestartGuidanceIncludesCommand and
// TestSetup758_UseCasesSayWhetherTheirProjectExists: they passed on a
// developer's machine, where the test process sits in a user session, and
// failed on the runner, where it sits under the runner's own service, so
// svcunit.Detect named that service's command.
func TestMain(m *testing.M) {
	detectUnit = func() svcunit.Commands { return svcunit.FromCgroup(userUnitCgroup) }
	os.Exit(m.Run())
}
