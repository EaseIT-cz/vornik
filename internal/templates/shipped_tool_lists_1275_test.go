package templates_test

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/templates"
)

// GitHub #1275: a project's allowedTools narrows its roles. No project this
// repository ships (project files, examples, and every template rendered with
// and without the daemon's scraper) may take a tool from a role of the swarm it
// ships with. On 2026-12-24, before the lists were corrected, most did.
func TestShippedProjectListsTakeNoToolFromARole_1275(t *testing.T) {
	swarms := map[string]*registry.Swarm{}
	addSwarm := func(raw, name string) {
		sw, err := registry.ParseSwarmMarkdown([]byte(raw), name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		swarms[sw.ID] = sw
	}
	files, err := filepath.Glob(filepath.Join(configsRoot, "swarms", "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no shipped swarms: %v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		addSwarm(string(raw), filepath.Base(f))
	}

	examined, withList := 0, 0
	check := func(name, raw string) {
		var p registry.Project
		if err := yaml.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sw := swarms[p.SwarmID]
		if sw == nil {
			t.Fatalf("%s: its swarm %q is not shipped, so nothing was compared", name, p.SwarmID)
		}
		examined++
		if len(p.Permissions.AllowedTools) > 0 {
			withList++
		}
		for _, role := range p.RolesLosingTools(sw) {
			t.Errorf("%s: its permissions.allowedTools takes tools from role %s", name, role)
		}
	}

	cat, err := templates.Load(filepath.Join(configsRoot, "project-templates"))
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(configsRoot, "project-templates", "*", "project.yaml.tmpl"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	for _, f := range dirs {
		slug := filepath.Base(filepath.Dir(f))
		m, ok := cat.Get(slug)
		if !ok {
			t.Fatalf("no template %s", slug)
		}
		params := map[string][]string{}
		for _, p := range m.Parameters {
			switch {
			case p.Name == "projectId":
				params[p.Name] = []string{slug} // the examples name these swarms
			case p.Default != "":
				params[p.Name] = []string{p.Default}
			case p.Name == "repo":
				params[p.Name] = []string{"owner/repo"}
			case p.Required:
				params[p.Name] = []string{"https://docs.example.com/a"}
			}
		}
		for _, scraper := range []bool{false, true} {
			cat.SetDaemonFacts(func() templates.DaemonFacts { return templates.DaemonFacts{Scraper: scraper} })
			out, err := cat.MaterialiseFilesMulti(m, params, nil)
			if err != nil {
				t.Fatalf("%s: %v", slug, err)
			}
			for path, raw := range out {
				if filepath.Dir(path) == "swarms" {
					addSwarm(raw, filepath.Base(path))
				}
			}
			check("template "+slug, out["projects/"+slug+".yaml"])
		}
	}

	for _, g := range []string{"projects/*.yaml", "projects/*.yaml.template", "examples/*.yaml"} {
		got, err := filepath.Glob(filepath.Join(configsRoot, g))
		if err != nil || len(got) == 0 {
			t.Fatalf("no shipped project files match %s: %v", g, err)
		}
		for _, f := range got {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			check(f, string(raw))
		}
	}
	t.Logf("examined %d shipped projects (each template twice), %d with a list", examined, withList)
	if withList == 0 {
		t.Fatal("no shipped project has a list: this test compared nothing")
	}
}
