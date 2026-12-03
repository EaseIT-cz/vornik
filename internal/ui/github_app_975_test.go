package ui

// GitHub #975 (github-app-channel design, item 7): the console lists every
// registered App with its own Forget, offers another App beside them, and a
// change applies at once through Changed (item 6).

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

func TestGitHubApp975_TheConsoleListsEveryAppAndForgetsOne(t *testing.T) {
	r := newRig802()
	apps := []config.GitHubAppRegistration{
		{AppID: 42, Slug: "vornik-me", Owner: "me", HTMLURL: "https://github.com/apps/vornik-me", PrivateKeyPath: "/s/github-app.pem",
			WebhookSecretCredential: config.GitHubAppWebhookSecretCredential},
		{AppID: 77, Slug: "vornik-org", Owner: "org", HTMLURL: "https://github.com/apps/vornik-org", PrivateKeyPath: "/s/github-app-77.pem",
			WebhookSecretCredential: config.GitHubAppWebhookSecretCredential + "_77"},
	}
	var forgot []int64
	changed := 0
	r.srv.githubApp.Registrations = func() []config.GitHubAppRegistration { return apps }
	r.srv.githubApp.Forget = func(_ context.Context, id int64, _ persistence.AdminAuditEntry) error {
		forgot = append(forgot, id)
		return nil
	}
	r.srv.githubApp.Changed = func() { changed++ }

	body := do802(t, r.srv, http.MethodGet, "/github", adminS802, nil, "same-origin").Body.String()
	for _, want := range []string{"GitHub App vornik-me", "GitHub App vornik-org", `name="app_id" value="42"`, `name="app_id" value="77"`,
		"github.com/apps/vornik-org/installations/new", config.GitHubAppWebhookSecretCredential + "_77", "Create another GitHub App"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	rec := do802(t, r.srv, http.MethodPost, "/github/forget", adminS802, url.Values{"confirm": {"yes"}, "app_id": {"77"}}, "same-origin")
	if rec.Code != http.StatusSeeOther || len(forgot) != 1 || forgot[0] != 77 {
		t.Fatalf("forget App 77 answered %d, forgot %v", rec.Code, forgot)
	}
	if changed != 1 {
		t.Fatalf("Changed ran %d times after a forget, want 1 (a change applies at once)", changed)
	}
}
