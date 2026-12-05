package agenthealth

import (
	"errors"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1014: a direct agent call's template rejection (topology 1) is
// recorded as reachable, not as a failure, and is counted for the doctor
// even when this breaker is disabled.
func TestTemplateRejection1014_AgentBreaker(t *testing.T) {
	raw := errors.New("HTTP 500: Error: Jinja Exception: Conflicting thinking settings: enable_thinking=false with reasoning_effort=low")
	r := newReg(agentCfg(), true)
	for i := 0; i < 10; i++ {
		r.Record("m1014-agent", false, raw)
	}
	if permitted, _, _ := r.Gate("m1014-agent"); !permitted {
		t.Fatal("template rejections opened the agent breaker")
	}
	off := newReg(agentCfg(), false)
	off.Record("m1014-off", false, raw)
	counted := map[string]int{}
	for _, tr := range chat.TemplateRejections() {
		counted[tr.Model] = tr.Count
	}
	if counted["m1014-agent"] != 10 || counted["m1014-off"] != 1 {
		t.Fatalf("counts %v; want 10 for the enabled breaker and 1 for the disabled one", counted)
	}
}
