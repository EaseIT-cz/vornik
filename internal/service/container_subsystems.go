package service

// MCP + Telegram + database + logger wiring extracted from
// container.go as part of the 2026-05-16 service-package split.
// Owns:
//   - initMCP            (per-project MCP server connections)
//   - brokerHeadersFor   (per-server HTTP header builder for MCP)
//   - initTelegram       (Telegram bot init + dispatcher wiring)
//   - initLogger         (zerolog setup)
//   - initDatabase       (Postgres pool + migration runner)
//   - collectDBMetrics   (periodic pool-stats publisher)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/integrations/dialguard"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/conversation/a2a"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/mcpconnect"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/spawn"
	"vornik.io/vornik/internal/storage"
	"vornik.io/vornik/internal/telegram"
	"vornik.io/vornik/internal/templates"
	"vornik.io/vornik/internal/trading"
)

// initMCP connects to MCP servers declared by each project, scoping
// clients per project so the same server name (e.g. "gmail") can appear
// in multiple projects with different credentials without colliding.
//
// Reuses an existing Manager across config reloads so the API server and
// dispatcher (which keep a pointer at init time) don't end up talking
// to a stale object.

// mcpReconnectBudget bounds the whole MCP reconcile initMCP kicks off. Since
// SyncProjects now dials concurrently (each server ≤30s), the batch normally
// finishes in ~one dial; this overall deadline is the backstop that guarantees
// the reload activator returns and releases the reloader's reloadMu even if
// several servers are offline. See the initMCP call site + the 2026-07-08
// watcher-wedge fix.
const mcpReconnectBudget = 35 * time.Second

// mcpStartupBudget bounds the boot-time reconcile: a server still dialling
// when it expires becomes pending, is installed when its dial finishes, and
// is retried by the reconnector otherwise, so one slow or dead server no
// longer holds the HTTP listener closed (MCP failed-connect recovery design,
// phase 2 P1). Reloads keep mcpReconnectBudget.
const mcpStartupBudget = 5 * time.Second

func (c *Container) initMCP() {
	c.initMCPWithBudget(mcpReconnectBudget)
}

// initMCPWithBudget reconciles the MCP manager within budget.
func (c *Container) initMCPWithBudget(budget time.Duration) {
	if c.Registry == nil {
		return
	}

	if c.mcpManager == nil {
		c.mcpManager = mcp.NewManager(c.Logger.With().Str("component", "mcp").Logger())
	}

	// Reconcile to the registry's current declarations via the
	// build-then-swap SyncProjects primitive. On startup this is
	// equivalent to the old per-project StartForProject loop; on a
	// config reload it ALSO drops projects that no longer declare
	// servers, and — crucially — it never leaves the catalog empty
	// while the re-dials are in flight. The previous reload pattern
	// (Manager.Close() then re-init) failed every in-flight and
	// incoming tool call for the duration of the reconnects (bug-sweep
	// follow-up 2026-06-04).
	desired := c.mcpDesiredServers()
	// Bound the whole reconnect. initMCP runs inside the config-reload
	// activator (SetActivator → initMCP), which holds the reloader's
	// reloadMu. SyncProjects dials each server serially, each dial bounded at
	// 30s; with one or more OFFLINE servers the serial
	// sum can hold reloadMu for minutes. An overall deadline caps that so the
	// reload cycle always returns and releases reloadMu — the watcher's
	// bounded TryReload then keeps the scan loop live either way. Root-cause
	// fix for the 2026-07-08 watcher wedge (offline MCP server stalled the
	// activator; the deferred initMCP-no-timeout follow-up from the
	// 2026-07-06 non-blocking-config-save design).
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	// The held agent read tools are read before any client is installed
	// (agent-administered design §6.5, amendment #481): this is the one
	// place the manager is wired with its store.
	c.wireReadSuspensions(ctx)
	c.mcpManager.SyncProjects(ctx, desired)
	if len(desired) == 0 {
		// No project needs MCP. Leave the Manager in place but empty;
		// the API server's mcpExecutor pointer remains valid and every
		// Tools()/Execute() call returns the empty/not-found path
		// cleanly.
		c.Logger.Info().Msg("MCP: no projects declare servers")
		return
	}

	c.Logger.Info().
		Int("servers", c.mcpManager.ServerCount()).
		Int("projects", c.mcpManager.ProjectCount()).
		Msg("MCP servers connected")
}

