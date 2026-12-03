package integrations

// GitHub #975: the registrations are read from the file as it is now. The old
// single block reads as the first App, list items follow, and the singular
// reader keeps returning the first App, so single-App callers are unchanged.

import (
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/config"
)

func TestReadGitHubAppRegistrations975(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "github_app_registration:\n  app_id: 11\n  slug: personal\n  private_key_path: /s/github-app.pem\n" +
		"github_app_registrations:\n  - app_id: 22\n    slug: org\n    private_key_path: /s/github-app-22.pem\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	apps := ReadGitHubAppRegistrations(path)
	if len(apps) != 2 || apps[0].AppID != 11 || apps[1].AppID != 22 {
		t.Fatalf("apps = %+v", apps)
	}
	if apps[0].WebhookSecretCredential != config.GitHubAppWebhookSecretCredential ||
		apps[1].WebhookSecretCredential != config.GitHubAppWebhookSecretCredential+"_22" {
		t.Fatalf("secret credentials = %q, %q", apps[0].WebhookSecretCredential, apps[1].WebhookSecretCredential)
	}
	if got := ReadGitHubAppRegistration(path); got.AppID != 11 {
		t.Fatalf("the singular reader returned %+v, want the first App", got)
	}
	keys := GitHubAppKeyPaths(path, "/s")
	if len(keys) != 3 || keys[0] != "/s/github-app.pem" {
		t.Fatalf("key paths = %v (the fixed instance path first, then every App's)", keys)
	}
	for _, want := range []string{"/s/github-app.pem", "/s/github-app-22.pem"} {
		if !contains(keys[1:], want) {
			t.Fatalf("key paths %v miss %s", keys, want)
		}
	}
	if len(ReadGitHubAppRegistrations(filepath.Join(t.TempDir(), "absent.yaml"))) != 0 {
		t.Fatal("an unreadable file must read as no registration")
	}
}

// Review c992 F1: a config file that does not parse (a write in progress, a
// hand edit) never narrows the guard: the last parsed key paths are kept, and
// every github-app*.pem file in the secrets directory is protected anyway.
func TestGitHubAppKeyPaths975_AMalformedFileNeverNarrowsTheGuard(t *testing.T) {
	dir, secrets := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	elsewhere := filepath.Join(dir, "keys", "org.pem") // named only by the config
	consoleKey := filepath.Join(secrets, "github-app-33.pem")
	if err := os.WriteFile(consoleKey, []byte("K"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := "github_app_registrations:\n  - app_id: 22\n    private_key_path: " + elsewhere + "\n"
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	has := func(paths []string, want string) bool {
		for _, p := range paths {
			if p == want {
				return true
			}
		}
		return false
	}
	if keys := GitHubAppKeyPaths(path, secrets); !has(keys, elsewhere) || !has(keys, consoleKey) {
		t.Fatalf("parsed file: key paths %v miss the named key or the console's key", keys)
	}
	if err := os.WriteFile(path, []byte("github_app_registrations: [\n  - app_id: 22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if keys := GitHubAppKeyPaths(path, secrets); !has(keys, elsewhere) || !has(keys, consoleKey) {
		t.Fatalf("malformed file narrowed the guard: key paths %v", keys)
	}
	// Review 7582 F1: a file that parses with the entry missing (truncated
	// mid-write) does not narrow it either.
	if err := os.WriteFile(path, []byte("github_app_registrations: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if keys := GitHubAppKeyPaths(path, secrets); !has(keys, elsewhere) {
		t.Fatalf("a truncated but valid file narrowed the guard: key paths %v", keys)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
