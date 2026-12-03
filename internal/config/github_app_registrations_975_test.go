package config

// GitHub #975 (github-app-channel design, "Several Apps per install", item
// 1): an install holds a list of Apps. The old single block reads as the
// first item with its fixed secret credential, so an existing install
// changes nothing; two records with one App id refuse to load.

import (
	"strings"
	"testing"
)

func TestGitHubApps975_TheOldSingleBlockIsAOneItemList(t *testing.T) {
	c := Config{GitHubAppRegistration: GitHubAppRegistration{AppID: 11, Slug: "a", PrivateKeyPath: "/s/github-app.pem"}}
	apps := c.GitHubApps()
	if len(apps) != 1 || apps[0].AppID != 11 || apps[0].PrivateKeyPath != "/s/github-app.pem" {
		t.Fatalf("apps = %+v", apps)
	}
	if apps[0].WebhookSecretCredential != GitHubAppWebhookSecretCredential {
		t.Fatalf("the old block's secret credential = %q, want %q", apps[0].WebhookSecretCredential, GitHubAppWebhookSecretCredential)
	}
	if len((Config{}).GitHubApps()) != 0 {
		t.Fatal("no registration must be an empty list")
	}
}

func TestGitHubApps975_TheListKeepsItsOrderAndNamesEachSecret(t *testing.T) {
	c := Config{
		GitHubAppRegistration: GitHubAppRegistration{AppID: 11, PrivateKeyPath: "/s/github-app.pem"},
		GitHubAppRegistrations: []GitHubAppRegistration{
			{AppID: 22, PrivateKeyPath: "/s/github-app-22.pem"},
			{AppID: 33, PrivateKeyPath: "/s/github-app-33.pem", WebhookSecretCredential: "MY_SECRET"},
		},
	}
	apps := c.GitHubApps()
	if len(apps) != 3 || apps[0].AppID != 11 || apps[1].AppID != 22 || apps[2].AppID != 33 {
		t.Fatalf("apps = %+v", apps)
	}
	if apps[1].WebhookSecretCredential != GitHubAppWebhookSecretCredential+"_22" {
		t.Fatalf("a list item without a credential names %q", apps[1].WebhookSecretCredential)
	}
	if apps[2].WebhookSecretCredential != "MY_SECRET" {
		t.Fatalf("a stated credential was replaced: %q", apps[2].WebhookSecretCredential)
	}
}

func TestGitHubApps975_OneAppIDTwiceRefusesToLoad(t *testing.T) {
	for name, c := range map[string]Config{
		"twice in the list": {GitHubAppRegistrations: []GitHubAppRegistration{
			{AppID: 22, PrivateKeyPath: "/a"}, {AppID: 22, PrivateKeyPath: "/b"}}},
		"the old block and the list": {
			GitHubAppRegistration:  GitHubAppRegistration{AppID: 22, PrivateKeyPath: "/a"},
			GitHubAppRegistrations: []GitHubAppRegistration{{AppID: 22, PrivateKeyPath: "/b"}}},
	} {
		err := c.validateGitHubApps()
		if err == nil || !strings.Contains(err.Error(), "22") {
			t.Errorf("%s: err = %v, want a refusal naming app_id 22", name, err)
		}
	}
	ok := Config{GitHubAppRegistrations: []GitHubAppRegistration{{AppID: 22, PrivateKeyPath: "/a"}, {AppID: 33, PrivateKeyPath: "/b"}}}
	if err := ok.validateGitHubApps(); err != nil {
		t.Fatalf("two distinct Apps refused: %v", err)
	}
	nokey := Config{GitHubAppRegistrations: []GitHubAppRegistration{{AppID: 22}}}
	if err := nokey.validateGitHubApps(); err == nil || !strings.Contains(err.Error(), "private_key_path") {
		t.Fatalf("a list item without a key loaded: %v", err)
	}
}

// Review c992 F3: two Apps may not share a webhook secret credential, stated
// or defaulted; the webhook verifies each App with its own secret.
func TestGitHubApps975_TwoAppsMayNotShareASecretCredential(t *testing.T) {
	c := Config{GitHubAppRegistrations: []GitHubAppRegistration{
		{AppID: 22, PrivateKeyPath: "/a"},
		{AppID: 33, PrivateKeyPath: "/b", WebhookSecretCredential: GitHubAppWebhookSecretCredential + "_22"},
	}}
	if err := c.validateGitHubApps(); err == nil || !strings.Contains(err.Error(), "webhook secret credential") {
		t.Fatalf("two Apps on one credential loaded: %v", err)
	}
}

// One webhook channel serves every registered App and its REST client dials
// one GitHub API, so registered Apps on different API bases refuse to load.
func TestGitHubApps975_RegisteredAppsShareOneAPIBase(t *testing.T) {
	c := Config{
		GitHubAppRegistration:  GitHubAppRegistration{AppID: 11, PrivateKeyPath: "/a"},
		GitHubAppRegistrations: []GitHubAppRegistration{{AppID: 22, PrivateKeyPath: "/b", APIBaseURL: "https://ghe.example/api/v3"}},
	}
	if err := c.validateGitHubApps(); err == nil || !strings.Contains(err.Error(), "api_base_url") {
		t.Fatalf("Apps on two GitHub APIs loaded: %v", err)
	}
	c.GitHubAppRegistrations[0].APIBaseURL = ""
	if err := c.validateGitHubApps(); err != nil {
		t.Fatalf("Apps on one API refused: %v", err)
	}
}