// mcpDesiredServers assembles the per-project MCP server configs the
// registry currently declares — the desired state SyncProjects
// reconciles the live manager against.
//
// It is the ONE builder of a project server's mcp.ServerConfig: boot,
// every reload (initMCPWithBudget) and the admin MCP refresh
// (adminMCPRefresher) all take their configs from here, so the credential,
// the withholding rules and the agent SSRF dial guard cannot differ by
// route (agent-administered design §6.6, GitHub #429). Do not build a
// project server's config anywhere else.
func (c *Container) mcpDesiredServers() map[string][]mcp.ServerConfig {
	daemonServers := indexMCPServersByName(c.daemonMCPServers())
	desired := make(map[string][]mcp.ServerConfig)
	var refused []mcp.Refusal
	var noGrant []mcpconnect.NoGrant
	withheldWhy := map[string]map[string]string{}
	seen := map[string]bool{}
	for _, p := range c.Registry.ListProjects() {
		if len(p.MCP.Servers) == 0 {
			continue
		}
		// Per-project throttle map gets converted from the registry
		// shape to the mcp shape once per project (the registry must
		// not import the mcp package and vice versa — keeps the
		// dependency arrow pointing only one way). Empty map stays
		// empty so the client's NewToolRateLimiter returns nil and
		// the throttle gate is zero-cost.
		var toolLimits map[string]mcp.ToolRateLimitSpec
		if len(p.MCP.ToolRateLimits) > 0 {
			toolLimits = make(map[string]mcp.ToolRateLimitSpec, len(p.MCP.ToolRateLimits))
			for name, spec := range p.MCP.ToolRateLimits {
				toolLimits[name] = mcp.ToolRateLimitSpec{
					RPS:   spec.RPS,
					Burst: spec.Burst,
				}
			}
		}
		servers := make([]mcp.ServerConfig, 0, len(p.MCP.Servers))
		for _, s := range p.MCP.Servers {
			cfg := mcp.ServerConfig{
				Name:           s.Name,
				Transport:      s.Transport,
				Command:        s.Command,
				Args:           s.Args,
				Env:            s.Env,
				URL:            s.URL,
				AllowedTools:   s.AllowedTools,
				TimeoutSeconds: s.TimeoutSeconds,
				Headers:        brokerHeadersFor(p, s.Name),
				ToolRateLimits: toolLimits,
				ProjectID:      p.ID,
				GuardedWrites:  s.GuardedWrites || s.BrokerReadOnly,

				RequireDeclaredTools: s.RequireDeclaredTools,
			}
			// Regression: template-bundles-v2 final review — name-only
			// subscription entries (tool-assistant template) were
			// silently skipped with `unsupported transport ""`. The
			// tool-assistant project.yaml.tmpl renders mcp.servers
			// entries as `- name: "<server>"` only, per the
			// name-presence subscription model documented in
			// internal/ui/project_config_form_mcp.go — the daemon must
			// supply the connection details for a project entry that
			// doesn't carry its own. When the project entry has no
			// transport of its own and its name matches a daemon-level
			// server (config.yaml's mcp.servers), inherit that
			// server's connection fields while keeping the project's
			// own AllowedTools narrowing. A project entry that already
			// declares its own transport stays verbatim (today's
			// behavior), and a name-only entry with no daemon match is
			// withheld with an error (2026-10-01; it used to fall through
			// to a dial that failed with `unsupported transport ""`).
			auth := s.Auth
			grants := mcpGrantsFor(p.ID, p.Permissions.Secrets)
			// Scope the CREDENTIAL is resolved under. The project's own by
			// default; an inherited daemon credential overrides it below.
			authProjectID := mcpCredentialScope(p.ID, false)
			fromConfig := false // set where the URL is inherited from config.yaml (#566 E3)
			if s.Transport == "" {
				if daemon, ok := daemonServers[s.Name]; ok {
					cfg.Transport = daemon.Transport
					cfg.Command = daemon.Command
					cfg.Args = append([]string(nil), daemon.Args...)
					cfg.Env = maps.Clone(daemon.Env)
					cfg.URL = daemon.URL
					cfg.GuardedWrites = cfg.GuardedWrites || daemon.GuardedWrites
					cfg.RequireDeclaredTools = cfg.RequireDeclaredTools || daemon.RequireDeclaredTools
					if cfg.TimeoutSeconds == 0 {
						cfg.TimeoutSeconds = daemon.TimeoutSeconds
					}
					fromConfig = true // GitHub #566 E3: the URL is config.yaml's
					// A name-only entry means "use that daemon server", so
					// it inherits the daemon block's credentials along with
					// its connection fields. The project's own
					// permissions.secrets does NOT gate an inherited block:
					// the credential belongs to the daemon-scope server
					// definition, which is admin-configured and reachable
					// from every project by design (auth design §9).
					//
					// When BOTH sides declare auth the config is ambiguous, so
					// the server is withheld rather than one side silently
					// winning (review-20260804-350e finding 1). Picking either
					// would make the load-time grant check on the project's
					// block meaningless while leaving it able to fail the whole
					// project — an operator would be validating a block that is
					// then discarded.
					if !daemon.Auth.IsZero() {
						if !s.Auth.IsZero() {
							c.Logger.Error().
								Str("project", p.ID).
								Str("server", s.Name).
								Msg("MCP: refusing to register server — the project entry and the daemon-scope server both declare auth; give the project entry its own transport/url to own the credential, or drop its auth block to inherit the daemon's")
							refused = append(refused, mcp.Refusal{Scope: p.ID, Server: s.Name, Reason: "both the project entry and the daemon-scope server declare auth"})
							continue
						}
						auth = daemon.Auth
						grants = mcpauth.Grants{Unrestricted: true}
						// The credential is inherited, so the GRANT it resolves
						// against is too — see mcpCredentialScope for why, and for
						// what breaks when this is skipped (it was, until
						// 2026-08-05).
						authProjectID = mcpCredentialScope(p.ID, true)
						c.Logger.Warn().
							Str("project", p.ID).
							Str("server", s.Name).
							Msg("MCP: project uses a daemon-scope server whose credentials are shared with every project")
					}
				} else {
					// A name-only subscription to a server config.yaml does not
					// define is a configuration error, not an outage: withhold it,
					// so the manager does not retry and alert on something that
					// can never connect (MCP failed-connect recovery design, As
					// built; the assistant project's "homeassistant", 2026-10-01).
					c.Logger.Error().
						Str("project", p.ID).
						Str("server", s.Name).
						Msg("MCP: refusing to register server — the project subscribes to it by name only, but config.yaml mcp.servers defines no server of that name; add it there or give the project entry its own transport")
					refused = append(refused, mcp.Refusal{Scope: p.ID, Server: s.Name, Reason: "subscribed by name only, but config.yaml mcp.servers does not define it"})
					continue
				}
			}
			// The program a stdio launch runs, minted here — where the loaded
			// config becomes a ServerConfig — and nowhere a request reaches
			// (process-spawn law, reading 3; S1b-2). After the inheritance
			// above, so a name-only subscription runs the daemon entry's
			// program.
			cfg.Program = c.configuredMCPProgram(cfg, "project", p.ID)
			c.guardManagedMCPServer(&cfg, fromConfig) // GitHub #560 M1c D5, #566 E3
			// The label must name BOTH the project doing the work and the
			// scope its credential actually resolves at — a log line reading
			// "project X" for a grant stored at project_id "" sends an
			// operator looking up the wrong row (review-20260805-e814).
			scopeLabel := "project " + p.ID
			if authProjectID == "" {
				scopeLabel = "project " + p.ID + " (credential at daemon scope)"
			}
			if err := c.resolveMCPAuth(&cfg, auth, grants, authProjectID, scopeLabel, p.ID); err != nil {
				refused = append(refused, mcp.Refusal{Scope: p.ID, Server: s.Name, Reason: refusalReason(err)})
				continue
			}
			if cfg.NotDialledReason != "" {
				// An oauth server with no grant is not dialled (auth design
				// §14, GitHub #91); a consent re-wires it.
				seen[mcpNoGrantKey(authProjectID, cfg)] = true
				noGrant = append(noGrant, mcpconnect.NoGrant{ProjectID: p.ID, CredentialScope: authProjectID, Server: cfg.Name})
				if withheldWhy[p.ID] == nil {
					withheldWhy[p.ID] = map[string]string{}
				}
				withheldWhy[p.ID][cfg.Name] = cfg.NotDialledReason
				continue
			}
			// An agent project's server is dialled through the SSRF guard
			// at every call, not only when its tools were listed (P4.3).
			c.guardAgentServer(&cfg, p.ID)
			servers = append(servers, cfg)
		}
		desired[p.ID] = servers
	}
	sortRefusals(refused)
	c.mcpWithheldMu.Lock()
	c.mcpRefusedProject = refused
	c.mcpNoGrantProject = noGrant
	c.mcpWithheldMu.Unlock()
	c.pruneNoGrantWarned(true, seen)
	if c.mcpManager != nil {
		c.mcpManager.SetWithheld(withheldWhy)
	}
	return desired
}

// mcpCredentialScope returns the project_id an MCP server's OAuth grant is
// resolved under.
//
// The design states the property — "daemon-scope servers are available to all
// projects" (auth design §9) — and this is the mechanism. A grant is stored per
// (project_id, server_name); a daemon-scope server's grant lives at "". So a
// project that subscribes to a daemon server by NAME ONLY, and therefore
// inherits its credential, must resolve that credential at "" as well. One
// consent serves every project that does not override it, which is the whole
// point of the daemon scope.
//
// A project entry that declares its own transport/url owns its own credential
// and resolves at its own id.
//
// Getting this wrong is quiet: the lookup misses, the server registers
// UNAUTHENTICATED (§8 registers rather than withholds an unconnected oauth
// server), initialize 401s, and the project holds the server with ZERO tools
// while the daemon-scope registry reports it healthy. Observed 2026-08-05.
func mcpCredentialScope(projectID string, inheritedFromDaemon bool) string {
	if inheritedFromDaemon {
		return ""
	}
	return projectID
}

// applyMCPAuth resolves a server's `auth:` block into cfg.AuthHeaders /
// cfg.AuthEnv and reports whether the server may be registered.
//
// Three outcomes, and the difference between them is the whole point:
//
//   - resolved (or nothing to resolve) -> true, credentials attached.
//   - mode oauth -> true with no credentials, logged once. The config surface
//     ships before the flow (design §11 steps 3-5), so an operator can write
//     and validate the block today; the server stays usable meanwhile rather
//     than disappearing from every agent's tool catalog.
//   - anything else (an unresolvable secret, a block that reached here without
//     passing config validation) -> false. Fail closed: a server registered
//     without the credential it declares 401s on every call, which reads as a
//     vendor permissions problem rather than a local misconfiguration.
//
// A deliberate deviation from design §8, which specifies "config load error"
// for an unresolvable secret ref: presence of a secret is environment state,
// not config text, so checking it at load would make `config validate` pass or
// fail depending on which host ran it. Load-time validation stays syntactic and
// this is where presence is enforced — with an ERROR naming the secret, which
// is the diagnostic the operator needs either way.
func (c *Container) applyMCPAuth(cfg *mcp.ServerConfig, auth mcpauth.Auth, grants mcpauth.Grants, projectID, scope string, consuming ...string) bool {
	return c.resolveMCPAuth(cfg, auth, grants, projectID, scope, consuming...) == nil
}

// errMCPAuthNotApplied would mark an OAuth credential applyMCPOAuthToken could
// not apply. Today that function always returns true (a server with no grant is
// registered, not dialled, and reported on the no-grant channel), so this is
// never returned; it keeps a future false from registering silently.
var errMCPAuthNotApplied = errors.New("the oauth credential could not be applied")

