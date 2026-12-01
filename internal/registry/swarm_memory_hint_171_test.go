package registry

// GitHub #171: every role receives memory_search (the always-granted
// baseline), but no part of its prompt said when to use it; the doctor's rule
// 4 asked 29 role prompts to say so one by one. The shared prelude says it once.
// Design: https://docs.vornik.io

import (
	"strings"
	"testing"
)

func TestBuiltinRolePrelude171_SaysWhenToSearchMemory(t *testing.T) {
	i := strings.Index(BuiltinRolePrelude, MemorySearchHint)
	if MemorySearchHint == "" || i < 0 {
		t.Fatalf("the prelude does not carry MemorySearchHint:\n%s", BuiltinRolePrelude)
	}
	safety := strings.Index(BuiltinRolePrelude, "IMPORTANT SAFETY RULES:")
	tools := strings.Index(BuiltinRolePrelude, "USING YOUR TOOLS:")
	if safety < 0 || tools < 0 || safety >= tools || tools >= i {
		t.Errorf("the hint must sit under its own heading after the safety rules (safety %d, tools %d, hint %d)", safety, tools, i)
	}
	for _, want := range []string{"memory_search", "your role's instructions do not say otherwise", "Say when it found nothing."} {
		if !strings.Contains(MemorySearchHint, want) {
			t.Errorf("MemorySearchHint lacks %q: %s", want, MemorySearchHint)
		}
	}
}

func TestBuildEffectiveRolePrompt171_EveryRoleGetsTheHint(t *testing.T) {
	sw := &Swarm{ID: "s", RolePrelude: "Swarm prelude."}
	for _, role := range []SwarmRole{
		{Name: "declares", SystemPrompt: "Lead.", Permissions: SwarmRolePermissions{AllowedTools: []string{"memory_search"}}},
		{Name: "undeclared", SystemPrompt: "Coder.", Permissions: SwarmRolePermissions{AllowedTools: []string{"file_read"}}},
		{Name: "no-prompt"},
	} {
		if got := BuildEffectiveRolePrompt(sw, role); !strings.Contains(got, MemorySearchHint) {
			t.Errorf("role %s: effective prompt lacks the hint:\n%s", role.Name, got)
		}
	}
}
