//go:build e2e_journeys

package journeys

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/test/e2e/testbed"
)

// The administrator does what the doctor advises: `credential import-env
// --apply` moves the secrets from the env files into the encrypted store. The
// next start then failed on this host (production, 2026-12-28 16:29, GitHub
// #1604): the Slack bot token was read from the environment only, and one
// project's channel stops the whole daemon. The running daemon hides it, so
// only a restart shows it. The log collector's token had the same fault.
func TestServicesStartWithSecretsOnlyInTheStore(t *testing.T) {
	if !testbed.HasEnterprise() {
		t.Skip("the Community Edition has no credential store")
	}
	arrived := make(chan struct{}, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer stored-collector" {
			select {
			case arrived <- struct{}{}:
			default:
			}
		}
	}))
	t.Cleanup(collector.Close)

	w := testbed.StartRelease(t, testbed.ThisTree(t, true), testbed.Options{Enterprise: true})
	m := &machine{World: w}
	m.storeCredential(t, "E2E_COLLECTOR", "stored-collector")
	w.Stop()

	config := filepath.Join(w.Dir, "vornik.yaml")
	replaceIn(t, config, "logging:\n", "logging:\n  forward:\n    enabled: true\n    scopes: [http, app]\n    flush_interval: 1s\n    http:\n      enabled: true\n      url: \""+
		collector.URL+"\"\n      bearer_token_env: E2E_COLLECTOR\n")
	replaceIn(t, config, "telegram:\n  enabled: false\n", "telegram:\n  enabled: false\n  bot_token: \"${E2E_TELEGRAM}\"\n")
	project := filepath.Join(w.Configs, "projects", testbed.Shop+".yaml")
	yaml, err := os.ReadFile(project)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, project, string(yaml)+`
slack:
  team_id: T0E2E
  signing_secret_env: E2E_SLACK_SIGNING
  bot_token_env: E2E_SLACK_BOT
email:
  imap_host: 127.0.0.1
  imap_port: 1
  imap_username: shop
  imap_password_env: E2E_IMAP
  smtp_host: 127.0.0.1
  smtp_port: 1
  smtp_username: shop
  smtp_password_env: E2E_SMTP
  from_address: shop@example.com
  sender_allowlist: [example.com]
`)
	env := filepath.Join(w.Dir, "secrets", "env")
	names := []string{"E2E_SLACK_SIGNING", "E2E_SLACK_BOT", "E2E_IMAP", "E2E_SMTP", "E2E_TELEGRAM"}
	putFile(t, env, strings.Join(names, "=of-this-test\n")+"=of-this-test\n")
	w.StartAgain(t)

	ctl(t, w, "credential", "import-env", "--apply")
	left, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.Contains(string(left), name+"=") {
			t.Fatalf("import-env left %s in the env file", name)
		}
	}
	w.Stop()
	w.StartAgain(t)
	readyAgain(t, w)
	testbed.Until(t, "the log collector to get the stored token", patience, func() string {
		select {
		case <-arrived:
			return ""
		default:
			return "no request with it yet"
		}
	})
}

func replaceIn(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), old) {
		t.Fatalf("%s has no %q (%v)", path, old, err)
	}
	putFile(t, path, strings.Replace(string(b), old, new, 1))
}

func putFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
