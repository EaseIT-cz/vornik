package service

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/configassist"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #930, config-assistant design §6.3.4e: the evidence runs the API
// layer renders must survive the adapter into the engine's request; without
// this, every engine test passes while the evidence never arrives.
//
// Found at: e2e-lane (the #809 bench daemon)
// Regression test at: unit (the adapter, between the producer and the engine)
// Lower because: the adapter is the one hop the API and engine tests do not
// cross; a bench round takes hours.

type capturingHealingEngine struct{ got configassist.HealingRequest }

func (c *capturingHealingEngine) ProposeForHealing(_ context.Context, req configassist.HealingRequest) (*configassist.Result, error) {
	c.got = req
	return &configassist.Result{Proposal: &persistence.ControlPlaneProposal{ID: "cpp_1"}}, nil
}

func TestHealingAdapter_CarriesEvidenceRuns_930(t *testing.T) {
	eng := &capturingHealingEngine{}
	a := &healingComparisonAdapter{engine: eng}
	in := configassist.HealingRequest{
		ProjectID: "p", WorkflowID: "w", Reason: "rate rose", EvidenceExecutionIDs: []string{"e1", "e2"},
		EvidenceRuns:   []configassist.EvidenceRun{{ExecutionID: "e1", TaskStatus: "FAILED"}},
		EvidenceUnread: 1, EvidenceRunsCut: 3,
	}
	if _, err := a.ProposeForHealing(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	g := eng.got
	if len(g.EvidenceRuns) != 1 || g.EvidenceRuns[0].ExecutionID != "e1" || g.EvidenceUnread != 1 || g.EvidenceRunsCut != 3 {
		t.Fatalf("the adapter dropped the evidence: %+v", g)
	}
	if g.ProjectID != "p" || g.WorkflowID != "w" || g.Reason != "rate rose" || len(g.EvidenceExecutionIDs) != 2 {
		t.Fatalf("the adapter changed the request: %+v", g)
	}
	if !g.Shadow {
		t.Fatal("the adapter must keep Shadow: the producer files the healing proposal itself")
	}
}
