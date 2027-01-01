// Package mcpconnect orchestrates the OAuth consent flow for MCP servers: it holds the
// in-flight authorization attempts, drives internal/mcpauth's discovery + registration + token
// exchange, persists the resulting grant, and records who consented to what.
//
// Separate from internal/mcpauth because that package is a LEAF by design — it must not depend
// on persistence or the registry, so the layer that knows about repositories, config trees and
// secrets lives here. mcpauth is the protocol; this is the wiring.
//
// Design: https://docs.vornik.io steps 3-5.
package mcpconnect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/agenttokens"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/persistence"
)

// CallbackPath is the single redirect URI path for this deployment.
//
// `/auth/<purpose>/callback` is the standard for a surface a human's BROWSER reaches, matching the
// existing `/auth/<provider>/callback` login flow; `/api/v1/…` is for surfaces another MACHINE
// reaches (see the callback-and-webhook-surfaces design). It is deliberately NOT under `/ui`: a
// redirect target is not a page in the console's information architecture, and it is not inside the
// control-plane hub either, because an operator who hand-edits mcp.servers needs a browser callback
// whether or not they ever open the hub (MCP auth design §7.2a).
//
// Registered as an EXACT pattern on the root mux, so it carries session authentication while the
// `/auth/` prefix that serves login stays public — `http.ServeMux` resolves the longest matching
// pattern, and neither registration depends on the other existing.
const CallbackPath = "/auth/mcp/callback"

// pendingTTL bounds how long an unfinished authorization stays resumable. Authorization codes
// live seconds to minutes, so anything older is a dead attempt whose state must not be
// replayable.
const pendingTTL = 10 * time.Minute

var (
	// ErrNoPublicBaseURL reports the §7.1 precondition: OAuth 2.1 requires a localhost or
	// HTTPS redirect URI, and Vornik commonly runs on a LAN address behind a tunnel, so the
	// callback must be an absolute HTTPS URL the vendor can reach.
	ErrNoPublicBaseURL = errors.New("server.public_base_url must be set to an https:// origin before an MCP server can be connected")

	// ErrUnknownState reports a callback whose state does not match a pending authorization:
	// an expired attempt, a daemon restart mid-flow, or a forged callback.
	ErrUnknownState = errors.New("no pending MCP authorization matches this callback")

	// ErrNotOAuth reports that the named server's auth block is not mode: oauth, so there is
	// nothing to consent to.
	ErrNotOAuth = errors.New("server is not configured with auth mode: oauth")
	// ErrNoRouterProvider refuses a flow on an instance with the EaseIT OAuth
	// router for a server that names no router provider: the router forwards
	// no code for a flow it did not start (design §16.5 C1).
	ErrNoRouterProvider = errors.New("this connector names no router provider; a managed instance's sign-ins go through the router (auth.router_provider)")
	// ErrRouterNeedsClient refuses a dynamically registered client on such an
	// instance: the router's allowlist admits EaseIT's client id only.
	ErrRouterNeedsClient = errors.New("a managed instance's sign-ins use the configured EaseIT client (auth.client_id); a dynamically registered client is refused by the router")
	// ErrRouterNeedsIssuer refuses a routed manual-endpoint server without
	// auth.issuer: the daemon would have no issuer to check iss against.
	ErrRouterNeedsIssuer = errors.New("a managed instance's manual-endpoint connector states its authorization server's issuer (auth.issuer), so the response's iss can be checked")
	// ErrRouterPublicClientOffered refuses a routed server configured with a
	// client secret for a provider that accepts public clients: the operator's
	// decision (2026-10-29, design §16.5 C4) is a public PKCE client wherever
	// one is offered, since one secret on every instance is an all-customer
	// secret.
	ErrRouterPublicClientOffered = errors.New("this provider accepts public clients, and a managed instance uses a public PKCE client wherever one is offered; drop auth.client_secret_from")
	// ErrScopeWidened is a grant wider than requested (design §16.5 C3).
	ErrScopeWidened = errors.New("the authorization server granted scopes that were not requested")
)

// SecretSource resolves a secret:// name to its value — satisfied by mcpauth.EnvSecretSource.
type SecretSource interface {
	Get(name string) (string, bool)
}

// AuditSink records the consent grant. Narrowed to the one method used so tests need no
// repository.
type AuditSink interface {
	Insert(ctx context.Context, entry *persistence.AdminAuditEntry) error
}

