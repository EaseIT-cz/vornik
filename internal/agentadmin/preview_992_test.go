package agentadmin

import (
	"encoding/json"
	"strings"
	"testing"
)

const month992 = `{"type":"object","additionalProperties":false,"required":["month"],"properties":{"month":{"type":"string","enum":["current","previous"]}}}`

func wf992(previewInputs string, schedule *ScheduleInput) DefineWorkflowInput {
	return DefineWorkflowInput{Project: "finance", Slug: "spend", Purpose: "spending", Inputs: json.RawMessage(month992), Egress: egress1(),
		Steps:    []StepInput{{Name: "read", Role: "reader", Instructions: "Summarise the month's spending."}},
		Schedule: schedule, PreviewInputs: json.RawMessage(previewInputs)}
}

func (tr *tree) preview992(in DefineWorkflowInput) (*Preview, string) {
	tr.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		tr.t.Fatal(err)
	}
	pv, why, err := tr.r.PreviewOf(tr.state(), raw)
	if err != nil {
		tr.t.Fatal(err)
	}
	return pv, why
}

// GitHub #992: preview_inputs are checked when the assistant files them, and
// change neither the workflow file nor what the person approves.
func TestDefineWorkflow992_PreviewInputs(t *testing.T) {
	tr := scheduleTree(t)
	with, without := tr.render(VerbDefineWorkflow, wf992(`{"month":"previous"}`, nil)), tr.render(VerbDefineWorkflow, wf992("", nil))
	tr.mustClass(with, Widening)
	if with.Ops[0].Content != without.Ops[0].Content || with.Grant.Workflows["hermes--finance--spend"] != without.Grant.Workflows["hermes--finance--spend"] {
		t.Error("preview_inputs changed the workflow or its reach")
	}
	if !strings.Contains(string(with.Rendered), "previous") {
		t.Error("the request does not hold preview_inputs")
	}
	for bad, want := range map[string]string{
		`{"month":"never"}`: "preview_inputs do not match the inputs schema",
		`{"year":"2026"}`:   "preview_inputs do not match the inputs schema",
		`{"month":"` + strings.Repeat("x", maxSchemaBytes) + `"}`: "preview_inputs are over",
	} {
		if c := tr.render(VerbDefineWorkflow, wf992(bad, nil)); c.Class != Refused || !strings.Contains(c.Reason, want) {
			t.Errorf("%.40s: %s %q", bad, c.Class, c.Reason)
		}
	}
}

// What a preview runs on, and every reason there is none. The state decides:
// a role or tool that is not approved now refuses.
func TestPreviewOf992(t *testing.T) {
	tr := scheduleTree(t)
	pv, why := tr.preview992(wf992(`{"month":"previous"}`, nil))
	if why != "" || string(pv.Inputs) != `{"month":"previous"}` || pv.ProjectID != "hermes--finance" || pv.Workflow.ID != "hermes--finance--spend" ||
		pv.ReachHash == "" || len(pv.Models) != 1 {
		t.Fatalf("%+v %q", pv, why)
	}
	pv, why = tr.preview992(wf992(`{"month":"previous"}`, &ScheduleInput{Cron: "0 8 1 * *", Inputs: json.RawMessage(`{"month":"current"}`)}))
	if why != "" || string(pv.Inputs) != `{"month":"current"}` {
		t.Errorf("a schedule's inputs do not win: %+v %q", pv, why)
	}
	if _, why = tr.preview992(wf992("", nil)); !strings.Contains(why, "no inputs") {
		t.Errorf("required inputs and none given: %q", why)
	}
	none := wf992("", nil)
	none.Inputs = nil
	if pv, why = tr.preview992(none); why != "" || string(pv.Inputs) != `{}` {
		t.Errorf("a workflow without inputs: %+v %q", pv, why)
	}
	doc := wf992("", nil)
	doc.Inputs = json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"list":{"type":"string","x-untrusted-document":{"max_bytes":1000,"media_type":"text/markdown"}}}}`)
	if _, why = tr.preview992(doc); !strings.Contains(why, "document") {
		t.Errorf("a document input: %q", why)
	}
	unknown := wf992(`{"month":"previous"}`, nil)
	unknown.Steps[0].Role = "writer"
	if _, why = tr.preview992(unknown); !strings.Contains(why, "could not be applied now") {
		t.Errorf("an unknown role: %q", why)
	}
	st := tr.state()
	st.Projects["hermes--finance"].LoadedSwarm.Roles[0].Permissions.AllowedTools = []string{"file_write", "mcp__bank__balance"}
	raw, _ := json.Marshal(wf992(`{"month":"previous"}`, nil))
	if _, why, err := tr.r.PreviewOf(st, raw); err != nil || why == "" {
		t.Errorf("a role with a tool nobody approved: %q %v", why, err)
	}
	tr = scheduleTree(t)
	tr.apply(tr.render(VerbDefineWorkflow, wf992(`{"month":"previous"}`, nil)))
	if _, why = tr.preview992(wf992(`{"month":"previous"}`, nil)); !strings.Contains(why, "no approval") {
		t.Errorf("an approved, unchanged workflow: %q", why)
	}
}
