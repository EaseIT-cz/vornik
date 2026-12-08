package config

// GitHub #673 (LLD 25 section F2): Vornik as an OAuth 2.1 authorization
// server for its companion endpoint, so a Claude Team or Enterprise org can
// add it as a custom connector. Off by default.

import (
	"fmt"
	"strings"
	"time"
)

// CompanionConfig holds companion-endpoint settings beyond the key model.
type CompanionConfig struct {
	OAuth CompanionOAuthConfig `yaml:"oauth" doc:"The companion endpoint as an OAuth 2.1 resource, for an org-wide Claude connector (off by default)." since:"2026.12.2"`
	// AuthorAttribution switches memory author stamping. Unset means on.
	AuthorAttribution *bool `yaml:"author_attribution" doc:"Stamp each new memory chunk with the API key that wrote it, so recall, recent_memory and memory_list can show and filter by author (on by default). Off stops stamping new chunks; existing stamps stay." since:"2026.12.3"`
}

// AuthorAttributionEnabled reports whether new chunks are stamped with their
// author. It is on unless companion.author_attribution is set to false.
func (c CompanionConfig) AuthorAttributionEnabled() bool {
	return c.AuthorAttribution == nil || *c.AuthorAttribution
}

// CompanionOAuthConfig configures the OAuth surface (LLD 25 F2.1). The
// issuer and resource derive from PublicURL, which must be HTTPS when this
// is on.
type CompanionOAuthConfig struct {
	Enabled             bool                         `yaml:"enabled" doc:"Serve the companion OAuth surface (discovery, registration, authorization, tokens). Needs public_url." since:"2026.12.2"`
	PublicURL           string                       `yaml:"public_url" doc:"The https origin a connector reaches; the issuer and the resource derive from it." since:"2026.12.2"`
	MemberDefault       *CompanionOAuthMemberDefault `yaml:"member_default" doc:"Enterprise: the companion key a member gets on first connect. Sign-in refuses until it is set." since:"2026.12.2"`
	AllowedRedirectURIs []string                     `yaml:"allowed_redirect_uris" doc:"The only redirect URIs a client may register (empty: Claude's callbacks on claude.ai and claude.com)." since:"2026.12.2"`
	AccessTokenTTL      time.Duration                `yaml:"access_token_ttl" doc:"Lifetime of an access token (0: 1h)." since:"2026.12.2"`
	RefreshTokenTTL     time.Duration                `yaml:"refresh_token_ttl" doc:"Lifetime of a refresh token (0: 720h, 30 days)." since:"2026.12.2"`
}

// CompanionOAuthMemberDefault is the key minted for a member on first connect
// (LLD 25 F2.5).
type CompanionOAuthMemberDefault struct {
	Project          string   `yaml:"project" doc:"The project the member's key is scoped to." since:"2026.12.2"`
	Workflows        []string `yaml:"workflows" doc:"The workflows the member's key may delegate." since:"2026.12.2"`
	BudgetUSD        float64  `yaml:"budget_usd" doc:"The member key's budget in USD." since:"2026.12.2"`
	MemoryRead       bool     `yaml:"memory_read" doc:"The member's key may recall." since:"2026.12.2"`
	MemoryWrite      bool     `yaml:"memory_write" doc:"The member's key may remember." since:"2026.12.2"`
	SkillRead        bool     `yaml:"skill_read" doc:"The member's key may read knowledge skills." since:"2026.12.2"`
	DefaultRepoScope string   `yaml:"default_repo_scope" doc:"The repo scope the member's key uses when a call names none." since:"2026.12.2"`
}

// DefaultCompanionOAuthRedirectURIs are Claude's connector callbacks.
var DefaultCompanionOAuthRedirectURIs = []string{
	"https://claude.ai/api/mcp/auth_callback",
	"https://claude.com/api/mcp/auth_callback",
}

// Resolved fills the defaults.
func (c CompanionOAuthConfig) Resolved() CompanionOAuthConfig {
	if len(c.AllowedRedirectURIs) == 0 {
		c.AllowedRedirectURIs = append([]string(nil), DefaultCompanionOAuthRedirectURIs...)
	}
	if c.AccessTokenTTL <= 0 {
		c.AccessTokenTTL = time.Hour
	}
	if c.RefreshTokenTTL <= 0 {
		c.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	return c
}

// validate refuses an enabled surface without an HTTPS public_url, a
// redirect URI that is not HTTPS, and a member_default with no project.
func (c CompanionOAuthConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	base := strings.TrimSpace(c.PublicURL)
	if base == "" {
		return fmt.Errorf("companion.oauth.enabled needs companion.oauth.public_url, the https origin a connector reaches")
	}
	if !strings.HasPrefix(base, "https://") {
		return fmt.Errorf("companion.oauth.public_url must be https, not %q", base)
	}
	if c.MemberDefault != nil && strings.TrimSpace(c.MemberDefault.Project) == "" {
		return fmt.Errorf("companion.oauth.member_default needs a project")
	}
	for _, u := range c.AllowedRedirectURIs {
		if !strings.HasPrefix(strings.TrimSpace(u), "https://") {
			return fmt.Errorf("companion.oauth.allowed_redirect_uris: %q is not an https redirect URI", u)
		}
	}
	return nil
}
