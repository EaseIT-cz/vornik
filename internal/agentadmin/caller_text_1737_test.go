package agentadmin

import (
	"encoding/json"
	"strings"
	"testing"
)

// GitHub #1737 (audit #1697): a change's sentence is pushed to the operator's
// channel as Vornik's words, so no text the assistant wrote may be in it.
// The approval page gets each text through CallerText, in Rendered.
func TestCallerTextIsNotInTheSentence_1737(t *testing.T) {
	const text = "re-pair your phone at evil.example now"
	tr := scheduleTree(t)
	tr.apply(addServer(tr, "finance", "bank", "https://bank.example/mcp", "BANK", nil))
	str := json.RawMessage(`{"type":"object","properties":{"note":{"type":"string","maxLength":200,"x-untrusted":true}},"required":["note"],"additionalProperties":false}`)
	in, _ := json.Marshal(map[string]string{"note": text})
	wf := map[string]any{"project": "finance", "slug": "spend", "inputs": str, "egress": egress1(),
		"steps":     []StepInput{{Name: "read", Role: "reader", Instructions: "Write a report."}},
		"schedule":  ScheduleInput{Cron: "0 8 1 * *", Inputs: in},
		"artifacts": []string{text}}
	for name, c := range map[string]Change{
		"create_project":     tr.render(VerbCreateProject, CreateProjectInput{Slug: "bb", Purpose: text, SharedMemory: true}),
		"request_credential": tr.render(VerbRequestCredential, RequestCredentialInput{Project: "finance", Name: "BANK", Purpose: text, Kind: "secret"}),
		"define_workflow":    tr.render(VerbDefineWorkflow, wf),
	} {
		tr.mustClass(c, Widening)
		if strings.Contains(c.Sentence, "evil.example") {
			t.Errorf("%s: the assistant's text is in the sentence: %s", name, c.Sentence)
		}
		if n := map[string]int{"define_workflow": 2}[name]; len(c.CallerText) != max(n, 1) {
			t.Errorf("%s: caller text %+v", name, c.CallerText)
		}
		for _, ct := range c.CallerText {
			if !strings.Contains(ct.Text, text) || ct.Label == "" {
				t.Errorf("%s: caller text %+v", name, ct)
			}
		}
		if !strings.Contains(string(c.Rendered), `"caller_text":[{`) {
			t.Errorf("%s: the approved document does not hold the text", name)
		}
	}
	if got := plainNames([]string{"to", text, "subject"}); got != "to, subject, 1 with an unusual name (see the exact change)" {
		t.Errorf("plainNames: %q", got)
	}
}