// Connector drives consent for one daemon.
type Connector struct {
	// PublishAccount atomically publishes supported account transitions; false uses operator behavior.
	PublishAccount func(context.Context, *persistence.MCPOAuthToken, string, bool) (bool, error)

	// Tokens persists grants. Required.
	Tokens persistence.MCPOAuthTokenRepository
	// Secrets resolves auth.client_secret_from. Required for confidential clients.
	Secrets SecretSource
	// Audit records who consented to what. Optional — a nil sink degrades to a log line
	// rather than blocking a consent the operator is standing in front of.
	Audit AuditSink
	// HTTP is the client used for discovery and token requests. Nil = http.DefaultClient.
	HTTP *http.Client
	// BaseURL returns server.public_base_url. A FUNCTION, not a captured string:
	// this connector is built once at boot, and an operator who sets
	// public_base_url and reloads config must not have to restart the daemon to
	// make Connect work — nor have the callback keep pointing at a stale origin
	// after the value changes. Empty (or nil) fails the §7.1 precondition up front.
	BaseURL func() string
	// Resolver maps a (project, server) pair to its configuration. Injected by the wiring
	// layer, which owns the registry and the daemon catalog — keeping it a function means
	// this package needs no registry dependency and stays testable with a literal.
	Resolver ServerResolver
	// OnGranted is called after a grant is stored, with the project and server
	// it was stored for. Optional; nil is a no-op.
	//
	// It exists because storing the token is not the same as USING it. The
	// access token is injected into an MCP client's headers when that client is
	// wired, which happens at boot and on config reload — so before this hook,
	// a completed consent changed nothing until the operator separately
	// reloaded or restarted. The callback page said "Connected" while the tool
	// surface kept sending unauthenticated requests and the control-plane badge
	// kept reporting that authentication was required. Reported 2026-08-05
	// against the atlassian server: consent at 22:21:26 did nothing, and a
	// manual `vornikctl config reload` at 22:24:32 is what actually connected
	// it.
	//
	// The implementation is expected to re-wire and re-probe. It must not
	// block: this runs on the operator's callback request, and re-dialling
	// every MCP server can take tens of seconds.
	OnGranted func(projectID, serverName string)
	// HTTPFor, when set and returning non-nil, is the client for a server's
	// discovery, registration, exchange and refresh calls instead of HTTP.
	// An agent project's server chooses its authorization server through its
	// own metadata, so those calls go through the SSRF guard
	// (agent-administered Vornik plan P4.4). It takes the ref, so the
	// container can choose by the URL's origin (GitHub #566, M7 E3).
	HTTPFor func(ref ServerRef) *http.Client
	// Router, when set and returning a redirect URI, routes every sign-in
	// through the EaseIT OAuth router (GitHub #566,
	// mcp-server-authentication-design.md §16): the redirect URI is the
	// router's, and the state names the instance.
	Router func() (redirectURI, instanceID string)
	Logger zerolog.Logger

	mu      sync.Mutex
	pending map[string]*pendingAuth

	// tokenCache is the read-through credential cache described in cache.go.
	// Zero value is usable, so the wiring layer keeps building Connector as a
	// struct literal.
	tokenCache tokenCacheMap
}

// pendingAuth is one in-flight authorization attempt, keyed by its state parameter.
//
// In-memory rather than persisted, deliberately: the window is minutes, the operator is standing
// in front of the browser, and a restart mid-consent is recoverable by clicking Connect again.
// Persisting it would put a PKCE verifier — a short-lived secret — in the database for no gain.
type pendingAuth struct {
	// Routed is a flow started through the EaseIT OAuth router (a managed
	// instance): its scope is confined by the router, so a widened grant is
	// refused (design §16.5 C3).
	Routed      bool
	ProjectID   string
	ServerName  string
	Metadata    mcpauth.Metadata
	Creds       mcpauth.ClientCredentials
	PKCE        mcpauth.PKCE
	Scopes      []string
	RedirectURI string
	ConnectedBy string
	CreatedAt   time.Time
	// Origin and FlowBinding are BeginOptions' (plan P4.4); HTTP is the
	// client the attempt started with.
	Origin      string
	FlowBinding string
	HTTP        *http.Client
}

// BeginOptions mark an attempt started somewhere other than the operator's
// session. Origin is opaque to the connector ("" = operator); FlowBinding is
// the sha256 (hex) of the flow cookie the callback must present.
type BeginOptions struct {
	Origin      string
	FlowBinding string
}

// Peek reports a pending attempt's origin and flow binding WITHOUT consuming
// it, so the callback can choose the operator or the device branch. It is
// not a replay defence: Complete consumes the state, and the vendor's code
// is single-use.
func (c *Connector) Peek(state string) (origin, binding string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reapExpiredLocked()
	p := c.pending[state]
	if p == nil {
		return "", "", false
	}
	return p.Origin, p.FlowBinding, true
}

// httpFor returns the client for a server's OAuth calls.
func (c *Connector) httpFor(ref ServerRef) *http.Client {
	if c.HTTPFor != nil {
		if h := c.HTTPFor(ref); h != nil {
			return h
		}
	}
	return c.HTTP
}

// ServerRef identifies the server being connected and carries its auth block.
type ServerRef struct {
	// ProjectID is "" for a daemon-scope server.
	ProjectID  string
	ServerName string
	URL        string
	Auth       mcpauth.Auth
	// GrantedSecrets is the project's permissions.secrets allowlist. Ignored for
	// daemon-scope servers, which have no project allowlist (design §9).
	GrantedSecrets []string
	// InheritedFrom names the project whose request produced a ref that was
	// REDIRECTED to daemon scope — a name-only subscriber inheriting the daemon
	// server's credential (design §9). ProjectID is "" in that case, because
	// that is where the one shared grant lives; this field keeps the asking
	// project reportable, so a surface can say "connected for project X via the
	// daemon-scope grant" instead of having to choose between two half-truths.
	//
	// Empty for a project that owns its credential and for a direct
	// daemon-scope lookup. Never part of a storage key.
	InheritedFrom string
	// FromDaemonConfig records URL provenance only: true exactly when URL
	// was taken from config.yaml (a daemon-level server, or a name-only
	// subscription that inherited the daemon entry's URL), whatever scope
	// the credential resolves at (GitHub #566, M7 E3). False, the default,
	// is the customer-guarded side.
	FromDaemonConfig bool
}

// ServerResolver resolves a (project, server) pair to its configuration. projectID "" means the
// daemon-scope catalog.
type ServerResolver func(projectID, serverName string) (ServerRef, bool)

// ResolveServer looks up a configured server. Returns false when the name is unknown in that
// scope, or when no resolver was wired.
func (c *Connector) ResolveServer(projectID, serverName string) (ServerRef, bool) {
	if c.Resolver == nil {
		return ServerRef{}, false
	}
	return c.Resolver(projectID, serverName)
}

