package registry

import (
	"strings"
	"testing"
)

// GitHub #869 (reasoning control design B2): a role may set reasoning to one
// of the levels. Anything else is refused at load, so a typo cannot silently
// leave a model reasoning at its default. xhigh and max since GitHub #1259;
// the refusal lists the levels.
//
// Found at: production (companion reviews failed on the output cap).
// Regression test at: unit. Lower because: the value is validated here.
func TestSwarmValidate_Reasoning_869(t *testing.T) {
	for _, tc := range []struct{ level, wantErr string }{
		{"", ""}, {"off", ""}, {"low", ""}, {"medium", ""}, {"high", ""}, {"xhigh", ""}, {"max", ""},
		{"none", "reasoning"}, {"LOW", "reasoning"}, {"ultra", "off, low, medium, high, xhigh, max"},
	} {
		s := &Swarm{ID: "s", Roles: []SwarmRole{{Name: "reviewer", Runtime: SwarmRoleRuntime{Image: "img"}, Reasoning: tc.level}}}
		err := s.Validate("s.md")
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%q: want valid, got %v", tc.level, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%q: want an error mentioning %q, got %v", tc.level, tc.wantErr, err)
		}
	}
}

// GitHub #1259: a role's thinking cap; a negative one is refused at load.
func TestSwarmValidate_ReasoningBudget_1259(t *testing.T) {
	for budget, wantErr := range map[int]bool{0: false, 2048: false, -1: true} {
		s := &Swarm{ID: "s", Roles: []SwarmRole{{Name: "reviewer", Runtime: SwarmRoleRuntime{Image: "img"}, Reasoning: "xhigh", ReasoningBudgetTokens: budget}}}
		err := s.Validate("s.md")
		if (err != nil) != wantErr || (wantErr && !strings.Contains(err.Error(), "reasoningBudgetTokens")) {
			t.Errorf("%d: %v, want an error naming the key: %v", budget, err, wantErr)
		}
	}
}
