package agenttools

import (
	"slices"
	"testing"
)

// GitHub #1275 (found at review, 2026-12-24): a project's allowedTools was
// documented as a restriction and nothing read it. A tool needs both lists.
func TestAllowlistNeedsBothLists_1275(t *testing.T) {
	const fetch, order = "mcp__scraper__web_fetch", "mcp__broker__place_order"
	for _, tc := range []struct {
		name          string
		role, project []string
		tool          string
		want          bool
	}{
		{"both name it", []string{"grep"}, []string{"grep"}, "grep", true},
		{"only the role names it", []string{"grep", "run_shell"}, []string{"grep"}, "run_shell", false},
		{"only the project names it", []string{"grep"}, []string{"grep", "run_shell"}, "run_shell", false},
		{"no project list adds no restriction", []string{"run_shell"}, nil, "run_shell", true},
		{"an empty project list adds none either", []string{"run_shell"}, []string{}, "run_shell", true},
		{"no role list is narrowed by the project's", nil, []string{fetch}, order, false},
		{"no role list, on the project's", nil, []string{fetch}, fetch, true},
		{"no list at all", nil, nil, order, true},
		{"role wildcard, project exact: that tool", []string{"mcp__*"}, []string{fetch}, fetch, true},
		{"role wildcard, project exact: not another", []string{"mcp__*"}, []string{fetch}, order, false},
		{"role exact, project server wildcard", []string{fetch, order}, []string{"mcp__scraper__*"}, fetch, true},
		{"role exact, other server's wildcard", []string{fetch, order}, []string{"mcp__scraper__*"}, order, false},
		{"bare name against a wildcard", []string{"web_fetch"}, []string{"mcp__*"}, fetch, true},
		{"a project of built-ins admits no MCP tool", []string{"mcp__*"}, []string{"file_read"}, fetch, false},
		{"lists without overlap admit nothing", []string{"grep"}, []string{"glob"}, "grep", false},
		{"the baseline is never taken away", []string{"memory_search"}, []string{"grep"}, "memory_search", true},
		{"file_write is not baseline", []string{"file_write"}, []string{"grep"}, "file_write", false},
	} {
		if got := (Allowlist{Role: tc.role, Project: tc.project}).Admits(tc.tool); got != tc.want {
			t.Errorf("%s: Admits(%s) = %v, want %v", tc.name, tc.tool, got, tc.want)
		}
	}
}

// What the container is given agrees with Admits for every built-in, for each
// shape of the two lists.
func TestAllowlistContainerAgreesWithAdmits_1275(t *testing.T) {
	lists := [][]string{nil, {"grep"}, {"file_read", "run_shell", "mcp__scraper__*"}, {"glob", "file_write", "memory_search"}}
	for _, role := range lists {
		for _, project := range lists {
			a := Allowlist{Role: role, Project: project}
			got := a.Container()
			for _, tool := range Names() {
				if Get(tool).Gate == GateExemptByDesign || tool == "current_time" {
					continue // the container adds these itself
				}
				// A role with no list has the defaults, not every built-in.
				want := IsAlwaysGranted(tool) || a.Admits(tool) && slices.Contains(a.Declared(), tool)
				if slices.Contains(got, tool) != want {
					t.Errorf("role %v project %v: container has %s = %v, want %v", role, project, tool, !want, want)
				}
			}
		}
	}
}

// Everything the project's list cannot take away only reads.
func TestHeldByEveryRoleNeverActs_1275(t *testing.T) {
	for _, tool := range Tools {
		if tool.Acts && HeldByEveryRole(tool.Name) {
			t.Errorf("%s acts and no project list can take it away", tool.Name)
		}
	}
}
