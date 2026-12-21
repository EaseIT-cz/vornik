package templates

import (
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1216 (control-plane hub design, amendment 2026-12-21; found at
// production: projects made from report-pipeline and docs-rag-sync had roles
// naming mcp__scraper__* and no subscription to it). With the daemon's scraper
// registered, both templates render a read-only name-only subscription; without
// it, none, so an install without the scraper withholds nothing.
func TestScraperSubscriptionFollowsTheDaemon_1216(t *testing.T) {
	cat, err := Load(filepath.Join("..", "..", "configs", "project-templates"))
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"report-pipeline", "docs-rag-sync"} {
		m, ok := cat.Get(slug)
		if !ok {
			t.Fatalf("no template %s", slug)
		}
		params := map[string][]string{"projectId": {"p1216"}}
		for _, p := range m.Parameters {
			if p.Name != "projectId" && p.Default != "" {
				params[p.Name] = []string{p.Default}
			} else if p.Required && p.Name != "projectId" {
				params[p.Name] = []string{"https://docs.example.com/a"}
			}
		}
		for _, has := range []bool{true, false} {
			cat.SetDaemonFacts(func() DaemonFacts { return DaemonFacts{Scraper: has} })
			out, err := cat.MaterialiseFilesMulti(m, params, nil)
			if err != nil {
				t.Fatalf("%s render (scraper=%v): %v", slug, has, err)
			}
			proj := out["projects/p1216.yaml"]
			// Parsed with the registry's own type, so a wrong key (an
			// ignored allowedTools exposes every tool) fails here.
			var p registry.Project
			if err := yaml.Unmarshal([]byte(proj), &p); err != nil {
				t.Fatalf("%s: rendered project does not parse: %v", slug, err)
			}
			var tools []string
			found := false
			for _, srv := range p.MCP.Servers {
				if srv.Name == "scraper" {
					found, tools = true, srv.AllowedTools
				}
			}
			if found != has {
				t.Errorf("%s with scraper=%v: subscription rendered=%v\n%s", slug, has, found, proj)
			}
			if has && strings.Join(tools, ",") != strings.Join(registry.ScraperReadOnlyTools, ",") {
				t.Errorf("%s: the subscription is not the read-only list: %v", slug, tools)
			}
		}
	}
}

// Without SetDaemonFacts (a catalog nobody wired) templates still render,
// with no subscription (code review 574c F4: fill the required parameters,
// so the render runs).
func TestUnwiredCatalogRendersWithoutTheScraper_1216(t *testing.T) {
	cat, err := Load(filepath.Join("..", "..", "configs", "project-templates"))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := cat.Get("report-pipeline")
	params := map[string][]string{"projectId": {"p1216"}}
	for _, p := range m.Parameters {
		if p.Name != "projectId" && p.Default != "" {
			params[p.Name] = []string{p.Default}
		} else if p.Required && p.Name != "projectId" {
			params[p.Name] = []string{"https://docs.example.com/a"}
		}
	}
	out, err := cat.MaterialiseFilesMulti(m, params, nil)
	if err != nil {
		t.Fatalf("an unwired catalog fails to render: %v", err)
	}
	if strings.Contains(out["projects/p1216.yaml"], "scraper") {
		t.Fatalf("an unwired catalog rendered the subscription:\n%s", out["projects/p1216.yaml"])
	}
}
