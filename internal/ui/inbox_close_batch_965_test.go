package ui

// GitHub #965 ("Slice 4 staging", item 5): the /inbox card of a per-item
// close row finds its top-level batch proposal, so the model-drafted comment
// is marked untrusted; a broker proposal still matches only exactly.

import (
	"testing"

	"vornik.io/vornik/internal/registry"
)

func TestInboxCloseBatch965_CardFindsItsProposal(t *testing.T) {
	wf := &registry.Workflow{ID: "issue-triage", Proposes: []registry.BrokerProposal{{
		Action: "forge_close_issue", Tool: registry.DaemonToolForgeCloseIssue, Output: "close-proposals.json", Batch: true}}}
	if err := registry.ValidateDaemonProposalsForTest(wf); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"forge_close_issue_12_a1b2c3", "forge_close_issue", "forge_close_issue_invalid_0"} {
		p, ok := proposalForRow(wf, kind)
		if !ok {
			t.Fatalf("kind %s found no proposal", kind)
		}
		if got := p.UntrustedArgPaths(); len(got) != 1 || got[0] != "comment" {
			t.Fatalf("kind %s: untrusted %v", kind, got)
		}
	}
	if _, ok := proposalForRow(wf, "forge_close_issuex"); ok {
		t.Fatal("a kind must be the action or start with action_")
	}
	bw := &registry.Workflow{ID: "mail", Broker: &registry.WorkflowBroker{Proposes: []registry.BrokerProposal{{Action: "gmail_reply"}}}}
	if _, ok := proposalForRow(bw, "gmail_reply_1"); ok {
		t.Fatal("a broker proposal matches only its exact action")
	}
	if _, ok := proposalForRow(bw, "gmail_reply"); !ok {
		t.Fatal("a broker proposal still matches exactly")
	}
}
