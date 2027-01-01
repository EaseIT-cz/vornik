package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/integrations"
)

// GitHub #1712 (audit #1697): the Integrations page took everyone without a
// project list for the administrator, so a user of every project ("*"), a
// managed instance's owner and a plain static key could replace the
// installation's Telegram bot. They keep the channels of the projects.
func TestIntegrations1712_OnlyAnAdministratorSetsUpTheDaemonsOwn(t *testing.T) {
	probes := 0
	shipped := integrationsRegistryFunc
	t.Cleanup(func() { integrationsRegistryFunc = shipped })
	integrationsRegistryFunc = func(g integrations.DialGuard) []integrations.IntegrationKind {
		kinds := shipped(g)
		for i := range kinds {
			kinds[i].Prober = countingProber1712{&probes}
		}
		return kinds
	}
	reg, _ := integrationsProjectRegistry(t)
	s := NewServer(WithProjectRegistry(reg))
	s.operatorCapability = config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}

	withKey := func(key string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			return r.WithContext(api.ContextWithAPIKeyForTesting(api.ContextWithAuthEnabled(r.Context(), true), key))
		}
	}
	session := func(role string, projects ...string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			return r.WithContext(sessionRequest1212(http.MethodGet, "/ui/", role, projects...).Context())
		}
	}
	for _, c := range []struct {
		name  string
		as    func(*http.Request) *http.Request
		admin bool
	}{
		{"a user of every project", session("user", "*"), false},
		{"a managed instance's owner", session("tenant_admin", "*"), false},
		{"a plain static key", withKey("sk-plain"), false},
		{"an administrator", session("admin", "*"), true},
		{"an admin key", withKey("sk-operator"), true},
		{"authentication off", withAuthOff, true},
	} {
		get := func(path string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			req := c.as(httptest.NewRequest(http.MethodGet, path, nil))
			if kind, ok := strings.CutPrefix(path, "/ui/integrations/"); ok {
				kind, _, _ = strings.Cut(kind, "?")
				s.IntegrationForm(rec, req, kind)
			} else {
				s.IntegrationsCatalog(rec, req)
			}
			return rec
		}
		catalog := get("/ui/integrations").Body.String()
		require.Equal(t, c.admin, strings.Contains(catalog, "Telegram"), "%s: the Telegram tile", c.name)
		require.Contains(t, catalog, "form-demo", "%s: the project's channels", c.name)
		require.Equal(t, http.StatusOK, get("/ui/integrations/email?project=form-demo").Code, c.name)
		require.Equal(t, c.admin, get("/ui/integrations/telegram").Code == http.StatusOK, "%s: the form", c.name)

		form := url.Values{"bot_token": {"x"}, "field": {"bot_token"}}
		for action, h := range map[string]func(http.ResponseWriter, *http.Request, string){
			"probe": s.IntegrationProbe, "save": s.IntegrationSave, "recheck": s.IntegrationRecheck, "assist": s.IntegrationAssist,
		} {
			probes = 0
			rec := httptest.NewRecorder()
			h(rec, c.as(formRequest("/ui/integrations/telegram/"+action, form)), "telegram")
			if c.admin {
				require.NotEqual(t, http.StatusForbidden, rec.Code, "%s: %s", c.name, action)
				continue
			}
			require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", c.name, action)
			require.Zero(t, probes, "%s: %s reached the provider", c.name, action)
		}
	}
}

// countingProber1712 fails every probe, so that a save writes nothing.
type countingProber1712 struct{ n *int }

func (countingProber1712) Kind() string { return "counting" }

func (p countingProber1712) Probe(context.Context, integrations.CandidateConfig) integrations.ProbeResult {
	*p.n++
	return integrations.ProbeResult{Outcome: integrations.OutcomeFail}
}
