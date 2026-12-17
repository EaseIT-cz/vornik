package agentadmin

// GitHub #1126 (broker design, amendment 2026-12-15): define_workflow's
// expects_reply renders into the egress block and is part of the reach
// signature, so an agent setting it needs the phone approval; a workflow
// that does not set it keeps its signature.

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

func replyWF1126(tr *tree, expects bool) Change {
	return tr.render(VerbDefineWorkflow, DefineWorkflowInput{Project: "finance", Slug: "spend", Purpose: "spending",
		Steps:        []StepInput{{Name: "read", Role: "reader", Instructions: "Summarise the month's spending."}},
		Inputs:       json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"month":{"type":"string","enum":["current","previous"]}}}`),
		Egress:       egress1(),
		ExpectsReply: expects})
}

func TestDefineWorkflow1126_ExpectsReplyRendersAndNeedsApproval(t *testing.T) {
	tr := scheduleTree(t)
	plain := replyWF1126(tr, false)
	if strings.Contains(plain.Ops[0].Content, "expects_reply") {
		t.Fatalf("expects_reply rendered when unset:\n%s", plain.Ops[0].Content)
	}
	tr.apply(plain)
	tr.mustClass(replyWF1126(tr, false), Inert)
	asks := replyWF1126(tr, true)
	if !strings.Contains(asks.Ops[0].Content, "expects_reply: true") {
		t.Fatalf("not rendered:\n%s", asks.Ops[0].Content)
	}
	tr.mustClass(asks, Widening)
}

// An approved workflow that does not set expects_reply keeps the reach hash
// it had before the field existed: canonicalOf marshals the struct with
// encoding/json, and omitempty drops a false flag (review 52b1).
func TestReach1126_AnUnsetFlagDoesNotEnterTheEgressHash(t *testing.T) {
	raw, err := canonicalOf(registry.BrokerEgress{Output: "result.json", Schema: map[string]any{"type": "object"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "expects_reply") {
		t.Fatalf("an unset flag is in the canonical egress: %s", raw)
	}
	raw, _ = canonicalOf(registry.BrokerEgress{Output: "result.json", ExpectsReply: true})
	if !strings.Contains(string(raw), `"expects_reply":true`) {
		t.Fatalf("a set flag is missing from the canonical egress: %s", raw)
	}
}
