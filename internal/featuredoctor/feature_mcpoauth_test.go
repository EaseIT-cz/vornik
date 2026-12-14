package featuredoctor

import (
	"context"
	"strings"
	"testing"
)

// LLD 25 F10 (GitHub #1033 item 7): the mcp-oauth feature checks the public
// sign-in surface. These tests cover the feature layer: registration, the
// public_url prerequisite, and that Verify reports what the prober says
// (the prober itself is tested in internal/api).

type stubOAuthProbe struct {
	got    string
	result PrereqResult
}

func (p *stubOAuthProbe) ProbeOAuthSurface(_ context.Context, publicURL string) PrereqResult {
	p.got = publicURL
	return p.result
}

func findFeature(t *testing.T, id string) Feature {
	t.Helper()
	for _, f := range Registry() {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("feature %q is not in the registry", id)
	return Feature{}
}

func TestMCPOAuth_RegisteredWithItsGateAndRefs(t *testing.T) {
	f := findFeature(t, "mcp-oauth")
	if len(f.Gates) != 1 || f.Gates[0].Key != "companion.oauth.enabled" || f.Gates[0].EnableTo != true {
		t.Fatalf("gates %+v", f.Gates)
	}
	if f.Apply != RestartRequired || f.IsEnterprise() || f.DocRef != "docs/public/guides/connectors.md" ||
		f.LLDRef != "https://docs.vornik.io" {
		t.Fatalf("feature %+v", f)
	}
}

func TestMCPOAuth_PublicURLPrerequisite(t *testing.T) {
	for _, c := range []struct {
		url  string
		ok   bool
		want string
	}{
		{"https://vornik.example.com", true, ""},
		{"", false, "not set"},
		{"http://vornik.example.com", false, "https"},
		{"https://localhost", false, "loopback"},
		{"https://127.0.0.1", false, "loopback"},
		{"https://192.168.1.10", false, "private"},
		{"https://[::1]:8443", false, "loopback"},
		{"https://[fd12::1]", false, "private"},
		{"https://100.64.0.1", false, "private"},
		{"https://[::ffff:192.168.1.10]", false, "private"},
		{"://bad", false, "parse"},
	} {
		r := checkMCPOAuthPublicURL(context.Background(), Deps{Config: stubConfig{vals: map[string]any{"companion.oauth.public_url": c.url}}})
		if r.OK != c.ok || (!c.ok && (!strings.Contains(r.Detail, c.want) || r.Fixable || r.Remediation == "")) {
			t.Errorf("%q: %+v, want ok=%v detail containing %q, not fixable, with a remediation", c.url, r, c.ok, c.want)
		}
	}
}

func TestMCPOAuth_VerifyReportsTheProbe(t *testing.T) {
	f := findFeature(t, "mcp-oauth")
	cfg := stubConfig{vals: map[string]any{"companion.oauth.enabled": true, "companion.oauth.public_url": "https://vornik.example.com/"}}
	probe := &stubOAuthProbe{result: PrereqResult{OK: false, Detail: "not examined: public_url resolves to a private address from this host", Remediation: "run the requests from outside"}}
	r := f.Verify(context.Background(), Deps{Config: cfg, OAuthSurface: probe})
	if r.OK || !strings.Contains(r.Detail, "not examined") || probe.got != "https://vornik.example.com" {
		t.Fatalf("verify %+v (probed %q); want the probe's degraded result, URL without a trailing slash", r, probe.got)
	}
	// No prober wired: never ok (nothing was examined).
	if r := f.Verify(context.Background(), Deps{Config: cfg}); r.OK || !strings.Contains(r.Detail, "not examined") {
		t.Fatalf("verify without a prober: %+v", r)
	}
}
