package registry

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// GitHub #1225 (security and tenancy design, amendment 2026-12-21; found at
// production, a prospect's project user got 403 on their project's
// workflows): definitions a project owns, and what a project uses.

func copiesTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func copiesSwarm(id, owner string) string {
	o := ""
	if owner != "" {
		o = "owner_project: " + owner + "\ncopied_from: s\n"
	}
	return "---\nswarmId: " + id + "\n" + o + "roles:\n  - name: worker\n    model: m\n    runtime:\n      image: img\n---\n# " + id + "\n\n### worker\n\nWork.\n"
}

func copiesWorkflow(id, owner, extraStep string) string {
	o := ""
	if owner != "" {
		o = "owner_project: " + owner + "\ncopied_from: wf\n"
	}
	next := "done"
	if extraStep != "" {
		next = "hop" // the extra step is named hop; chain through it so it is reachable
	}
	return "---\nworkflowId: " + id + "\n" + o + "entrypoint: work\nsteps:\n  work:\n    type: agent\n    prompt: \"Work.\"\n    role: worker\n    on_success: " + next + "\n" + extraStep + "terminals:\n  done:\n    status: COMPLETED\n---\n"
}

func TestOwnedDefinitionsReachOnlyTheirProject_1225(t *testing.T) {
	dir := copiesTree(t, map[string]string{
		"swarms/s.md":         copiesSwarm("s", ""),
		"swarms/p-s.md":       copiesSwarm("p-s", "p"),
		"workflows/wf.md":     copiesWorkflow("wf", "", ""),
		"workflows/p-wf.md":   copiesWorkflow("p-wf", "p", ""),
		"projects/p.yaml":     "projectId: p\nswarmId: p-s\ndefaultWorkflowId: p-wf\n",
		"projects/q.yaml":     "projectId: q\nswarmId: s\ndefaultWorkflowId: p-wf\n",
		"projects/r.yaml":     "projectId: r\nswarmId: p-s\ndefaultWorkflowId: wf\n",
		"projects/plain.yaml": "projectId: plain\nswarmId: s\ndefaultWorkflowId: wf\n",
	})
	reg := New()
	err := reg.Load(dir)
	if reg.GetProject("p") == nil || reg.GetProject("plain") == nil {
		t.Fatalf("the owner and an unrelated project must load: %v", err)
	}
	for _, id := range []string{"q", "r"} {
		if reg.GetProject(id) != nil {
			t.Errorf("project %s references a definition project p owns and was not stripped", id)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "p-wf") || !strings.Contains(err.Error(), "p-s") {
		t.Errorf("the warning does not name the copies: %v", err)
	}
	if w := reg.GetWorkflow("p-wf"); w == nil || w.OwnerProject != "p" || w.CopiedFrom != "wf" {
		t.Errorf("ownership fields not loaded: %+v", w)
	}
}

func TestStepIntoAnotherProjectsCopyIsInvalid_1225(t *testing.T) {
	dir := copiesTree(t, map[string]string{
		"swarms/s.md":       copiesSwarm("s", ""),
		"workflows/wf.md":   copiesWorkflow("wf", "", ""),
		"workflows/p-wf.md": copiesWorkflow("p-wf", "p", ""),
		// A shared workflow whose step delegates into p's copy.
		"workflows/leaky.md": copiesWorkflow("leaky", "", "  hop:\n    type: agent\n    prompt: \"x\"\n    role: worker\n    delegated_workflow: p-wf\n    on_success: done\n"),
		// p's own workflow may name p's copy.
		"workflows/p-own.md": copiesWorkflow("p-own", "p", "  hop:\n    type: agent\n    prompt: \"x\"\n    role: worker\n    delegated_workflow: p-wf\n    on_success: done\n"),
		"projects/p.yaml":    "projectId: p\nswarmId: s\ndefaultWorkflowId: p-own\n",
		"projects/q.yaml":    "projectId: q\nswarmId: s\ndefaultWorkflowId: leaky\n",
	})
	reg := New()
	_ = reg.Load(dir)
	if reg.GetWorkflow("leaky") != nil {
		t.Error("a shared workflow naming p's copy in a step was not stripped")
	}
	if reg.GetProject("q") != nil {
		t.Error("the project using the stripped workflow still loads")
	}
	if reg.GetWorkflow("p-own") == nil || reg.GetProject("p") == nil {
		t.Error("p's own workflow naming p's copy must stay valid")
	}
}

func TestWorkflowsUsedBy_1225(t *testing.T) {
	dir := copiesTree(t, map[string]string{
		"swarms/s.md":        copiesSwarm("s", ""),
		"workflows/main.md":  copiesWorkflow("main", "", "  hop:\n    type: agent\n    prompt: \"x\"\n    role: worker\n    delegated_workflow: leaf\n    on_success: done\n"),
		"workflows/leaf.md":  copiesWorkflow("leaf", "", ""),
		"workflows/cand.md":  copiesWorkflow("cand", "", ""),
		"workflows/other.md": copiesWorkflow("other", "", ""),
		"projects/p.yaml":    "projectId: p\nswarmId: s\ndefaultWorkflowId: main\nadaptiveCandidateWorkflows: [cand]\n",
	})
	reg := New()
	if err := reg.Load(dir); err != nil {
		t.Fatal(err)
	}
	p := reg.GetProject("p")
	got := reg.WorkflowsUsedBy(p)
	sort.Strings(got)
	if strings.Join(got, ",") != "cand,leaf,main" {
		t.Fatalf("WorkflowsUsedBy = %v, want cand,leaf,main", got)
	}
	direct := ProjectFileWorkflowRefs(p)
	sort.Strings(direct)
	if strings.Join(direct, ",") != "cand,main" {
		t.Fatalf("ProjectFileWorkflowRefs = %v, want cand,main", direct)
	}
}
