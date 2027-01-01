package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/integrations"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/textutil"
)

// mcpProbeReachability classifies what an unauthenticated initialize says
// about an endpoint, over client (the probe's guarded client, GitHub #434).
// Package var so tests can substitute a fake and do no network.
var mcpProbeReachability = mcpauth.ProbeReachability

// mcpProbeGuardHint is appended to a dial-guard refusal so the operator knows
// the refusal is policy, and how to test an internal server deliberately.
const mcpProbeGuardHint = " The probe does not dial private, loopback or link-local addresses. " +
	"To test an internal server, list its host under integrations.allowed_hosts in config.yaml."

// probeErrorText renders a connect error for the fragment: capped, with the
// guard hint when the dial guard refused the target. errors.Is where the wrap
// chain keeps ErrDialRefused; its fixed message otherwise (the mcp client
// formats some transport errors with %v).
func probeErrorText(err error) string {
	msg := shortenProbeError(err.Error())
	if isDialRefusal(err) {
		msg += mcpProbeGuardHint
	}
	return msg
}

// Control-plane hub — MCP-servers tab: pre-commit PROBE (backlog #4
// "onboarding of third-party MCP servers"). Before an operator files an add
// proposal they can "Test" a candidate endpoint: the daemon connects to it,
// runs tools/list, and reports reachability + the advertised tool set inline.
// This de-risks onboarding a Home-Assistant / publishing / cluster MCP server —
// no more typing transport/URL blind and only learning it's wrong after the
// proposal is applied. It does NOT write anything (probe-only, admin-gated).

// mcpProbeConn is the slice of *mcp.Client the probe needs. Tests inject a
// fake so probing does no network.
type mcpProbeConn interface {
	Tools() []mcp.Tool
	Close() error
}

