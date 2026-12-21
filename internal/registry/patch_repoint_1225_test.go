package registry

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1225: a project copy repoints every reference the project file
// makes to the source, and every step reference in the project's own
// definitions; nothing else is touched.
func TestRepointProjectWorkflowRefs_1225(t *testing.T) {
	in := []byte(`projectId: p
# kept
swarmId: s
defaultWorkflowId: wf
adaptiveCandidateWorkflows: [wf, other]
webhooks:
  sources:
    - name: a
      workflow_id: wf
      reply_workflow_id: other
github_app:
  pr_review_workflow_id: wf
forge:
  ci:
    success_workflow_id: wf
autonomy:
  workflow_id: wf
description: "wf is mentioned in prose and must stay"
`)
	out, n, err := RepointProjectWorkflowRefs(in, "wf", "p-wf")
	if err != nil {
		t.Fatal(err)
	}
	if n != 6 {
		t.Errorf("repointed %d references, want 6", n)
	}
	var p Project
	if err := yaml.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	refs := strings.Join(ProjectFileWorkflowRefs(&p), ",")
	if strings.Contains(","+refs+",", ",wf,") || !strings.Contains(refs, "p-wf") || !strings.Contains(refs, "other") {
		t.Errorf("refs after repoint: %s", refs)
	}
	if !strings.Contains(string(out), "# kept") || !strings.Contains(string(out), "wf is mentioned in prose") {
		t.Errorf("a comment or an unrelated value changed:\n%s", out)
	}

	sw, n, err := RepointProjectSwarm([]byte("projectId: p\nswarmId: s\n"), "s", "p-s")
	if err != nil || n != 1 || !strings.Contains(string(sw), "swarmId: p-s") {
		t.Errorf("swarm repoint: n=%d err=%v\n%s", n, err, sw)
	}
}

func TestRepointStepWorkflowRefs_1225(t *testing.T) {
	fm := []byte(`workflowId: mine
steps:
  a:
    type: agent
    delegated_workflow: wf
  b:
    type: parallel
    branches:
      - workflow: wf
      - workflow: keep
  c:
    type: spawn_project
    initial_task:
      workflow: wf
`)
	out, n, err := RepointStepWorkflowRefs(fm, "wf", "p-wf")
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if strings.Contains(string(out), ": wf\n") || !strings.Contains(string(out), "workflow: keep") {
		t.Errorf("after repoint:\n%s", out)
	}
}

// The repoint key lists and the readers are two copies of one fact; each
// key the patch rewrites must be one the reader reads (GitHub #1225 review
// afbb), so a field added to one side cannot diverge silently.
func TestRepointKeysMatchTheReaders_1225(t *testing.T) {
	build := func(path []string) map[string]any {
		var v any = "wf"
		for i := len(path) - 1; i >= 0; i-- {
			if path[i] == "[]" {
				v = []any{v}
			} else {
				v = map[string]any{path[i]: v}
			}
		}
		return v.(map[string]any)
	}
	for _, path := range projectWorkflowRefPaths {
		doc := build(path)
		doc["projectId"] = "p"
		raw, _ := yaml.Marshal(doc)
		var p Project
		if err := yaml.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if got := ProjectFileWorkflowRefs(&p); len(got) != 1 || got[0] != "wf" {
			t.Errorf("project key %v is repointed but not read: %v", path, got)
		}
	}
	for _, path := range stepWorkflowRefPaths {
		raw, _ := yaml.Marshal(map[string]any{"steps": map[string]any{"a": build(path)}})
		var w Workflow
		if err := yaml.Unmarshal(raw, &w); err != nil {
			t.Fatal(err)
		}
		if got := StepWorkflowRefs(&w); len(got) != 1 || got[0] != "wf" {
			t.Errorf("step key %v is repointed but not read: %v", path, got)
		}
	}
	if len(projectWorkflowRefPaths) != 11 || len(stepWorkflowRefPaths) != 4 {
		t.Errorf("a reference key was added or removed: update both lists and ProjectFileWorkflowRefs/StepWorkflowRefs")
	}
}
