package service

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/controlplane"
)

// GitHub #1063 (control-plane apply design, amendment #859, note
// 2026-12-10): the engine's reload bound comes from the container. Zero, the
// production value, leaves the engine on DefaultReloadTimeout; a test sets a
// wider bound so a loaded host fails only on a real hang. Found 2026-12-09:
// TestTestConnection_ProbeAPIChecksApprovalItself timed out one reload at
// 10 s in a batch gate's make test beside parallel lanes; alone it takes
// 0.7 s.
func TestProposalApplierReloadTimeoutSeam_1063(t *testing.T) {
	f := newAgentAdminFixture(t)
	if e := f.c.newProposalApplier(); e == nil || e.ReloadTimeout != agentAdminReloadTimeout {
		t.Fatalf("the fixture's engine bound: %v, want %v", e, agentAdminReloadTimeout)
	}
	f.c.controlPlaneReloadTimeout = 0
	if e := f.c.newProposalApplier(); e == nil || e.ReloadTimeout != 0 {
		t.Fatalf("an unset bound must stay zero (the engine's default, %v): %v", controlplane.DefaultReloadTimeout, e.ReloadTimeout)
	}
	if agentAdminReloadTimeout < 30*time.Second {
		t.Fatalf("the fixture's bound %v is too tight to absorb a loaded host", agentAdminReloadTimeout)
	}
}
