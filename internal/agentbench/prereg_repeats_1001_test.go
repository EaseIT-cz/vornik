package agentbench

import "testing"

// GitHub #1001 (public agent benchmark design §8.5): the repeat count is
// pre-registered, and a pre-registration without one hashes exactly as it
// did before the field existed.
func TestPreRegistrationRepeatsKeepsOldHashes1001(t *testing.T) {
	p := PreRegistration{Kind: RunKindComparison, Arms: []string{"a", "b"}, Metric: "m", TargetDelta: 0.1,
		SigmaD: 0.4, SigmaN: 10, ComputedPairs: 100, Rationale: "r"}
	before, err := p.Hash()
	if err != nil {
		t.Fatal(err)
	}
	p.Repeats = 0
	if after, _ := p.Hash(); after != before {
		t.Fatal("Repeats zero changed the hash: older pre-registrations would read as edited")
	}
	p.Repeats = 3
	if with, _ := p.Hash(); with == before {
		t.Fatal("a repeat count must be part of what the hash commits to")
	}
}
