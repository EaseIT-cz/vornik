package service

// GitHub #973 (github-app-channel design, the 2026-12-01 multi-App
// amendment, item 6 in its single-App form). Found at production
// 2026-12-01: after Forget and a new App in /ui/github, GitHub's ping and
// installation event were refused 401 "signature mismatch" until a
// restart, because applyGitHubHotConfig built the registered channel only
// when none existed and the running one kept the old App's secret.
// Regression level: integration, a full container boot and real reloads.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

func registerApp973(t *testing.T, f *slackReloadFixture, appID, secret string) {
	t.Helper()
	raw, err := os.ReadFile(f.configFile)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if i := strings.Index(s, "\ngithub_app_registration:"); i >= 0 {
		s = s[:i+1]
	}
	key := writeKey(t)
	s += "github_app_registration:\n  app_id: " + appID + "\n  slug: app-" + appID + "\n  private_key_path: " + key + "\n"
	if err := os.WriteFile(f.configFile, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.GitHubAppWebhookSecretCredential, secret)
	if err := f.c.ConfigReloader.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
}

// pingStatus973 posts a ping signed with secret. GitHub names the delivering
// App in X-GitHub-Hook-Installation-Target-ID; since #975 the channel picks
// the secret by it, so the helper sends the App id the secret belongs to.
func pingStatus973(f *slackReloadFixture, secret string) int {
	return pingAs975(f, secret, appOfSecret973[secret])
}

var appOfSecret973 = map[string]string{"secret-of-the-first-app": "5983297", "secret-of-the-second-app": "6006749"}

func pingAs975(f *slackReloadFixture, secret, appID string) int {
	body := `{"zen":"hi","hook_id":1}`
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/github-app/webhook", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-GitHub-Delivery", "d-"+secret+"-"+appID)
	if appID != "" {
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", appID)
	}
	w := httptest.NewRecorder()
	f.c.serveGitHubWebhook(w, req)
	return w.Code
}

func TestReload973_AReRegisteredAppIsServedWithoutARestart(t *testing.T) {
	f := newSlackReloadFixture(t, []string{"C_A"}, []string{"U_A"})
	if f.c.githubApps == nil {
		t.Fatal("the container built no App bindings; the test proves nothing")
	}
	registerApp973(t, f, "5983297", "secret-of-the-first-app")
	if code := pingStatus973(f, "secret-of-the-first-app"); code == http.StatusUnauthorized || code == http.StatusNotFound {
		t.Fatalf("the first App's ping got %d", code)
	}
	registerApp973(t, f, "6006749", "secret-of-the-second-app")
	if code := pingStatus973(f, "secret-of-the-second-app"); code == http.StatusUnauthorized || code == http.StatusNotFound {
		t.Fatalf("the re-registered App's ping got %d after a reload: the channel kept the old secret", code)
	}
	if code := pingStatus973(f, "secret-of-the-first-app"); code != http.StatusUnauthorized {
		t.Fatalf("the forgotten App's secret still verifies (%d)", code)
	}
}

// Review d0ef F8a: forgetting the App stops serving the route at the next
// reload.
func TestReload973_AForgottenAppStopsBeingServed(t *testing.T) {
	f := newSlackReloadFixture(t, []string{"C_A"}, []string{"U_A"})
	registerApp973(t, f, "5983297", "secret-of-the-first-app")
	raw, err := os.ReadFile(f.configFile)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	s = s[:strings.Index(s, "\ngithub_app_registration:")+1]
	if err := os.WriteFile(f.configFile, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.c.ConfigReloader.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if code := pingStatus973(f, "secret-of-the-first-app"); code != http.StatusNotFound {
		t.Fatalf("a forgotten App's delivery got %d, want 404 (no channel)", code)
	}
}