// Grant returns the stored grant for a pair, or nil when there is none. Exposed for the status
// endpoint and the control-plane row: it carries the token, so callers must never render it.
//
// "No grant" is an ordinary answer at this layer — the status endpoint asks about servers the
// operator has never connected — so the repository's ErrNotFound is translated to a nil grant
// here rather than propagated. The repository keeps the strict contract; this accessor states
// the looser one it has always advertised.
func (c *Connector) Grant(ctx context.Context, projectID, serverName string) (*persistence.MCPOAuthToken, error) {
	tok, err := c.Tokens.Get(ctx, projectID, serverName, "")
	if errors.Is(err, persistence.ErrNotFound) {
		return nil, nil
	}
	return tok, err
}

// BeginResult is what the operator needs in order to consent.
type BeginResult struct {
	// AuthorizationURL is opened in a browser.
	AuthorizationURL string
	// Resource and Scopes are what the CLI DISPLAYS before the operator consents, so they
	// see the ask; after the callback it compares the recorded grant against them (§7.2a,
	// review round-2 N1 — the CLI is a verifier, not a success light).
	Resource string
	Scopes   []string
	// DroppedScopes are scopes the vendor advertises that this request
	// deliberately did NOT ask for, because a daemon-scope server may not
	// inherit write access implicitly (§12.2). Empty on every other path.
	//
	// It exists because the rule was invisible. The CLI prints the FINAL scope
	// list, so a downgraded ask looked exactly like a vendor that offers only
	// reads — an operator connected Atlassian on 2026-08-22, received a
	// read-only grant, and concluded the vendor had no createJiraIssue when in
	// fact we had declined to ask for it. A withheld capability has to say so.
	DroppedScopes []string
	State         string
}

// ScopesDowngraded reports whether this request asked for less than the vendor
// advertises because of the daemon-scope rule.
func (r BeginResult) ScopesDowngraded() bool { return len(r.DroppedScopes) > 0 }

// DroppedScopeNotice is the operator-facing explanation for a downgraded ask,
// or "" when nothing was withheld.
//
// It names both remedies deliberately. Telling someone that two scopes were
// withheld, without telling them the two ways to get them, converts a silent
// failure into a visible dead end — which is barely an improvement.
func DroppedScopeNotice(server string, dropped []string) string {
	if len(dropped) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"NOTE: %d scope(s) the server advertises were NOT requested: %s.\n"+
			"      A daemon-scope grant is reachable from EVERY project, so write scopes\n"+
			"      are never inherited from the vendor's default list. To grant them:\n"+
			"        - name them in auth.scopes for %q in config.yaml (all projects), or\n"+
			"        - connect this server for one project: --project <id>  (confined)\n",
		len(dropped), strings.Join(dropped, ", "), server)
}

// RedirectURI is the single redirect URI for this deployment.
func (c *Connector) RedirectURI() (string, error) {
	if uri, _ := c.router(); uri != "" {
		// §16 R2: one URI for every flow of the instance; config validation
		// already required it to be https under the instance's parent domain.
		return uri, nil
	}
	raw := ""
	if c.BaseURL != nil {
		raw = c.BaseURL()
	}
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return "", ErrNoPublicBaseURL
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: %q does not parse as a URL", ErrNoPublicBaseURL, base)
	}
	// OAuth 2.1 requires https, with loopback the only exception. Fail BEFORE the
	// operator is sent to the vendor's consent screen: failing after consent wastes
	// their time and strands an authorization code (§7.1).
	if u.Scheme != "https" && !dialguard.IsLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("%w: %q is neither https nor loopback", ErrNoPublicBaseURL, base)
	}
	return base + CallbackPath, nil
}

// Begin starts an authorization attempt: discover, resolve or register a client, and build the
// URL the operator opens. Nothing is persisted until Complete — a half-finished consent leaves
// no grant behind.
func (c *Connector) Begin(ctx context.Context, ref ServerRef, connectedBy string) (BeginResult, error) {
	return c.BeginWith(ctx, ref, connectedBy, BeginOptions{})
}

