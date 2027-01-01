package companionpush

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1759 (found by reading the code while fixing #1705): a subscription
// approved before 2027.1.0 went on sending its stored credential to an http
// address. The event is still sent; the credential goes only where the
// schedule's push may send one.
func TestSubscriptionPass1759_NoCredentialOverHTTP(t *testing.T) {
	for _, c := range []struct {
		url    string
		bearer bool
	}{
		{"http://hooks.example/s3cret-path", false},
		{"http://203.0.113.7/x", false},
		{"http://homeassistant.local:8123/x", false},
		{"http://192.168.7.7:8123/x", true},
		{"http://127.0.0.1:8123/x", true},
	} {
		t.Run(c.url, func(t *testing.T) {
			e := newSubEnv(t)
			if err := e.subs.Upsert(context.Background(), persistence.CompanionSubscription{APIKeyID: e.key.ID, URL: c.url,
				TokenFrom: "secret://alpha/HOOK", Kinds: []string{"approval"}, State: "active"}); err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			p := e.pusher()
			p.cfg.Logger = zerolog.New(&logged)
			DialForTest(p, func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, e.srv.Listener.Addr().String())
			})
			p.Pass(context.Background())
			if logged.Len() != 0 {
				t.Fatalf("a pass with nothing to send logged %s", logged.String())
			}
			e.record("approval", "approved", "apr-1", "", "alpha")
			e.record("approval", "denied", "apr-2", "", "alpha")
			p.Pass(context.Background())
			want := ""
			if c.bearer {
				want = "Bearer hook-secret"
			}
			if len(e.rx.auth) != 2 || e.rx.auth[0] != want || e.rx.auth[1] != want {
				t.Fatalf("Authorization of the two events = %q, want %q", e.rx.auth, want)
			}
			if n := strings.Count(logged.String(), "not_https"); (n == 1) == c.bearer || n > 1 {
				t.Fatalf("not_https logged %d times: %s", n, logged.String())
			}
			if s := logged.String(); strings.Contains(s, "s3cret-path") || strings.Contains(s, "hook-secret") {
				t.Fatalf("the log holds a secret: %s", s)
			}
		})
	}
}

func TestMaySendBearer(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://hooks.example/x": true, "http://[::1]/x": true, "http://10.0.0.5/x": true, "http://[fd00::5]/x": true,
		"http://hooks.example/x": false, "http://localhost/x": false, "http://8.8.8.8/x": false, "ftp://hooks.example/x": false,
		"://": false, "": false,
	} {
		if got := MaySendBearer(raw); got != want {
			t.Errorf("%q: %v, want %v", raw, got, want)
		}
	}
}
