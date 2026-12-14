package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/companionauth"
)

// LLD 25 F4.1 A (GitHub #1024), end to end: vornikctl's Login against the
// real OAuth server. Login registers a device client, prints the code and
// polls; the test plays the person (types the code, approves); Login stores
// the tokens; Token then refreshes them through the server.

func TestCompanionLogin1024_EndToEndThroughTheRealServer(t *testing.T) {
	e := newOAuthEnv673(t)
	srv := httptest.NewServer(e.mux)
	t.Cleanup(srv.Close)
	// The server's public URL and the test server's URL differ; the client
	// talks to the test server, the tokens carry the configured resource.
	path := filepath.Join(t.TempDir(), "default.key")
	raw, _ := e.companionKey(nil)

	var out bytes.Buffer
	var mu sync.Mutex
	approved := false
	approve := func() {
		mu.Lock()
		defer mu.Unlock()
		if approved {
			return
		}
		m := regexp.MustCompile(`code ([0-9A-Z]{4}-[0-9A-Z]{4})`).FindStringSubmatch(out.String())
		if m == nil {
			t.Errorf("no code printed: %q", out.String())
			return
		}
		b := e.browser()
		_, flow := enterCode(b, m[1])
		b.get(oauthConsentPath + "?flow=" + flow)
		if rec := b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673); rec.Code != http.StatusOK {
			t.Errorf("approve: %d", rec.Code)
		}
		approved = true
	}
	load := func(p string) (string, error) {
		b, err := os.ReadFile(p)
		return strings.TrimSpace(string(b)), err
	}
	err := companionauth.Login(context.Background(), companionauth.LoginOptions{
		URL: srv.URL, Path: path, ClientName: "vornikctl on test", Load: load, HTTP: srv.Client(), Out: &out, Now: time.Now,
		Sleep: func(context.Context, time.Duration) error { approve(); return nil },
	})
	if err != nil {
		t.Fatalf("Login: %v (output %q)", err, out.String())
	}
	content, _ := load(path)
	f, err := companionauth.Parse(content)
	if err != nil || !e.live(f.AccessToken) {
		t.Fatalf("stored sign-in %+v %v; the access token must be live", f, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", fi.Mode().Perm())
	}
	// Force a refresh: the server rotates, the old access token stays valid
	// until it expires, the new one is live.
	tok, err := companionauth.Token(context.Background(), path, load, srv.Client(), func() time.Time { return time.Now().Add(2 * time.Hour) })
	if err != nil || tok == f.AccessToken || !e.live(tok) {
		t.Fatalf("refresh through the server: %q %v", tok, err)
	}
}
