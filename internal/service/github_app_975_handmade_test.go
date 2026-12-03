package service

// GitHub #975, item 2 (review 2429 B1): hand-made github_app projects beside
// registered Apps, each in the App set by its own app_id and secret.

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/registry"
)

func handMade975(t *testing.T, id string, appID int64, secretEnv, secret string) *registry.Project {
	t.Helper()
	p := inboundOnlyProject(id)
	p.GitHubApp.AppID = appID
	p.GitHubApp.InstallationID = 100 + appID
	p.GitHubApp.WebhookSecretEnv = secretEnv
	p.GitHubApp.PrivateKeyPath = writePEM(t, filepath.Join(t.TempDir(), id+".pem"))
	t.Setenv(secretEnv, secret)
	return p
}

func registered975() *githubRegisteredOpts {
	return &githubRegisteredOpts{secret: "secret-reg-11", apps: map[int64]string{11: "secret-reg-11", 22: "secret-reg-22"}}
}

func ping975(ch interface {
	HandleWebhook(http.ResponseWriter, *http.Request)
}, secret, appID string) int {
	r := signedReq(secret, "ping", "d-"+appID+"-"+secret, []byte(`{"zen":"x"}`))
	if appID != "" {
		r.Header.Set("X-GitHub-Hook-Installation-Target-ID", appID)
	}
	w := httptest.NewRecorder()
	ch.HandleWebhook(w, r)
	return w.Code
}

func TestGitHubApp975_HandMadeAppsBesideRegisteredOnesEachVerifyWithTheirOwnSecret(t *testing.T) {
	a := handMade975(t, "hand-a", 33, "GH_975_A", "secret-hand-33")
	b := handMade975(t, "hand-b", 44, "GH_975_B", "secret-hand-44")
	ch, enabled, err := buildGitHubChannelRegistered([]*registry.Project{a, b}, nil, nil, zerolog.Nop(), registered975())
	if err != nil {
		t.Fatalf("two hand-made Apps beside two registered ones refused: %v", err)
	}
	if len(enabled) != 2 {
		t.Fatalf("enabled = %d projects", len(enabled))
	}
	for app, secret := range map[string]string{"11": "secret-reg-11", "22": "secret-reg-22", "33": "secret-hand-33", "44": "secret-hand-44"} {
		if code := ping975(ch, secret, app); code != http.StatusOK {
			t.Errorf("App %s with its own secret: %d, want 200", app, code)
		}
	}
	if code := ping975(ch, "secret-hand-33", "44"); code != http.StatusUnauthorized {
		t.Errorf("App 33's secret under App 44's id: %d, want 401", code)
	}
	if got := ch.HandMadeApps(); len(got) != 2 || got[33] != "secret-hand-33" || got[44] != "secret-hand-44" {
		t.Errorf("the channel's hand-made App set = %v", got)
	}
}

func TestGitHubApp975_AHandMadeProjectBesideRegisteredAppsNeedsItsOwnAppID(t *testing.T) {
	for name, c := range map[string]struct {
		appID int64
		field string
	}{
		"no app_id":                 {0, "github_app.app_id"},
		"a registered App's app_id": {22, "is a registered App"},
	} {
		p := handMade975(t, "hand", c.appID, "GH_975_C", "secret-hand")
		_, _, err := buildGitHubChannelRegistered([]*registry.Project{p}, nil, nil, zerolog.Nop(), registered975())
		if err == nil || !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: err = %v, want a refusal naming %q", name, err, c.field)
		}
	}
	// Review 3562 F1: an empty secret is refused where the set is built.
	if _, err := handMadeAppSet([]*registry.Project{inboundOnlyProject("e")}, []github.Config{{AppID: 55}}, nil); err == nil ||
		!strings.Contains(err.Error(), "webhook_secret_env") {
		t.Fatalf("an empty hand-made secret entered the App set: %v", err)
	}
	// With no registered App a hand-made project needs no app_id, as before.
	p := handMade975(t, "hand", 0, "GH_975_D", "secret-hand")
	if _, _, err := buildGitHubChannelRegistered([]*registry.Project{p}, nil, nil, zerolog.Nop(), nil); err != nil {
		t.Fatalf("a hand-made project alone was refused: %v", err)
	}
}

// Review 0942 F2: an App registered after boot whose id a hand-made project
// also names. The registered App wins the id; the reload says so.
func TestGitHubApp975_ARegisteredAppWinsAnIDAHandMadeProjectNames(t *testing.T) {
	set, collisions := unionAppSetsReporting(map[int64]string{33: "secret-registered"}, map[int64]string{33: "secret-hand", 44: "secret-hand-44"})
	if set[33] != "secret-registered" || set[44] != "secret-hand-44" {
		t.Fatalf("set = %v: the registered App must win id 33 and the other hand-made App stay", set)
	}
	if len(collisions) != 1 || collisions[0] != 33 {
		t.Fatalf("collisions = %v, want [33]", collisions)
	}
}
