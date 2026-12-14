package config

// GitHub #673 (LLD 25 section F2): Vornik as an OAuth 2.1 authorization
// server for its companion endpoint, so a Claude Team or Enterprise org can
// add it as a custom connector. Off by default.

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// CompanionConfig holds companion-endpoint settings beyond the key model.
type CompanionConfig struct {
	OAuth CompanionOAuthConfig `yaml:"oauth" doc:"The companion endpoint as an OAuth 2.1 resource, for an org-wide Claude connector (off by default)." since:"2026.12.2"`
}

// CompanionOAuthConfig configures the OAuth surface (LLD 25 F2.1). The
// issuer and resource derive from PublicURL, which must be HTTPS when this
// is on.
type CompanionOAuthConfig struct {
	Enabled       bool                         `yaml:"enabled" doc:"Serve the companion OAuth surface (discovery, registration, authorization, tokens). Needs public_url." since:"2026.12.2"`
	PublicURL     string                       `yaml:"public_url" doc:"The https origin a connector reaches; the issuer and the resource derive from it." since:"2026.12.2"`
	MemberDefault *CompanionOAuthMemberDefault `yaml:"member_default" doc:"Enterprise: the companion key a member gets on first connect. Sign-in refuses until it is set." since:"2026.12.2"`
	// MemberProjects lists more projects a member may connect an app to, each
	// with its own rights; the consent page offers member_default first, then
	// each entry the member is allowed (GitHub #1085, LLD 25 amendment
	// 2026-12-11). member_default stays required.
	MemberProjects      []CompanionOAuthMemberDefault `yaml:"member_projects" doc:"Enterprise: more projects a member may connect an app to, each with the rights of member_default's shape. The consent page offers member_default first, then each entry the member belongs to. member_default stays required." since:"2026.12.3"`
	AllowedRedirectURIs []string                      `yaml:"allowed_redirect_uris" doc:"The only redirect URIs a client may register (empty: Claude's callbacks on claude.ai and claude.com, and ChatGPT's). Setting it replaces that list." since:"2026.12.2"`
	AccessTokenTTL      time.Duration                 `yaml:"access_token_ttl" doc:"Lifetime of an access token (0: 1h)." since:"2026.12.2"`
	RefreshTokenTTL     time.Duration                 `yaml:"refresh_token_ttl" doc:"Lifetime of a refresh token (0: 720h, 30 days)." since:"2026.12.2"`
	// ClientMetadataDocuments turns Client ID Metadata Documents on or off
	// (LLD 25 F6); unset means on.
	// AllowLoopbackRedirects admits loopback redirects for clients that run
	// OAuth on the user's machine (LLD 25 F7, RFC 8252 §7.3).
	RedirectPresets         []string `yaml:"redirect_presets" doc:"Named apps whose return addresses are allowed on top of allowed_redirect_uris (or its defaults), without replacing them. Known presets: cursor, which adds cursor://anysphere.cursor-mcp/oauth/callback (Cursor also needs allow_loopback_redirects: true)." since:"2026.12.3"`
	AllowLoopbackRedirects  bool     `yaml:"allow_loopback_redirects" doc:"Accept http://127.0.0.1, http://[::1] and http://localhost redirects on any port, for clients that run OAuth on the user's machine (Codex, Gemini CLI, Cursor, Claude Code). Off by default; PKCE stays mandatory." since:"2026.12.3"`
	ClientMetadataDocuments *bool    `yaml:"client_metadata_documents" doc:"Accept clients that identify themselves by the https URL of a client metadata document (CIMD; unset: on). The redirect URIs still must be in allowed_redirect_uris." since:"2026.12.3"`
}

