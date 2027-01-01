package service

import (
	"context"
	"errors"
	"net/http"
	"time"

	"vornik.io/vornik/internal/agenttokens"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/mcpconnect"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secretstore"
)

// MCP OAuth wiring (mcp-server-authentication-design.md steps 3-5). Owns the single Connector
// the UI callback, the CLI and the injection path all share — one instance because the in-flight
// authorization attempts (state → PKCE verifier) live in it, so a second instance would reject
// the callback for a consent the first one started.

// mcpOAuthHTTPTimeout bounds discovery and token requests. Generous relative to a token
// endpoint's normal latency, tight enough that a hung vendor cannot hold an operator's browser
// (or a task's tool call) indefinitely.
const mcpOAuthHTTPTimeout = 30 * time.Second

// mcpConnector returns the shared Connector, or nil when the deployment has no token store (no
// database wired at all).
//
// The connector is built even when public_base_url is unset: the precondition then fails at
// Begin with an actionable error, which is better than a missing route that fails AFTER the
// operator has consented at the vendor (§7.1).
func (c *Container) mcpConnector() *mcpconnect.Connector {
	c.mcpOAuthOnce.Do(func() {
		if c.repos == nil || c.repos.MCPOAuthTokens == nil {
			return
		}
		var audit mcpconnect.AuditSink
		if c.repos.AdminAudit != nil {
			audit = c.repos.AdminAudit
		}
		oauthFallback, oauthPerServer := c.mcpOAuthClients()
		c.mcpOAuth = &mcpconnect.Connector{
			// An agent project's tokens are sealed into their row with the
			// namespace key (agent-administered Vornik plan P4.4); operator
			// projects' rows pass through unchanged.
			Tokens:         c.agentSealedTokens(),
			PublishAccount: c.publishOAuthAccount,
			// Operator secrets resolve from the process environment (where the
			// daemon's secrets dir lands at boot and projectdoctor writes);
			// agent secrets (secret://<ns>/<NAME>) from the namespaced store
			// (agent-administered Vornik design §8.1). secretSource asks the
			// container per lookup, so a store created after boot is seen.
			Secrets: c.secretSource(),
			Audit:   audit,
			HTTP:    oauthFallback,
			// Read LIVE rather than captured: the connector is built once at
			// boot, and setting public_base_url then reloading config must be
			// enough — an operator should not have to restart the daemon to
			// make Connect work. OAuth 2.1 needs an origin the vendor can
			// redirect to.
			//
			// This went through c.Config.Server.PublicBaseURL until 2026-08-05,
			// which is NOT live — c.Config is never swapped on reload — so the
			// intent above was defeated and Connect kept using the boot-time
			// origin. c.publicOrigin reads the value a reload published, and
			// honours the auth.external_base_url fallback the narrower field
			// skipped.
			BaseURL:  c.publicOrigin,
			Resolver: c.mcpServerRef,
			// Storing a grant is not the same as USING one. The access token is
			// injected when an MCP client is wired, so without this a completed
			// consent changed nothing until the operator separately reloaded:
			// the callback page said "Connected" while the tool surface kept
			// sending unauthenticated requests and the badge kept saying
			// authentication was required.
			OnGranted: c.onMCPGrantChanged,
			// An agent project's server names its authorization server in
			// its own metadata: those calls go through the SSRF guard (P4.4).
			HTTPFor: oauthPerServer,
			// GitHub #566 (§16): a managed instance with a router routes
			// every sign-in through it.
			Router: c.oauthRouter,
			Logger: c.Logger.With().Str("component", "mcp-oauth").Logger(),
		}
		// §7.2a boot sweep: a redirect URI that changed while the daemon was down
		// leaves stored DCR clients registered at the vendor under a callback this
		// deployment no longer serves. Drop them once, here, so the operator sees
		// "needs reconnect" on the tab instead of a vendor rejection mid-consent.
		//
		// Best-effort by construction: RedirectURI() errors when public_base_url is
		// unset or not https, and in that state there is nothing to compare against —
		// flagging every grant on a misconfiguration would be worse than waiting for
		// the next connect, which refuses with an actionable error anyway.
		ctx, cancel := context.WithTimeout(context.Background(), mcpOAuthHTTPTimeout)
		defer cancel()
		switch n, err := c.mcpOAuth.InvalidateStaleClients(ctx); {
		case err != nil:
			c.Logger.Debug().Err(err).
				Msg("MCP OAuth: skipped the stale-redirect-URI sweep (no usable public_base_url yet)")
		case n > 0:
			c.Logger.Warn().Int("grants", n).
				Msg("MCP OAuth: server.public_base_url changed — dropped stored client registrations; affected grants need reconnect")
		}
	})
	return c.mcpOAuth
}

