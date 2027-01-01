package cli

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1004 finding 11 (design §12.47 item 3): compare shows each arm's
// agent model limits, since a model comparison may differ in them.
func TestServingLimitsLine1004(t *testing.T) {
	if got := servingLimitsLine(&agentbench.ServingLimits{Model: "m"}); !strings.Contains(got, "no model_limits entry") {
		t.Fatalf("a missing entry read as %q", got)
	}
	got := servingLimitsLine(&agentbench.ServingLimits{Model: "m", ContextSize: 32768, Reasoning: "high", HasEntry: true})
	if got != "m: context 32768, max tokens default, reasoning high" {
		t.Fatalf("line %q", got)
	}
	// GitHub #1259: a thinking cap is an arm's setting too.
	got = servingLimitsLine(&agentbench.ServingLimits{Model: "m", Reasoning: "xhigh", ReasoningBudgetTokens: 2048, HasEntry: true})
	if !strings.HasSuffix(got, "reasoning xhigh, thinking cap 2048") {
		t.Errorf("the cap is missing: %q", got)
	}
	if !strings.Contains(servingLimitsLine(nil), "not recorded") {
		t.Fatal("a journal without limits must say so")
	}
}
