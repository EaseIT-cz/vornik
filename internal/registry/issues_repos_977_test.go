package registry

// GitHub #977 (github-app-channel design, item 8, extended): an issues-only
// project may name several forge.issues repositories. It gets credentials
// when every repository has an active binding of one App and one
// installation, the token scoped to exactly those repositories; bindings on
// different installations or Apps, or a repository with no binding, resolve
// nothing (one token cannot reach them all).

import (
	"slices"
	"testing"
)

func issuesProject977(repos ...string) *Project {
	p := &Project{ID: "housekeeping"}
	p.Forge.Provider = "github"
	p.Forge.GitHub.UseRegistration = true
	p.Forge.Issues.Repos = repos
	return p
}

func TestIssuesRepos977_SeveralRepositoriesOfOneInstallationShareAScopedToken(t *testing.T) {
	binds := map[string]GitHubAppCreds{
		"org/a": {AppID: 11, InstallationID: 501, PrivateKeyPath: "/k.pem"},
		"org/b": {AppID: 11, InstallationID: 501, PrivateKeyPath: "/k.pem"},
		"org/c": {AppID: 11, InstallationID: 502, PrivateKeyPath: "/k.pem"},   // another installation
		"me/d":  {AppID: 22, InstallationID: 501, PrivateKeyPath: "/k22.pem"}, // another App
	}
	SetGitHubAppIssuesResolver(func(_, repo string) (GitHubAppCreds, bool) { c, ok := binds[repo]; return c, ok })
	t.Cleanup(func() { SetGitHubAppIssuesResolver(nil) })

	cfg, ok := issuesProject977("org/a", "org/b").resolveIssuesForge()
	if !ok || cfg.AppID != 11 || cfg.InstallationID != 501 || !slices.Equal(cfg.Repositories, []string{"org/a", "org/b"}) {
		t.Fatalf("two repositories of one installation: %+v (%v)", cfg, ok)
	}
	for name, repos := range map[string][]string{
		"another installation":         {"org/a", "org/c"},
		"another App":                  {"org/a", "me/d"},
		"a repository with no binding": {"org/a", "org/x"},
	} {
		if cfg, ok := issuesProject977(repos...).resolveIssuesForge(); ok {
			t.Errorf("%s: resolved %+v; one token cannot reach them all", name, cfg)
		}
	}
	if cfg, ok := issuesProject977("org/a").resolveIssuesForge(); !ok || !slices.Equal(cfg.Repositories, []string{"org/a"}) {
		t.Fatalf("one repository, as #976: %+v (%v)", cfg, ok)
	}
}
