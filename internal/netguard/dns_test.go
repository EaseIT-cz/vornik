package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// GitHub #1666: the DNS branch of publicIPsForHost and the checked-IP dial
// in dialContext were never exercised — every existing test used IP literals
// or replaced DialContext wholesale. These tests inject a fake resolver and
// a recording dial so a hostname resolving to a private address is refused
// with no real DNS and no network. Found at: review.
func ipAddr(s string) net.IPAddr {
	return net.IPAddr{IP: net.ParseIP(s)}
}

func fakeLookup(m map[string][]net.IPAddr, err error) func(context.Context, string) ([]net.IPAddr, error) {
	return func(_ context.Context, host string) ([]net.IPAddr, error) {
		if err != nil {
			return nil, err
		}
		addrs, ok := m[host]
		if !ok {
			return nil, fmt.Errorf("no such host %q", host)
		}
		return addrs, nil
	}
}

// installSeams replaces the resolver and dial seams and restores the real
// ones when the test ends.
func installSeams(t *testing.T, lookup func(context.Context, string) ([]net.IPAddr, error), dial func(context.Context, string, string) (net.Conn, error)) {
	t.Helper()
	oldLookup, oldDial := lookupIPAddr, dialAddr
	lookupIPAddr, dialAddr = lookup, dial
	t.Cleanup(func() { lookupIPAddr, dialAddr = oldLookup, oldDial })
}

type recordingDial struct {
	calls []string
	// failFirst, when >0, fails that many initial dials before succeeding.
	failFirst int
	// forwardTo, when set, dials that address instead of returning a pipe,
	// so a test can serve real HTTP through the checked-IP dial.
	forwardTo string
}

func (d *recordingDial) dial(_ context.Context, _, addr string) (net.Conn, error) {
	d.calls = append(d.calls, addr)
	if d.failFirst > 0 {
		d.failFirst--
		return nil, errors.New("dial refused")
	}
	if d.forwardTo != "" {
		return (&net.Dialer{}).DialContext(context.Background(), "tcp", d.forwardTo)
	}
	a, b := net.Pipe()
	_ = b.Close()
	return a, nil
}

func TestPublicIPsForHost_AllPrivate(t *testing.T) {
	installSeams(t, fakeLookup(map[string][]net.IPAddr{
		"attacker.example": {ipAddr("10.0.0.1"), ipAddr("169.254.169.254")},
	}, nil), new(recordingDial).dial)

	if _, err := publicIPsForHost(context.Background(), "attacker.example"); err == nil {
		t.Fatal("publicIPsForHost(attacker.example -> private) = nil, want error")
	}
	if err := ValidateURL(context.Background(), "http://attacker.example/latest/meta-data/"); err == nil {
		t.Fatal("ValidateURL(attacker.example -> private) = nil, want error")
	}

	rec := &recordingDial{}
	installSeams(t, fakeLookup(map[string][]net.IPAddr{
		"attacker.example": {ipAddr("10.0.0.1")},
	}, nil), rec.dial)
	if _, err := dialContext(context.Background(), "tcp", "attacker.example:80"); err == nil {
		t.Fatal("dialContext(attacker.example -> private) = nil, want error")
	}
	if len(rec.calls) != 0 {
		t.Fatalf("dial attempted %d times for a private-resolving host, want 0", len(rec.calls))
	}
}

func TestPublicIPsForHost_MixedPublicAndPrivate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		addrs []net.IPAddr
	}{
		{"private second", []net.IPAddr{ipAddr("93.184.216.34"), ipAddr("10.0.0.1")}},
		{"private first", []net.IPAddr{ipAddr("127.0.0.1"), ipAddr("93.184.216.34")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingDial{}
			installSeams(t, fakeLookup(map[string][]net.IPAddr{"mixed.example": tc.addrs}, nil), rec.dial)
			if _, err := publicIPsForHost(context.Background(), "mixed.example"); err == nil {
				t.Fatal("publicIPsForHost(mixed public/private) = nil, want error (ANY-private rule)")
			}
			if _, err := dialContext(context.Background(), "tcp", "mixed.example:443"); err == nil {
				t.Fatal("dialContext(mixed public/private) = nil, want error")
			}
			if len(rec.calls) != 0 {
				t.Fatalf("dial attempted %d times for a mixed answer, want 0", len(rec.calls))
			}
		})
	}
}