// resolveMCPAuth is applyMCPAuth with the refusal's reason: nil means register,
// an error is the refusal the hub and the doctor show (GitHub #625 item 5).
func (c *Container) resolveMCPAuth(cfg *mcp.ServerConfig, auth mcpauth.Auth, grants mcpauth.Grants, projectID, scope string, consuming ...string) error {
	if auth.IsZero() {
		return nil
	}
	inj, err := mcpauth.Resolve(auth, cfg.Transport, c.secretSource(), grants)
	switch {
	case errors.Is(err, mcpauth.ErrOAuthNotWired):
		// mode: oauth resolves from the token store rather than from config —
		// the credential is a grant a human gave, not a value an operator
		// wrote. Delegated to the connector, which refreshes as needed.
		if !c.applyMCPOAuthToken(cfg, projectID, scope, consuming...) {
			return errMCPAuthNotApplied
		}
		return nil
	case err != nil:
		// Never log the error's cause at a level that could carry a value:
		// mcpauth guarantees its messages name fields and secret NAMES only.
		c.Logger.Error().
			Err(err).
			Str("server", cfg.Name).
			Str("scope", scope).
			Msg("MCP: refusing to register server — its auth block could not be resolved")
		return err
	}
	consumer := projectID
	if len(consuming) > 0 {
		consumer = consuming[0]
	}
	if _, agent := agentns.FromID(consumer); agent && cfg.Transport != "stdio" && len(inj.Headers) > 0 {
		cfg.AuthHeaders = nil
		cfg.AuthEnv = inj.Env
		transport := cfg.Transport
		cfg.AuthHeaderProvider = func(_ context.Context) (map[string]string, error) {
			current, err := mcpauth.Resolve(auth, transport, c.secretSource(), grants)
			if err != nil {
				return nil, err
			}
			return current.Headers, nil
		}
		return nil
	}
	cfg.AuthHeaders = inj.Headers
	cfg.AuthEnv = inj.Env
	return nil
}

// configuredMCPProgram mints the stdio program of a ServerConfig built from
// loaded config: the config loader's hand-off, the one place outside the
// sandbox bridge that may call spawn.NewConfiguredCommand (pinned by
// TestSpawnLaw_OnlyNamedPackagesImportSpawn). Non-stdio servers carry none.
func (c *Container) configuredMCPProgram(cfg mcp.ServerConfig, scope, project string) spawn.ConfiguredCommand {
	if cfg.Transport != "stdio" {
		return spawn.ConfiguredCommand{}
	}
	// GitHub #560 (M1c D2): a managed instance starts no stdio MCP server; the
	// client refuses a stdio server with no program (ErrNoConfiguredProgram).
	if c.Config != nil && c.Config.Hosting.Managed() {
		c.Logger.Warn().Str("mode", "managed").Str("scope", scope).Str("project", project).Str("server", cfg.Name).
			Msg("MCP: withheld — managed hosting starts no stdio MCP server")
		return spawn.ConfiguredCommand{}
	}
	return spawn.NewConfiguredCommand(cfg.Command, cfg.Args...)
}

// guardManagedMCPServer gives a configured HTTP MCP server a guarded client in
// managed hosting (GitHub #560, M1c D5): public addresses only, no loopback
// grant, same-host redirects, the policy read on every dial. A client already
// set (an integration's, the agent-admin guard's) is kept. Self-hosted, the
// configuration is the operator's and nothing changes.
//
// fromConfig is the URL's provenance (GitHub #566, M7 E3): a URL taken from
// config.yaml gets ImageServerClient, the only client that may reach an
// image-declared loopback server; a URL from a project file, which the owner
// can write through the agent-admin verbs, never does.
func (c *Container) guardManagedMCPServer(cfg *mcp.ServerConfig, fromConfig bool) {
	if c.Config == nil || !c.Config.Hosting.Managed() || cfg.HTTPClient != nil || cfg.Transport == "stdio" || cfg.URL == "" {
		return
	}
	timeout := 30 * time.Second
	if cfg.TimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
	}
	if fromConfig {
		cfg.HTTPClient = dialguard.ImageServerClient(cfg.URL, timeout)
		return
	}
	cfg.HTTPClient = dialguard.CustomerURLClient(cfg.URL, nil, timeout)
}

// daemonMCPServerConfigs converts the daemon-level MCP catalog (config.yaml's
// mcp.servers) into client configs with any `auth:` block resolved. Shared by
// the discovery registry so an authenticated daemon-scope server is probed WITH
// its credential — without it the catalog would report every such server
// unreachable.
func (c *Container) daemonMCPServerConfigs() []mcp.ServerConfig {
	declared := c.daemonMCPServers()
	servers := make([]mcp.ServerConfig, 0, len(declared))
	seen := map[string]bool{}
	var refused []mcp.Refusal
	for _, s := range declared {
		cfg := mcp.ServerConfig{
			Name:           s.Name,
			Transport:      s.Transport,
			Command:        s.Command,
			Args:           s.Args,
			Env:            s.Env,
			URL:            s.URL,
			AllowedTools:   s.AllowedTools,
			TimeoutSeconds: s.TimeoutSeconds,
			GuardedWrites:  s.GuardedWrites,

			RequireDeclaredTools: s.RequireDeclaredTools,
		}
		cfg.Program = c.configuredMCPProgram(cfg, "daemon", "")
		c.guardManagedMCPServer(&cfg, true) // GitHub #560 M1c D5, #566 E3: config.yaml's URL
		// Daemon-scope servers are admin-configured and have no project
		// allowlist to check against.
		if err := c.resolveMCPAuth(&cfg, s.Auth, mcpauth.Grants{Unrestricted: true}, "", "daemon"); err != nil {
			refused = append(refused, mcp.Refusal{Server: s.Name, Reason: refusalReason(err)})
			continue
		}
		if cfg.NotDialledReason != "" {
			// Kept in the catalog, not dialled (auth design §14).
			seen[mcpNoGrantKey("", cfg)] = true
		}
		servers = append(servers, cfg)
	}
	c.pruneNoGrantWarned(false, seen)
	sortRefusals(refused)
	c.mcpWithheldMu.Lock()
	c.mcpRefusedDaemon = refused
	c.mcpWithheldMu.Unlock()
	return servers
}

// daemonMCPServers returns the CURRENT daemon-level MCP catalog: the value a
// reload published, or the boot config when no reload has happened yet.
//
// Every reader of the daemon catalog must come through here. Reading
// c.Config.MCP.Servers directly pins the caller to the boot value, because
// c.Config is never swapped on reload (see applyHotConfig) — that is exactly
// how an added server ended up invisible to the tool manager, the discovery
// registry and the connect path all at once.
func (c *Container) daemonMCPServers() []config.MCPServerConfig {
	if live := c.daemonMCPLive.Load(); live != nil {
		return *live
	}
	if c.Config == nil {
		return nil
	}
	return c.Config.MCP.Servers
}

// templateDaemonFacts is what project templates render on (GitHub #1216):
// read live, so a scraper registered by a reload counts at the next create.
func (c *Container) templateDaemonFacts() templates.DaemonFacts {
	for _, s := range c.daemonMCPServers() {
		if s.Name == "scraper" {
			return templates.DaemonFacts{Scraper: true}
		}
	}
	return templates.DaemonFacts{}
}

// publishDaemonMCPURLs hands the daemon catalogue's URLs to the registry, so
// a name-only `broker` subscription resolves to the broker the daemon dials
// (trading-broker-design.md, amendment 2026-11-13). Called at start and on
// every reload (publishDaemonMCPServers).
func publishDaemonMCPURLs(servers []config.MCPServerConfig) {
	urls := make(map[string]string, len(servers))
	for _, srv := range servers {
		urls[srv.Name] = srv.URL
	}
	registry.SetDaemonMCPURLs(urls)
}

// publishDaemonMCPServers makes a freshly-parsed catalog the live one. Called
// from the reload activator before the MCP subsystems reconcile against it.
func (c *Container) publishDaemonMCPServers(servers []config.MCPServerConfig) {
	snapshot := append([]config.MCPServerConfig(nil), servers...)
	c.daemonMCPLive.Store(&snapshot)
	publishDaemonMCPURLs(servers)
}

// publicOrigin returns the CURRENT public origin — the value a reload
// published, or the boot config's when no reload has happened yet.
//
// Goes through Config.PublicOrigin() rather than reading
// Server.PublicBaseURL, so the auth.external_base_url fallback is honoured
// here too; the connector used to read the narrower field directly.
func (c *Container) publicOrigin() string {
	if live := c.publicOriginLive.Load(); live != nil {
		return *live
	}
	if c.Config == nil {
		return ""
	}
	return c.Config.PublicOrigin()
}

// a2aBaseURLProvider keeps published A2A cards on the same canonical public
// origin as OAuth callbacks. The provider reads live so a config reload updates
// future discovery documents without a daemon restart.
func (c *Container) a2aBaseURLProvider() a2a.PublicBaseURLProvider {
	return a2a.PublicBaseURLFunc(c.publicOrigin)
}

// publishPublicOrigin makes a freshly-parsed origin the live one.
func (c *Container) publishPublicOrigin(origin string) {
	c.publicOriginLive.Store(&origin)
}

