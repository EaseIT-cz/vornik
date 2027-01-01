package registry

import (
	"strings"
	"testing"
)

// GitHub #1308: a project named in missions.call_projects that a mission can
// never call is said at load, and the project still loads.
func TestRegistry_MissionCallProjectsWarnings_1308(t *testing.T) {
	const swarm = "---\nswarmId: \"s\"\nroles:\n  - name: \"coder\"\n    runtime:\n      image: \"test:latest\"\n---\n"
	const workflow = "---\nworkflowId: \"w\"\nentrypoint: \"start\"\nsteps:\n  start:\n    type: \"agent\"\n    prompt: \"do work\"\n    role: \"coder\"\n    on_success: \"done\"\nterminals:\n  done:\n    status: \"COMPLETED\"\n---\n"
	project := func(id, more string) string {
		return "projectId: \"" + id + "\"\nswarmId: \"s\"\ndefaultWorkflowId: \"w\"\n" + more
	}
	dir := t.TempDir()
	writeRegistryFixture(t, dir, map[string]string{
		"projects/home.yaml":   project("home", "canCallProjects: [\"open\", \"closed\"]\nmissions:\n  call_projects: [\"open\", \"closed\", \"nowhere\", \"barred\"]\n"),
		"projects/open.yaml":   project("open", "acceptCallsFrom: [\"home\"]\n"),
		"projects/barred.yaml": project("barred", "acceptCallsFrom: [\"home\"]\n"),
		"projects/closed.yaml": project("closed", ""),
		"swarms/s.md":          swarm,
		"workflows/w.md":       workflow,
	})
	reg := New()
	err := reg.Load(dir)
	if err == nil {
		t.Fatal("want warnings")
	}
	for _, want := range []string{"'nowhere', which does not exist", "'closed', which does not list it in acceptCallsFrom", "'barred', which is not in its own canCallProjects"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no warning %q in: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "'open'") {
		t.Errorf("a project that can be called is warned about: %v", err)
	}
	if reg.GetProject("home") == nil {
		t.Error("the project must load all the same")
	}
}
