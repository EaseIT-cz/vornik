package registry

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1133 (forge-provider-design.md §10.2): the forge.gitlab block.
func TestResolveForge_GitLab_1133(t *testing.T) {
	p := &Project{ID: "p", Forge: ProjectForge{Provider: forge.ProviderGitLab}}
	cfg, ok := p.ResolveForge()
	if !ok || cfg.Provider != forge.ProviderGitLab {
		t.Fatalf("ResolveForge = %+v, %v", cfg, ok)
	}
	if cfg.GitLab.BaseURL != "https://gitlab.com" || cfg.GitLab.TokenEnv != "GITLAB_TOKEN" || cfg.GitLab.LabelsOnOpen {
		t.Errorf("defaults: base %q token_env %q", cfg.GitLab.BaseURL, cfg.GitLab.TokenEnv)
	}
	p.Forge.GitLab = ProjectGitLab{BaseURL: "https://git.example.org/", TokenEnv: "GL_VORNIK", AllowedCIDRs: []string{"10.0.0.0/8"}, LabelsOnOpen: true}
	cfg, _ = p.ResolveForge()
	if cfg.GitLab.BaseURL != "https://git.example.org" || cfg.GitLab.TokenEnv != "GL_VORNIK" || len(cfg.GitLab.AllowedCIDRs) != 1 || !cfg.GitLab.LabelsOnOpen {
		t.Errorf("configured block not carried: %+v", cfg.GitLab)
	}
}

func TestProjectValidate_GitLabBlock_1133(t *testing.T) {
	for name, tc := range map[string]struct {
		g    ProjectGitLab
		want string
	}{
		"defaults":       {ProjectGitLab{}, ""},
		"self-managed":   {ProjectGitLab{BaseURL: "https://git.example.org", AllowedCIDRs: []string{"10.0.0.0/8"}}, ""},
		"no scheme":      {ProjectGitLab{BaseURL: "git.example.org"}, "forge.gitlab.base_url"},
		"a path":         {ProjectGitLab{BaseURL: "https://git.example.org/gitlab/api"}, ""},
		"user info":      {ProjectGitLab{BaseURL: "https://u:p@git.example.org"}, "forge.gitlab.base_url"},
		"bad cidr":       {ProjectGitLab{AllowedCIDRs: []string{"10.0.0.0"}}, "forge.gitlab.allowed_cidrs"},
		"public range":   {ProjectGitLab{AllowedCIDRs: []string{"8.8.8.0/24"}}, "forge.gitlab.allowed_cidrs"},
		"loopback range": {ProjectGitLab{AllowedCIDRs: []string{"127.0.0.0/8"}}, "forge.gitlab.allowed_cidrs"},
		"token env bad":  {ProjectGitLab{TokenEnv: "has space"}, "forge.gitlab.token_env"},
	} {
		p := &Project{ID: "p", DisplayName: "P", SwarmID: "s", DefaultWorkflowID: "w",
			Forge: ProjectForge{Provider: forge.ProviderGitLab, GitLab: tc.g}}
		err := p.Validate("p.yaml")
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: want an error on %s, got %v", name, tc.want, err)
		}
	}
}