// daemonMCPServersByName indexes the daemon-level MCP server catalog
// (config.yaml's mcp.servers block) by name so mcpDesiredServers can
// look up connection details for a project entry that only supplies a
// name. Returns an empty map (not nil misuse) when cfg is nil or
// declares no daemon-level servers, so callers can index it
// unconditionally.
// indexMCPServersByName indexes a daemon catalog slice by server name.
//
// Takes the SLICE, not a *config.Config: the previous
// daemonMCPServersByName(cfg) shape is what made every caller reach for
// c.Config, which is pinned to boot and never swapped on reload. Callers now
// pass c.daemonMCPServers() so an added or removed server is seen live.
func indexMCPServersByName(servers []config.MCPServerConfig) map[string]config.MCPServerConfig {
	byName := make(map[string]config.MCPServerConfig, len(servers))
	for _, s := range servers {
		byName[s.Name] = s
	}
	return byName
}

// initMCPRegistry builds the daemon-level MCP discovery registry from
// config.MCP.Servers and runs an initial refresh so the surface comes
// up populated. Distinct from initMCP — the registry serves the
// discovery API (/api/v1/mcp/servers, /ui/mcp) only; it never grants
// tool access to projects.
//
// It is built even with no servers configured (GitHub #1216). The API,
// console, doctor and wizard take this pointer once, at boot, so a registry
// built later by the first reload would reach none of them; the listing then
// stayed empty until a restart.
func (c *Container) initMCPRegistry() {
	servers := c.daemonMCPServerConfigs()
	c.mcpRegistry = mcp.NewRegistry(servers, 0,
		c.Logger.With().Str("component", "mcp-registry").Logger())
	if len(servers) == 0 {
		c.Logger.Debug().Msg("MCP daemon-level registry: no servers configured yet")
		return
	}

	// Run the first refresh in a goroutine bounded by 30s so
	// daemon startup isn't gated on a slow MCP server reaching out.
	// Snapshot() will return the pre-seeded "not yet refreshed"
	// rows in the meantime, so the API/UI surface is always live.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.mcpRegistry.RefreshAll(ctx)
		c.Logger.Info().
			Int("servers", c.mcpRegistry.ServerCount()).
			Msg("MCP daemon-level registry initial refresh complete")
	}()
}

// refreshMCPRegistry re-points the daemon-level discovery registry at the
// newly-activated config and re-probes it. Called from the config-reload
// activator alongside initMCP.
//
// Handles the registry being nil at boot-time (no servers configured then) by
// building it on first use, so adding the very first MCP server through the
// hub works without a restart too — the case that would otherwise still look
// broken after this fix.
func (c *Container) refreshMCPRegistry() {
	servers := c.daemonMCPServerConfigs()
	if c.mcpRegistry == nil {
		if len(servers) == 0 {
			return
		}
		c.initMCPRegistry()
		return
	}
	c.mcpRegistry.SetServers(servers)
	if len(servers) == 0 {
		// Nothing to probe. Since #1216 the registry exists from boot, so a
		// reload with no daemon-wide servers reaches here; starting a probe
		// goroutine for an empty list only adds work and a log line that
		// races the reload's own (found by the batch gate's race lane).
		return
	}
	// Re-probe off the reload path: RefreshAll dials every server, and the
	// reloader holds a lock that in-flight tool calls also want.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.mcpRegistry.RefreshAll(ctx)
		c.Logger.Info().
			Int("servers", c.mcpRegistry.ServerCount()).
			Msg("MCP daemon-level registry refreshed after config reload")
	}()
}

// brokerHeadersFor returns the per-server HTTP headers the daemon
// must attach to JSON-RPC calls bound for that MCP server. Today
// only the well-known "broker" server gets any — X-Project-ID
// (the broker refuses place_order without it) and X-Project-Caps
// (a JSON envelope of the project's per-call cap overlay so the
// safety envelope can scope position / turnover / rate limits to
// what the operator wrote in the project YAML, instead of the
// broker-wide env-var fallback). Returns nil for any other server
// name so non-broker MCPs see no daemon-injected headers.
func brokerHeadersFor(p *registry.Project, serverName string) map[string]string {
	if serverName != "broker" || p == nil {
		return nil
	}
	caps := struct {
		EntryPolicy                trading.EntryPolicy `json:"entry_policy"`
		MaxPositionUSD             float64             `json:"max_position_usd"`
		MaxDailyTurnoverUSD        float64             `json:"max_daily_turnover_usd"`
		MaxOrdersPerHour           int                 `json:"max_orders_per_hour"`
		MaxOrdersPerMinute         int                 `json:"max_orders_per_minute"`
		DrawdownCircuitBreakerPct  float64             `json:"drawdown_circuit_breaker_pct"`
		DailyLossCircuitBreakerPct float64             `json:"daily_loss_circuit_breaker_pct"` // audit T4
		KillSwitch                 bool                `json:"kill_switch"`
		Mode                       string              `json:"mode"` // audit T1 defence-in-depth
	}{
		EntryPolicy:                p.Trading.EntryPolicy,
		MaxPositionUSD:             p.Trading.Caps.MaxPositionUSD,
		MaxDailyTurnoverUSD:        p.Trading.Caps.MaxDailyTurnoverUSD,
		MaxOrdersPerHour:           p.Trading.Caps.MaxOrdersPerHour,
		MaxOrdersPerMinute:         p.Trading.Caps.MaxOrdersPerMinute,
		DrawdownCircuitBreakerPct:  p.Trading.Caps.DrawdownCircuitBreakerPct,
		DailyLossCircuitBreakerPct: p.Trading.Caps.DailyLossCircuitBreakerPct,
		KillSwitch:                 p.Trading.KillSwitch,
		Mode:                       p.Trading.Mode,
	}
	headers := map[string]string{"X-Project-ID": p.ID}
	encoded, err := json.Marshal(caps)
	if err == nil {
		headers["X-Project-Caps"] = string(encoded)
	} else {
		// Marshal of a fixed struct shape can't fail in practice. If
		// it ever did, we deliberately do NOT attach an overlay — the
		// broker now fails closed on a missing X-Project-Caps (audit
		// T3) rather than falling back to unlimited env caps, so a
		// project-id-only header refuses orders instead of trading
		// uncapped.
		_ = encoded
	}
	// Audit T2: authenticate the daemon→broker channel with the
	// shared secret when configured (symmetric with the broker's
	// VORNIK_BROKER_INTERNAL_KEY). Empty → no header, and the broker
	// logs that its order surface is unauthenticated.
	if key := strings.TrimSpace(os.Getenv("VORNIK_BROKER_INTERNAL_KEY")); key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	return headers
}

