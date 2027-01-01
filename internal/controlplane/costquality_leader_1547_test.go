package controlplane

import (
	"context"
	"testing"
)

type gate1547 bool

func (g gate1547) IsLeader() bool { return bool(g) }

// GitHub #1547: the worker ran on every node of a cluster, and two nodes that
// read the same figures could file one proposal twice.
func TestCostQualityWorker1547_OnlyTheLeaderProposes(t *testing.T) {
	proposals := &fakeProposals{}
	for _, leads := range []gate1547{false, true} {
		w := newCQWorker(proposals, true, true)
		w.LeaderGate = leads
		w.tick(context.Background())
	}
	if n := len(proposals.created); n != 1 {
		t.Errorf("two nodes filed %d proposals, want 1", n)
	}
}
