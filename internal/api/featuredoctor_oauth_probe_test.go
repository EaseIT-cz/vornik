package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// LLD 25 F10 (GitHub #1033 item 7): the probe behind the mcp-oauth doctor
// check. Seam tests replace only the resolver, the dialer and the TLS roots;
// the timeout, the size cap and the no-redirect rule are the production
// ones. One test goes through the real guard.

// probeServer serves a well-formed sign-in surface for https://example.com,
// with break points per step, on a certificate valid until notAfter.
type probeServer struct {
	srv                                      *httptest.Server
	hits                                     atomic.Int32
	roots                                    *x509.CertPool
	break1, break2, break3, redirect1, huge1 bool
}

func newProbeServer(t *testing.T, notAfter time.Time) *probeServer {
	t.Helper()
	p := &probeServer{}
	base := "https://example.com"
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.hits.Add(1)
		switch {
		case r.URL.Path == "/.well-known/oauth-protected-resource/api/v1/mcp/companion":
			if p.redirect1 {
				http.Redirect(w, r, "https://elsewhere.example.net/x", http.StatusFound)
				return
			}
			if p.huge1 {
				_, _ = w.Write([]byte(`{"resource":"` + strings.Repeat("a", 70<<10) + `"}`))
				return
			}
			res := base + "/api/v1/mcp/companion"
			if p.break1 {
				res = "https://other.example/api/v1/mcp/companion"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": res, "authorization_servers": []string{base}})
		case r.URL.Path == "/.well-known/oauth-authorization-server":
			iss := base
			if p.break2 {
				iss = "https://wrong.example"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": iss})
		case r.URL.Path == "/api/v1/mcp/companion" && r.Method == http.MethodPost:
			if p.break3 {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource/api/v1/mcp/companion"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	cert, pool := selfSignedFor(t, "example.com", notAfter)
	p.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)
	p.roots = pool
	return p
}

func selfSignedFor(t *testing.T, host string, notAfter time.Time) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: notAfter, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// seamProbe routes every dial to the test server and resolves example.com
// to a public address.
func (p *probeServer) seamProbe() oauthSurfaceProbe {
	addr := p.srv.Listener.Addr().String()
	return oauthSurfaceProbe{now: time.Now, seam: &oauthProbeSeam{
		resolve: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("93.184.216.34")}, nil },
		dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		roots: p.roots,
	}}
}

func TestOAuthProbe_AWellFormedSurfacePasses(t *testing.T) {
	p := newProbeServer(t, time.Now().Add(90*24*time.Hour))
	r := p.seamProbe().ProbeOAuthSurface(context.Background(), "https://example.com")
	if !r.OK {
		t.Fatalf("a well-formed surface: %+v", r)
	}
}

func TestOAuthProbe_EachStepsFailureIsNamed(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*probeServer)
		want string
	}{
		"step 1 resource":  {func(p *probeServer) { p.break1 = true }, "step 1"},
		"step 2 issuer":    {func(p *probeServer) { p.break2 = true }, "step 2"},
		"step 3 challenge": {func(p *probeServer) { p.break3 = true }, "step 3"},
		// Each names the code's own signal, so the test fails if the rule
		// it guards is removed (review 8bac F1, F2).
		"redirect":       {func(p *probeServer) { p.redirect1 = true }, "redirects are not followed"},
		"oversized body": {func(p *probeServer) { p.huge1 = true }, "larger than"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProbeServer(t, time.Now().Add(90*24*time.Hour))
			c.set(p)
			r := p.seamProbe().ProbeOAuthSurface(context.Background(), "https://example.com")
			if r.OK || !strings.Contains(r.Detail, c.want) || r.Remediation == "" {
				t.Fatalf("%+v; want a failure naming %q with a remediation", r, c.want)
			}
		})
	}
}

func TestOAuthProbe_Certificates(t *testing.T) {
	p := newProbeServer(t, time.Now().Add(10*24*time.Hour))
	r := p.seamProbe().ProbeOAuthSurface(context.Background(), "https://example.com")
	if r.OK || !strings.Contains(r.Detail, "step 4") || !strings.Contains(r.Detail, "expires") {
		t.Fatalf("a certificate expiring in 10 days: %+v", r)
	}
	p = newProbeServer(t, time.Now().Add(-time.Hour))
	r = p.seamProbe().ProbeOAuthSurface(context.Background(), "https://example.com")
	if r.OK || !strings.Contains(r.Detail, "step 1") || !strings.Contains(strings.ToLower(r.Detail), "certificate") {
		t.Fatalf("an expired certificate: %+v; want a step-1 handshake failure", r)
	}
}

// A mixed public and private result counts as private, as for the guard
// (review 8bac F5).
func TestOAuthProbe_AMixedResolutionIsNotExamined(t *testing.T) {
	p := newProbeServer(t, time.Now().Add(90*24*time.Hour))
	probe := p.seamProbe()
	probe.seam.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.5")}, nil
	}
	r := probe.ProbeOAuthSurface(context.Background(), "https://example.com")
	if r.OK || !strings.Contains(r.Detail, "private") || p.hits.Load() != 0 {
		t.Fatalf("%+v (hits %d)", r, p.hits.Load())
	}
}

func TestOAuthProbe_AHostThatDoesNotResolveIsNotExamined(t *testing.T) {
	p := newProbeServer(t, time.Now().Add(90*24*time.Hour))
	probe := p.seamProbe()
	probe.seam.resolve = func(context.Context, string) ([]net.IP, error) {
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	r := probe.ProbeOAuthSurface(context.Background(), "https://example.com")
	if r.OK || !strings.Contains(r.Detail, "not examined") || !strings.Contains(r.Detail, "does not resolve") || p.hits.Load() != 0 {
		t.Fatalf("%+v (hits %d)", r, p.hits.Load())
	}
}

// Through the real guard: a public URL that resolves to a private address
// is reported "not examined", degraded, and the server is never contacted.
func TestOAuthProbe_PrivateResolutionIsNotExaminedThroughTheRealGuard(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	r := oauthSurfaceProbe{now: time.Now}.ProbeOAuthSurface(context.Background(), srv.URL)
	if r.OK || !strings.Contains(r.Detail, "not examined") || !strings.Contains(r.Detail, "private") || hits.Load() != 0 {
		t.Fatalf("%+v (hits %d); want not examined, never ok, no request", r, hits.Load())
	}
}
