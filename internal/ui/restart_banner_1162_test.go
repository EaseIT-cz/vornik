package ui

import (
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1162 (found at production: vornik.cloud, whose admins have no
// shell): the restart banner showed only `systemctl --user restart vornik`.
// It now names the unit this daemon runs under, and offers the in-console
// restart when the unit declares it restarts the daemon.
func TestRestartBanner_OffersTheRestart_1162(t *testing.T) {
	pendingServer := func() *Server {
		s := NewServer(WithConfigReloader(statusReloader{
			fakeBoundedReloader: fakeBoundedReloader{outcome: config.ReloadDeferred},
			status:              config.ReloadStatus{PendingActivation: true},
		}))
		s.applyConfigEdit("project foo config")
		return s
	}
	t.Setenv("INVOCATION_ID", "abc")
	t.Setenv("VORNIK_RESTART_ON_EXIT", "1")
	v := pendingServer().restartBanner()
	if !v.Pending || !v.CanRestart || v.Restart == "" {
		t.Fatalf("supervised: %+v, want the restart offered with a command", v)
	}
	t.Setenv("VORNIK_RESTART_ON_EXIT", "")
	if v := pendingServer().restartBanner(); v.CanRestart {
		t.Fatal("an unsupervised daemon must not offer the in-console restart")
	}
}
