package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/forgeci"
	"vornik.io/vornik/internal/forgereview"
	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secretstore"
)

// buildGitHubChannel scans the project registry for every project
// carrying a fully configured `github_app` block and constructs
// one *github.Channel that routes inbound webhooks across them by
// matching `payload.installation.id` against each project's
// configured `github_app.installation_id`. Returns (nil, nil) when
// no project has the channel enabled — the service container then
// leaves the API route unmounted entirely.
//
// Single-installation back-compat: when exactly one project has
// the channel enabled, the channel is built with the legacy
// top-level Config fields and behaves identically to the
// pre-multi-installation code path.
//
// Multi-installation mode: when two or more projects have the
// channel enabled, the channel is built with a non-empty
// Config.Installations slice. Every installation_id MUST be
// distinct across the enabled projects (validated by github.New);
// a collision is an operator misconfiguration that aborts boot.
//
// The second return value is the slice of enabled projects, used
// by the service container to wire one DispatcherReceiver +
// session-store project resolution per installation. In single-
// install mode the slice has exactly one entry — same behaviour
// as before.
//
// Returned errors are operator-facing — empty webhook secret env
// var, missing PEM file, malformed key — and abort daemon boot so
// the misconfig surfaces at startup rather than the first
// delivery.
func buildGitHubChannel(projects []*registry.Project, logger zerolog.Logger) (*github.Channel, []*registry.Project, error) {
	return buildGitHubChannelWithTaskCreator(projects, nil, logger)
}

// taskCreatorFromRepo returns a closure that builds a
// githubTaskCreator pinned to a project. Encapsulates the
// nil-checks required to keep the channel usable when the
// container hasn't yet wired a task repo (e.g. during early-boot
// tests). Returns nil from the closure when the prerequisites
// aren't met so the channel falls back to its no-op log path.
func taskCreatorFromRepo(
	taskRepo persistence.TaskRepository,
	review *forgereview.Coordinator,
	labelMap map[string]string,
	logger zerolog.Logger,
	ciFor func(*registry.Project) *forgeci.Ingest,
) func(*registry.Project) github.TaskCreator {
	return func(p *registry.Project) github.TaskCreator {
		if taskRepo == nil || p == nil {
			return nil
		}
		g := newGitHubTaskCreator(taskRepo, p, labelMap, logger)
		// CI-outcome ingestion, when the project enables it. Nil leaves the
		// creator exactly as it behaved before the feature existed.
		if ciFor != nil {
			g.ci = ciFor(p)
		}
		// The SAME coordinator instance the generic webhook ingress uses, so
		// the two paths cannot diverge on the pause or coalescing rules. May be
		// nil, in which case both degrade to always-enqueue.
		g.review = review
		return g
	}
}

// buildGitHubChannelWithTaskCreator is the slice 4F variant of
// buildGitHubChannel that injects an optional TaskCreator factory
// into the channel's Config before construction. The
// taskCreatorFor closure is invoked per-project (once in
// single-installation mode, once per installation in
// multi-installation mode) and may return nil to fall back to the
// existing "TaskCreator not wired" log path.
//
// Kept as a separate function (rather than a single variadic) so
// the existing buildGitHubChannel tests don't need to thread an
// extra closure through every call.
func buildGitHubChannelWithTaskCreator(
	projects []*registry.Project,
	taskCreatorFor func(*registry.Project) github.TaskCreator,
	logger zerolog.Logger,
) (*github.Channel, []*registry.Project, error) {
	return buildGitHubChannelWithAllowedHosts(projects, taskCreatorFor, nil, logger)
}

// buildGitHubChannelWithAllowedHosts is buildGitHubChannelWithTaskCreator
// with the operator's integrations.allowed_hosts, which the channel's REST
// client dials through (GitHub #494, integrations-hub-design "Amendment
// 2026-10-21 (#494)"): a GitHub Enterprise api_base_url on a private network
// must be listed there.
func buildGitHubChannelWithAllowedHosts(
	projects []*registry.Project,
	taskCreatorFor func(*registry.Project) github.TaskCreator,
	allowedHosts []string,
	logger zerolog.Logger,
) (*github.Channel, []*registry.Project, error) {
	return buildGitHubChannelRegistered(projects, taskCreatorFor, allowedHosts, logger, nil)
}

// githubRegisteredOpts makes the channel serve the instance's registered
// Apps beside any hand-made projects (GitHub #800, #975). apps is the App
// set, App id to webhook secret; secret is one of them, which github.New
// requires and the App set makes unused.
type githubRegisteredOpts struct {
	secret, apiBase string
	apps            map[int64]string
	onEvent         func(context.Context, github.InstallationEvent) error
	onDrop          func(reason string)
}