// BeginWith is Begin with the attempt's origin recorded (plan P4.4).
func (c *Connector) BeginWith(ctx context.Context, ref ServerRef, connectedBy string, opts BeginOptions) (BeginResult, error) {
	if ref.Auth.EffectiveMode() != mcpauth.ModeOAuth {
		return BeginResult{}, fmt.Errorf("%w: %q is mode %q", ErrNotOAuth, ref.ServerName, ref.Auth.EffectiveMode())
	}
	routed := false
	if uri, _ := c.router(); uri != "" {
		routed = true
		if ref.Auth.RouterProvider == "" {
			return BeginResult{}, fmt.Errorf("%w: server %q", ErrNoRouterProvider, ref.ServerName)
		}
		if ref.Auth.ClientID == "" {
			return BeginResult{}, fmt.Errorf("%w: server %q", ErrRouterNeedsClient, ref.ServerName)
		}
		if ref.Auth.AuthorizationEndpoint != "" && ref.Auth.Issuer == "" {
			return BeginResult{}, fmt.Errorf("%w: server %q", ErrRouterNeedsIssuer, ref.ServerName)
		}
	}
	redirectURI, err := c.RedirectURI()
	if err != nil {
		return BeginResult{}, err
	}
	// §7.2a: a DCR registration PINS its redirect_uris, so a client registered under a
	// redirect URI this deployment no longer serves is dead at the vendor — the
	// authorization request is rejected for a redirect_uri the client never registered.
	// Drop it here, BEFORE resolveClient can pick it up, so this connect re-registers
	// instead of walking the operator into a vendor error. Grants keep their tokens but
	// are flagged needs_reconnect rather than failing silently later.
	c.invalidateStaleClients(ctx, redirectURI)

	md, err := c.resolveMetadata(ctx, ref)
	if err != nil {
		return BeginResult{}, err
	}
	if routed && ref.Auth.ClientSecretFrom != "" && slices.Contains(md.TokenEndpointAuthMethods, "none") {
		return BeginResult{}, fmt.Errorf("%w: server %q", ErrRouterPublicClientOffered, ref.ServerName)
	}
	if md.IssuerMismatch {
		// RFC 8414 §3.3, the premise of the iss check. A managed instance
		// refuses the server; a self host keeps a working connector to a
		// non-conforming server but checks no iss for it (design §16.5 C2,
		// as shipped).
		if routed {
			return BeginResult{}, errMetadataIssuer(ref.ServerName)
		}
		// Fail closed all the same (commit security review of ac63c9bae and
		// its background review): iss is accepted only as the URL the
		// metadata came from, never the issuer it claims.
		c.Logger.Warn().Str("server", ref.ServerName).
			Msg("mcp oauth: the authorization server's metadata names another issuer than its URL (RFC 8414 §3.3); iss is accepted only as that URL")
	}

	scopes := ref.Auth.Scopes
	if len(scopes) == 0 {
		// Design §12.3's implementation default: request what the PRM
		// advertises, and let the operator see the full list on the hand-off
		// so an over-broad grant is visible rather than implicit.
		scopes = md.ScopesSupported
	}
	var dropped []string
	if ref.ProjectID == "" {
		// §12.2, hardened from "warning only": a daemon-scope token is
		// reachable from EVERY project, so write scopes there must be named
		// explicitly in config rather than inherited from the PRM default.
		if len(ref.Auth.Scopes) == 0 {
			scopes = readOnlyScopes(md.ScopesSupported)
			// Record what was withheld. The rule stays; the silence does not.
			dropped = missingScopes(md.ScopesSupported, scopes)
		}
	}

	creds, err := c.resolveClient(ctx, ref, md, redirectURI, scopes)
	if err != nil {
		return BeginResult{}, err
	}

	pkce, err := mcpauth.NewPKCE()
	if err != nil {
		return BeginResult{}, err
	}
	state, err := c.newState()
	if err != nil {
		return BeginResult{}, err
	}
	authURL, err := mcpauth.AuthorizationURL(md, creds, redirectURI, scopes, state, pkce)
	if err != nil {
		return BeginResult{}, err
	}
	if routed {
		// Every flow starts at the router, which records it for the
		// signed-in member in this browser and forwards a code only for a
		// flow it recorded (design §16.5 C1; the router design §2.2).
		if authURL, err = routerStartURL(redirectURI, ref.Auth.RouterProvider, authURL); err != nil {
			return BeginResult{}, err
		}
	}

	c.mu.Lock()
	if c.pending == nil {
		c.pending = make(map[string]*pendingAuth)
	}
	c.reapExpiredLocked()
	c.pending[state] = &pendingAuth{
		ProjectID: ref.ProjectID, ServerName: ref.ServerName,
		Metadata: md, Creds: creds, PKCE: pkce, Scopes: scopes,
		RedirectURI: redirectURI, ConnectedBy: connectedBy, CreatedAt: time.Now(),
		Origin: opts.Origin, FlowBinding: opts.FlowBinding, HTTP: c.httpFor(ref),
		Routed: routed,
	}
	c.mu.Unlock()

	if len(dropped) > 0 {
		// Warn as well as return it: the CLI is one consumer, and a control-plane
		// or UI flow that forgets to render DroppedScopes would restore exactly
		// the silence this exists to end.
		c.Logger.Warn().
			Str("server", ref.ServerName).
			Strs("withheld_scopes", dropped).
			Strs("requested_scopes", scopes).
			Msg("mcp oauth: daemon-scope request withheld advertised scopes — write scopes are " +
				"never inherited on a daemon-scope server (auth design §12.2). Name them in " +
				"auth.scopes, or connect the server for a single project.")
	}

	return BeginResult{
		AuthorizationURL: authURL,
		Resource:         md.Resource,
		Scopes:           scopes,
		DroppedScopes:    dropped,
		State:            state,
	}, nil
}

// Complete finishes an authorization from the callback: exchange the code, persist the grant,
// and record the consent.
func (c *Connector) Complete(ctx context.Context, state, code string) (*persistence.MCPOAuthToken, error) {
	return c.CompleteWith(ctx, CompleteRequest{State: state, Code: code}, nil)
}

// CompleteRequest is what a callback carries to the completion: the state and
// code, and the authorization response's iss and scope (RFC 9207; the router
// forwards both, design §16.5 C2, C3).
type CompleteRequest struct {
	State, Code, Iss, Scope string
}

func errMetadataIssuer(server string) error {
	return fmt.Errorf("%w: server %q's authorization-server metadata names another issuer than its URL", mcpauth.ErrIssuerMismatch, server)
}

// CompleteRequestFromQuery reads a CompleteRequest from a callback's query.
func CompleteRequestFromQuery(q url.Values) CompleteRequest {
	return CompleteRequest{
		State: strings.TrimSpace(q.Get("state")),
		Code:  strings.TrimSpace(q.Get("code")),
		Iss:   strings.TrimSpace(q.Get("iss")),
		Scope: strings.TrimSpace(q.Get("scope")),
	}
}

// ScopeWidenedError is ErrScopeWidened with the scopes granted beyond the
// request, and whether the grant was revoked at the authorization server.
type ScopeWidenedError struct {
	Extra   []string
	Revoked bool
	// Host is the authorization server's host, for the page that asks to
	// revoke it there when it could not be revoked here.
	Host string
}