// agentSealedTokens wraps the token repository so agent projects' tokens
// are sealed. A token write creates the store's key on first use; a read
// never does.
func (c *Container) agentSealedTokens() *agenttokens.Repo {
	return &agenttokens.Repo{
		MCPOAuthTokenRepository: c.repos.MCPOAuthTokens,
		ForWrite: func() (agenttokens.Sealer, error) {
			st, err := c.secretStoreForWrite()
			if err != nil {
				return nil, err
			}
			return st, nil
		},
		ForRead: func() (agenttokens.Sealer, error) {
			src := c.currentSecretSource()
			if src.Store == nil {
				if src.KeyErr != nil {
					return nil, src.KeyErr
				}
				return nil, errors.New("no sealed credential can be read: the secret store key (store.key) does not exist yet")
			}
			return src.Store, nil
		},
	}
}

// signInsOpened counts the stored MCP sign-ins that hold a sealed token, and
// how many of them key opens (GitHub #1507, the doctor's secret_store_key). A
// nil key opens none.
func (c *Container) signInsOpened(ctx context.Context, key []byte) (total, opened int, err error) {
	rows, err := c.repos.MCPOAuthTokens.ListAll(ctx)
	if err != nil {
		return 0, 0, err
	}
	tokens := agenttokens.Repo{
		MCPOAuthTokenRepository: c.repos.MCPOAuthTokens,
		ForRead:                 func() (agenttokens.Sealer, error) { return secretstore.New(c.repos.AgentSecrets, key) },
	}
	for _, r := range rows {
		if !isSealed(r.AccessToken) && !isSealed(r.RefreshToken) {
			continue
		}
		total++
		if _, err := tokens.Get(ctx, r.ProjectID, r.ServerName, r.OwnerUserID); err == nil {
			opened++
		} else if !errors.Is(err, agenttokens.ErrUnreadable) {
			return 0, 0, err
		}
	}
	return total, opened, nil
}

// mcpServerRef resolves the (project, server) pair an operator named into the ServerRef the
// connector needs: the server's URL, its auth block, and the project's secret grants.
//
// projectID "" means the daemon-scope catalog (config.yaml's mcp.servers). A project entry that
// carries no transport of its own inherits the daemon server's connection details, exactly as
// mcpDesiredServers does at wiring time — otherwise `vornikctl mcp connect` would report "no such
// server" for the name-only subscription shape the project form emits.
// onMCPGrantChanged re-wires the MCP subsystems after a grant is stored or
// revoked, so a consent takes effect without a reload.
//
// Runs ASYNCHRONOUSLY, and that is the whole design constraint. It executes on
// the operator's OAuth callback request, and initMCP re-dials every configured
// server under a 35s budget — doing that inline would leave the browser hanging
// on the page that is supposed to say "Connected". Fired in the background, it
// completes in the seconds the operator spends reading that page and navigating
// back to the MCP tab.
//
// Reuses exactly the paths a config reload uses (initMCP for the tool-serving
// manager, refreshMCPRegistry for the discovery catalog) rather than inventing a
// narrower single-server reconcile: those two are already the tested seam, and a
// second partial path is how the two surfaces drift apart again.
func (c *Container) onMCPGrantChanged(projectID, serverName string) {
	log := c.Logger.With().
		Str("component", "mcp-oauth").
		Str("project", projectID).
		Str("server", serverName).
		Logger()
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Error().Interface("panic", rec).
					Msg("mcp oauth: re-wire after grant change panicked")
			}
		}()
		c.initMCP()
		c.refreshMCPRegistry()
		log.Info().Msg("mcp oauth: re-wired after grant change — no reload needed")
	}()
}

