package workflowhealing

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #921 (bench arm C, 2026-11-25): a candidate whose trial failed kept
// its proposal pending, and the one-pending-proposal-per-workflow cap then
// refused every later candidate ("workflow already has a pending
// proposal"). Rejecting a candidate now rejects its pending proposal, so the
// workflow can be proposed for again.
func TestReject_FreesThePendingProposal_921(t *testing.T) {
	cr := newFakeCandidateRepo()
	seedPromoCandidate(t, cr, persistence.HealingCandidateTrialFailed, "wpr_1")
	pr := newFakeProposalRepo()
	pr.put(&persistence.WorkflowProposal{ID: "wpr_1", WorkflowID: "wf_1", Status: persistence.WorkflowProposalStatusPending})

	got, err := NewPromoter(cr, pr, nil, nil, zerolog.Nop()).Reject(context.Background(), "whc_test")
	if err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if got.Status != persistence.HealingCandidateRejected {
		t.Fatalf("candidate status = %s, want rejected", got.Status)
	}
	p, _ := pr.Get(context.Background(), "wpr_1")
	if p.Status != persistence.WorkflowProposalStatusRejected {
		t.Fatalf("proposal status = %s, want rejected (it held the workflow's one pending slot)", p.Status)
	}
}

// A candidate rejected before #921, or whose proposal could not be closed then,
// keeps a pending proposal that no page could close and that blocks the
// workflow. Rejecting it again closes the proposal. Found on the operator's
// own installation, 2026-12-26 (GitHub #1519).
func TestReject_AgainClosesTheProposalLeftOpen_1519(t *testing.T) {
	cr := newFakeCandidateRepo()
	seedPromoCandidate(t, cr, persistence.HealingCandidateRejected, "wpr_1")
	pr := newFakeProposalRepo()
	pr.put(&persistence.WorkflowProposal{ID: "wpr_1", WorkflowID: "wf_1", Status: persistence.WorkflowProposalStatusPending})
	p := NewPromoter(cr, pr, nil, nil, zerolog.Nop())
	if _, err := p.Reject(context.Background(), "whc_test"); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if got, _ := pr.Get(context.Background(), "wpr_1"); got.Status != persistence.WorkflowProposalStatusRejected {
		t.Errorf("proposal status = %s, want rejected", got.Status)
	}
	if _, err := p.Reject(context.Background(), "whc_test"); !errors.Is(err, ErrCandidateTerminal) {
		t.Errorf("with nothing left to close: %v, want ErrCandidateTerminal", err)
	}
}

// A proposal that was applied is left alone, and a missing one does not fail
// the rejection.
func TestReject_LeavesADecidedProposalAlone_921(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status persistence.WorkflowProposalStatus
		seed   bool
	}{
		{"applied", persistence.WorkflowProposalStatusApplied, true},
		{"missing", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cr := newFakeCandidateRepo()
			seedPromoCandidate(t, cr, persistence.HealingCandidateTrialFailed, "wpr_1")
			pr := newFakeProposalRepo()
			if tc.seed {
				pr.put(&persistence.WorkflowProposal{ID: "wpr_1", WorkflowID: "wf_1", Status: tc.status})
			}
			if _, err := NewPromoter(cr, pr, nil, nil, zerolog.Nop()).Reject(context.Background(), "whc_test"); err != nil {
				t.Fatalf("Reject: %v", err)
			}
			if len(pr.decided) != 0 {
				t.Fatalf("decided %v, want nothing", pr.decided)
			}
		})
	}
}

// The approved proposal of a rejected candidate is closed, for a candidate
// rejected now and for one rejected earlier. Incident: the operator's candidate
// was rejected, its approved proposal could not be closed from any page and
// could still be applied over months of changes (GitHub #1538).
func TestReject_ClosesAnApprovedProposal_1538(t *testing.T) {
	for _, status := range []persistence.HealingCandidateStatus{persistence.HealingCandidateTrialFailed, persistence.HealingCandidateRejected} {
		cr := newFakeCandidateRepo()
		seedPromoCandidate(t, cr, status, "wpr_1")
		pr := newFakeProposalRepo()
		pr.put(&persistence.WorkflowProposal{ID: "wpr_1", WorkflowID: "wf_1", Status: persistence.WorkflowProposalStatusApproved})
		if _, err := NewPromoter(cr, pr, nil, nil, zerolog.Nop()).Reject(context.Background(), "whc_test"); err != nil {
			t.Fatalf("%s: Reject: %v", status, err)
		}
		if len(pr.decided) != 1 {
			t.Fatalf("%s: decided %v, want the proposal closed", status, pr.decided)
		}
	}
}