func (c *Container) initTelegram() error {
	cfg := c.Config.Telegram
	if !cfg.Enabled {
		c.Logger.Debug().Msg("telegram bot disabled in config")
		return nil
	}

	if cfg.BotToken == "" {
		return fmt.Errorf("telegram bot token not configured")
	}

	if c.ChatClient == nil {
		return fmt.Errorf("chat client required for telegram bot")
	}

	// Convert string user IDs to int64 and copy the per-user project
	// scope across. Config-level validation has already enforced the
	// polymorphic YAML shape (see config.UserAccess.UnmarshalYAML).
	allowedUsers := make(map[int64]telegram.UserAccess, len(cfg.AllowedUsers))
	for userIDStr, ua := range cfg.AllowedUsers {
		userID, err := strconv.ParseInt(userIDStr, 10, 64)
		if err != nil {
			c.Logger.Warn().
				Str("user_id_raw", userIDStr).
				Err(err).
				Msg("telegram allowed_users: skipping non-numeric user ID")
			continue
		}
		allowedUsers[userID] = telegram.UserAccess{
			Allowed:  ua.Allowed,
			Projects: ua.Projects,
		}
	}

	botOpts := []telegram.BotOption{
		telegram.WithLogger(c.Logger),
		telegram.WithTaskRepository(c.repos.Tasks),
		telegram.WithSkillRepository(c.repos.Skills),
		telegram.WithSkillRatingRollup(c.repos.RatingRollup, c.repos.ExecInjectedSkills),
		telegram.WithExecutionRepository(c.repos.Executions),
		telegram.WithArtifactRepository(c.repos.Artifacts),
		telegram.WithTaskCredentialRepository(c.sealedTaskCredentials()),
		telegram.WithRegistry(c.Registry),
		telegram.WithTaskWatcherRepository(c.repos.Watchers),
	}
	if c.Config.Runtime.ProjectWorkspacePath != "" {
		botOpts = append(botOpts, telegram.WithProjectWorkspacePath(c.Config.Runtime.ProjectWorkspacePath))
	}
	// Read-path conversation compaction: when enabled, overflow turns are
	// condensed into a deterministic topic gist instead of being dropped
	// (fixes silent context loss on long sessions). Off → legacy truncation.
	if c.Config.Chat.Compaction.Enabled {
		botOpts = append(botOpts, telegram.WithCompactor(memory.NewChatGist(c.Config.Chat.Compaction.MaxGistTerms)))
	}
	if c.mcpManager != nil {
		botOpts = append(botOpts, telegram.WithMCPManager(c.mcpManager))
	}
	botOpts = append(botOpts, telegram.WithAuditRepository(c.repos.ToolAudit))
	botOpts = append(botOpts, telegram.WithLLMUsageRepository(c.repos.LLMUsage))
	// Two-tier intent judge: the heuristic tier runs sync on
	// every dispatcher tool call; the async LLM refiner re-
	// evaluates medium+ risk verdicts. Both verdicts persist
	// to intent_verdicts for calibration. The refiner uses the
	// dispatcher's chat router with the model id pinned below
	// (empty leaves the router's default in place).
	botOpts = append(botOpts, telegram.WithIntentJudgeRepository(
		c.repos.IntentVerdicts,
		c.Config.Intentjudge.RefinerModel,
	))
	// Phase 28 — conversational task lifecycle. Per-task reply
	// routing + /inbox command. nil-safe.
	// GitHub #994: a checkpoint under an Art 18 restriction is never
	// forwarded to the chat.
	// A nil repository stays nil, so the bot's own nil checks still hold.
	var botMessages persistence.TaskMessageRepository
	if c.repos.Messages != nil {
		botMessages = persistence.NewRestrictedCheckpoints(c.repos.Messages, c.DB)
	}
	botOpts = append(botOpts, telegram.WithTaskMessageRepository(botMessages), telegram.WithTaskNotices(c.taskNotices()))
	// DB-backed telegram session store (horizontal-scaling
	// follow-on). When wired, every post-turn write persists
	// conversation history + active project to channel_sessions,
	// and the bot rehydrates each chat on the first inbound
	// after a daemon restart / replica failover. Nil persister
	// (SQLite single-process or unwired repo) preserves the
	// pre-feature in-memory-only behaviour.
	if p := c.channelSessionPersister("telegram"); p != nil {
		botOpts = append(botOpts, telegram.WithSessionPersister(p))
	}
	// Cluster gate (2026.8.0 horizontal-scaling follow-on): only
	// the elected leader calls Telegram getUpdates so two replicas
	// can't both consume the same update and double-reply the
	// user. Nil elector (single-process default) leaves the loop
	// running on every daemon. The matching offset persistence
	// closes the failover-window replay (next block).
	c.telegramPollerElector = c.initWorkerElector("telegram_poller")
	if c.telegramPollerElector != nil {
		botOpts = append(botOpts, telegram.WithLeaderGate(c.telegramPollerElector))
	}
	if c.repos != nil && c.repos.TelegramPollerState != nil {
		// pollerBotID is the key into telegram_poller_state.
		// Token's hex prefix is stable per BotFather identity and
		// already unique across deployments; using it avoids an
		// extra getMe round-trip at boot. Single-bot deployments
		// see one row in the table; multi-bot deployments get one
		// per token automatically.
		botID := telegramPollerBotID(c.Config.Telegram.BotToken)
		if botID != "" {
			botOpts = append(botOpts, telegram.WithPollerStateRepository(c.repos.TelegramPollerState, botID))
		}
	}
	if c.Scheduler != nil {
		botOpts = append(botOpts, telegram.WithRescheduler(c.Scheduler))
	}
	if c.Executor != nil {
		// Steering "Reject" taps cancel an approval task + cascade to its
		// children (reuses Executor.CancelChildren).
		botOpts = append(botOpts, telegram.WithChildCanceller(c.Executor))
		// /cancel stops the running execution through the shared cancel
		// primitive (05-scheduler.md §4.11, GitHub #300).
		botOpts = append(botOpts, telegram.WithTaskTeardown(c.Executor))
	}
	// Operator-profile cross-channel linking (/link slash command).
	// All three repos are required; missing any disables the
	// command with a clear operator message rather than 500ing.
	if c.repos != nil && c.repos.OperatorProfiles != nil && c.repos.OperatorIdentityLinks != nil {
		botOpts = append(botOpts, telegram.WithOperatorLinkRepositories(
			c.repos.OperatorProfiles,
			c.repos.OperatorIdentityLinks,
			c.repos.ProfileUseAudit,
		))
	}
	// Phase 29 — Telegram Forum Topics. One topic per task in the
	// configured supergroup so lifecycle events fan out to a
	// dedicated thread and operator replies route via
	// message_thread_id. Disabled when forum_chat_id == 0.
	if c.Config.Telegram.ForumChatID != 0 {
		botOpts = append(botOpts,
			telegram.WithForumChatID(c.Config.Telegram.ForumChatID, c.Config.Telegram.ForumTopicIconColor),
			telegram.WithTelegramThreadRepository(c.repos.TelegramThreads),
		)
	}
	if c.pricingTable != nil {
		botOpts = append(botOpts, telegram.WithPricing(c.pricingTable))
	}
	botOpts = append(botOpts, telegram.WithRateLimiter(c.rateLimiter))
	if globalModel := c.Config.Runtime.AgentLLM.Model; globalModel != "" {
		botOpts = append(botOpts, telegram.WithDefaultModel(globalModel))
	}
	if c.memoryManager != nil {
		// Give the dispatcher direct RAG access so it can answer user
		// questions from project memory instead of scheduling a research
		// task for every topic that's already been worked on.
		botOpts = append(botOpts, telegram.WithMemorySearcher(c.memoryManager.Searcher))
		// Memory corrector: the dispatcher's memory_correct tool lets
		// the LLM refute wrong facts in the corpus when the user
		// corrects them mid-conversation.
		corrector := memory.NewCorrector(c.memoryManager.Repository(), c.memoryManager.Searcher)
		// Confidence floor for the fuzzy claim-refute path (0 → the
		// package default). See container_dispatcher.go / incident
		// 2026-07-31.
		corrector.MinRefuteScore = c.Config.Memory.MinRefuteScore
		botOpts = append(botOpts, telegram.WithMemoryCorrector(corrector))
	}
	if c.artifactStore != nil {
		// Snapshot Telegram-uploaded inputs into the artifact store
		// when create_task is called. The task payload then references
		// the artifact storage path, so retries survive /tmp reaping
		// and workspace cleanup.
		botOpts = append(botOpts, telegram.WithArtifactStore(c.artifactStore))
	}
	if c.voiceSTT != nil || c.voiceTTS != nil {
		// Voice round-trip: inbound voice attachments get transcribed
		// before reaching HandleMessage; outbound replies route through
		// sendVoice when the chat's most-recent inbound was voice. Either
		// provider may be nil — the option is nil-safe per direction.
		botOpts = append(botOpts, telegram.WithVoiceProviders(telegram.VoiceProviders{
			STT:              c.voiceSTT,
			TTS:              c.voiceTTS,
			SyntheticReplies: c.syntheticVoice,
		}))
	}

	var sessionTTL time.Duration
	if cfg.SessionTTL != "" {
		if d, err := time.ParseDuration(cfg.SessionTTL); err == nil {
			sessionTTL = d
		} else {
			c.Logger.Warn().Err(err).Str("value", cfg.SessionTTL).Msg("invalid session_ttl — TTL disabled")
		}
	}

	// Default MaxHistoryTokens to 70% of context_size when not explicitly set,
	// leaving headroom for the system prompt, tool catalog, and model response.
	// 70% was chosen because typical dispatcher system prompts with a ~5-role
	// swarm plus tools consume roughly 15-20% of context; the remainder is
	// response + reasoning tokens. Operators who want strict behavior can set
	// max_history_tokens explicitly; set to -1 to disable token-aware trim.
	maxHistoryTokens := c.Config.Chat.MaxHistoryTokens
	if maxHistoryTokens == 0 && c.Config.Chat.ContextSize > 0 {
		maxHistoryTokens = c.Config.Chat.ContextSize * 70 / 100
	} else if maxHistoryTokens < 0 {
		maxHistoryTokens = 0
	}

	// Dispatcher iteration cap: prefer the Telegram-specific
	// override (telegram.dispatcher_max_iterations) when set,
	// otherwise fall back to the chat-wide one. Either lets an
	// operator tune the bot's tool-call loop independently of
	// the dispatcher's compiled-in 10 default.
	maxToolIters := c.Config.Telegram.DispatcherMaxIterations
	if maxToolIters == 0 {
		maxToolIters = c.Config.Chat.MaxToolIterations
	}

	// Say so at boot when the bot is reachable by anyone. A denial that
	// surprises the operator is bad; an OPEN bot that never announces itself
	// is worse, and until 2026-08-05 that was the silent default.
	if len(allowedUsers) == 0 {
		if c.Config.Telegram.AllowUnlistedUsers {
			c.Logger.Warn().
				Msg("telegram: allowed_users is empty and allow_unlisted_users is true — " +
					"ANY Telegram user who finds this bot can drive it. Intended for dev only.")
		} else {
			c.Logger.Warn().
				Msg("telegram: allowed_users is empty — every inbound message will be DENIED. " +
					"List the user IDs, or set telegram.allow_unlisted_users: true for dev.")
		}
	}

	bot, err := telegram.NewBot(
		telegram.BotConfig{
			Token:               cfg.BotToken,
			AllowedUsers:        allowedUsers,
			AllowUnlistedUsers:  c.Config.Telegram.AllowUnlistedUsers,
			RateLimit:           cfg.RateLimit,
			MaxHistory:          c.Config.Chat.MaxHistory,
			MaxHistoryTokens:    maxHistoryTokens,
			MaxToolIterations:   maxToolIters,
			SessionPath:         cfg.SessionPath,
			SessionTTL:          sessionTTL,
			DispatchTimeout:     resolveDispatchTimeout(c.Config.Chat.DispatchTimeout, c.Config.Chat.Timeout),
			DispatcherProjectID: c.Config.Telegram.DispatcherProjectID,
			WebUIBaseURL:        c.Config.Telegram.WebUIBaseURL,
		},
		c.ChatClient,
		botOpts...,
	)
	if err != nil {
		return fmt.Errorf("failed to create telegram bot: %w", err)
	}

	// Art 50 (GitHub #342): pushes outside ChannelReceiver share its disclosure state.
	bot.SetAIDisclosure(c.AIDisclosure)
	bot.SetAIMarker(c.aiMarker()) // EU AI Act Art 50(2), rows 11, 13 (GitHub #117)
	c.TelegramBot = bot

	// Phase 4 (oidc-identity-permissions-design §5.1/§5.3): route the bot's
	// authorization questions through the compat shim, so a LINKED identity
	// is authorized by the resolver while an unlinked one keeps working off
	// the legacy allowlist, until identity.channel_compat: strict.
	bot.SetIdentityShim(c.chatAuthShim())
	// #497: the bot's non-tool readers (/status, follow-ups, watcher pushes,
	// forum notices) scrub a task's stored text for every chat that is not an
	// admin's private chat, with the scrubber the dispatcher tools use.
	bot.SetTaskTextScrubber(c.taskTextScrubber())
	// The §5.2 redemption half of `/link`. Wired independently of the shim:
	// the shim answers "may this speaker act", this answers "which account is
	// this speaker", and a deployment can reach the second before the first
	// has anything to resolve — which is in fact the ONLY order that works,
	// since nobody can be resolved until somebody has linked.
	if acc := c.accountsService(); acc != nil {
		bot.SetAccountLinker(acc)
	}
	// §5.2b: scrub a pasted link code out of any text about to reach a model,
	// and burn it. Wired unconditionally — the scrub half needs no store, and a
	// deployment without identity wiring must not be the one that forwards a
	// credential to an LLM.
	bot.SetLinkCodeExposureGuard(c.linkCodeExposureGuard())

	// Wire the scraper-block → Telegram notify hook (design 2026-07-19). Inert
	// unless enabled with at least one curated portal. Runs on a daemon-lifetime
	// context; a portal/cooldown change needs a restart (MVP). Requires the MCP
	// manager (the hook lives at Manager.Execute) and the bot as the sink.
	if bnCfg := c.Config.Scraper.BlockNotify; bnCfg.Enabled && len(bnCfg.Portals) > 0 && c.mcpManager != nil {
		cooldown, _ := time.ParseDuration(bnCfg.Cooldown) // 0 on empty/invalid → defaults to 6h
		bn := mcp.NewBlockNotifier(
			bnCfg.Portals, cooldown, bot,
			c.Logger.With().Str("component", "scraper-block-notify").Logger(),
		)
		bn.Start(context.Background())
		c.mcpManager.SetBlockNotifier(bn)
		c.Logger.Info().
			Int("portals", len(bnCfg.Portals)).
			Str("cooldown", cooldown.String()).
			Msg("scraper block-notify: enabled")
	}
	return nil
}

