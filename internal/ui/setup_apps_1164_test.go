package ui

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// GitHub #1164 (found at production, 2026-12-18): setup never mentioned app
// connections, so Claude found no sign-in service. Lower because: no browser
// runs in the unit lane; this reads the rendered page.
func TestSetupPage1164_ConnectAIApps(t *testing.T) {
	page := func(change func(*config.Config), accounts bool) string {
		cfg := &config.Config{}
		cfg.Telegram.DispatcherProjectID = "assistant-project"
		change(cfg)
		body := renderSetup758(t, NewServer(WithOnboardingDetector(onboarding.Detector{Config: cfg}),
			WithProjectRegistry(newAssistantRegistry(t)), WithCompanionOAuthAccounts(func() bool { return accounts })))
		apps, hello := strings.Index(body, `<details id="apps"`), strings.Index(body, `<section id="hello-step"`)
		if apps < strings.Index(body, `id="memory-step"`) || apps > hello {
			t.Fatal("the apps step is not between memory and hello")
		}
		return body[apps:hello]
	}
	for name, c := range map[string]struct {
		change   func(*config.Config)
		accounts bool
		want     []string
		not      []string
	}{
		"Enterprise": {func(c *config.Config) { c.Server.PublicBaseURL = "https://v.example/" }, true,
			[]string{`value="https://v.example"`, `data-choices="1"`, `<option value="assistant-project" selected>`, `id="apps-remember" checked`, `id="apps-start-work" class`, "Everyone who may use the project"},
			[]string{"apps-connector", "a companion key"}},
		"Enterprise with an entry": {func(c *config.Config) {
			c.Companion.OAuth.MemberDefault = &config.CompanionOAuthMemberDefault{Project: "p"}
		}, true, []string{`data-choices="0"`, "stays as it is"}, []string{"apps-project", "apps-start-work"}},
		"Community": {func(c *config.Config) { c.Server.PublicBaseURL = "http://v.example" }, false,
			[]string{`value=""`, `data-choices="0"`, "everything that key can"}, []string{"apps-project", "the account they use"}},
		"on": {func(c *config.Config) {
			c.Companion.OAuth.Enabled, c.Companion.OAuth.PublicURL = true, "https://v.example/"
		}, true, []string{"<code id=\"apps-connector\">https://v.example/api/v1/mcp/companion</code>"}, []string{"apps-form"}},
	} {
		got := page(c.change, c.accounts)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: the step lacks %q", name, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: the step shows %q", name, w)
			}
		}
	}
	js := setupJS1184(t)
	for _, w := range []string{"post('/api/v1/setup/connect-apps'", "V.applyAndWait(say)", "form.dataset.choices === '1'", "r.body.connector_url"} {
		if !strings.Contains(js, w) {
			t.Errorf("setup.js lacks %q", w)
		}
	}
}
