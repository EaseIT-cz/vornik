// Package netguard provides an SSRF-hardened HTTP client for in-process
// fetches of caller-influenced URLs. It resolves the target host before
// dialing and refuses loopback / RFC1918 / link-local / multicast / cloud-
// metadata addresses, and re-validates every redirect hop so a public URL
// cannot bounce the daemon into its own internal network.
//
// internal/memory.URLLivenessChecker keeps its own resolve-then-dial (it is
// bound to that subsystem's Repository) but decides by IsPrivateIP and
// IsLocalHostname here (GitHub #905 folded its own, shorter list).
//
// Which addresses are refused is not decided here: IsPrivateIP delegates to
// dialguard.IsBlockedIP, the daemon's one list (GitHub #505), so this package
// depends on internal/integrations/dialguard (a stdlib-only leaf) and never
// the reverse.
package netguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"vornik.io/vornik/internal/integrations/dialguard"
)

// Tests replace these two (GitHub #1666); nothing else may.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr
var dialAddr = (&net.Dialer{}).DialContext

// IsPrivateIP reports whether ip is one an SSRF guard must refuse. It is
// dialguard.IsBlockedIP, the daemon's one list (GitHub #505: this package kept
// its own and missed 0.0.0.0/8, broadcast, Alibaba Cloud's metadata address
// and IPv4 embedded in NAT64 / 6to4 / IPv4-compatible IPv6); nil is refused.
func IsPrivateIP(ip net.IP) bool {
	return ip == nil || dialguard.IsBlockedIP(ip)
}

// IsLocalHostname reports whether host is "localhost" or a "*.localhost" name.
func IsLocalHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// publicIPsForHost resolves host and returns its addresses, erroring if the
// host is a local name or ANY resolved address is private/link-local/loopback.
// An IP-literal host is checked directly without a DNS lookup.
func publicIPsForHost(ctx context.Context, host string) ([]net.IP, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, fmt.Errorf("URL host is empty")
	}
	if IsLocalHostname(host) {
		return nil, fmt.Errorf("local hostname %q is not allowed", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsPrivateIP(ip) {
			return nil, fmt.Errorf("private IP %q is not allowed", host)
		}
		return []net.IP{ip}, nil
	}
	addrs, err := lookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve host %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("host %q resolved no addresses", host)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if IsPrivateIP(addr.IP) {
			return nil, fmt.Errorf("host %q resolves to private IP %q", host, addr.IP.String())
		}
		ips = append(ips, addr.IP)
	}
	return ips, nil
}

// ValidateURL rejects a target that would let a caller-influenced URL trigger
// SSRF: only http(s) with a public-routable host, no userinfo.
func ValidateURL(ctx context.Context, raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q", parsed.Scheme)
	}
	if parsed.User != nil {
		return fmt.Errorf("URL userinfo is not allowed")
	}
	_, err = publicIPsForHost(ctx, parsed.Hostname())
	return err
}

// dialContext resolves the host, refuses private addresses, and dials only a
// public IP — so the guard applies to the address actually connected to, not
// just the URL string.
func dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := publicIPsForHost(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, derr := dialAddr(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("host %q resolved no addresses", host)
}

// CheckRedirectLimit restores Go's default bound for custom redirect callbacks.
// via contains already-issued requests, including the original; no request-local
// state is retained, so callers can share their HTTP client concurrently.
func CheckRedirectLimit(via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 requests")
	}
	return nil
}

// NewGuardedClient returns an *http.Client with the given overall timeout whose
// DialContext refuses private/link-local/loopback targets and whose
// CheckRedirect re-validates each hop, so a public URL cannot redirect into the
// internal network (cloud metadata, admin ports, RFC1918).
func NewGuardedClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: dialContext,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if err := CheckRedirectLimit(via); err != nil {
				return err
			}
			return ValidateURL(req.Context(), req.URL.String())
		},
	}
}