// initLogger initializes structured JSON logging using zerolog.
// telegramPollerBotID derives a stable identifier for the
// telegram_poller_state row from the bot token. We use a short
// prefix of the token rather than the full token so an operator
// inspecting the table doesn't see the secret in plaintext, and
// the prefix is still unique per BotFather identity (Telegram
// tokens encode the bot's numeric ID in the first segment). Empty
// token → empty botID → persistence disabled.
func telegramPollerBotID(token string) string {
	if token == "" {
		return ""
	}
	// Telegram tokens look like "12345:ABC...". The numeric
	// part before the colon is the bot's user ID — stable per
	// bot. If for any reason the token doesn't contain a colon,
	// fall back to a length-bounded hex prefix; never embed the
	// secret half.
	for i, r := range token {
		if r == ':' {
			return "tg:" + token[:i]
		}
		if i >= 16 {
			break
		}
	}
	if len(token) > 8 {
		return "tg:" + token[:8]
	}
	return "tg:" + token
}

func (c *Container) initLogger() {
	// Configure log level
	level := zerolog.InfoLevel
	switch c.Config.Logging.Level {
	case "debug":
		level = zerolog.DebugLevel
	case "warn":
		level = zerolog.WarnLevel
	case "error":
		level = zerolog.ErrorLevel
	}

	// Create logger with JSON output
	// The daemon-log ring's tap sits beside stdout from the first line
	// (live-task-observation design, Change 2026-10-08 C6).
	c.Logger = zerolog.New(c.rootLogWriter(os.Stdout)).With().
		Timestamp().
		Logger().
		Level(level)
}

// openDatabase is how initDatabase opens the backend: storage.Open, unless a
// test replaced it with WithDatabaseOpener.
func (c *Container) openDatabase() func(context.Context, config.DatabaseConfig) (*storage.Backend, error) {
	if c.databaseOpener != nil {
		return c.databaseOpener
	}
	return storage.Open
}

const (
	upgradeNoticeEvery = 15 * time.Second
	// upgradeStartExtension is the shipped unit's own TimeoutStartSec.
	upgradeStartExtension = 5 * time.Minute
)

// tellUpgrade logs a database upgrade and asks systemd for more time. Without
// that the unit's limit killed a longer upgrade, and the next start began the
// cut-off migration anew and was killed again (GitHub #1492).
func (c *Container) tellUpgrade(e persistence.UpgradeEvent) {
	line := c.Logger.Info()
	if e.Err != nil {
		line = c.Logger.Error().Err(e.Err)
	}
	line.Str("step", e.Step).Dur("elapsed", e.Elapsed).Msg("database upgrade " + e.Message)
	if err := sdNotify(fmt.Sprintf("EXTEND_TIMEOUT_USEC=%d", upgradeStartExtension.Microseconds())); err != nil {
		c.Logger.Warn().Err(err).Msg("could not ask systemd for more time to start")
	}
}

