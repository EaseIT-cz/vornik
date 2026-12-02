package registry

// GitHub #965 (github-app-channel design, "Phase 2b", "Slice 4 staging" and
// "where the proposal is declared", option C): a daemon-tool proposal is
// declared in the workflow's top-level proposes, only as a batch with the
// daemon's own schema; broker.proposes refuses it, so declaring it never
// makes a broker workflow (and the delegate check, which reads only
// broker.proposes, never sees it).

import (
	"strings"
	"testing"
)

func closeBatch() BrokerProposal {
	return BrokerProposal{Action: "forge_close_issue", Tool: DaemonToolForgeCloseIssue, Output: "close-proposals.json",
		Batch: true, MaxArgsBytes: 32768, ApprovalTTL: "168h"}
}

func TestDaemonTool965_TopLevelCloseBatchLoads(t *testing.T) {
	props := []BrokerProposal{closeBatch()}
	if err := validateDaemonProposals(props, nil); err != nil {
		t.Fatalf("the close batch must load at the top level: %v", err)
	}
	if props[0].ArgsSchema == nil {
		t.Fatal("the loader fills in the daemon's own args schema")
	}
	if got := props[0].UntrustedArgPaths(); len(got) != 1 || got[0] != "comment" {
		t.Fatalf("the model-drafted comment must be the one untrusted field, got %v", got)
	}
}

func TestDaemonTool965_TopLevelRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		mut        func(*BrokerProposal)
	}{
		{"without batch", "batch", func(p *BrokerProposal) { p.Batch = false }},
		{"with its own schema", "args_schema", func(p *BrokerProposal) { p.ArgsSchema = map[string]any{"type": "object"} }},
		{"with standing", "standing", func(p *BrokerProposal) { p.Standing = &BrokerStanding{} }},
		{"an MCP tool", "daemon tool", func(p *BrokerProposal) { p.Tool = "mcp__w__send" }},
		{"another non-MCP tool", "daemon tool", func(p *BrokerProposal) { p.Tool = "forge.reopen_issue" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := closeBatch()
			tc.mut(&p)
			err := validateDaemonProposals([]BrokerProposal{p}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal naming %q, got %v", tc.want, err)
			}
		})
	}
}

// Each list has one kind: broker.proposes refuses a daemon tool, so a
// workflow that proposes closes is not a broker workflow.
func TestDaemonTool965_BrokerProposesRefusesTheDaemonTool(t *testing.T) {
	src := validBrokerYAML + "proposes:\n  - action: forge_close_issue\n    tool: forge.close_issue\n    output: close-proposals.json\n    batch: true\n"
	err := parseBroker(t, src).Validate()
	if err == nil || !strings.Contains(err.Error(), "top-level proposes") {
		t.Fatalf("got %v", err)
	}
	src = validBrokerYAML + "proposes:" + strings.Replace(validProposal, "    output: proposal.json\n", "    output: proposal.json\n    batch: true\n", 1)
	if err := parseBroker(t, src).Validate(); err == nil || !strings.Contains(err.Error(), "batch") {
		t.Fatalf("batch on an MCP tool must be refused: %v", err)
	}
}

// Review 8d48 F1/F3: the top-level loader runs every field check a broker
// proposal has (here: a bad approval_ttl), and a top-level list may sit
// beside a broker block without sharing an action or an output.
func TestDaemonTool965_TopLevelFieldChecksAndCoexistence(t *testing.T) {
	p := closeBatch()
	p.ApprovalTTL = "forever"
	if err := validateDaemonProposals([]BrokerProposal{p}, nil); err == nil || !strings.Contains(err.Error(), "approval_ttl") {
		t.Fatalf("a bad approval_ttl must fail load: %v", err)
	}
	b := parseBroker(t, validBrokerYAML+"proposes:"+validProposal)
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := validateDaemonProposals([]BrokerProposal{closeBatch()}, b); err != nil {
		t.Fatalf("a top-level close batch beside a broker block must load: %v", err)
	}
	clash := closeBatch()
	clash.Output = "proposal.json" // the broker proposal's output
	if err := validateDaemonProposals([]BrokerProposal{clash}, b); err == nil || !strings.Contains(err.Error(), "output") {
		t.Fatalf("an output shared with the broker block must be refused: %v", err)
	}
}