func (c *Container) mcpServerRef(projectID, serverName string) (mcpconnect.ServerRef, bool) {
	// LIVE catalog, not c.Config: a server added by a config reload must be
	// resolvable by `vornikctl mcp connect`, which is the whole point of
	// adding it. c.Config is pinned to boot.
	daemonServers := indexMCPServersByName(c.daemonMCPServers())

	if projectID == "" {
		s, ok := daemonServers[serverName]
		if !ok {
			return mcpconnect.ServerRef{}, false
		}
		return mcpconnect.ServerRef{ServerName: s.Name, URL: s.URL, Auth: s.Auth, FromDaemonConfig: true}, true
	}

	var proj *registry.Project
	if c.Registry != nil {
		for _, p := range c.Registry.ListProjects() {
			if p.ID == projectID {
				proj = p
				break
			}
		}
	}
	if proj == nil {
		return mcpconnect.ServerRef{}, false
	}
	for _, s := range proj.MCP.Servers {
		if s.Name != serverName {
			continue
		}
		ref := mcpconnect.ServerRef{
			ProjectID:      proj.ID,
			ServerName:     s.Name,
			URL:            s.URL,
			Auth:           s.Auth,
			GrantedSecrets: proj.Permissions.Secrets,
		}
		if s.Transport == "" {
			if daemon, ok := daemonServers[s.Name]; ok {
				ref.URL = daemon.URL
				ref.FromDaemonConfig = true // URL provenance, whatever the credential's scope (#566 E3)
				// The project's own auth block wins when it has one; the
				// ambiguous both-sides case is refused at wiring time
				// (mcpDesiredServers), not silently resolved here.
				if s.Auth.IsZero() {
					ref.Auth = daemon.Auth
					if !daemon.Auth.IsZero() {
						// Inheriting the credential means resolving it at the
						// scope it is STORED at, and the ref's ProjectID is
						// half that storage key. This must agree with
						// mcpCredentialScope in mcpDesiredServers, because the
						// two together decide whether a consent an operator
						// gives is the one the wiring later reads.
						//
						// Without it `mcp connect -p <proj> <server>` writes a
						// project-scope grant that the wiring — resolving at
						// daemon scope — never looks at: the operator completes
						// consent, is told it succeeded, and the server still
						// has no tools. Same shape as the 2026-08-05 bug this
						// rule was written for, one surface over.
						ref.ProjectID = mcpCredentialScope(proj.ID, true)
						ref.InheritedFrom = proj.ID
					}
				}
			}
		}
		return ref, true
	}
	// A project API that signs in with OAuth 2.0 (GitHub #963, agent-
	// administered design part 6, §6.14 item 6). An API and a server never
	// share a name in one project, so the token store's key stays unique.
	for _, a := range proj.APIs {
		if a.Name == serverName && a.Auth.OAuth != nil {
			return mcpconnect.ServerRef{ProjectID: proj.ID, ServerName: a.Name, URL: a.BaseURL,
				Auth: apiOAuthAuth(*a.Auth.OAuth), GrantedSecrets: proj.Permissions.Secrets}, true
		}
	}
	return mcpconnect.ServerRef{}, false
}

// apiOAuthAuth is an API's OAuth block as the connector's configuration.
// OmitResource is always set from the API's own send_resource, so an API
// never takes the MCP default of sending it (review 585f F5).
func apiOAuthAuth(o registry.ProjectAPIOAuth) mcpauth.Auth {
	return mcpauth.Auth{Mode: "oauth", Scopes: append([]string(nil), o.Scopes...), ClientID: o.ClientID,
		ClientSecretFrom: o.ClientSecretFrom, AuthorizationEndpoint: o.AuthorizationEndpoint, TokenEndpoint: o.TokenEndpoint,
		OmitResource: !o.SendResource, AuthorizeParams: o.AuthorizeParams, TokenParams: o.TokenParams,
		TokenResponsePath: o.TokenResponsePath}
}

// mcpOAuthClients returns the connector's HTTP clients: the fallback, and the
// per-server function it consults first. Both dial through the shared guard
// (GitHub #494, integrations-hub-design "Amendment 2026-10-21 (#494)"): the
// server's own metadata names the authorization, token and registration
// endpoints, so a plain client let a public MCP server point the daemon's
// code exchange at a private address. An operator project's server may use
// the operator's integrations.allowed_hosts and its own loopback URL host; an
// agent project's server only its own loopback URL host (agentOAuthHTTP).
//
// GitHub #566 (M7 E3): a ref whose URL came from config.yaml
// (FromDaemonConfig) is checked first, ahead of the agent branch: in managed
// hosting it gets ImageServerClient, the only client that may reach an
// image-declared loopback server, and is otherwise the customer guard. So the
// three choices are: an image-server-aware client for a config.yaml URL in
// managed hosting, the agent client for an agent project's own server, and
// the customer client for everything else.
func (c *Container) mcpOAuthClients() (*http.Client, func(ref mcpconnect.ServerRef) *http.Client) {
	var allowed []string
	if c.Config != nil {
		allowed = c.Config.Integrations.AllowedHosts
	}
	// GitHub #560 (M1c D5): both through CustomerURLClient, so managed
	// hosting refuses loopback and cross-host redirects; self-hosted they are
	// the guards they were (LoopbackURLGuard("", allowed) is AllowedHosts only).
	fallback := dialguard.CustomerURLClient("", allowed, mcpOAuthHTTPTimeout)
	managed := c.Config != nil && c.Config.Hosting.Managed()
	perServer := func(ref mcpconnect.ServerRef) *http.Client {
		if managed && ref.FromDaemonConfig {
			return dialguard.ImageServerClient(ref.URL, mcpOAuthHTTPTimeout)
		}
		if h := c.agentOAuthHTTP(ref.ProjectID, ref.URL); h != nil {
			return h
		}
		return dialguard.CustomerURLClient(ref.URL, allowed, mcpOAuthHTTPTimeout)
	}
	return fallback, perServer
}

// oauthRouter is the EaseIT OAuth router of a managed instance (GitHub #566,
// mcp-server-authentication-design.md §16 R1, R2): its redirect URI and the
// instance id, or empty when none is configured. Validate has checked both.
func (c *Container) oauthRouter() (redirectURI, instanceID string) {
	if c.Config == nil || !c.Config.Hosting.Managed() {
		return "", ""
	}
	return c.Config.Hosting.OAuthRedirectURI, c.Config.Hosting.InstanceID
}