func (e *ScopeWidenedError) Error() string {
	return fmt.Sprintf("%v: %s", ErrScopeWidened, strings.Join(e.Extra, " "))
}

func (e *ScopeWidenedError) Unwrap() error { return ErrScopeWidened }

// checkIss applies RFC 9207 to a flow (design §16.5 C2): an absent iss is
// refused where the server sends one, and a present iss must equal the one
// expected issuer (expectedIssuer), by simple string comparison (RFC 9207
// §2.4). Only when no issuer is known at all (a self host's manual endpoint
// without auth.issuer; a routed one requires it) is a present iss accepted.
func checkIss(md mcpauth.Metadata, iss string) error {
	iss = strings.TrimSuffix(iss, "/")
	if iss == "" {
		if md.IssParameterSupported {
			return fmt.Errorf("%w: the authorization response carries no iss, and this server sends one", mcpauth.ErrIssuerMismatch)
		}
		return nil
	}
	expected := expectedIssuer(md)
	if expected == "" {
		if md.IssParameterSupported {
			return fmt.Errorf("%w: no issuer is known to compare iss with", mcpauth.ErrIssuerMismatch)
		}
		return nil
	}
	if iss != expected {
		return fmt.Errorf("%w: the authorization response names another issuer than the one the flow started against", mcpauth.ErrIssuerMismatch)
	}
	return nil
}

// expectedIssuer is the issuer a flow's iss must equal. When the metadata
// named another issuer than the URL it was fetched from, or none at all, it
// is that URL: the claimed issuer is self-asserted, and a malicious server
// could claim an honest one's, which is the mix-up itself (the commit
// security reviews of ac63c9bae and 573ff4f36).
func expectedIssuer(md mcpauth.Metadata) string {
	if md.IssuerMismatch {
		return md.IssuerFetchedFrom
	}
	return md.Issuer
}

// widenedScopes returns the granted scopes that were not requested.
func widenedScopes(requested []string, granted string) []string {
	asked := map[string]bool{}
	for _, s := range requested {
		asked[s] = true
	}
	var extra []string
	for _, s := range strings.Fields(granted) {
		if !asked[s] {
			extra = append(extra, s)
		}
	}
	return extra
}

// routerStartURL is the router's start for a flow: <the redirect URI's
// origin>/oauth/start?provider=<name>&authorize=<the vendor URL>.
func routerStartURL(redirectURI, provider, authorizeURL string) (string, error) {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("mcpconnect: the router's redirect URI is not a URL")
	}
	start := url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/oauth/start",
		RawQuery: url.Values{"provider": {provider}, "authorize": {authorizeURL}}.Encode()}
	return start.String(), nil
}

// CompleteWithIdentity is Complete with a hook that runs after the code
// exchange succeeds and BEFORE the token is persisted, cached, recorded or
// wired; it receives the response's raw id_token (agent-administered design
// §22.2.14 item 2). A hook error is returned and none of those runs, so a
// device sign-in can suspend the grants a replaced account held before the
// new token is usable. A nil hook is Complete.
func (c *Connector) CompleteWithIdentity(ctx context.Context, req CompleteRequest, before func(ctx context.Context, idToken string) error) (*persistence.MCPOAuthToken, error) {
	return c.CompleteWith(ctx, req, before)
}

// CompleteWith is the completion. The pending entry is consumed first and
// once, whatever follows: a second presentation of the state, a replayed
// callback included, is ErrUnknownState, and a refused check leaves nothing
// to retry (design §16.5 C2, c31d F4). Then iss is checked, before any token
// request; then the grant's scope, before anything is stored.
func (c *Connector) CompleteWith(ctx context.Context, req CompleteRequest, before func(ctx context.Context, idToken string) error) (*persistence.MCPOAuthToken, error) {
	state, code := req.State, req.Code
	c.mu.Lock()
	c.reapExpiredLocked()
	p := c.pending[state]
	// One-shot: the state is consumed whether or not the exchange succeeds, so a
	// leaked callback URL cannot be replayed.
	delete(c.pending, state)
	c.mu.Unlock()

	if p == nil {
		return nil, ErrUnknownState
	}
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("mcpconnect: callback carried no authorization code")
	}
	if err := checkIss(p.Metadata, req.Iss); err != nil {
		return nil, err
	}

	hc := p.HTTP
	if hc == nil {
		hc = c.HTTP
	}
	tr, err := mcpauth.ExchangeCode(ctx, hc, p.Metadata, p.Creds, p.RedirectURI, code, p.PKCE)
	if err != nil {
		return nil, err
	}
	if before != nil {
		if err := before(ctx, tr.IDToken); err != nil {
			return nil, err
		}
	}

	granted := tr.Scopes
	if granted == "" {
		granted = req.Scope
	}
	if granted == "" {
		// Not every server echoes `scope`; recording what we asked for is
		// better than recording nothing, and the CLI's comparison then
		// reports a match rather than a spurious mismatch.
		granted = strings.Join(p.Scopes, " ")
	}
	if extra := widenedScopes(p.Scopes, granted); len(extra) > 0 {
		if p.Routed {
			return nil, c.refuseWidened(ctx, hc, p, tr, extra)
		}
		// A self host keeps the grant, as before: providers add scopes such
		// as offline_access on their own, and refusing them would break
		// working connectors (design §16.5 C3, as shipped). The router
		// confines a managed flow's scope to the provider's configured set,
		// so a widened managed grant is anomalous and refused.
		c.Logger.Warn().Str("server", p.ServerName).Strs("extra_scopes", extra).
			Msg("mcp oauth: the grant is wider than requested; stored, as a self-hosted daemon does (a managed instance refuses it)")
	}
	tok := &persistence.MCPOAuthToken{
		ProjectID:    p.ProjectID,
		ServerName:   p.ServerName,
		Resource:     p.Metadata.Resource,
		ClientID:     p.Creds.ID,
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		ExpiresAt:    tr.ExpiresAt,
		Scopes:       granted,
		// What the stored ClientID is registered under (§7.2a). Recorded from the
		// flow that just completed rather than recomputed, so it is the URI the
		// vendor actually saw.
		RedirectURI:   p.RedirectURI,
		TokenEndpoint: p.Metadata.TokenEndpoint,
		ConnectedBy:   p.ConnectedBy,
		ConnectedAt:   time.Now().UTC(),
	}
	handled := false
	if c.PublishAccount != nil {
		var err error
		handled, err = c.PublishAccount(ctx, tok, tr.IDToken, false)
		if err != nil {
			return nil, fmt.Errorf("mcpconnect: persist grant: %w", err)
		}
	}
	if !handled {
		if err := c.Tokens.Upsert(ctx, tok); err != nil {
			return nil, fmt.Errorf("mcpconnect: persist grant: %w", err)
		}
		c.primeCachedToken(tok.ProjectID, tok.ServerName, tok)
	}
	c.recordGrant(ctx, "mcp.oauth.connect", tok)
	c.notifyGranted(tok.ProjectID, tok.ServerName)
	return tok, nil
}