// initDatabase initializes the database connection.
func (c *Container) initDatabase() error {
	driver := c.Config.Database.Driver
	if driver == "" {
		driver = "postgres"
	}
	c.Logger.Info().
		Str("driver", driver).
		Str("host", c.Config.Database.Host).
		Int("port", c.Config.Database.Port).
		Str("database", c.Config.Database.Name).
		Msg("opening database backend")

	upgradeCtx := persistence.WithUpgradeObserver(context.Background(),
		persistence.UpgradeObserver{Every: upgradeNoticeEvery, Notify: c.tellUpgrade})
	backend, err := c.openDatabase()(upgradeCtx, c.Config.Database)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}

	// Run pending migrations. A failed migration stops boot, as SQLite's
	// eager migrate in storage.Open already did (GitHub #1146;
	// 07-state-and-persistence.md, amendment 2026-12-17): serving on a schema
	// the code does not match fails writes while reporting ready, and the
	// runner's refusal of a newer schema (#581 D1) is one of these errors.
	// The unit restarts the daemon, so a transient failure is retried.
	// A backend whose open already migrated (SQLite) is not migrated a second
	// time: that pass was a schema no-op, and 21 % of the unit-test package's
	// race profile (#418, storage-abstraction design, "The second SQLite
	// migrate at boot", 2026-10-17).
	if !backend.MigratedAtOpen {
		if err := backend.Migrate(upgradeCtx); err != nil {
			return fmt.Errorf("database migration failed: %w", err)
		}
	}

	// Verify connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if backend.PG != nil {
		if err := backend.PG.PingContext(ctx); err != nil {
			return fmt.Errorf("failed to ping database: %w", err)
		}
	}

	c.backend = backend
	c.DB = backend.DB
	if err := c.startSQLiteFlushLoop(ctx); err != nil {
		return err
	}

	// Initialize DB metrics if observability registry is available
	if registry := c.observabilityRegistry(); registry != nil {
		c.dbMetrics = persistence.NewDBMetrics(registry)
		// Start periodic stats collection in background
		go c.collectDBMetrics()
	}

	// Build the repository surface. The Postgres factory wraps the
	// shared DBTX with metrics; the SQLite backend already wired its
	// own repos in storage.openSQLite, so reuse those directly (no
	// metrics wrapping for sqlite — single-file embedded DB, pool
	// stats don't apply).
	if backend.Driver == "sqlite" {
		c.repos = backend.Repos
	} else {
		c.repos = storage.Build(c.instrumentedDB())
	}
	c.logAuditFailures()

	// EU AI Act Art 50(1). Built here rather than lazily at each channel
	// so there is exactly one instance and one place a wiring mistake
	// could happen. Every dispatcher.ChannelReceiver takes it.
	c.AIDisclosure = aidisclosure.New(c.Config.AIDisclosure, c.repos.ChannelDisclosure)

	return nil
}

// collectDBMetrics periodically records database connection pool metrics.
// This goroutine may be started during init before Run() sets collectorsCtx,
// so we re-read the context pointer on every iteration. A nil done channel
// in a select blocks forever, which is correct while the context is not yet set.
func (c *Container) collectDBMetrics() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		var done <-chan struct{}
		if ctx := c.collectorsCtx; ctx != nil {
			done = ctx.Done()
		}

		select {
		case <-ticker.C:
			if c.DB == nil || c.dbMetrics == nil {
				continue
			}
			c.dbMetrics.RecordPoolStats(c.Config.Database.Name, c.DB.Stats())
		case <-done:
			return
		}
	}
}

// applyMCPOAuthToken attaches a stored OAuth grant's access token, refreshing it first when it is
// near expiry.
//
// Three outcomes, and the difference is what an operator can act on:
//
//   - a usable token -> attached as a bearer, exactly like mode: static.
//   - no grant yet, or one needing re-consent -> the server is REGISTERED without a credential.
//     Its calls will 401 at the vendor, which is honest and recoverable by `vornikctl mcp
//     connect`; withholding the server instead would make its tools vanish from every agent's
//     catalog and read as a missing integration rather than a missing consent.
//   - a real failure (the store is unreachable) -> withheld, as for any other unresolvable auth.
//
// Note the asymmetry with mode: static, where an unresolvable secret WITHHOLDS the server. There
// the credential is config an operator can fix in place; here it is a human consent that must be
// given through a browser, and hiding the server would hide the thing they need to connect.
//
// It returns true for every outcome but an unresolvable server ref, which is
// also true: whether to dial is the caller's decision, read from
// cfg.NotDialledReason (set on no grant, auth design §14). The project pass
// withholds such a server, the daemon pass keeps it listed but not dialled,
// and the agent tools listing refuses it with errServerNotDialled.
func (c *Container) applyMCPOAuthToken(cfg *mcp.ServerConfig, projectID, scope string, consuming ...string) bool {
	conn := c.mcpConnector()
	if conn == nil {
		c.Logger.Warn().
			Str("server", cfg.Name).
			Str("scope", scope).
			Msg("MCP: auth mode oauth is configured but no token store is wired — this server will connect unauthenticated")
		return true
	}
	consumer := projectID
	if len(consuming) > 0 {
		consumer = consuming[0]
	}
	_, agentConsumer := agentns.FromID(consumer)
	refName := mcpOAuthRefName(consumer, cfg.Name)
	ref, ok := c.mcpServerRef(projectID, refName)
	if !ok {
		// Should not happen: the caller just read this server out of the same
		// config. Register unauthenticated rather than dropping it.
		c.Logger.Warn().Str("server", cfg.Name).Str("scope", scope).
			Msg("MCP: could not resolve the server for OAuth injection — connecting unauthenticated")
		return true
	}

	// LATE BINDING. The credential is NOT resolved here; a provider is
	// installed and consulted on every request instead.
	//
	// Resolving it here is what caused the 2026-08-25 P0. This function runs
	// only inside mcpDesiredServers — at boot, on config reload, on consent
	// and on the admin MCP refresh — so a
	// bearer written into cfg.AuthHeaders here is valid for the vendor's
	// access-token lifetime and dead for however long the daemon runs after
	// that, with nothing to notice. Measured on this deployment: an 8-hour
	// Atlassian token, 58h41m between two rewires, and ~51 hours during which
	// every call 401'd while `vornikctl mcp oauth-status` reported the grant
	// connected and healthy.
	//
	// See https://docs.vornik.io §3.1.
	cfg.AuthHeaderProvider = func(ctx context.Context) (map[string]string, error) {
		ctx, cancel := context.WithTimeout(ctx, mcpOAuthHTTPTimeout)
		defer cancel()
		var token string
		var err error
		if agentConsumer {
			token, err = conn.AccessToken(ctx, ref)
		} else {
			token, err = conn.CachedAccessToken(ctx, ref)
		}
		if err != nil {
			return nil, err
		}
		if token == "" {
			// Never consented. The server stays registered and calls
			// unauthenticated, so its tools remain visible and the operator
			// can see what needs connecting (auth design §8).
			return nil, nil
		}
		return map[string]string{"Authorization": "Bearer " + token}, nil
	}
	// The eviction half of the one-shot retry: a 401 means the vendor
	// disagrees with our stored expiry, and only the vendor is authoritative.
	cfg.AuthInvalidator = func(context.Context) {
		conn.InvalidateToken(ref.ProjectID, ref.ServerName)
	}

	// Probe ONCE at wiring time — not to bind the credential, but to say
	// something useful in the log about a server the operator is about to see
	// in the catalog. The outcome never withholds the server: a grant that
	// needs reconnect now may be reconnected in a minute, and the provider
	// will pick that up without another rewire.
	probeCtx, cancel := context.WithTimeout(context.Background(), mcpOAuthHTTPTimeout)
	defer cancel()
	probeToken := conn.CachedAccessToken
	if agentConsumer {
		probeToken = conn.AccessToken
	}
	switch token, err := probeToken(probeCtx, ref); {
	case errors.Is(err, mcpconnect.ErrNeedsReconnect):
		c.Logger.Warn().
			Str("server", cfg.Name).
			Str("scope", scope).
			Msg("MCP: the stored OAuth grant needs an operator reconnect — its tool calls will FAIL until it is reconnected (run: vornikctl mcp connect)")
	case err != nil:
		// Not fatal any more. The read may be a transient database blip, and
		// the provider re-reads on the next call; withholding the server here
		// would make its tools vanish from every agent's catalog for a
		// condition that may already have cleared.
		c.Logger.Error().Err(err).
			Str("server", cfg.Name).
			Str("scope", scope).
			Msg("MCP: could not read the OAuth grant at wiring time — the credential will be resolved per call")
	case token == "":
		// No grant, no dial (auth design §14, GitHub #91; supersedes §8
		// note 1 for this case). The server used to be dialled
		// unauthenticated: initialize 401'd and the client logged a WARN
		// that read as a broken credential, on every reconnect and
		// registry refresh. One WARN with the remedy, until the state
		// changes; a consent re-wires it (OnGranted).
		cfg.NotDialledReason = mcpconnect.NoGrantRemedy(projectID, refName)
		if c.noteNoGrantWarned(mcpNoGrantKey(projectID, *cfg)) {
			remedy := mcpconnect.ConnectCommand(projectID, refName)
			if strings.HasPrefix(remedy, "vornikctl ") {
				remedy = "run: " + remedy
			}
			c.Logger.Warn().
				Str("server", cfg.Name).
				Str("scope", scope).
				Msg("MCP: auth mode oauth is configured but no grant is stored for " + scope + "; not connecting it until one is (" + remedy + ")")
		}
	default:
		c.clearNoGrantWarned(mcpNoGrantKey(projectID, *cfg))
	}
	return true
}

