package agentbench

import (
	"strings"
	"testing"
)

// GitHub #1004 finding 14 (design §12.50): raised role caps join the arm
// as a role_max_tokens pair, present only when a floor was given.
func TestRoleCapsPair1004(t *testing.T) {
	base := arm1004(map[string]string{"coder": "m"}, "cfg", "serve", HarnessVersion)
	if v := axisValue(pairMap(base.fieldPairs()), "role_max_tokens"); v != "" {
		t.Fatalf("an arm without a floor carries a caps pair: %q", v)
	}
	raised := base
	raised.RoleMaxTokensFloor = 8192
	raised.RoleMaxTokens = map[string]int{"lead": 8192, "coder": 16384}
	if v := axisValue(pairMap(raised.fieldPairs()), "role_max_tokens"); v != "coder=16384,lead=8192" {
		t.Fatalf("caps pair %q", v)
	}
	if !containsString(ComparabilityAxes(), "role_max_tokens") {
		t.Fatal("role_max_tokens cannot be declared")
	}
	other := raised
	other.RoleMaxTokens = map[string]int{"lead": 4096, "coder": 16384}
	for name, b := range map[string]ArmFields{"different caps": other, "one raised, one not": base} {
		if err := CheckComparableExcept(raised, b, []string{"models"}); err == nil || !strings.Contains(err.Error(), "role_max_tokens") {
			t.Errorf("%s: a models comparison must refuse: %v", name, err)
		}
		if err := CheckComparableExcept(raised, b, []string{"role_max_tokens"}); err != nil {
			t.Errorf("%s: declared, it must pass: %v", name, err)
		}
	}
	same := raised
	if err := CheckComparableExcept(raised, same, []string{"models"}); err != nil {
		t.Fatalf("equal raised caps: %v", err)
	}
}
