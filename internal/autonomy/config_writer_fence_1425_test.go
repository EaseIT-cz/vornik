package autonomy

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/configlock"
)

// GitHub #1425 (found at review): on a daemon that is not the config writer,
// "/autopilot on" answered "enabled" although nothing could be saved. The
// person who switches is told; switching off still stops the loop here.
func TestConfigWriterFence1425_AutopilotSwitchSaysItWasRefused(t *testing.T) {
	reg := registryWithProject(t, "p1", "autonomy:\n  enabled: false\n  goal: \"do stuff\"\n  pollInterval: \"1h\"\n")
	m := New(nil, reg, &mockTaskRepo{}, nil)
	t.Cleanup(m.Stop)
	refuse := func(context.Context) (bool, string) { return false, "lease held by node-b" }
	t.Cleanup(func() { configlock.SetWriterCheck(nil) })

	configlock.SetWriterCheck(refuse)
	if err := m.EnableProject("p1"); !errors.Is(err, configlock.ErrNotConfigWriter) {
		t.Errorf("EnableProject: err = %v, want ErrNotConfigWriter", err)
	}
	if m.ActiveLoops() != 0 || m.IsAutonomyEnabled("p1") {
		t.Error("a refused switch-on started the loop")
	}

	configlock.SetWriterCheck(nil)
	if err := m.EnableProject("p1"); err != nil {
		t.Fatal(err)
	}
	configlock.SetWriterCheck(refuse)
	if err := m.DisableProject("p1"); !errors.Is(err, configlock.ErrNotConfigWriter) {
		t.Errorf("DisableProject: err = %v, want ErrNotConfigWriter", err)
	}
	if m.ActiveLoops() != 0 || m.IsAutonomyEnabled("p1") {
		t.Error("switch-off did not stop the loop on this daemon")
	}
}
