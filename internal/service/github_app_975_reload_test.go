package service

// GitHub #975 (github-app-channel design, "Several Apps per install", items
// 2 and 6). Two Apps registered on one install, the old single block and a
// list item: each App's delivery verifies with its own secret, picked by
// X-GitHub-Hook-Installation-Target-ID; a header naming the other App, no
// header, or an unknown App is refused; forgetting the first App applies at
// the next reload without a restart. Level: integration, a full container
// boot and real reloads (the level #973 was found and tested at).

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

func writeTwoApps975(t *testing.T, f *slackReloadFixture, single bool) {
	t.Helper()
	raw, err := os.ReadFile(f.configFile)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, k := range []string{"\ngithub_app_registration:", "\ngithub_app_registrations:"} {
		if i := strings.Index(s, k); i >= 0 {
			s = s[:i+1]
		}
	}
	if single {
		s += "github_app_registration:\n  app_id: 11\n  slug: personal\n  private_key_path: " + writeKey(t) + "\n"
	}
	s += "github_app_registrations:\n  - app_id: 22\n    slug: org\n    private_key_path: " + writeKey(t) + "\n"
	if err := os.WriteFile(f.configFile, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.c.ConfigReloader.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
}

func TestReload975_TwoAppsEachVerifiedWithItsOwnSecret(t *testing.T) {
	f := newSlackReloadFixture(t, []string{"C_A"}, []string{"U_A"})
	if f.c.githubApps == nil {
		t.Fatal("the container built no App bindings; the test proves nothing")
	}
	t.Setenv(config.GitHubAppWebhookSecretCredential, "secret-personal")
	t.Setenv(config.GitHubAppWebhookSecretCredential+"_22", "secret-org")
	writeTwoApps975(t, f, true)

	served := func(code int) bool { return code != http.StatusUnauthorized && code != http.StatusNotFound }
	if code := pingAs975(f, "secret-personal", "11"); !served(code) {
		t.Fatalf("the personal App's ping got %d", code)
	}
	if code := pingAs975(f, "secret-org", "22"); !served(code) {
		t.Fatalf("the organisation App's ping got %d beside the personal App", code)
	}
	for name, c := range map[string]struct{ secret, app string }{
		"the org's signature under the personal App's id": {"secret-org", "11"},
		"no App header":  {"secret-personal", ""},
		"an unknown App": {"secret-personal", "99"},
	} {
		if code := pingAs975(f, c.secret, c.app); code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, code)
		}
	}

	// Forget the personal App: the organisation's App keeps working, with
	// no restart, and the forgotten App's secret stops verifying.
	writeTwoApps975(t, f, false)
	if code := pingAs975(f, "secret-org", "22"); !served(code) {
		t.Fatalf("after forgetting the personal App, the organisation App's ping got %d", code)
	}
	if code := pingAs975(f, "secret-personal", "11"); code != http.StatusUnauthorized {
		t.Fatalf("the forgotten App still verifies (%d)", code)
	}
}
