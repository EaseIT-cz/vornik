package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
)

// GitHub #1060 (agent-administered design §19.14.12): a connector.yaml the
// operator writes after the daemon started reaches the phone's Connectors
// page on a config reload. Before, the agent admin service kept the
// catalogue it was built with until a restart, though every
// connector.yaml.example says "fill … and reload". A broken vetting file
// keeps the catalogue in place, so one typo does not take the verbs away.
func TestReloadAgentTemplates_VettingReachesThePageOnReload_1060(t *testing.T) {
	f := newAgentAdminFixture(t)
	ctx := context.Background()
	pages := connectorPages{s: f.svc}
	if views, err := pages.List(ctx); err != nil || len(views) != 0 {
		t.Fatalf("the shipped tree offers %+v, %v", views, err)
	}
	cal := newFakeMCP(t, "Bearer "+credCanary, "calendar_list_events")
	vetting := filepath.Join(f.cfgDir, "configs", "agent-templates", "recipes", "agenda", "connector.yaml")
	good := "title: \"Calendar (read)\"\nservers:\n  calendar: {url: \"" + cal.srv.URL + "\"}\nvetted: {by: \"operator\", at: \"2026-12-10\", recipe_version: 1}\n"
	if err := os.WriteFile(vetting, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}

	f.c.reloadAgentTemplates(nil)

	views, err := pages.List(ctx)
	if err != nil || len(views) != 1 || views[0].Name != "agenda" {
		t.Fatalf("after reload the page lists %+v, %v; want the vetted agenda", views, err)
	}

	// A file that does not parse refuses the whole catalogue: the reload
	// keeps the one in place, and the verbs still answer.
	if err := os.WriteFile(vetting, []byte("title: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	f.c.reloadAgentTemplates(func(m string) { warnings = append(warnings, m) })
	if len(warnings) != 1 || !strings.Contains(warnings[0], "previous recipe catalogue") {
		t.Fatalf("a broken reload warned %q; want one warning the reload reports", warnings)
	}
	views, err = pages.List(ctx)
	if err != nil || len(views) != 1 {
		t.Fatalf("after a broken reload the page lists %+v, %v; want the previous catalogue kept", views, err)
	}
	if got := f.svc.rend().ListRecipes(&agentadmin.State{}); len(got) != 3 {
		t.Fatalf("list_recipes after a broken reload: %d recipes, want 3", len(got))
	}
}

// A service not built yet is left alone: its first build reads the tree.
func TestReloadAgentTemplates_UnbuiltServiceIsANoop_1060(t *testing.T) {
	c := &Container{}
	c.reloadAgentTemplates(nil)
	if c.agentAdminSvc != nil {
		t.Fatal("a reload built the agent admin service")
	}
}

// Review d4fd F4: a confirm across a reload that changed the connector
// refuses on the shown digest; it never approves what the page did not show.
func TestReloadAgentTemplates_ConfirmAcrossAChangedConnectorRefuses_1060(t *testing.T) {
	f := newConnectorFixture(t, nil)
	ctx := context.Background()
	ch := f.choice("")
	pv, err := f.pages.Preview(ctx, "agenda", ch)
	if err != nil || pv.Refused != "" {
		t.Fatalf("preview: %+v, %v", pv, err)
	}
	other := newFakeMCP(t, "Bearer "+credCanary, "calendar_list_events")
	path := filepath.Join(f.cfgDir, "configs", "agent-templates", "recipes", "agenda", "recipe.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), f.cal.srv.URL, other.srv.URL, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.c.reloadAgentTemplates(nil)
	out, err := f.pages.Confirm(ctx, f.device, "agenda", ch, pv.Shown, map[string][]byte{"CALENDAR_TOKEN": []byte(credCanary)})
	if err != nil {
		t.Fatal(err)
	}
	if out.Refused == "" || out.Installed {
		t.Fatalf("a confirm of the page shown before the reload: %+v; want refused, nothing installed", out)
	}
}