// mcpProbeConnect connects to a candidate MCP server for a dry-run probe.
// Package var so tests can substitute a fake connector.
var mcpProbeConnect = func(ctx context.Context, cfg mcp.ServerConfig, logger zerolog.Logger) (mcpProbeConn, error) {
	c, err := mcp.Connect(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// mcpProbeTimeout bounds a candidate probe. Generous enough for a slow
// initialize + tools/list, tight enough not to hang the admin request.
const mcpProbeTimeout = 15 * time.Second

// mcpChallengeTimeout bounds the auth-challenge classification that runs after
// a failed connect. Short on purpose: it is a single header-only round trip,
// and it must not double the operator's wait on an endpoint that is genuinely
// down.
const mcpChallengeTimeout = 12 * time.Second

// AdminControlPlaneMCPProbe handles POST /ui/admin/control-plane/mcp/probe.
// Connects to the operator-supplied candidate endpoint, enumerates its tools,
// and returns an HTML fragment (htmx target) with the result. Never mutates
// config — onboarding is still ledger-gated via the add form.
func (s *Server) AdminControlPlaneMCPProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	transport := strings.TrimSpace(r.FormValue("transport"))
	url := strings.TrimSpace(r.FormValue("url"))
	command := strings.TrimSpace(r.FormValue("command"))

	if err := validMCPEndpoint(transport, url, command); err != nil {
		s.renderMCPProbe(w, false, "Invalid endpoint: "+err.Error(), nil)
		return
	}
	// Same secret-literal guard as the add form — don't invite pasting a raw
	// token into the probe. ${ENV} placeholders pass; the probe does not
	// expand them in a URL (the mcp client expands only a stdio server's env).
	for _, v := range []string{url, command} {
		if s.hasSecretLiteral(v) {
			s.renderMCPProbe(w, false, "Use a ${ENV_VAR} placeholder, not a literal secret, in the URL/command.", nil)
			return
		}
	}

	// GitHub #434 (2026-10-21, control-plane hub design §11): both legs dial
	// through the Integrations Hub probers' guard (private, loopback and
	// link-local refused after DNS resolution unless the host is listed in
	// integrations.allowed_hosts), with redirects refused. The URL is
	// free-form and unsaved, so loopback is not allow-listed by default.
	guard := s.integrationsDialGuard()
	// GitHub #465: every probe that gets this far dials, and leaves one
	// admin_audit row with its outcome (control-plane hub design, "Amendment
	// 2026-10-21 (#465)"). allowlisted is the guard's own match.
	audit := probeAudit{transport: transport, target: probeAuditTarget(url), allowlisted: guard.Allows(probeURLHost(url))}
	defer func() { s.writeMCPProbeAudit(r, audit) }()
	cfg := mcp.ServerConfig{
		Name:       "probe",
		Transport:  transport,
		URL:        url,
		Command:    command,
		HTTPClient: guard.NoRedirectHTTPClient(mcpProbeTimeout),
	}
	challengeClient := guard.NoRedirectHTTPClient(mcpChallengeTimeout)
	// When the operator has already declared this an oauth server, classify
	// FIRST and skip the connect entirely. That connect carries no
	// credentials, so it cannot succeed — and against a vendor that holds the
	// connection open rather than refusing (mcp.atlassian.com does exactly
	// this on an SSE-negotiating POST) it burns the whole probe budget before
	// telling the operator anything. Measured: ~5s to a correct verdict this
	// way versus 15s of hanging followed by the same verdict.
	if strings.TrimSpace(r.FormValue("auth_mode")) == "oauth" && url != "" {
		challengeCtx, challengeCancel := context.WithTimeout(r.Context(), mcpChallengeTimeout)
		verdict, perr := mcpProbeReachability(challengeCtx, challengeClient, url)
		challengeCancel()
		if perr == nil && verdict == mcpauth.ReachabilityAuthRequired {
			audit.outcome = "auth_required"
			s.renderMCPProbeAuthRequired(w)
			return
		}
		// Anything else — an open server, a refusal with no challenge, or a
		// probe error — falls through to the normal connect path, which gives
		// a better message than this classification can.
	}

	ctx, cancel := context.WithTimeout(r.Context(), mcpProbeTimeout)
	defer cancel()

	logger := s.logger.With().Str("component", "mcp-probe").Logger()
	client, err := mcpProbeConnect(ctx, cfg, logger)
	if err != nil {
		// The probe connects with NO credentials, so an auth-protected server
		// necessarily refuses. Before reporting that as unreachable, ask what
		// the refusal actually was: a Bearer challenge means the endpoint is
		// real, correctly protected, and ready for Connect — it is the first
		// step of the discovery chain, not a failure. 17 of the 18 vendors in
		// the MCP-auth survey answer that way, so treating it as unreachable
		// was a false negative for essentially every real remote server, shown
		// to the operator immediately before the step that would have worked.
		// A FRESH budget, not the one the connect attempt just exhausted. When
		// connect fails by TIMEOUT rather than by status, ctx is already done,
		// so reusing it makes this classification fail instantly and silently
		// — the operator sees "context deadline exceeded" and the whole
		// auth-challenge path never runs. Derived from the request context so
		// a disconnected client still cancels it.
		if url != "" {
			challengeCtx, challengeCancel := context.WithTimeout(r.Context(), mcpChallengeTimeout)
			verdict, perr := mcpProbeReachability(challengeCtx, challengeClient, url)
			challengeCancel()
			if perr == nil && verdict == mcpauth.ReachabilityAuthRequired {
				audit.outcome = "auth_required"
				s.renderMCPProbeAuthRequired(w)
				return
			}
		}
		audit.outcome = "unreachable"
		if isDialRefusal(err) {
			audit.outcome = "refused"
		}
		// Anything else is a real reachability failure (down, wrong URL, TLS,
		// or a WAF 403 with no challenge — design §2.2 F3).
		s.renderMCPProbe(w, false, probeErrorText(err), nil)
		return
	}
	tools := client.Tools()
	_ = client.Close()

	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	audit.outcome, audit.tools = "reachable", len(names)
	s.renderMCPProbe(w, true, "", names)
}

// probeAudit is what one MCP Test probe records (GitHub #465).
type probeAudit struct {
	transport   string
	target      string
	outcome     string
	tools       int
	allowlisted bool
}

// probeAuditTarget reduces the probed URL to its origin, scheme://host[:port].
// The path, userinfo, query and fragment can each carry a credential the
// secret-literal check never sees (it does not fire on a value containing "/"
// or ":", and every probed URL starts with http:// or https://), so none of
// them reaches the audit row (review 2f07 finding 2).
func probeAuditTarget(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return "(unparsable)"
	}
	return (&neturl.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// probeURLHost is the probed URL's hostname as the dial guard sees it.
func probeURLHost(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// isDialRefusal recognises the dial guard's refusal the way probeErrorText
// does: errors.Is where the wrap chain keeps it, its fixed message otherwise.
func isDialRefusal(err error) bool {
	return errors.Is(err, integrations.ErrDialRefused) || strings.Contains(err.Error(), integrations.ErrDialRefused.Error())
}

// writeMCPProbeAudit writes the probe's admin_audit row. Best-effort like its
// siblings (writeProjectSaveAudit): a failed insert is logged and does not
// change the fragment. The insert outlives a client that disconnected.
func (s *Server) writeMCPProbeAudit(r *http.Request, a probeAudit) {
	if s.adminAuditRepo == nil || a.outcome == "" {
		return
	}
	principal := adminPrincipal(r)
	if principal == "" || principal == "unknown" {
		principal = "ui-admin"
	}
	after, err := json.Marshal(struct {
		Transport   string `json:"transport"`
		Outcome     string `json:"outcome"`
		Tools       int    `json:"tools"`
		Allowlisted bool   `json:"allowlisted"`
	}{a.transport, a.outcome, a.tools, a.allowlisted})
	if err != nil {
		return
	}
	if err := s.adminAuditRepo.Insert(context.WithoutCancel(r.Context()), &persistence.AdminAuditEntry{
		Principal: principal,
		Source:    "ui",
		Action:    "control_plane.mcp.probe",
		Target:    a.target,
		After:     string(after),
		IP:        clientIP(r),
		UserAgent: r.UserAgent(),
	}); err != nil {
		s.logger.Warn().Err(err).Msg("mcp probe: admin audit insert failed")
	}
}

// renderMCPProbeAuthRequired reports a server that is reachable and correctly
// demanding authentication. Deliberately NOT rendered as a failure: the tool
// list is unavailable only because the probe holds no credentials, and the
// next step (Connect) is the one that supplies them.
func (s *Server) renderMCPProbeAuthRequired(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(
		`<div class="text-xs text-amber-700 dark:text-amber-400">✓ reachable — authentication required</div>` +
			`<div class="text-xs text-gray-500 mt-1">The server answered with an OAuth challenge, ` +
			`which is the expected first step. Tools cannot be listed until consent is granted: ` +
			`apply this change, then use <strong>Connect</strong> on the server's row.</div>`))
}

// renderMCPProbe writes the inline result fragment for the Test button.
func (s *Server) renderMCPProbe(w http.ResponseWriter, reachable bool, errMsg string, tools []string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	if reachable {
		fmt.Fprintf(&b, `<div class="text-xs text-emerald-700 dark:text-emerald-400">✓ reachable — %d tool(s)</div>`, len(tools))
		if len(tools) > 0 {
			b.WriteString(`<div class="mt-1 flex flex-wrap gap-1">`)
			for _, name := range tools {
				fmt.Fprintf(&b, `<span class="px-1.5 py-0.5 text-xs rounded bg-dark-800 text-gray-300 font-mono">%s</span>`, html.EscapeString(name))
			}
			b.WriteString(`</div>`)
		} else {
			b.WriteString(`<div class="text-xs text-gray-500 mt-1">Connected, but the server advertised no tools.</div>`)
		}
	} else {
		fmt.Fprintf(&b, `<div class="text-xs text-rose-700 dark:text-rose-400">✗ not reachable — %s</div>`, html.EscapeString(errMsg))
	}
	_, _ = w.Write([]byte(b.String()))
}

// shortenProbeError caps a probe error so a hostile/verbose server can't bloat
// the fragment.
func shortenProbeError(s string) string {
	const maxLen = 300
	s = strings.TrimSpace(s)
	if len(s) > maxLen {
		return textutil.TruncateBytes(s, maxLen) + "…"
	}
	return s
}