// Disconnect deletes a grant and records it. Config is untouched, so reconnecting needs no
// config change.
func (c *Connector) Disconnect(ctx context.Context, projectID, serverName, actor string) error {
	// Evict FIRST and unconditionally: a disconnect whose delete succeeds but
	// whose cache entry survives would keep presenting a credential the
	// operator has explicitly withdrawn. Eviction is idempotent and costs
	// nothing when there was nothing cached.
	c.InvalidateToken(projectID, serverName)
	existing, err := c.Tokens.Get(ctx, projectID, serverName, "")
	// A grant that cannot be opened (the installation's key is lost) is removed
	// too: there is no other way to sign in again (GitHub #1507).
	if err != nil && !errors.Is(err, persistence.ErrNotFound) && !errors.Is(err, agenttokens.ErrUnreadable) {
		return err
	}
	if existing == nil {
		existing = &persistence.MCPOAuthToken{ProjectID: projectID, ServerName: serverName}
	}
	handled := false
	if c.PublishAccount != nil {
		handled, err = c.PublishAccount(ctx, existing, "", true)
		if err != nil {
			return err
		}
	}
	if !handled {
		if err := c.Tokens.Delete(ctx, projectID, serverName, ""); err != nil {
			return err
		}
	}
	existing.ConnectedBy = actor
	c.recordGrant(ctx, "mcp.oauth.disconnect", existing)
	// Disconnect needs the re-wire just as much as connect does: without it the
	// client keeps its injected Authorization header and goes on using a grant
	// the operator just revoked.
	c.notifyGranted(projectID, serverName)
	return nil
}

// notifyGranted invokes OnGranted nil-safely. Panic-guarded because this runs
// on the operator's callback request and a wiring bug in the hook must not take
// the response — or the daemon — down after a consent that already succeeded.
func (c *Connector) notifyGranted(projectID, serverName string) {
	if c.OnGranted == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			c.Logger.Error().Interface("panic", rec).
				Str("project", projectID).Str("server", serverName).
				Msg("mcp oauth: OnGranted hook panicked; the grant is stored but the re-wire did not run")
		}
	}()
	c.OnGranted(projectID, serverName)
}

// GrantRecord is the §7.2 ledger payload — no token, no config diff, so it is safe to display,
// retain and export.
type GrantRecord struct {
	ProjectID  string `json:"project_id"`
	ServerName string `json:"server_name"`
	Resource   string `json:"resource"`
	Scopes     string `json:"scopes"`
	Actor      string `json:"actor"`
	// DaemonScope makes the §12.2 blast radius explicit in the record itself: this grant is
	// reachable from every project on the daemon.
	DaemonScope bool `json:"daemon_scope"`
}

// recordGrant writes the consent record.
//
// DEVIATION from design §7.2, which specified a proposal-shaped row in control_plane_proposals
// with a distinct operation type. Recorded in admin_audit instead — whose documented Action
// examples already include "mcp.refresh" and whose Target is documented as "typically a project
// ID, key ID, or MCP server name", and which has a UI at /ui/admin/audit today.
//
// The reason is that §7.2 also requires the record be written at COMPLETION and NOT gated on
// approval. A proposal row that is never approved or applied would sit in the control-plane
// inbox looking actionable forever, which is worse than no record. admin_audit satisfies every
// stated property — visible, retained, exportable, no token, no diff — and is the trail an
// operator already reads for "who did what, when".
func (c *Connector) recordGrant(ctx context.Context, action string, tok *persistence.MCPOAuthToken) {
	rec := GrantRecord{
		ProjectID:   tok.ProjectID,
		ServerName:  tok.ServerName,
		Resource:    tok.Resource,
		Scopes:      tok.Scopes,
		Actor:       tok.ConnectedBy,
		DaemonScope: tok.ProjectID == "",
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		payload = []byte("{}")
	}
	log := c.Logger.Info().
		Str("action", action).
		Str("project", tok.ProjectID).
		Str("server", tok.ServerName).
		Str("resource", tok.Resource).
		Str("scopes", tok.Scopes).
		Str("actor", tok.ConnectedBy)

	if c.Audit == nil {
		log.Msg("mcp oauth: grant recorded in the log only (no audit sink wired)")
		return
	}
	entry := &persistence.AdminAuditEntry{
		ID:        persistence.GenerateID("admaud"),
		Timestamp: time.Now().UTC(),
		Principal: tok.ConnectedBy,
		Source:    "ui",
		Action:    action,
		Target:    grantTarget(tok),
		After:     string(payload),
	}
	if err := c.Audit.Insert(ctx, entry); err != nil {
		// The consent already happened; failing the operator's flow over an
		// audit write would be worse than a loud log line.
		c.Logger.Error().Err(err).
			Str("action", action).
			Str("server", tok.ServerName).
			Msg("mcp oauth: failed to record the consent grant")
		return
	}
	log.Msg("mcp oauth: grant recorded")
}

