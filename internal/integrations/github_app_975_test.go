package integrations

// GitHub #975 (github-app-channel design, "Several Apps per install", items
// 1 and 7): the console registers a second App beside the first (a personal
// account's and an organisation's) and forgets one App without touching the
// other. The first App keeps the single block, its fixed key and secret; a
// further App is a github_app_registrations item with its own key file and
// secret credential.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
)

func orgApp975() *github.ManifestApp {
	return &github.ManifestApp{ID: 77, Slug: "vornik-org", Name: "Vornik (org)", Owner: "org",
		HTMLURL: "https://github.com/apps/vornik-org", PEM: "-----BEGIN RSA PRIVATE KEY-----\norg\n-----END RSA PRIVATE KEY-----\n",
		WebhookSecret: "wh-org"}
}

func TestGitHubApp975_ASecondAppIsAListItemWithItsOwnKeyAndSecret(t *testing.T) {
	ctx, who := context.Background(), persistence.AdminAuditEntry{Principal: "operator:o1"}
	d, creds, _ := deps802(t)
	if err := RegisterGitHubApp(ctx, d, app802(), "", who); err != nil {
		t.Fatal(err)
	}
	if err := RegisterGitHubApp(ctx, d, orgApp975(), "https://api.github.com", who); err != nil {
		t.Fatalf("a second App was refused: %v", err)
	}
	if err := config.ValidateFile(d.ConfigPath); err != nil {
		t.Fatalf("config no longer validates: %v", err)
	}
	apps := ReadGitHubAppRegistrations(d.ConfigPath)
	if len(apps) != 2 || apps[0].AppID != 42 || apps[1].AppID != 77 {
		t.Fatalf("apps = %+v", apps)
	}
	key := filepath.Join(d.SecretsDir, "github-app-77.pem")
	if apps[1].PrivateKeyPath != key || apps[1].WebhookSecretCredential != config.GitHubAppWebhookSecretCredential+"_77" {
		t.Fatalf("the second App = %+v", apps[1])
	}
	if st, err := os.Stat(key); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the second App's key: %v", err)
	}
	if creds.vals[config.GitHubAppWebhookSecretCredential+"_77"] != "wh-org" || creds.vals[config.GitHubAppWebhookSecretCredential] != "wh-secret" {
		t.Fatalf("secrets = %v", creds.vals)
	}
	if err := RegisterGitHubApp(ctx, d, orgApp975(), "", who); !errors.Is(err, ErrGitHubAppExists) {
		t.Fatalf("registering App 77 again = %v, want ErrGitHubAppExists", err)
	}
	third := orgApp975()
	third.ID = 88
	if err := RegisterGitHubApp(ctx, d, third, "https://ghes.example/api/v3", who); !errors.Is(err, ErrGitHubAppOtherAPI) {
		t.Fatalf("an App on another GitHub API = %v, want ErrGitHubAppOtherAPI", err)
	}
}

func TestGitHubApp975_ForgettingOneAppLeavesTheOther(t *testing.T) {
	ctx, who := context.Background(), persistence.AdminAuditEntry{}
	for name, forget := range map[string]int64{"the list App": 77, "the first App": 42} {
		d, creds, _ := deps802(t)
		if err := RegisterGitHubApp(ctx, d, app802(), "", who); err != nil {
			t.Fatal(err)
		}
		if err := RegisterGitHubApp(ctx, d, orgApp975(), "", who); err != nil {
			t.Fatal(err)
		}
		if err := ForgetGitHubApp(ctx, d, forget, who); err != nil {
			t.Fatalf("%s: forget: %v", name, err)
		}
		if err := config.ValidateFile(d.ConfigPath); err != nil {
			t.Fatalf("%s: config no longer validates: %v", name, err)
		}
		apps := ReadGitHubAppRegistrations(d.ConfigPath)
		keep, keepKey, goneKey := int64(42), filepath.Join(d.SecretsDir, "github-app.pem"), filepath.Join(d.SecretsDir, "github-app-77.pem")
		keepCred, goneCred := config.GitHubAppWebhookSecretCredential, config.GitHubAppWebhookSecretCredential+"_77"
		if forget == 42 {
			keep, keepKey, goneKey, keepCred, goneCred = 77, goneKey, keepKey, goneCred, keepCred
		}
		if len(apps) != 1 || apps[0].AppID != keep {
			t.Fatalf("%s: apps after forget = %+v, want only App %d", name, apps, keep)
		}
		if _, err := os.Stat(goneKey); !os.IsNotExist(err) {
			t.Errorf("%s: the forgotten App's key is still there", name)
		}
		if _, err := os.Stat(keepKey); err != nil {
			t.Errorf("%s: the remaining App's key is gone: %v", name, err)
		}
		if _, ok := creds.vals[goneCred]; ok {
			t.Errorf("%s: the forgotten App's secret is still stored", name)
		}
		if _, ok := creds.vals[keepCred]; !ok {
			t.Errorf("%s: the remaining App's secret is gone", name)
		}
		if err := ForgetGitHubApp(ctx, d, 999, who); err != nil {
			t.Errorf("%s: forgetting an App that is not registered = %v, want nothing", name, err)
		}
	}
}

