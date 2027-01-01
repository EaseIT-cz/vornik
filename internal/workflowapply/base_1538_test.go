package workflowapply

import (
	"context"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1538. Incident, 2026-12-26: a proposal of 31 May, written against
// version 1.0 of a workflow, was approved and applied. It replaced the whole
// file, undid seven months of changes and added a step with a role no project
// had, so every task sent to the workflow failed.
func TestApply1538_RefusesWithoutWriting(t *testing.T) {
	noRole := errors.New("no such role")
	for name, tc := range map[string]struct {
		deployed string
		edit     func(*persistence.WorkflowProposal)
		check    func(*registry.Workflow) error
		want     error
	}{
		"changed since":         {genome("research", "edited later"), nil, nil, ErrWorkflowChanged},
		"base not recorded":     {genome("research", "prior"), func(p *persistence.WorkflowProposal) { p.BaseHash = "" }, nil, ErrWorkflowChanged},
		"deployed unreadable":   {"not a workflow", nil, nil, ErrWorkflowChanged},
		"proposal not valid":    {genome("research", "prior"), func(p *persistence.WorkflowProposal) { p.ProposalYAML = "---\nworkflowId: research\n---\n" }, nil, ErrProposalUnusable},
		"another workflow":      {genome("research", "prior"), func(p *persistence.WorkflowProposal) { p.ProposalYAML = genome("other", "x") }, nil, ErrProposalUnusable},
		"a role nobody defines": {genome("research", "prior"), nil, func(*registry.Workflow) error { return noRole }, noRole},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newStubProposalRepo()
			p := approvedFixture("wpr-1", "research")
			if tc.edit != nil {
				tc.edit(p)
			}
			_ = repo.Insert(context.Background(), p)
			w := &stubWriter{files: map[string]string{"research": tc.deployed}}
			_, err := NewApplier(repo, w, &stubReloader{}, ApplierConfig{CheckChange: tc.check}).Apply(context.Background(), "wpr-1", "op")
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "nothing was written") {
				t.Fatalf("Apply = %v, want %v", err, tc.want)
			}
			if w.gotWorkflowID != "" || repo.markCalled != "" {
				t.Fatal("a refused apply wrote the file or stamped the row")
			}
		})
	}
}