func grantTarget(tok *persistence.MCPOAuthToken) string {
	if tok.ProjectID == "" {
		return "daemon/" + tok.ServerName
	}
	return tok.ProjectID + "/" + tok.ServerName
}

// resolveMetadata returns the server's authorization metadata, preferring explicitly configured
// endpoints over discovery. F4: a server that publishes no PRM anywhere (Intercom) is only
// reachable this way.
func (c *Connector) resolveMetadata(ctx context.Context, ref ServerRef) (mcpauth.Metadata, error) {
	if ref.Auth.AuthorizationEndpoint != "" && ref.Auth.TokenEndpoint != "" {
		return mcpauth.Metadata{
			Resource:              ref.URL,
			AuthorizationEndpoint: ref.Auth.AuthorizationEndpoint,
			TokenEndpoint:         ref.Auth.TokenEndpoint,
			ScopesSupported:       ref.Auth.Scopes,
			Issuer:                strings.TrimSuffix(ref.Auth.Issuer, "/"),
			IssParameterSupported: ref.Auth.IssParameterSupported,
			OmitResource:          ref.Auth.OmitResource,
			AuthorizeParams:       ref.Auth.AuthorizeParams,
			TokenParams:           ref.Auth.TokenParams,
			TokenResponsePath:     ref.Auth.TokenResponsePath,
		}, nil
	}
	md, err := mcpauth.Discover(ctx, c.httpFor(ref), ref.URL)
	if err != nil {
		return mcpauth.Metadata{}, err
	}
	return md, nil
}

// resolveClient returns the OAuth client to use: the configured one, the stored DCR one, or a
// freshly registered one.
//
// A stored client_id is reused across projects and daemon processes — one client per
// (deployment, server), which is why it lives on the token row (§7.2a). Re-registering per
// connect would leave unbounded garbage clients at the authorization server.
func (c *Connector) resolveClient(ctx context.Context, ref ServerRef, md mcpauth.Metadata, redirectURI string, scopes []string) (mcpauth.ClientCredentials, error) {
	if ref.Auth.ClientID != "" {
		return c.configuredClient(ref)
	}

	// Reuse a previously registered client for this server, from any scope on this
	// deployment: the registration pinned the redirect URI, which is shared.
	if stored, err := c.storedClient(ctx, ref); err == nil && stored.ID != "" {
		return stored, nil
	}

	if !md.SupportsDCR() {
		return mcpauth.ClientCredentials{}, fmt.Errorf("%w for %q — set auth.client_id (and auth.client_secret_from if the vendor issued a secret)",
			mcpauth.ErrNoDCR, ref.ServerName)
	}
	return mcpauth.Register(ctx, c.httpFor(ref), md, redirectURI, scopes)
}

// configuredClient resolves an operator-configured client, including its secret when the vendor
// issued one. This is the F1 path: Slack, GitHub and Box offer no dynamic registration, and
// Slack's authorization server accepts only a confidential client.
func (c *Connector) configuredClient(ref ServerRef) (mcpauth.ClientCredentials, error) {
	creds := mcpauth.ClientCredentials{ID: ref.Auth.ClientID}
	if ref.Auth.ClientSecretFrom == "" {
		return creds, nil
	}
	name, ok := mcpauth.ParseSecretRef(ref.Auth.ClientSecretFrom)
	if !ok {
		return creds, errors.New("mcpconnect: auth.client_secret_from is not a secret:// reference")
	}
	// permissions.secrets gates the OAuth path exactly as it gates mode:
	// static — a project must not reach a client secret it was never granted.
	// Daemon-scope servers have no project allowlist to check against.
	if ref.ProjectID != "" {
		if err := ref.Auth.ValidateSecretGrants(ref.GrantedSecrets); err != nil {
			return creds, fmt.Errorf("mcpconnect: %w", err)
		}
	}
	secret, ok := c.secretValue(name)
	if !ok {
		return creds, fmt.Errorf("%w: client_secret_from names secret %q, %s",
			mcpauth.ErrSecretUnresolved, name, mcpauth.MissingWhere(name))
	}
	creds.Secret = secret
	return creds, nil
}

// storedClient looks for an already-registered client id for this server.
//
// A dynamically registered client's SECRET is not stored (the token row has no column for it,
// deliberately — see §6's column list), so a confidential DCR client cannot be reused. That is
// acceptable because DCR and confidential-client are disjoint in the survey: every AS offering
// DCR accepts a public client. A confidential client is always operator-configured, and that
// path is handled above.
func (c *Connector) storedClient(ctx context.Context, ref ServerRef) (mcpauth.ClientCredentials, error) {
	tok, err := c.Tokens.Get(ctx, ref.ProjectID, ref.ServerName, "")
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return mcpauth.ClientCredentials{}, err
	}
	if tok != nil && tok.ClientID != "" {
		return mcpauth.ClientCredentials{ID: tok.ClientID}, nil
	}
	if ref.ProjectID != "" {
		// Fall back to the daemon-scope row for the same server: same
		// deployment, same redirect URI, so the same client applies.
		if tok, err := c.Tokens.Get(ctx, "", ref.ServerName, ""); err == nil && tok != nil && tok.ClientID != "" {
			return mcpauth.ClientCredentials{ID: tok.ClientID}, nil
		}
	}
	return mcpauth.ClientCredentials{}, nil
}

