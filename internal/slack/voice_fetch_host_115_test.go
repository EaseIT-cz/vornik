package slack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// CE code-scanning #115, voice half (found 2026-12-07 in review, after the
// 2026-12-06 fix pinned only the image fetch): fetchSlackFileBytes sent the
// installation's bot token to whatever url_private files.info returned. A
// non-Slack https host must never be fetched with the token.
func TestFetchSlackFileBytes_RefusesANonSlackHTTPSHost_115(t *testing.T) {
	var reached int
	var sawToken string
	evil := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		sawToken = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("audio"))
	}))
	t.Cleanup(evil.Close)
	cfg := validConfig()
	cfg.HTTPClient = evil.Client() // trusts the test server, so a request would really arrive
	ch := makeChannel(t, cfg, time.Now())
	inst := ch.installationsByID["T123"]
	if inst == nil {
		t.Fatal("setup: no T123 installation")
	}
	if _, err := ch.fetchSlackFileBytes(context.Background(), inst, evil.URL+"/files-pri/clip.m4a"); err == nil {
		t.Fatal("a non-Slack https host was fetched")
	}
	if reached != 0 || sawToken != "" {
		t.Fatalf("the request reached a non-Slack host (%d times, Authorization %q)", reached, sawToken)
	}
}
