package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/templates"
)

// GitHub #1215 (found at production, operator 2026-12-21: a new project from a
// shipped template showed "Configuration valid" red on its setup page, and
// saving the "Fix" page did not clear it). The project doctor's check is
// ResolveProjectConfig: the project, its swarm and every workflow it names
// must be in the registry. This renders every shipped template into a copy of
// the shipped config tree, loads it as the daemon does, and requires that
// nothing is stripped and the new project resolves.
// Lower because: the report came from the console; what decides the check is
// the rendered files and the registry, which this drives with no daemon.
func TestEveryShippedTemplateMakesAProjectThatResolves_1215(t *testing.T) {
	shipped := filepath.Join("..", "..", "configs")
	cat, err := templates.Load(filepath.Join(shipped, "project-templates"))
	if err != nil {
		t.Fatal(err)
	}
	// Every template directory, hidden ones included: `vornikctl init project
	// --template` creates from them too (List omits hidden templates).
	dirs, err := os.ReadDir(filepath.Join(shipped, "project-templates"))
	if err != nil {
		t.Fatal(err)
	}
	examined := 0
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		m, ok := cat.Get(d.Name())
		if !ok {
			t.Errorf("template directory %s has no loadable manifest", d.Name())
			continue
		}
		t.Run(m.Slug, func(t *testing.T) {
			projectID := "t1215-" + m.Slug
			if len(projectID) > 32 {
				projectID = projectID[:32]
			}
			params := sampleTemplateParams(m, projectID)
			var rendered map[string]string
			if m.NeedsMultiValue() {
				rendered, err = cat.MaterialiseFilesMulti(m, params, nil)
			} else {
				flat := map[string]string{}
				for k, v := range params {
					flat[k] = v[len(v)-1]
				}
				rendered, err = cat.MaterialiseFiles(m, flat)
			}
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			tmp := t.TempDir()
			for _, sub := range []string{"projects", "swarms", "workflows"} {
				if err := copyRegistryDir(filepath.Join(shipped, sub), filepath.Join(tmp, sub)); err != nil {
					t.Fatal(err)
				}
			}
			for target, body := range rendered {
				p := filepath.Join(tmp, target)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			reg := newCLIRegistry(tmp)
			if err := reg.Load(tmp); err != nil {
				t.Fatalf("the registry load with this template's files reports: %v", err)
			}
			if _, _, _, err := reg.ResolveProjectConfig(projectID); err != nil {
				t.Errorf("the new project does not resolve (the doctor's Configuration valid): %v", err)
			}
		})
		examined++
	}
	if examined < 10 {
		t.Fatalf("examined %d templates, want the 10 shipped", examined)
	}
}

// sampleTemplateParams fills a template's parameters the way a person would:
// the project id, each default, and a plausible value for each required
// parameter without one.
func sampleTemplateParams(m templates.Manifest, projectID string) map[string][]string {
	params := map[string][]string{"projectId": {projectID}}
	for _, p := range m.Parameters {
		if p.Name == "projectId" {
			continue
		}
		switch {
		case p.Default != "":
			params[p.Name] = []string{p.Default}
		case !p.Required:
			continue
		case p.Type == "list":
			params[p.Name] = []string{"https://docs.example.com/guide"}
		case p.Type == "enum" && len(p.Options) > 0:
			params[p.Name] = []string{p.Options[0]}
		case strings.Contains(p.Pattern, "/"):
			params[p.Name] = []string{"acme/widgets"}
		default:
			params[p.Name] = []string{"Sample " + p.Name}
		}
	}
	return params
}