func TestDialContext_PublicOnlyDialsCheckedIP(t *testing.T) {
	installSeams(t, fakeLookup(map[string][]net.IPAddr{
		"public.example": {ipAddr("93.184.216.34"), ipAddr("93.184.216.35")},
	}, nil), new(recordingDial).dial)

	ips, err := publicIPsForHost(context.Background(), "public.example")
	if err != nil {
		t.Fatalf("publicIPsForHost(public only) = %v, want nil", err)
	}
	if len(ips) != 2 || ips[0].String() != "93.184.216.34" || ips[1].String() != "93.184.216.35" {
		t.Fatalf("publicIPsForHost = %v, want both resolved public IPs", ips)
	}

	rec := &recordingDial{}
	installSeams(t, fakeLookup(map[string][]net.IPAddr{
		"public.example": {ipAddr("93.184.216.34"), ipAddr("93.184.216.35")},
	}, nil), rec.dial)
	conn, err := dialContext(context.Background(), "tcp", "public.example:8443")
	if err != nil {
		t.Fatalf("dialContext(public only) = %v, want nil", err)
	}
	_ = conn.Close()
	if len(rec.calls) != 1 || rec.calls[0] != "93.184.216.34:8443" {
		t.Fatalf("dial calls = %v, want exactly [93.184.216.34:8443] (checked IP, not hostname)", rec.calls)
	}

	// A failed first checked IP falls through to the next public IP.
	rec2 := &recordingDial{failFirst: 1}
	installSeams(t, fakeLookup(map[string][]net.IPAddr{
		"public.example": {ipAddr("93.184.216.34"), ipAddr("93.184.216.35")},
	}, nil), rec2.dial)
	conn, err = dialContext(context.Background(), "tcp", "public.example:8443")
	if err != nil {
		t.Fatalf("dialContext(fallback) = %v, want nil", err)
	}
	_ = conn.Close()
	if len(rec2.calls) != 2 || rec2.calls[1] != "93.184.216.35:8443" {
		t.Fatalf("fallback dial calls = %v, want second dial to 93.184.216.35:8443", rec2.calls)
	}
}

func TestPublicIPsForHost_ResolverErrorAndEmpty(t *testing.T) {
	rec := &recordingDial{}
	installSeams(t, fakeLookup(nil, errors.New("no DNS")), rec.dial)
	_, err := publicIPsForHost(context.Background(), "broken.example")
	if err == nil || !strings.HasPrefix(err.Error(), `resolve host "broken.example":`) {
		t.Fatalf("publicIPsForHost(resolver error) = %v, want wrapped resolve host error", err)
	}
	if _, err := dialContext(context.Background(), "tcp", "broken.example:80"); err == nil {
		t.Fatal("dialContext(resolver error) = nil, want error")
	}
	if len(rec.calls) != 0 {
		t.Fatalf("dial attempted %d times after resolver error, want 0", len(rec.calls))
	}

	installSeams(t, fakeLookup(map[string][]net.IPAddr{"empty.example": {}}, nil), rec.dial)
	if _, err := publicIPsForHost(context.Background(), "empty.example"); err == nil || !strings.Contains(err.Error(), "resolved no addresses") {
		t.Fatalf("publicIPsForHost(empty answer) = %v, want resolved no addresses", err)
	}
	if _, err := dialContext(context.Background(), "tcp", "empty.example:80"); err == nil {
		t.Fatal("dialContext(empty answer) = nil, want error")
	}
	if len(rec.calls) != 0 {
		t.Fatalf("dial attempted %d times after empty answer, want 0", len(rec.calls))
	}
}

// A public first hop that redirects to a name resolving to a private
// address must be refused by the real CheckRedirect/dialContext, and the
// private target must never be dialed. The fake dial forwards the
// checked-IP dial to a loopback test server, so the first hop is served
// for real while the guard still sees only the fake-resolved IPs.
func TestGuardedClient_RedirectToPrivateResolvingName(t *testing.T) {
	var hits int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/start" {
			u, _ := url.Parse(server.URL)
			port := u.Port()
			http.Redirect(w, r, "http://private.example:"+port+"/secret", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	serverAddr := server.Listener.Addr().String()
	_, port, err := net.SplitHostPort(serverAddr)
	if err != nil {
		t.Fatal(err)
	}

	rec := &recordingDial{forwardTo: serverAddr}
	installSeams(t, fakeLookup(map[string][]net.IPAddr{
		"public.example":  {ipAddr("93.184.216.34")},
		"private.example": {ipAddr("169.254.169.254")},
	}, nil), rec.dial)

	client := NewGuardedClient(2 * time.Second)
	resp, err := client.Get("http://public.example:" + port + "/start")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("guarded client followed redirect to a private-resolving name, want error")
	}
	if hits != 1 {
		t.Fatalf("server hits = %d, want 1 (only the first hop)", hits)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("dial calls = %v, want exactly one dial (the public first hop)", rec.calls)
	}
}
