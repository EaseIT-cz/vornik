package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"vornik.io/vornik/internal/featuredoctor"
	"vornik.io/vornik/internal/netguard"
)

// The probe behind the mcp-oauth doctor check (LLD 25 F10). It asks the
// instance's public URL, from the daemon, for what an app asks for before
// sign-in, through the guarded client, following no redirect, reading each
// answer through a 64 KiB cap.

const (
	oauthProbeTimeout    = 10 * time.Second
	oauthProbeBodyCap    = 64 << 10
	mcpOAuthCertWarnDays = 14 // a weekly renewal pipeline that failed once
)

// oauthProbeSeam replaces the resolver, the dialer and the TLS roots in
// tests only; the timeout, the cap and the redirect rule stay as in
// production.
type oauthProbeSeam struct {
	resolve func(ctx context.Context, host string) ([]net.IP, error)
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	roots   *x509.CertPool
}

type oauthSurfaceProbe struct {
	now  func() time.Time
	seam *oauthProbeSeam
}

var _ featuredoctor.OAuthSurfaceProber = oauthSurfaceProbe{}

func (p oauthSurfaceProbe) client() *http.Client {
	c := netguard.NewGuardedClient(oauthProbeTimeout)
	if p.seam != nil {
		c.Transport = &http.Transport{DialContext: p.seam.dial, TLSClientConfig: &tls.Config{RootCAs: p.seam.roots, MinVersion: tls.VersionTLS12}}
	}
	// A check examines the URL it names, not where it is sent (review cff1 F1).
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func (p oauthSurfaceProbe) resolve(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if p.seam != nil {
		return p.seam.resolve(ctx, host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, err
}

// ProbeOAuthSurface runs the four F10 steps, stopping at the first failure.
func (p oauthSurfaceProbe) ProbeOAuthSurface(ctx context.Context, publicURL string) featuredoctor.PrereqResult {
	base := strings.TrimRight(publicURL, "/")
	resource := base + companionMCPPath
	urls := []string{base + oauthResourceMetadataPath + companionMCPPath, base + oauthServerMetadataPath, resource}
	outside := "run these requests from outside this network: GET " + urls[0] + ", GET " + urls[1] + ", and an unauthenticated POST " + urls[2] + " (expect 401 with resource_metadata)"
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return featuredoctor.PrereqResult{Detail: "not examined: public_url does not parse", Remediation: "fix companion.oauth.public_url"}
	}
	ips, rerr := p.resolve(ctx, u.Hostname())
	if len(ips) == 0 {
		why := "no addresses"
		if rerr != nil {
			why = rerr.Error()
		}
		return featuredoctor.PrereqResult{Detail: "not examined: public_url does not resolve from this host (" + u.Hostname() + ": " + clip(why) + ")",
			Remediation: "check the DNS record for " + u.Hostname() + "; then " + outside}
	}
	// Every address returned is scanned, even with a resolver error beside
	// it (review 8bac F4): any private one means the guard would refuse.
	for _, ip := range ips {
		if netguard.IsPrivateIP(ip) || ip.IsLoopback() {
			// The guard would refuse to dial it; an operator-configured URL is
			// no exemption (AGENTS.md §8). Not examined, never ok (§4).
			return featuredoctor.PrereqResult{Detail: fmt.Sprintf("not examined: public_url resolves to a private address from this host (%s)", ip),
				Remediation: outside}
		}
	}
	hc := p.client()
	defer hc.CloseIdleConnections()

	// Step 1: protected resource metadata.
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	resp, err := p.get(ctx, hc, urls[0], &prm)
	if err != nil {
		return probeFail(1, urls[0], err.Error(), "check that the TLS proxy forwards /.well-known/ to Vornik and that its certificate is valid for "+u.Hostname())
	}
	if prm.Resource != resource || !containsString(prm.AuthorizationServers, base) {
		return probeFail(1, urls[0], fmt.Sprintf("resource %q, authorization_servers %q; want %q and %q", clip(prm.Resource), clip(strings.Join(prm.AuthorizationServers, " ")), resource, base),
			"set companion.oauth.public_url to exactly the address apps use, then restart")
	}
	cert := leafCert(resp)

	// Step 2: authorization server metadata.
	var asm struct {
		Issuer string `json:"issuer"`
	}
	if _, err := p.get(ctx, hc, urls[1], &asm); err != nil {
		return probeFail(2, urls[1], err.Error(), "check that the TLS proxy forwards /.well-known/ to Vornik")
	}
	if asm.Issuer != base {
		return probeFail(2, urls[1], fmt.Sprintf("issuer %q; want %q", clip(asm.Issuer), base), "set companion.oauth.public_url to exactly the address apps use, then restart")
	}

	// Step 3: an unauthenticated MCP request is challenged.
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, resource, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	r3, err := hc.Do(req)
	if err != nil {
		return probeFail(3, resource, err.Error(), "check that the TLS proxy forwards POST "+companionMCPPath+" to Vornik")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r3.Body, oauthProbeBodyCap))
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusUnauthorized || !strings.Contains(r3.Header.Get("WWW-Authenticate"), "resource_metadata=") {
		return probeFail(3, resource, fmt.Sprintf("HTTP %d, WWW-Authenticate %q; want 401 with resource_metadata", r3.StatusCode, clip(r3.Header.Get("WWW-Authenticate"))),
			"check that the TLS proxy passes the WWW-Authenticate header and the 401 through unchanged")
	}

	// Step 4: the certificate's remaining life. No certificate seen means
	// step 4 was not examined, never passed (review 8bac F3).
	if cert == nil {
		return featuredoctor.PrereqResult{Detail: "step 4 not examined: no TLS certificate was seen on " + urls[0],
			Remediation: "check that " + base + " is served over TLS by the proxy in front of Vornik"}
	}
	if left := cert.NotAfter.Sub(p.now()); left < mcpOAuthCertWarnDays*24*time.Hour {
		return probeFail(4, base, fmt.Sprintf("the certificate for %s expires %s (in %d day(s))", u.Hostname(), cert.NotAfter.UTC().Format("2006-01-02"), int(left.Hours()/24)),
			"renew the certificate; apps refuse to sign in once it expires")
	}
	return featuredoctor.PrereqResult{OK: true, Detail: "the public sign-in surface answers as apps expect at " + base}
}

// get fetches u through the cap and decodes JSON into out; a non-200, a
// redirect or an oversized body is an error.
func (p oauthSurfaceProbe) get(ctx context.Context, hc *http.Client, u string, out any) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		var cerr *tls.CertificateVerificationError
		if errors.As(err, &cerr) {
			return nil, fmt.Errorf("TLS certificate not accepted: %v", cerr.Err)
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d (want 200; redirects are not followed)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, oauthProbeBodyCap+1))
	if err != nil {
		return nil, err
	}
	if len(body) > oauthProbeBodyCap {
		return nil, fmt.Errorf("answer larger than %d KiB", oauthProbeBodyCap>>10)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return nil, fmt.Errorf("answer is not JSON: %v", err)
	}
	return resp, nil
}

func leafCert(resp *http.Response) *x509.Certificate {
	if resp == nil || resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return nil
	}
	return resp.TLS.PeerCertificates[0]
}

// clip bounds a value the probe received before it is quoted in doctor
// output (an answer may hold up to the 64 KiB cap).
func clip(v string) string {
	const limit = 200
	if len(v) <= limit {
		return v
	}
	return strings.ToValidUTF8(v[:limit], "") + "…"
}

func probeFail(step int, u, got, fix string) featuredoctor.PrereqResult {
	return featuredoctor.PrereqResult{Detail: fmt.Sprintf("step %d (%s): %s", step, u, got), Remediation: fix}
}
