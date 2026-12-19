package service

import "testing"

// GitHub #1148: on a default config (retention.enabled off) the daemon still
// plans the fixed-grace sweeps (push targets, companion events, sessions,
// keys, codes), housekeeping-only; before, initRetention returned and no
// sweep ever ran. With retention on, the full plan is unchanged.
func TestInitRetention_DefaultConfigPlansHousekeeping_1148(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := newComposerWiringTestConfig(t)
		cfg.Node.Profile = "all" // the default single-node install: a worker
		cfg.Retention.Enabled = enabled
		c, err := newUnitTestContainer(t, cfg, isolatedConfigPath(t))
		if err != nil {
			t.Fatalf("NewContainer: %v", err)
		}
		if c.retentionPlan == nil {
			t.Fatalf("retention.enabled=%v: no retention plan, so no sweep would run", enabled)
		}
		if got := c.retentionPlan.housekeepingOnly; got == enabled {
			t.Fatalf("retention.enabled=%v: housekeepingOnly=%v", enabled, got)
		}
	}
}
