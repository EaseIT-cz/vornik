package config

import (
	"strings"
	"testing"
)

// GitHub #1085: a project appears once across member_default and
// member_projects, and every entry names a project.
func TestCompanionOAuthMemberProjects1085_Validate(t *testing.T) {
	base := func() CompanionOAuthConfig {
		return CompanionOAuthConfig{Enabled: true, PublicURL: "https://v.example",
			MemberDefault:  &CompanionOAuthMemberDefault{Project: "a"},
			MemberProjects: []CompanionOAuthMemberDefault{{Project: "b"}}}
	}
	if err := base().validate(); err != nil {
		t.Fatalf("a valid list: %v", err)
	}
	dup := base()
	dup.MemberProjects = append(dup.MemberProjects, CompanionOAuthMemberDefault{Project: "a"})
	if err := dup.validate(); err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Fatalf("a project listed twice: %v", err)
	}
	empty := base()
	empty.MemberProjects = append(empty.MemberProjects, CompanionOAuthMemberDefault{})
	if err := empty.validate(); err == nil || !strings.Contains(err.Error(), "member_projects") {
		t.Fatalf("an entry with no project: %v", err)
	}
}
