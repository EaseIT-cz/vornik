package registry

import (
	"strings"
	"testing"
)

// GitHub #1260; missions design 10.15.
func TestChangeRequestRepo(t *testing.T) {
	p := &Project{}
	p.Forge.Issues = ProjectForgeIssues{OpenChangeRequests: true, Repos: []string{"Acme/Shop"}}
	for origin, want := range map[string]string{
		"github.com/acme/shop":           "Acme/Shop",
		"GitHub.com/acme/shop":           "Acme/Shop",
		"evil.example/acme/shop":         "", // the push carries GitHub's token
		"evil.example/x/acme/shop":       "",
		"github.com/x/acme/shop":         "",
		"github.com/acme/shop-fork":      "",
		"github.com/acme/shop and x/y/z": "",
		"acme/shop":                      "",
		"":                               "",
	} {
		if got := p.ChangeRequestRepo("github.com", origin); got != want {
			t.Errorf("%q: got %q, want %q", origin, got, want)
		}
	}
	if got := p.ChangeRequestRepo("", "/acme/shop"); got != "" {
		t.Errorf("a forge without a host: %q", got)
	}
	p.Forge.Issues.OpenChangeRequests = false
	if got := p.ChangeRequestRepo("github.com", "github.com/acme/shop"); got != "" {
		t.Errorf("switched off: %q", got)
	}
	if got := (*Project)(nil).ChangeRequestRepo("github.com", "github.com/acme/shop"); got != "" {
		t.Errorf("no project: %q", got)
	}
}

func TestOpenChangeRequests_NeedsARepository(t *testing.T) {
	if err := (ProjectForgeIssues{OpenChangeRequests: true}).Validate(); err == nil || !strings.Contains(err.Error(), "repos") {
		t.Errorf("no repository: %v", err)
	}
}

// GitHub #1137: a GitLab project is named with all its groups; on GitHub the
// rule stays owner/repo.
func TestForgeIssueRepos_1137(t *testing.T) {
	for _, tc := range []struct {
		provider, repo string
		ok             bool
	}{
		{"gitlab", "a/b", true}, {"gitlab", "a/b/c", true}, {"gitlab", "a", false}, {"gitlab", "a/../c", false}, {"gitlab", "a/b/c?x=1", false},
		{"github", "a/b", true}, {"github", "a/b/c", false}, {"", "a/b", true}, {"", "a/b/c", false}, {"", "../r", false},
	} {
		p := &Project{ID: "p", DisplayName: "P", SwarmID: "s", DefaultWorkflowID: "w"}
		p.Forge.Provider = tc.provider
		p.Forge.Issues = ProjectForgeIssues{OpenChangeRequests: true, Repos: []string{tc.repo}}
		err := p.Validate("p.yaml")
		if refused := err != nil && strings.Contains(err.Error(), "forge.issues"); refused == tc.ok {
			t.Errorf("%s %s: %v", tc.provider, tc.repo, err)
		}
		if got := p.ForgeIssueRepoAllowed(tc.repo); got != tc.ok {
			t.Errorf("%s %s: allowed %v", tc.provider, tc.repo, got)
		}
		if got := len(p.ForgeRepos()) == 1; got != tc.ok {
			t.Errorf("%s %s: in the project's repositories %v", tc.provider, tc.repo, got)
		}
	}
}

// The push carries the token, so the whole address in front of the project has
// to be the instance's: its port, and its path when it runs under one.
func TestChangeRequestRepo_GitLab1137(t *testing.T) {
	p := &Project{}
	p.Forge.Issues = ProjectForgeIssues{OpenChangeRequests: true, Repos: []string{"a/b/c"}}
	for _, tc := range []struct{ host, origin, want string }{
		{"git.example:8443", "git.example:8443/A/b/c", "a/b/c"},
		{"git.example:8443", "git.example/a/b/c", ""},
		{"git.example", "git.example/x/a/b/c", ""},
		{"git.example", "git.example/b/c", ""},
		{"git.example", "git.example.evil/a/b/c", ""},
		{"git.example", "git.evilone/a/b/c", ""},
		{"example/gitlab", "example/gitlab/a/b/c", "a/b/c"},
		{"example/gitlab", "example/other/a/b/c", ""},
		{"example/gitlab", "example/a/b/c", ""},
		{"example/gitlab", "example/gitlab", ""},
	} {
		if got := p.ChangeRequestRepo(tc.host, tc.origin); got != tc.want {
			t.Errorf("%s from %s: %q", tc.origin, tc.host, got)
		}
	}
}