// InvalidateStaleClients drops stored clients registered under a redirect URI this
// deployment no longer serves, returning how many grants were flagged.
//
// Called at boot and before each connect. Exported for the boot path; Begin uses the
// unexported wrapper so a sweep failure cannot fail a connect that might still work.
func (c *Connector) InvalidateStaleClients(ctx context.Context) (int, error) {
	redirectURI, err := c.RedirectURI()
	if err != nil {
		// public_base_url unset or not https: there is no current URI to compare
		// against, so invalidating would flag every grant on a misconfiguration.
		// Connect already refuses in that state with an actionable error (§7.1).
		return 0, err
	}
	if c.Tokens == nil {
		return 0, nil
	}
	return c.Tokens.InvalidateStaleRedirectURIs(ctx, redirectURI)
}

// invalidateStaleClients is the best-effort form used on the connect path: a sweep that
// errors must not block a consent, because the stored client may well still be valid and
// the operator is standing there waiting.
func (c *Connector) invalidateStaleClients(ctx context.Context, redirectURI string) {
	if c.Tokens == nil {
		return
	}
	n, err := c.Tokens.InvalidateStaleRedirectURIs(ctx, redirectURI)
	if err != nil {
		c.Logger.Warn().Err(err).Msg("mcpconnect: could not sweep stale redirect URIs; continuing with the stored client")
		return
	}
	if n > 0 {
		c.Logger.Warn().Int("grants", n).Str("redirect_uri", redirectURI).
			Msg("mcpconnect: dropped stored OAuth client(s) registered under a previous redirect URI — affected grants need reconnect")
	}
}

func (c *Connector) secretValue(name string) (string, bool) {
	if c.Secrets == nil {
		return "", false
	}
	return c.Secrets.Get(name)
}

// reapExpiredLocked drops attempts past the TTL. Called on every Begin and Complete rather than
// on a timer: the map is tiny, and a background goroutine for a handful of entries is more
// machinery than the problem deserves.
func (c *Connector) reapExpiredLocked() {
	cutoff := time.Now().Add(-pendingTTL)
	for state, p := range c.pending {
		if p.CreatedAt.Before(cutoff) {
			delete(c.pending, state)
		}
	}
}

// readOnlyScopes filters a PRM's advertised scopes down to the ones that only read.
//
// §12.2's hardening for daemon-scope servers: a token there is reachable from every project, so
// a compromise in ANY project reaches that vendor account. Write scopes must be named explicitly
// in config rather than inherited from the PRM default.
//
// The filter is deliberately conservative — it keeps a scope only when it clearly reads — so an
// unrecognised scope is DROPPED rather than assumed harmless. An operator who needs it names it.
// missingScopes returns the entries of advertised that kept does not contain,
// preserving the vendor's order so the notice reads the way the PRM lists them.
func missingScopes(advertised, kept []string) []string {
	have := make(map[string]bool, len(kept))
	for _, s := range kept {
		have[s] = true
	}
	var out []string
	for _, s := range advertised {
		if s != "" && !have[s] {
			out = append(out, s)
		}
	}
	return out
}

func readOnlyScopes(scopes []string) []string {
	var out []string
	for _, s := range scopes {
		lower := strings.ToLower(s)
		switch {
		case lower == "offline_access", lower == "openid", lower == "profile", lower == "email":
			// Not resource access at all; needed for refresh to work.
			out = append(out, s)
		case strings.HasPrefix(lower, "read:"), strings.HasPrefix(lower, "read."),
			strings.HasSuffix(lower, ":read"), strings.HasSuffix(lower, ".read"),
			strings.HasSuffix(lower, ".readonly"):
			out = append(out, s)
		}
	}
	return out
}

// router is Router's answer, or empty when no router is configured.
func (c *Connector) router() (redirectURI, instanceID string) {
	if c.Router == nil {
		return "", ""
	}
	return c.Router()
}

// newState is the state of a new authorization attempt: routed (naming the
// instance, §16 R3) when the router is configured, else NewState's.
func (c *Connector) newState() (string, error) {
	if uri, id := c.router(); uri != "" {
		return mcpauth.NewRoutedState(id)
	}
	return mcpauth.NewState()
}

// refuseWidened answers a widened grant (design §16.5 C3): nothing is stored,
// and the token is revoked where the server offers RFC 7009, the refresh
// token first. Neither token is logged.
func (c *Connector) refuseWidened(ctx context.Context, hc *http.Client, p *pendingAuth, tr mcpauth.TokenResponse, extra []string) error {
	e := &ScopeWidenedError{Extra: extra}
	if u, err := url.Parse(p.Metadata.AuthorizationEndpoint); err == nil {
		e.Host = u.Host
	}
	if p.Metadata.RevocationEndpoint != "" {
		token, hint := tr.RefreshToken, "refresh_token"
		if token == "" {
			token, hint = tr.AccessToken, "access_token"
		}
		if err := mcpauth.Revoke(ctx, hc, p.Metadata, p.Creds, token, hint); err != nil {
			c.Logger.Warn().Str("server", p.ServerName).Err(err).Msg("mcp oauth: a widened grant could not be revoked; the page asks to revoke it at the provider")
		} else {
			e.Revoked = true
		}
	}
	c.Logger.Warn().Str("server", p.ServerName).Strs("extra_scopes", extra).Bool("revoked", e.Revoked).
		Msg("mcp oauth: refused a grant wider than requested; nothing was stored")
	return e
}
