package config

import (
	"strings"
	"testing"
)

// GitHub #1112 (LLD 25, amendment 2026-12-15): load warns, naming the
// project, for every entry with no workflows (member_default included), and
// refuses a tools list that is empty or names an unknown tool.
func TestCompanionOAuth1112_WarnsForEntriesWithNoWorkflows(t *testing.T) {
	c := CompanionOAuthConfig{
		MemberDefault: &CompanionOAuthMemberDefault{Project: "proj-m", MemoryRead: true},
		MemberProjects: []CompanionOAuthMemberDefault{
			{Project: "proj-w", Workflows: []string{"research"}},
			{Project: "proj-none"},
		},
	}
	got := strings.Join(c.Warnings(), "\n")
	for _, want := range []string{"proj-m: no workflows listed", "proj-none: this entry grants no workflows, memory or skills"} {
		if !strings.Contains(got, want) {
			t.Fatalf("warnings %q lack %q", got, want)
		}
	}
	if strings.Contains(got, "proj-w") {
		t.Fatalf("an entry with workflows is not warned about: %q", got)
	}
}

func TestCompanionOAuth1112_RefusesABadToolsList(t *testing.T) {
	for _, tools := range [][]string{{}, {"recall", "nope"}} {
		c := CompanionOAuthConfig{Enabled: true, PublicURL: "https://vornik.example",
			MemberDefault: &CompanionOAuthMemberDefault{Project: "proj-m", MemoryRead: true, Tools: tools}}
		if err := c.validate(); err == nil || !strings.Contains(err.Error(), "tools") {
			t.Fatalf("tools %v: err %v, want a refusal naming tools", tools, err)
		}
	}
	c := CompanionOAuthConfig{Enabled: true, PublicURL: "https://vornik.example",
		MemberDefault: &CompanionOAuthMemberDefault{Project: "proj-m", MemoryRead: true, Tools: []string{"recall"}}}
	if err := c.validate(); err != nil {
		t.Fatalf("a valid list: %v", err)
	}
}
