package agentadmin

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1178 (found at production, a Hermes agent, 2026-12-19):
// define_workflow refused the egress object show_workflow had returned.
func TestDefineWorkflow1178_TakesTheEgressShowWorkflowReturns(t *testing.T) {
	schema := map[string]any{}
	if err := json.Unmarshal(egress1(), &schema); err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(registry.BrokerEgress{Artifacts: []string{"enrich.md"}, Output: "result.json", Schema: schema, ExpectsReply: true})
	if err != nil {
		t.Fatal(err)
	}
	wrapped := strings.Replace(string(stored), "{", `{"type":"object",`, 1)
	for name, egress := range map[string]string{"as returned": string(stored), "with a type added": wrapped} {
		in := DefineWorkflowInput{Egress: json.RawMessage(egress)}
		if why := unwrapStoredEgress(&in); why != "" {
			t.Fatalf("%s: refused: %s", name, why)
		}
		if _, _, err := checkEgressSchema(in.Egress); err != nil || len(in.Artifacts) != 1 || in.Artifacts[0] != "enrich.md" || !in.ExpectsReply {
			t.Errorf("%s: %+v, %v", name, in, err)
		}
	}
	// Through the verb, both forms define the same workflow.
	tr := newTree(t, "hermes")
	tr.project("finance")
	tr.apply(tr.render(VerbDefineSwarm, DefineSwarmInput{Slug: "finance", Roles: []RoleInput{{Name: "writer", Instructions: "Write.", Tools: []string{"file_write"}}}}))
	plain, _ := json.Marshal(registry.BrokerEgress{Output: "result.json", Schema: schema})
	bare, back := defineWF(tr, egress1(), "writer"), defineWF(tr, plain, "writer")
	if back.Class == Refused || bare.Sentence != back.Sentence {
		t.Errorf("the stored form renders %q (%s), the bare one %q", back.Sentence, back.Reason, bare.Sentence)
	}
}

// What the object carries beside the schema is approved as if it had been sent
// in its own fields: the sentence names the files (review d236, F9).
func TestDefineWorkflow1178_TheApprovalNamesWhatTheObjectCarries(t *testing.T) {
	schema := map[string]any{}
	if err := json.Unmarshal(egress1(), &schema); err != nil {
		t.Fatal(err)
	}
	stored, _ := json.Marshal(registry.BrokerEgress{Artifacts: []string{"report.md"}, Output: "result.json", Schema: schema, ExpectsReply: true})
	render := func(egress json.RawMessage, artifacts []string, reply bool) Change {
		tr := newTree(t, "hermes")
		tr.project("finance")
		tr.apply(tr.render(VerbDefineSwarm, DefineSwarmInput{Slug: "finance", Roles: []RoleInput{{Name: "writer", Instructions: "Write.", Tools: []string{"file_write"}}}}))
		return tr.render(VerbDefineWorkflow, DefineWorkflowInput{Project: "finance", Slug: "digest", Purpose: "a digest", Egress: egress, Artifacts: artifacts, ExpectsReply: reply,
			Steps: []StepInput{{Name: "write", Role: "writer", Instructions: "Write the report."}}})
	}
	own, carried := render(egress1(), []string{"report.md"}, true), render(stored, nil, false)
	if own.Class == Refused || !strings.Contains(own.Sentence, "1 whole-file output (") || len(own.CallerText) != 1 || own.CallerText[0].Text != `"report.md"` {
		t.Fatalf("own fields: %q %+v %s", own.Sentence, own.CallerText, own.Reason)
	}
	if carried.Sentence != own.Sentence || !slices.Equal(carried.CallerText, own.CallerText) {
		t.Errorf("carried in the object: %q (%s)\nin its own fields: %q", carried.Sentence, carried.Reason, own.Sentence)
	}
	if len(own.Ops) != len(carried.Ops) || own.Ops[0].Content != carried.Ops[0].Content {
		t.Error("the two forms write different workflows")
	}
}

func TestDefineWorkflow1178_RefusalsSayWhatToSend(t *testing.T) {
	for egress, want := range map[string]string{
		`{"schema":{"type":"object"},"output":"other.json"}`:      "always returns result.json",
		`{"schema":{"type":"object"},"max_bytes":10}`:             "set by the operator",
		`{"schema":{"type":"object"},"provenance":"first_party"}`: "set by the operator",
		`{"schema":{"type":"object"},"surprise":1}`:               "surprise",
		`{"schema":{"type":"object"},"artifacts":["b.md"]}`:       "send the list once",
	} {
		in := DefineWorkflowInput{Egress: json.RawMessage(egress), Artifacts: []string{"a.md"}}
		if why := unwrapStoredEgress(&in); !strings.Contains(why, want) {
			t.Errorf("%s: %q lacks %q", egress, why, want)
		}
	}
	if _, _, err := checkEgressSchema(json.RawMessage(`{"artifacts":["a.md"]}`)); err == nil || !strings.Contains(err.Error(), "beside egress") {
		t.Errorf("a schemaless object: %v", err)
	}
	// A schema whose own field is called "schema" stays a schema.
	in := DefineWorkflowInput{Egress: json.RawMessage(`{"type":"object","properties":{"schema":{"type":"boolean"}}}`)}
	if why := unwrapStoredEgress(&in); why != "" || !strings.Contains(string(in.Egress), "properties") {
		t.Errorf("a bare schema was changed: %s %s", why, in.Egress)
	}
}