func (o *githubRegisteredOpts) apply(cfg *github.Config) error {
	if o == nil {
		return nil
	}
	if cfg.APIBaseURL != "" && strings.TrimRight(cfg.APIBaseURL, "/") != strings.TrimRight(o.apiBase, "/") && o.apiBase != "" {
		return errors.New("a hand-made github_app project's api_base_url differs from the registered App's")
	}
	if cfg.WebhookSecret == "" {
		cfg.WebhookSecret = o.secret
	}
	cfg.Registered, cfg.OnInstallationEvent, cfg.OnDrop = true, o.onEvent, o.onDrop
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = o.apiBase
	}
	return nil
}

// handMadeAppSet is the App set entries of hand-made github_app projects
// served beside registered Apps (GitHub #975, review 2429 B1): each by its
// own app_id with its own secret. A project with no app_id, or whose app_id
// is a registered App's, is refused with the field named; two projects on
// one App must share its secret.
func handMadeAppSet(projects []*registry.Project, cfgs []github.Config, registered map[int64]string) (map[int64]string, error) {
	out := map[int64]string{}
	for i, p := range projects {
		id, secret := cfgs[i].AppID, cfgs[i].WebhookSecret
		if secret == "" {
			return nil, fmt.Errorf("project %q github_app.webhook_secret_env: resolves to no secret", p.ID)
		}
		if id <= 0 {
			return nil, fmt.Errorf("project %q github_app.app_id: required beside a registered GitHub App, so the webhook can tell the Apps apart", p.ID)
		}
		if _, ok := registered[id]; ok {
			return nil, fmt.Errorf("project %q github_app.app_id: %d is a registered App; use use_registration: true instead of a hand-made block", p.ID, id)
		}
		if prev, ok := out[id]; ok && prev != secret {
			return nil, fmt.Errorf("project %q github_app: webhook secret differs from another project on App %d; one App has one secret", p.ID, id)
		}
		out[id] = secret
	}
	return out, nil
}

// unionAppSets is the hand-made Apps' set with the registered Apps' laid
// over it. A registered App wins an id a hand-made project also names (an
// App registered after boot; review 0942 F2): its real deliveries verify, and
// the hand-made project's are refused. collisions lists such ids so a reload
// can say so.
func unionAppSets(registered, handMade map[int64]string) map[int64]string {
	out, _ := unionAppSetsReporting(registered, handMade)
	return out
}

func unionAppSetsReporting(registered, handMade map[int64]string) (map[int64]string, []int64) {
	out := make(map[int64]string, len(registered)+len(handMade))
	for id, s := range handMade {
		out[id] = s
	}
	var collisions []int64
	for id, s := range registered {
		if _, ok := handMade[id]; ok {
			collisions = append(collisions, id)
		}
		out[id] = s
	}
	return out, collisions
}

// handMadeGitHubProjects are the projects whose own github_app block routes
// them. An App-backed project routes through its binding instead (#800).
func handMadeGitHubProjects(projects []*registry.Project) []*registry.Project {
	var out []*registry.Project
	for _, p := range projects {
		if p.GitHubApp.Enabled() && !p.GitHubApp.UseRegistration {
			out = append(out, p)
		}
	}
	return out
}

// buildRegisteredOnly is the registered App's channel with no hand-made
// project beside it; nil when nothing is registered.
func buildRegisteredOnly(reg *githubRegisteredOpts, allowedHosts []string, logger zerolog.Logger) (*github.Channel, error) {
	if reg == nil {
		return nil, nil
	}
	cfg := github.Config{HTTPClient: githubAPIClient(reg.apiBase, allowedHosts), Logger: channelLogger(logger, "github-app", "")}
	if err := reg.apply(&cfg); err != nil {
		return nil, err
	}
	ch, err := github.New(cfg)
	if err != nil {
		return nil, err
	}
	ch.SetAppSecrets(reg.apps)
	return ch, nil
}

