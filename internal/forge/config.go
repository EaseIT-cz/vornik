package forge

import (
	"fmt"
	"sort"
	"strings"
)

// Provider discriminator values. Defined here (not scattered as string literals)
// so config, factory, and impls agree on one spelling.
const (
	ProviderGitHub = "github"
	ProviderGitLab = "gitlab"
	ProviderGitea  = "gitea"
)

// Config is the provider-discriminated configuration for a project's forge.
// Exactly one provider's credential block is populated, selected by Provider.
// New future providers add a field here and a Register call in their impl
// package — no change to callers.
type Config struct {
	Provider string

	// MentionHandle is the bot handle commands are addressed to, WITHOUT the
	// leading @ ("vornik-companion"). Empty falls back to
	// forgereview.DefaultHandle.
	//
	// Configurable because it is deployment-specific in two ways: every CE
	// customer installs their own GitHub App under their own name, whose slug a
	// hardcoded handle would never match; and a handle that happens to be a real
	// account notifies a stranger on every command. Use the App's own slug
	// unless you own the handle you pick.
	MentionHandle string

	GitHub GitHubConfig
	GitLab GitLabConfig
}

// GitLabConfig is a GitLab project's connection (forge-provider-design.md
// §10.2). The token is read by name from the daemon's secrets at each call,
// so a rotated token applies without a restart.
type GitLabConfig struct {
	// BaseURL is the instance, without a trailing slash; the API is at
	// BaseURL + "/api/v4".
	BaseURL string
	// TokenEnv names the variable holding a project or group access token
	// (scopes api, write_repository).
	TokenEnv string
	// AllowedCIDRs lets the client reach a self-managed instance on a
	// private address; every other private address stays refused.
	AllowedCIDRs []string
	// LabelsOnOpen makes an issue opened with a label a labelled one. GitHub
	// sends a labeled event for it; GitLab sends only open (GitHub #1137).
	LabelsOnOpen bool
}

// GitHubConfig carries the GitHub App credentials. The private key is read from
// PrivateKeyPath at mint time and never leaves the daemon process.
type GitHubConfig struct {
	AppID          int64
	InstallationID int64
	PrivateKeyPath string
	APIBaseURL     string // GitHub Enterprise override; empty → api.github.com
	// Repositories scopes every token the provider mints (GitHub #820): the
	// block's repo, or for an App-backed block the binding's. Empty mints an
	// installation-wide token (a hand-made block taking the repo from each
	// event), logged at each mint.
	Repositories []string
	// AppBacked (use_registration) exempts the block from the instance-key
	// guard: its key is the instance key by design.
	AppBacked bool
}

// Constructor builds one provider's ForgeProvider from a Config. Impl packages
// register a Constructor under their provider name in init(), so the core
// package never imports the impls (avoids the core→impl cycle: impls import the
// core for the interface).
type Constructor func(Config) (ForgeProvider, error)

var registry = map[string]Constructor{}

// Register wires a provider constructor under name. Called from an impl package's
// init(); last write wins. Not safe for concurrent calls, which is fine: all
// registration happens at package-init time before New is reachable.
func Register(name string, c Constructor) {
	registry[strings.TrimSpace(name)] = c
}

// New builds the ForgeProvider for cfg.Provider, already bound to its
// credentials. A missing or unknown provider is a clear error, never a nil
// provider — so a typo'd or unwired config fails loudly at wire time.
func New(cfg Config) (ForgeProvider, error) {
	name := strings.TrimSpace(cfg.Provider)
	if name == "" {
		return nil, fmt.Errorf("forge: no provider configured")
	}
	c, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("forge: unknown provider %q (known: %s)", name, strings.Join(known(), ", "))
	}
	return c(cfg)
}

// builtProviders are the providers this source tree implements (GitHub
// #1133, forge-provider-design.md §10.1.4). Project validation reads this
// list rather than the registry, because the registry is filled by the
// provider packages' init() and vornikctl validates projects without
// importing them; TestBuiltProvidersAreRegistered (internal/service) holds
// the two equal in the daemon.
var builtProviders = []string{ProviderGitHub, ProviderGitLab}

// Built reports whether name is a provider this binary implements.
func Built(name string) bool {
	for _, p := range builtProviders {
		if p == strings.TrimSpace(name) {
			return true
		}
	}
	return false
}

// BuiltProviders returns the implemented provider names, sorted.
func BuiltProviders() []string {
	out := append([]string(nil), builtProviders...)
	sort.Strings(out)
	return out
}

// Known returns the registered provider names, sorted.
func Known() []string { return known() }

// known returns the registered provider names, sorted, for error messages.
func known() []string {
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