// mcpOAuthRefName is the server name an oauth grant is stored under: an
// agent write entry signs in as its integration (plan P4.3b).
func mcpOAuthRefName(projectID, name string) string {
	if _, agent := agentns.FromID(projectID); agent {
		return agentns.IntegrationOf(name)
	}
	return name
}

// mcpNoGrantKey keys the WARN-once set: an explicit scope marker ("d" for a
// grant at daemon scope, owned by the daemon pass; "p" for a project's own,
// owned by the project pass; review 030f B2), the credential scope, the
// grant name and the URL (auth design §14 item 2; a re-pointed URL warns
// again). A project's name-only subscription to a daemon server resolves its
// grant at daemon scope, so it shares the daemon pass's "d" key and is pruned
// only by that pass.
func mcpNoGrantKey(credentialScope string, cfg mcp.ServerConfig) string {
	marker := "p"
	if credentialScope == "" {
		marker = "d"
	}
	return marker + "\x00" + credentialScope + "\x00" + mcpOAuthRefName(credentialScope, cfg.Name) + "\x00" + cfg.URL
}

// noteNoGrantWarned records key and reports whether it is new (so the WARN
// is due).
func (c *Container) noteNoGrantWarned(key string) bool {
	c.mcpNoGrantMu.Lock()
	defer c.mcpNoGrantMu.Unlock()
	if c.mcpNoGrantWarned[key] {
		return false
	}
	if c.mcpNoGrantWarned == nil {
		c.mcpNoGrantWarned = map[string]bool{}
	}
	c.mcpNoGrantWarned[key] = true
	return true
}

func (c *Container) clearNoGrantWarned(key string) {
	c.mcpNoGrantMu.Lock()
	defer c.mcpNoGrantMu.Unlock()
	delete(c.mcpNoGrantWarned, key)
}

// pruneNoGrantWarned drops the keys a wiring pass owns and no longer saw:
// the project pass owns project-scoped keys, the daemon pass daemon-scoped
// ones (review 5fe0 F5), so a server removed and added back warns again.
func (c *Container) pruneNoGrantWarned(projectScoped bool, seen map[string]bool) {
	c.mcpNoGrantMu.Lock()
	defer c.mcpNoGrantMu.Unlock()
	own := "d\x00"
	if projectScoped {
		own = "p\x00"
	}
	for k := range c.mcpNoGrantWarned {
		if !strings.HasPrefix(k, own) || seen[k] {
			continue
		}
		delete(c.mcpNoGrantWarned, k)
	}
}

// mcpNoGrant is the doctor's source (auth design §14 F3): current state
// only, from the project pass's withheld list and the registry's
// not-dialled servers, never the WARN-once set.
func (c *Container) mcpNoGrant() []mcpconnect.NoGrant {
	c.mcpWithheldMu.Lock()
	out := append([]mcpconnect.NoGrant(nil), c.mcpNoGrantProject...)
	c.mcpWithheldMu.Unlock()
	if c.mcpRegistry != nil {
		for _, name := range c.mcpRegistry.NotDialled() {
			out = append(out, mcpconnect.NoGrant{Server: name})
		}
	}
	return out
}

// roleToolCeiling resolves the ceiling (the role's allowedTools and the
// project's, GitHub #1275) for a task, for the
// grant_step_tools provider to validate a grant against.
//
// Returns the zero ceiling at every resolution gap, which the provider treats as "unrestricted" —
// the same fail-open rule the advertise filter and the invoke gate use. A grant
// against a zero ceiling can still only narrow, so the invariant holds.
func (c *Container) roleToolCeiling(ctx context.Context, taskID string) (string, agenttools.Allowlist) {
	none := agenttools.Allowlist{}
	if c == nil || c.repos == nil || c.repos.Executions == nil || c.Registry == nil {
		return "", none
	}
	exec, err := c.repos.Executions.GetByTaskID(ctx, taskID)
	if err != nil || exec == nil || exec.CurrentStepID == nil || *exec.CurrentStepID == "" {
		return "", none
	}
	// The execution's own workflow, the default only when it records none:
	// the tool gate's rule, shared (api.ExecutionStepRole). Resolving through
	// the default judged a non-default workflow's grant against another role
	// (GitHub #551).
	defaultID := ""
	if _, wf, err := c.Registry.GetProjectWithWorkflow(exec.ProjectID); err == nil && wf != nil {
		defaultID = wf.ID
	}
	role := api.ExecutionStepRole(c.Registry, exec, defaultID)
	if role == "" {
		return "", none
	}
	project, swarm, err := c.Registry.GetProjectWithSwarm(exec.ProjectID)
	if err != nil || swarm == nil {
		return "", none
	}
	for i := range swarm.Roles {
		if swarm.Roles[i].Name == role {
			return role, project.ToolAllowlist(swarm.Roles[i])
		}
	}
	return "", none
}

// chatAuthShim builds the §5.3 compatibility shim, with the operator's
// identity.channel_compat, once: every channel gets the same instance, so the
// WARN dedup and the legacy-grant counter are shared. It is built also without
// an identity store; the allowlists then decide alone, and strict admits nobody.
//
// Built under a sync.Once: initTelegram and the Slack loop in initHTTPServer
// both call this, and a bare nil-check-then-assign is a latent race the day
// either moves into a goroutine (review-20260914-3c36, minor).
//
// The metrics holder is deliberately created DETACHED. The served registry
// does not exist during subsystem init, and passing nil to a metrics
// constructor that falls back to DefaultRegisterer is the 2026-06-06
// invisible-metric trap. initHTTPServer's pass-2 block attaches it to the
// registry /metrics actually serves; grants counted before then are drained
// into the counter, not lost.
func (c *Container) chatAuthShim() *chatauth.Shim {
	c.chatShimOnce.Do(func() {
		var identities chatauth.Resolver
		if c.repos != nil && c.repos.Identity != nil {
			identities = authz.NewService(c.repos.Identity)
		}
		c.chatAuthMetrics = chatauth.NewMetrics(nil)
		c.chatShim = chatauth.New(
			identities,
			c.chatAuthMetrics,
			c.Logger.With().Str("component", "chat-auth").Logger(),
		)
		c.chatShim.SetStrict(func() bool { return !c.liveConfig().Identity.LegacyCompat() })
	})
	return c.chatShim
}

// mcpWithheldServers is the doctor's list: the project servers the last
// project pass refused, as "project/server: reason".
func (c *Container) mcpWithheldServers() []string {
	c.mcpWithheldMu.Lock()
	defer c.mcpWithheldMu.Unlock()
	out := make([]string, 0, len(c.mcpRefusedProject))
	for _, r := range c.mcpRefusedProject {
		out = append(out, r.Scope+"/"+r.Server+": "+r.Reason)
	}
	return out
}

// mcpRefusals is the hub's list (GitHub #625 item 5): the daemon pass's
// refusals, then the project pass's.
func (c *Container) mcpRefusals() []mcp.Refusal {
	c.mcpWithheldMu.Lock()
	defer c.mcpWithheldMu.Unlock()
	out := append([]mcp.Refusal(nil), c.mcpRefusedDaemon...)
	return append(out, c.mcpRefusedProject...)
}

// scraperEntryForDoctor is the daemon-wide scraper entry for the doctor's
// scraper_token (GitHub #1711), or nil. A refused entry sends nothing: its
// secret is not set.
func (c *Container) scraperEntryForDoctor() *api.ScraperEntry {
	for _, s := range c.daemonMCPServers() {
		if s.Name != "scraper" {
			continue
		}
		entry := &api.ScraperEntry{URL: s.URL}
		for _, r := range c.mcpRefusals() {
			if r.Scope == "" && r.Server == s.Name {
				return entry
			}
		}
		if inj, err := mcpauth.Resolve(s.Auth, s.Transport, c.secretSource(), mcpauth.Grants{Unrestricted: true}); err == nil {
			entry.AuthHeaders = inj.Headers
		}
		return entry
	}
	return nil
}

// maxRefusalReason caps a refusal's text on the hub; the journal keeps it whole.
const maxRefusalReason = 300

// refusalReason is the text a refusal shows. mcpauth's errors name fields and
// secret names, never a value (they are logged at ERROR for the same reason).
func refusalReason(err error) string {
	s := err.Error()
	if len(s) > maxRefusalReason {
		s = strings.ToValidUTF8(s[:maxRefusalReason], "") + "…"
	}
	return s
}

// sortRefusals orders refusals by scope, then server.
func sortRefusals(rs []mcp.Refusal) {
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].Scope != rs[j].Scope {
			return rs[i].Scope < rs[j].Scope
		}
		return rs[i].Server < rs[j].Server
	})
}
