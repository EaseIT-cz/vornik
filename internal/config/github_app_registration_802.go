package config

import (
	"fmt"
	"strings"
)

// GitHubAppRegistration is the instance's GitHub App, created through the
// console's App-manifest flow (GitHub #802; github-app-channel design,
// "One-click App creation"). It holds no secret: the private key is the
// file at PrivateKeyPath (0600) and the webhook secret is the operator
// credential WebhookSecretCredential.
type GitHubAppRegistration struct {
	AppID          int64  `yaml:"app_id,omitempty" json:"app_id,omitempty" doc:"The App's numeric id, written by the console's Create GitHub App."`
	Slug           string `yaml:"slug,omitempty" json:"slug,omitempty" doc:"The App's slug on GitHub (github.com/apps/<slug>)."`
	Owner          string `yaml:"owner,omitempty" json:"owner,omitempty" doc:"The account or organisation that owns the App."`
	HTMLURL        string `yaml:"html_url,omitempty" json:"html_url,omitempty" doc:"The App's page on GitHub; installing starts at <html_url>/installations/new."`
	APIBaseURL     string `yaml:"api_base_url,omitempty" json:"api_base_url,omitempty" doc:"GitHub's REST base for the App (empty: api.github.com; GitHub Enterprise: https://<host>/api/v3)."`
	PrivateKeyPath string `yaml:"private_key_path,omitempty" json:"private_key_path,omitempty" doc:"The App's private key file, written 0600 by the console."`
	// WebhookSecretCredential names the operator credential holding this
	// App's webhook secret (GitHub #975). Empty reads as the default: the
	// old single block's VORNIK_GITHUB_APP_WEBHOOK_SECRET, a list item's
	// VORNIK_GITHUB_APP_WEBHOOK_SECRET_<app_id>.
	WebhookSecretCredential string `yaml:"webhook_secret_credential,omitempty" json:"webhook_secret_credential,omitempty" doc:"The operator credential holding this App's webhook secret (default VORNIK_GITHUB_APP_WEBHOOK_SECRET for the single block, VORNIK_GITHUB_APP_WEBHOOK_SECRET_<app_id> for a list item)."`
	// AllowedAccounts are the GitHub logins whose installations of this App
	// are onboarded (GitHub #972); empty means the App's owner only.
	AllowedAccounts []string `yaml:"allowed_accounts,omitempty" json:"allowed_accounts,omitempty" doc:"GitHub logins (users or organisations) whose installations of this App are onboarded; empty means the App's owner only."`
}

// AccountAllowed reports whether an installation by login is onboarded
// (GitHub #972): login is in AllowedAccounts, or, with none listed, is the
// App's owner. Logins compare case-insensitively; an empty login never is.
func (g GitHubAppRegistration) AccountAllowed(login string) bool {
	login = strings.TrimSpace(login)
	if login == "" {
		return false
	}
	allowed := g.AllowedAccounts
	if len(allowed) == 0 {
		allowed = []string{g.Owner}
	}
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(a), login) {
			return true
		}
	}
	return false
}

// GitHubAppWebhookSecretCredential is the operator credential that holds the
// registered App's webhook secret.
const GitHubAppWebhookSecretCredential = "VORNIK_GITHUB_APP_WEBHOOK_SECRET"

// Registered reports whether an App is registered: an id and a key path.
func (g GitHubAppRegistration) Registered() bool {
	return g.AppID > 0 && strings.TrimSpace(g.PrivateKeyPath) != ""
}

// GitHubApps is every registered App (GitHub #975), in GitHubAppsFrom's order.
func (c Config) GitHubApps() []GitHubAppRegistration {
	return GitHubAppsFrom(c.GitHubAppRegistration, c.GitHubAppRegistrations)
}

// GitHubAppsFrom is every registered App (github-app-channel design, "Several
// Apps per install", item 1): the old single github_app_registration block
// first, then github_app_registrations in order, each with its webhook secret
// credential filled. The single block keeps its fixed credential, so an
// install written before the list changes nothing.
func GitHubAppsFrom(single GitHubAppRegistration, list []GitHubAppRegistration) []GitHubAppRegistration {
	var out []GitHubAppRegistration
	if single.AppID > 0 {
		if single.WebhookSecretCredential == "" {
			single.WebhookSecretCredential = GitHubAppWebhookSecretCredential
		}
		out = append(out, single)
	}
	for _, a := range list {
		if a.WebhookSecretCredential == "" {
			a.WebhookSecretCredential = fmt.Sprintf("%s_%d", GitHubAppWebhookSecretCredential, a.AppID)
		}
		out = append(out, a)
	}
	return out
}

// validateGitHubApps refuses a list item without an id or a key, and one App
// id registered twice: the webhook picks an App by its id.
func (c *Config) validateGitHubApps() error {
	for i, a := range c.GitHubAppRegistrations {
		if a.AppID <= 0 {
			return fmt.Errorf("github_app_registrations[%d].app_id: must be a positive App id", i)
		}
		if strings.TrimSpace(a.PrivateKeyPath) == "" {
			return fmt.Errorf("github_app_registrations[%d].private_key_path: is required", i)
		}
	}
	seen, creds := map[int64]bool{}, map[string]int64{}
	apps := c.GitHubApps()
	for _, a := range apps {
		if strings.TrimRight(a.APIBaseURL, "/") != strings.TrimRight(apps[0].APIBaseURL, "/") {
			return fmt.Errorf("github_app_registrations: app_id %d's api_base_url %q differs from app_id %d's %q; every registered App must use one GitHub API (one webhook channel serves them)", a.AppID, a.APIBaseURL, apps[0].AppID, apps[0].APIBaseURL)
		}
	}
	for _, a := range apps {
		if seen[a.AppID] {
			return fmt.Errorf("github_app_registrations: app_id %d is registered twice; each App is registered once", a.AppID)
		}
		seen[a.AppID] = true
		if other, ok := creds[a.WebhookSecretCredential]; ok {
			return fmt.Errorf("github_app_registrations: app_id %d and app_id %d both use webhook secret credential %q; each App must have its own credential", other, a.AppID, a.WebhookSecretCredential)
		}
		creds[a.WebhookSecretCredential] = a.AppID
	}
	return nil
}