// Review 1257 F1: a config file that does not parse refuses a register; it is
// never read as "no App yet", which would write a further App as the first.
func TestGitHubApp975_RegisterRefusesAFileThatDoesNotParse(t *testing.T) {
	d, _, _ := deps802(t)
	if err := os.WriteFile(d.ConfigPath, []byte("github_app_registrations: [\n  - app_id: 42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RegisterGitHubApp(context.Background(), d, orgApp975(), "", persistence.AdminAuditEntry{}); err == nil {
		t.Fatal("a register over a file that does not parse succeeded")
	}
	if _, err := os.Stat(filepath.Join(d.SecretsDir, "github-app.pem")); !os.IsNotExist(err) {
		t.Fatal("the refused register wrote the first App's key file")
	}
}

// Review 1257 F2: a forget whose entry is already gone still removes that
// App's key file and secret, so a forget that failed half way can be retried.
func TestGitHubApp975_ARetriedForgetRemovesTheLeftovers(t *testing.T) {
	ctx, who := context.Background(), persistence.AdminAuditEntry{}
	d, creds, _ := deps802(t)
	if err := RegisterGitHubApp(ctx, d, app802(), "", who); err != nil {
		t.Fatal(err)
	}
	if err := RegisterGitHubApp(ctx, d, orgApp975(), "", who); err != nil {
		t.Fatal(err)
	}
	// The entry of App 77 is gone, its key and secret are left (a forget that
	// failed after writing the config).
	raw, _ := os.ReadFile(d.ConfigPath)
	out, _, err := config.RemoveYAMLListItemByField(raw, "github_app_registrations", "app_id", "77")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.ConfigPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ForgetGitHubApp(ctx, d, 77, who); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.SecretsDir, "github-app-77.pem")); !os.IsNotExist(err) {
		t.Error("the leftover key file of App 77 is still there")
	}
	if _, ok := creds.vals[config.GitHubAppWebhookSecretCredential+"_77"]; ok {
		t.Error("the leftover secret of App 77 is still stored")
	}
	// The first App, still registered, keeps its fixed key and secret.
	if _, err := os.Stat(filepath.Join(d.SecretsDir, "github-app.pem")); err != nil {
		t.Errorf("the first App's key was removed: %v", err)
	}
	if _, ok := creds.vals[config.GitHubAppWebhookSecretCredential]; !ok {
		t.Error("the first App's secret was removed")
	}
}

// Review de95 F-A: a leftover cleanup never removes a name a remaining entry
// still uses, even one written by hand with the fixed names.
func TestGitHubApp975_ALeftoverCleanupKeepsNamesStillInUse(t *testing.T) {
	ctx, who := context.Background(), persistence.AdminAuditEntry{}
	d, creds, _ := deps802(t)
	key := filepath.Join(d.SecretsDir, "github-app.pem")
	if err := os.MkdirAll(d.SecretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("K"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds.vals = map[string]string{config.GitHubAppWebhookSecretCredential: "s"}
	cfg := "github_app_registrations:\n  - app_id: 55\n    private_key_path: " + key + "\n    webhook_secret_credential: " +
		config.GitHubAppWebhookSecretCredential + "\n"
	if err := os.WriteFile(d.ConfigPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ForgetGitHubApp(ctx, d, 999, who); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); err != nil {
		t.Fatalf("a key a remaining entry names was removed: %v", err)
	}
	if _, ok := creds.vals[config.GitHubAppWebhookSecretCredential]; !ok {
		t.Fatal("a credential a remaining entry names was removed")
	}
}
