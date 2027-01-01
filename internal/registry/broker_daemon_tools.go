package registry

import (
	"fmt"
	"strings"
)

// GitHub #965 (github-app-channel design, "Phase 2b", "Slice 4 staging"):
// daemon tools are broker-action tools the daemon runs itself, through an
// executor registered with the broker-action worker, not as MCP tools. The
// loader and the delegate check accept them by exact name; the worker refuses
// a row of one with no executor registered.

// DaemonToolForgeCloseIssue closes an issue the weekly grooming run proposed
// and the operator approved.
const DaemonToolForgeCloseIssue = "forge.close_issue"

// IsDaemonBrokerTool reports whether tool is a daemon tool.
func IsDaemonBrokerTool(tool string) bool {
	return tool == DaemonToolForgeCloseIssue
}

// closeIssueItemSchema is the daemon's schema for one forge.close_issue batch
// item. The comment is model-drafted from untrusted issue text, so it is the
// one x-untrusted leaf, and short: 20 items must fit the 32 KiB file ceiling.
// repo may be a GitLab project in nested groups (GitHub #1137);
// ForgeIssueRepoAllowed holds a GitHub project to owner/repo.
func closeIssueItemSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"repo", "issue", "reason", "comment"},
		"properties": map[string]any{
			"repo":         map[string]any{"type": "string", "pattern": `^[A-Za-z0-9][A-Za-z0-9_.-]*(/[A-Za-z0-9][A-Za-z0-9_.-]*){1,20}$`, "maxLength": 256},
			"issue":        map[string]any{"type": "integer", "minimum": 1, "maximum": 100000000},
			"reason":       map[string]any{"enum": []any{"completed", "not_planned", "duplicate"}},
			"duplicate_of": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000000},
			"sha":          map[string]any{"type": "string", "pattern": `^[0-9a-f]{7,40}$`, "maxLength": 40},
			"comment":      map[string]any{"type": "string", "maxLength": 1000, "x-untrusted": true},
		},
	}
}

// validateDaemonProposals checks a workflow's top-level proposes (#965):
// daemon tools only, each a batch with the daemon's schema filled in, no
// standing grant; output names distinct from each other and from the broker
// block's outputs. The output, size and TTL rules are those of any proposal.
func validateDaemonProposals(props []BrokerProposal, broker *WorkflowBroker) error {
	seenAction, seenOutput := map[string]bool{}, map[string]bool{}
	if broker != nil {
		seenOutput[strings.TrimSpace(broker.Egress.Output)] = true
		for _, bp := range broker.Proposes {
			seenAction[bp.Action] = true
			seenOutput[strings.TrimSpace(bp.Output)] = true
		}
	}
	for i := range props {
		p := &props[i]
		at := fmt.Sprintf("proposes[%d]", i)
		if !IsDaemonBrokerTool(p.Tool) {
			return fmt.Errorf("%s.tool %q: only a daemon tool (%s) is proposed here; MCP and API writes go in broker.proposes", at, p.Tool, DaemonToolForgeCloseIssue)
		}
		if !brokerActionNameRE.MatchString(p.Action) {
			return fmt.Errorf("%s.action must match %s", at, brokerActionNameRE)
		}
		if seenAction[p.Action] {
			return fmt.Errorf("%s: duplicate action %q", at, p.Action)
		}
		seenAction[p.Action] = true
		if !p.Batch {
			return fmt.Errorf("%s: %s is proposed only as a batch (batch: true)", at, p.Tool)
		}
		if p.ArgsSchema != nil {
			return fmt.Errorf("%s.args_schema must be absent: the daemon owns %s's schema", at, p.Tool)
		}
		if p.Standing != nil {
			return fmt.Errorf("%s.standing is not allowed for %s: each close is approved by a person", at, p.Tool)
		}
		out := strings.TrimSpace(p.Output)
		if !isBareJSONName(out) || seenOutput[out] {
			return fmt.Errorf("%s.output must be a bare .json file name used by no other output", at)
		}
		seenOutput[out] = true
		if p.MaxArgsBytes < 0 || p.MaxArgsBytes > BrokerArgsMaxBytesCeiling {
			return fmt.Errorf("%s.max_args_bytes must be between 0 and %d", at, BrokerArgsMaxBytesCeiling)
		}
		if _, err := p.EffectiveApprovalTTL(); err != nil {
			return fmt.Errorf("%s.approval_ttl: %w", at, err)
		}
		p.ArgsSchema = closeIssueItemSchema()
		w := &brokerSchemaWalker{args: true}
		if err := w.walk(at+".args_schema", p.ArgsSchema, unitMultiplier); err != nil {
			return fmt.Errorf("%s: the daemon schema fails the walker: %w", at, err)
		}
		if _, err := CompileBrokerSchema(p.Action+"-args", p.ArgsSchema); err != nil {
			return fmt.Errorf("%s: the daemon schema does not compile: %w", at, err)
		}
	}
	return nil
}

// ValidateDaemonProposalsForTest runs the loader's top-level proposes check
// on wf, filling in the daemon schema, for other packages' tests.
func ValidateDaemonProposalsForTest(wf *Workflow) error {
	return validateDaemonProposals(wf.Proposes, wf.Broker)
}