// ClientMetadataDocumentsOn reports whether metadata-document clients are
// accepted: on unless set to false.
func (c CompanionOAuthConfig) ClientMetadataDocumentsOn() bool {
	return c.ClientMetadataDocuments == nil || *c.ClientMetadataDocuments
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

// DefaultCompanionOAuthRedirectURIs are Claude's and ChatGPT's connector
// callbacks.
var DefaultCompanionOAuthRedirectURIs = []string{
	"https://claude.ai/api/mcp/auth_callback",
	"https://claude.com/api/mcp/auth_callback",
	// ChatGPT's stable callback, used when the server supports RFC 9207
	// (LLD 25 F7).
	"https://chatgpt.com/connector_platform_oauth_redirect",
}

// companionOAuthRedirectPresets are the named apps redirect_presets can add
// (LLD 25 F11). Each address must pass checkAllowedRedirect and is never a
// loopback one: loopback stays behind allow_loopback_redirects. A private-use
// scheme can be claimed by any app on the user's machine, so a preset is the
// operator's opt-in, exactly as hand-listing the address would be.
var companionOAuthRedirectPresets = map[string][]string{
	"cursor": {"cursor://anysphere.cursor-mcp/oauth/callback"},
}

// Resolved fills the defaults and appends the presets' addresses to whichever
// list applies, first occurrence kept (LLD 25 F11).
func (c CompanionOAuthConfig) Resolved() CompanionOAuthConfig {
	if len(c.AllowedRedirectURIs) == 0 {
		c.AllowedRedirectURIs = append([]string(nil), DefaultCompanionOAuthRedirectURIs...)
	} else {
		c.AllowedRedirectURIs = append([]string(nil), c.AllowedRedirectURIs...)
	}
	for _, name := range c.RedirectPresets {
		for _, u := range companionOAuthRedirectPresets[name] {
			if !containsStr(c.AllowedRedirectURIs, u) {
				c.AllowedRedirectURIs = append(c.AllowedRedirectURIs, u)
			}
		}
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
	// Preset names are checked even with the surface off, so a typo does not
	// wait for the day it is enabled (review cf7f F2).
	for _, name := range c.RedirectPresets {
		if _, ok := companionOAuthRedirectPresets[name]; !ok {
			known := make([]string, 0, len(companionOAuthRedirectPresets))
			for k := range companionOAuthRedirectPresets {
				known = append(known, k)
			}
			sort.Strings(known)
			return fmt.Errorf("companion.oauth.redirect_presets: unknown preset %q (known: %s)", name, strings.Join(known, ", "))
		}
	}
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
	seen := map[string]bool{}
	if c.MemberDefault != nil {
		seen[strings.TrimSpace(c.MemberDefault.Project)] = true
	}
	for i, e := range c.MemberProjects {
		p := strings.TrimSpace(e.Project)
		if p == "" {
			return fmt.Errorf("companion.oauth.member_projects[%d] needs a project", i)
		}
		if seen[p] {
			return fmt.Errorf("companion.oauth.member_projects: project %q is listed twice (member_default counts)", p)
		}
		seen[p] = true
	}
	for _, u := range c.AllowedRedirectURIs {
		if err := checkAllowedRedirect(strings.TrimSpace(u)); err != nil {
			return fmt.Errorf("companion.oauth.allowed_redirect_uris: %q %w", u, err)
		}
	}
	return nil
}

// checkAllowedRedirect refuses an allowed_redirect_uris entry that is not
// https or a private-use scheme, that names a loopback host (loopback comes
// only from allow_loopback_redirects), or that carries a fragment (RFC 6749
// §3.1.2) (LLD 25 F7).
func checkAllowedRedirect(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Scheme == "":
		return fmt.Errorf("is not an absolute URI")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return fmt.Errorf("has a fragment")
	case u.Scheme == "http":
		return fmt.Errorf("is http; loopback redirects come from allow_loopback_redirects, and others must be https")
	case u.Scheme == "https" && u.Hostname() == "":
		return fmt.Errorf("has no host")
	case u.Scheme == "https":
		switch u.Hostname() {
		case "127.0.0.1", "::1", "localhost":
			return fmt.Errorf("names a loopback host; use allow_loopback_redirects")
		}
	case !strings.Contains(raw, "://"):
		return fmt.Errorf("is not a scheme://... private-use redirect")
	}
	return nil
}

func containsStr(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
