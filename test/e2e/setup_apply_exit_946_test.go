//go:build e2e_http
// +build e2e_http

package e2e_test

// #946: POST /api/v1/setup/apply answered 202 and the daemon exited 0, so
// systemd's Restart=on-failure left it down. service.Run read the restart
// flag before the container ran (Go evaluates call arguments left to right).
// Found on a clean Fedora 45 VM (2026-11-27); this lane runs the real binary
// and reads its exit status, which no #758 test did.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28.

import (
	"net/http"
	"testing"
	"time"
)

func TestSetupApply946_ARequestedRestartExits75(t *testing.T) {
	d := layout879(t)
	// What systemd and the shipped unit give the daemon: a supervisor that
	// restarts it (setup_apply_758.go, supervisedRestart).
	d.env = []string{"INVOCATION_ID=e2e946", "VORNIK_RESTART_ON_EXIT=1"}
	d.start(t)
	d.waitHealthy(t)

	if code, body := d.do(t, http.MethodPost, "/api/v1/setup/apply", ""); code != http.StatusAccepted {
		t.Fatalf("setup/apply = %d %s, want 202", code, body)
	}
	select {
	case <-d.exited:
	case <-time.After(60 * time.Second):
		t.Fatalf("the daemon did not exit within 60 s of setup/apply:\n%s", d.log())
	}
	if got := d.cmd.ProcessState.ExitCode(); got != 75 {
		t.Fatalf("after setup/apply the daemon exited %d, want 75 (EX_TEMPFAIL, which Restart=on-failure restarts):\n%s", got, d.log())
	}
}