func buildGitHubChannelRegistered(
	projects []*registry.Project,
	taskCreatorFor func(*registry.Project) github.TaskCreator,
	allowedHosts []string,
	logger zerolog.Logger,
	reg *githubRegisteredOpts,
) (*github.Channel, []*registry.Project, error) {
	enabled := handMadeGitHubProjects(projects)
	if len(enabled) == 0 {
		ch, err := buildRegisteredOnly(reg, allowedHosts, logger)
		return ch, nil, err
	}

	// Single-installation back-compat path. Behaviour matches the
	// pre-multi-installation code: top-level Config fields,
	// single project pinned to the channel. Test surface for this
	// path is the existing container_github_test.go suite.
	if len(enabled) == 1 {
		picked := enabled[0]
		cfg, err := resolveGitHubAppConfig(picked)
		if err != nil {
			return nil, []*registry.Project{picked}, fmt.Errorf("project %q github_app: %w", picked.ID, err)
		}
		cfg.HTTPClient = githubAPIClient(cfg.APIBaseURL, allowedHosts)
		if taskCreatorFor != nil {
			if tc := taskCreatorFor(picked); tc != nil {
				cfg.TaskCreator = tc
			}
		}
		cfg.Logger = channelLogger(logger, "github-app", picked.ID)
		var handMade map[int64]string
		if reg != nil {
			if handMade, err = handMadeAppSet([]*registry.Project{picked}, []github.Config{cfg}, reg.apps); err != nil {
				return nil, []*registry.Project{picked}, err
			}
		}
		if err := reg.apply(&cfg); err != nil {
			return nil, []*registry.Project{picked}, fmt.Errorf("project %q github_app: %w", picked.ID, err)
		}
		ch, err := github.New(cfg)
		if err != nil {
			return nil, []*registry.Project{picked}, fmt.Errorf("project %q github_app: %w", picked.ID, err)
		}
		if reg != nil {
			ch.SetHandMadeApps(handMade)
			ch.SetAppSecrets(unionAppSets(reg.apps, handMade))
		}
		return ch, []*registry.Project{picked}, nil
	}

	// Multi-installation path. Every enabled project must share
	// the same WebhookSecret + APIBaseURL (one channel = one
	// HTTP handler = one secret to verify against), so the first
	// project's values win and the rest are checked for
	// consistency. Mismatch aborts boot.
	first := enabled[0]
	baseCfg, err := resolveGitHubAppConfig(first)
	if err != nil {
		return nil, enabled, fmt.Errorf("project %q github_app: %w", first.ID, err)
	}
	baseCfg.HTTPClient = githubAPIClient(baseCfg.APIBaseURL, allowedHosts)
	installs := make([]github.InstallationConfig, 0, len(enabled))
	installs = append(installs, installationConfigFromConfigWithTaskCreator(first.ID, baseCfg, taskCreatorFor, first))
	cfgs := []github.Config{baseCfg}

	for _, p := range enabled[1:] {
		cfg, err := resolveGitHubAppConfig(p)
		if err != nil {
			return nil, enabled, fmt.Errorf("project %q github_app: %w", p.ID, err)
		}
		cfgs = append(cfgs, cfg)
		// Beside registered Apps the App set picks each project's App by id
		// (#975), so projects on different Apps keep their own secrets.
		if reg == nil && cfg.WebhookSecret != baseCfg.WebhookSecret {
			return nil, enabled, fmt.Errorf("project %q github_app: WebhookSecret differs from project %q — every github-app project must share the same secret (one webhook URL on the GitHub App settings page)", p.ID, first.ID)
		}
		if cfg.APIBaseURL != baseCfg.APIBaseURL {
			return nil, enabled, fmt.Errorf("project %q github_app: APIBaseURL %q differs from project %q (%q)", p.ID, cfg.APIBaseURL, first.ID, baseCfg.APIBaseURL)
		}
		installs = append(installs, installationConfigFromConfigWithTaskCreator(p.ID, cfg, taskCreatorFor, p))
	}

	multiCfg := github.Config{
		WebhookSecret: baseCfg.WebhookSecret,
		APIBaseURL:    baseCfg.APIBaseURL,
		HTTPClient:    baseCfg.HTTPClient,
		Installations: installs,
		// One handler serves every installation, so the logger
		// carries no single project_id.
		Logger: channelLogger(logger, "github-app", ""),
	}
	var handMade map[int64]string
	if reg != nil {
		if handMade, err = handMadeAppSet(enabled, cfgs, reg.apps); err != nil {
			return nil, enabled, err
		}
	}
	if err := reg.apply(&multiCfg); err != nil {
		return nil, enabled, fmt.Errorf("github-app multi-installation channel: %w", err)
	}
	ch, err := github.New(multiCfg)
	if err != nil {
		return nil, enabled, fmt.Errorf("github-app multi-installation channel: %w", err)
	}
	if reg != nil {
		ch.SetHandMadeApps(handMade)
		ch.SetAppSecrets(unionAppSets(reg.apps, handMade))
	}
	fmt.Fprintf(os.Stderr, "vornik/service: github-app channel wired with %d installations: %s\n",
		len(enabled), strings.Join(projectIDs(enabled), ","))
	return ch, enabled, nil
}

