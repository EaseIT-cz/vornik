package featuredoctor

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"

	"vornik.io/vornik/internal/netguard"
	"vornik.io/vornik/internal/version"
)

// OAuthSurfaceProber probes the instance's public OAuth sign-in surface
// from the daemon (LLD 25 F10): the protected resource metadata, the
// authorization server metadata, the unauthenticated 401 challenge and the
// certificate. Implemented in internal/api over the guarded client.
type OAuthSurfaceProber interface {
	ProbeOAuthSurface(ctx context.Context, publicURL string) PrereqResult
}

// mcpOAuthFeature declares the companion OAuth surface (LLD 25 F10). It is
// Community: the surface ships in Community (the companion-key consent
// path) and the check touches no Enterprise data.
func mcpOAuthFeature() Feature {
	return Feature{
		ID:      "mcp-oauth",
		Title:   "AI apps sign in to Vornik with OAuth",
		Summary: "Claude, ChatGPT, Codex, Gemini CLI, VS Code and Cursor connect by signing in through the browser; the check probes the public URL, its certificate and the discovery documents the apps read.",
		LLDRef:  "https://docs.vornik.io",
		DocRef:  "docs/public/guides/connectors.md",
		Edition: version.EditionCommunity,
		Apply:   RestartRequired,
		Gates:   []Gate{{Key: "companion.oauth.enabled", EnableTo: true}},
		Prereqs: []Prereq{{Name: "companion.oauth.public_url is a public https address", Check: checkMCPOAuthPublicURL}},
		Verify: func(ctx context.Context, d Deps) PrereqResult {
			if r := checkMCPOAuthPublicURL(ctx, d); !r.OK {
				return r
			}
			if d.OAuthSurface == nil {
				return PrereqResult{OK: false, Detail: "not examined: no prober is wired in this build",
					Remediation: "sign in from an app (docs/public/guides/connectors.md) to check the surface by hand"}
			}
			return d.OAuthSurface.ProbeOAuthSurface(ctx, mcpOAuthPublicURL(d))
		},
	}
}

func mcpOAuthPublicURL(d Deps) string {
	if d.Config == nil {
		return ""
	}
	v, _ := d.Config.GateValue("companion.oauth.public_url")
	s, _ := v.(string)
	return strings.TrimRight(strings.TrimSpace(s), "/")
}

// checkMCPOAuthPublicURL is the prerequisite: public_url is set, parses,
// is https, and does not name a loopback host or a private IP literal.
// The operator fixes it in config; the doctor cannot.
func checkMCPOAuthPublicURL(_ context.Context, d Deps) PrereqResult {
	return CheckMCPOAuthPublicURL(mcpOAuthPublicURL(d))
}

// CheckMCPOAuthPublicURL is that check for one address; the setup page makes
// it before it writes one (GitHub #1164).
func CheckMCPOAuthPublicURL(raw string) PrereqResult {
	fix := "set companion.oauth.public_url to the https address apps reach Vornik at (docs/public/guides/connectors.md), then restart"
	bad := func(detail string) PrereqResult {
		return PrereqResult{OK: false, Fixable: false, Detail: detail, Remediation: fix}
	}
	if raw == "" {
		return bad("companion.oauth.public_url is not set")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return bad(fmt.Sprintf("companion.oauth.public_url %q does not parse as an absolute URL", raw))
	}
	if u.Scheme != "https" {
		return bad(fmt.Sprintf("companion.oauth.public_url %q is not https; apps refuse to sign in over plain http", raw))
	}
	host := u.Hostname()
	if netguard.IsLocalHostname(host) {
		return bad(fmt.Sprintf("companion.oauth.public_url names %q, a loopback host apps cannot reach", host))
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() {
			return bad(fmt.Sprintf("companion.oauth.public_url names %s, a loopback address apps cannot reach", host))
		}
		if netguard.IsPrivateIP(ip) {
			return bad(fmt.Sprintf("companion.oauth.public_url names %s, a private address apps outside this network cannot reach", host))
		}
	}
	return PrereqResult{OK: true, Detail: "public_url is " + raw}
}
