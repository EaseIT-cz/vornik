package projectarchive

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1156 (found at production): deleting an agent's home project through
// the archive left its swarm and workflow files behind, and no record said so.
func TestSweeper1156_DefinitionsOfADeletedProject(t *testing.T) {
	due := registry.ProjectLifecycle{Status: "archived", ScheduledDeleteAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
	step := func(target string) map[string]registry.WorkflowStep {
		return map[string]registry.WorkflowStep{"s": {DelegatedWorkflow: target}}
	}
	projects := map[string]*registry.Project{
		"hermes--home":  {ID: "hermes--home", SwarmID: "hermes--home", DefaultWorkflowID: "hermes--home--run", Lifecycle: due},
		"hermes--other": {ID: "hermes--other", SwarmID: "hermes--other", DefaultWorkflowID: "hermes--other--run"},
		"shop":          {ID: "shop", SwarmID: "shop-swarm", DefaultWorkflowID: "shop-copy", AdaptiveCandidateWorkflows: []string{"adaptive", "solo"}, Lifecycle: due},
		"stays":         {ID: "stays", SwarmID: "team", DefaultWorkflowID: "adaptive"},
	}
	workflows := map[string]*registry.Workflow{
		"hermes--home--run":    {ID: "hermes--home--run"},
		"hermes--home--spare":  {ID: "hermes--home--spare"},
		"hermes--home--shared": {ID: "hermes--home--shared"},
		"hermes--other--run":   {ID: "hermes--other--run", Steps: step("hermes--home--shared")},
		"shop-copy":            {ID: "shop-copy", OwnerProject: "shop"},
		"adaptive":             {ID: "adaptive"},
		"solo":                 {ID: "solo"},
	}
	swarms := map[string]*registry.Swarm{
		"hermes--home": {ID: "hermes--home"}, "hermes--other": {ID: "hermes--other"}, "shop-swarm": {ID: "shop-swarm"}, "team": {ID: "team"},
	}
	reg := newTestRegistry(projects)
	registry.SeedWorkflowsForTest(reg, workflows)
	registry.SeedSwarmsForTest(reg, swarms)

	dir := t.TempDir()
	write := func(rel string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for id := range projects {
		write("projects/" + id + ".yaml")
	}
	for id := range workflows {
		write("workflows/" + id + ".md")
	}
	for id := range swarms {
		write("swarms/" + id + ".md")
	}

	audit := &stubAudit{}
	s := NewSweeper(Config{Registry: reg, DataDeleter: &stubDeleter{}, ConfigDir: dir, ArtifactBasePath: t.TempDir(), AuditRepo: audit, Logger: zerolog.Nop()})
	s.sweepOnce(context.Background())

	var got []string
	for _, kind := range []string{"projects", "swarms", "workflows"} {
		entries, err := os.ReadDir(filepath.Join(dir, kind))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			got = append(got, kind+"/"+e.Name())
		}
	}
	want := []string{
		"projects/hermes--other.yaml", "projects/stays.yaml",
		"swarms/hermes--other.md", "swarms/shop-swarm.md", "swarms/team.md",
		"workflows/adaptive.md", "workflows/hermes--home--shared.md", "workflows/hermes--other--run.md", "workflows/solo.md",
	}
	if !slices.Equal(got, want) {
		t.Errorf("files left:\n got %v\nwant %v", got, want)
	}

	// The operator is told what an ordinary project left unused; the audit
	// row says what went.
	if o, ok := s.LastOutcome("shop"); !ok || o.Err != nil || !slices.Equal(o.Unused, []string{"swarm shop-swarm", "workflow solo"}) {
		t.Errorf("outcome %+v", o)
	}
	found := false
	for _, row := range audit.rows {
		if row.Action != "project.deleted" || row.Target != "hermes--home" {
			continue
		}
		found = true
		removed := auditPayload(t, row)["definitions_removed"].([]any)
		if len(removed) != 3 || removed[0] != "swarm hermes--home" || removed[1] != "workflow hermes--home--run" || removed[2] != "workflow hermes--home--spare" {
			t.Errorf("audit: removed %v", removed)
		}
	}
	if !found {
		t.Error("no project.deleted row for hermes--home")
	}
}
