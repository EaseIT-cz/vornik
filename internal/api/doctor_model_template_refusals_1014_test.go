package api

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1014: model_template_refusals warns for a model whose template
// refused requests since start, naming the config key, and never an endpoint.
// The chat package's records are process-wide, so the check's output is
// matched per model rather than asserted empty.
func TestModelTemplateRefusals1014(t *testing.T) {
	h := &DoctorHandlers{}
	before := h.checkModelTemplateRefusals()
	if before.Name != "model_template_refusals" {
		t.Fatalf("name %q", before.Name)
	}
	chat.NoteTemplateRejection("m1014-doctor")
	got := h.checkModelTemplateRefusals()
	if got.Status != "WARNING" {
		t.Fatalf("status %s after a rejection", got.Status)
	}
	var line string
	for _, it := range got.Items {
		if strings.HasPrefix(it, "m1014-doctor:") {
			line = it
		}
	}
	if line == "" || !strings.Contains(line, "1 request(s) refused") ||
		!strings.Contains(line, "runtime.agent_llm.model_limits.m1014-doctor.reasoning_template_variable") {
		t.Fatalf("item %q in %v", line, got.Items)
	}
}

func TestModelTemplateRefusals1014_Lines(t *testing.T) {
	ok := modelTemplateRefusals(nil, nil)
	if ok.Status != "OK" || len(ok.Items) != 0 {
		t.Fatalf("empty records: %+v", ok)
	}
	got := modelTemplateRefusals(
		[]chat.LearnedTemplateVariable{{Model: "qwen4-35b", Variable: "enable_thinking", Others: 1}},
		[]chat.TemplateRejection{{Model: "broken-m", Count: 7, Last: time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)}})
	if got.Status != "WARNING" || len(got.Items) != 2 {
		t.Fatalf("%+v", got)
	}
	learned, rejected := got.Items[0], got.Items[1]
	for _, want := range []string{"qwen4-35b:", "until Vornik sent enable_thinking", "1 other variable(s)",
		"runtime.agent_llm.model_limits.qwen4-35b.reasoning_template_variable: enable_thinking"} {
		if !strings.Contains(learned, want) {
			t.Errorf("learned line lacks %q: %s", want, learned)
		}
	}
	for _, want := range []string{"broken-m: 7 request(s) refused", "2026-12-05T01:00:00Z", "check the template the server loads"} {
		if !strings.Contains(rejected, want) {
			t.Errorf("rejection line lacks %q: %s", want, rejected)
		}
	}
}
