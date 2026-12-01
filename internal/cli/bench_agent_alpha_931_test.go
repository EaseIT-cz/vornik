package cli

// #931: the report names the alpha a run was sized at.

import (
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

func TestBenchAgentReport931_ResolvableLineNamesAlpha(t *testing.T) {
	if got := resolvableLine(agentbench.PowerCheck{ResolvableDelta: 0.0982, AvailablePairs: 41, Alpha: 0.025}); got != "resolvable delta\t0.0982 at 41 pairs, alpha 0.025" {
		t.Errorf("at alpha 0.025: %q", got)
	}
	if got := resolvableLine(agentbench.PowerCheck{ResolvableDelta: 0.0893, AvailablePairs: 41}); got != "resolvable delta\t0.0893 at 41 pairs, alpha 0.05" {
		t.Errorf("at the default: %q", got)
	}
}