// githubAPIClient is the GitHub App channel's REST client (GitHub #494,
// integrations-hub-design "Amendment 2026-10-21 (#494)"). Before, the channel
// fell back to http.DefaultClient, so api_base_url was dialled unguarded. A
// loopback api_base_url (a test or local stub) is its own LoopbackHosts
// entry; a private GitHub Enterprise must be in integrations.allowed_hosts.
// Timeout 0, as DefaultClient had: the request's context bounds it.
func githubAPIClient(apiBaseURL string, allowedHosts []string) *http.Client {
	return dialguard.LoopbackURLGuard(apiBaseURL, allowedHosts).HTTPClient(0)
}

// installationConfigFromConfigWithTaskCreator combines the multi-
// installation translation with the slice-4F TaskCreator factory.
// When taskCreatorFor is nil the resulting InstallationConfig
// keeps TaskCreator unset (same as the pre-4F shape).
func installationConfigFromConfigWithTaskCreator(
	projectID string,
	cfg github.Config,
	taskCreatorFor func(*registry.Project) github.TaskCreator,
	project *registry.Project,
) github.InstallationConfig {
	out := installationConfigFromConfig(projectID, cfg)
	if taskCreatorFor != nil && project != nil {
		if tc := taskCreatorFor(project); tc != nil {
			out.TaskCreator = tc
		}
	}
	return out
}

// installationConfigFromConfig translates a resolved github.Config
// (single-installation shape) into one entry in the
// multi-installation Installations slice. ProjectID is the vornik
// project ID; the rest mirror the per-project github_app block.
func installationConfigFromConfig(projectID string, cfg github.Config) github.InstallationConfig {
	return github.InstallationConfig{
		ProjectID:       projectID,
		InstallationID:  cfg.InstallationID,
		AppID:           cfg.AppID,
		PrivateKey:      cfg.PrivateKey,
		PrivateKeyHash:  cfg.PrivateKeyHash,
		RepoAllowlist:   cfg.RepoAllowlist,
		TaskLabels:      cfg.TaskLabels,
		PRReviewLabels:  cfg.PRReviewLabels,
		SenderAllowlist: cfg.SenderAllowlist,
		MentionHandle:   cfg.MentionHandle,

		// TaskCreator wired separately by the service container —
		// each installation gets its own per-project adapter.
		TaskCreator: nil,
	}
}

// projectIDs is a small helper for the boot log line.
func projectIDs(ps []*registry.Project) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.ID)
	}
	return out
}

// resolveGitHubAppConfig translates a project's github_app YAML block
// into the github.Config the channel constructor consumes:
// secrets are read from env vars (mirrors ProjectWebhookSource.SecretEnv),
// the private key is loaded from disk and parsed, and string
// allowlists pass through verbatim.
func resolveGitHubAppConfig(project *registry.Project) (github.Config, error) {
	p := project.GitHubApp
	secret := secretstore.Value(p.WebhookSecretEnv)
	if strings.TrimSpace(secret) == "" {
		return github.Config{}, fmt.Errorf("webhook_secret_env %q is unset or empty", p.WebhookSecretEnv)
	}

	cfg := github.Config{
		AppID:           p.AppID,
		InstallationID:  p.InstallationID,
		APIBaseURL:      p.APIBaseURL,
		WebhookSecret:   secret,
		RepoAllowlist:   p.RepoAllowlist,
		TaskLabels:      p.TaskLabels,
		PRReviewLabels:  p.PRReviewLabels,
		SenderAllowlist: p.SenderAllowlist,
		// From the project's `forge.mention_handle`, NOT a github_app key: the
		// handle is one setting for both forge ingresses, and giving this one
		// its own key would let a deployment answer commands under two
		// different names.
		MentionHandle: project.MentionHandle(),
	}

	if strings.TrimSpace(p.PrivateKeyPath) != "" {
		pemBytes, err := os.ReadFile(p.PrivateKeyPath)
		if err != nil {
			return github.Config{}, fmt.Errorf("read private_key_path %q: %w", p.PrivateKeyPath, err)
		}
		key, err := github.LoadPrivateKeyPEM(pemBytes)
		if err != nil {
			return github.Config{}, err
		}
		cfg.PrivateKey = key
		cfg.PrivateKeyHash = github.KeyHash(pemBytes) // #820 mint-time guard
	} else if p.AppID != 0 || p.InstallationID != 0 {
		// Validate at the registry layer should have caught this
		// (all-or-nothing), but belt-and-braces: refuse to construct
		// an outbound-half-configured channel.
		return github.Config{}, errors.New("app_id / installation_id set but private_key_path is empty")
	}

	return cfg, nil
}
