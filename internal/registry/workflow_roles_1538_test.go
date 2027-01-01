package registry

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rolesWF(id string, step WorkflowStep) *Workflow {
	return &Workflow{ID: id, Steps: map[string]WorkflowStep{"s": step}}
}

// GitHub #1538: every way a project can come to run a workflow is checked, and
// a project that cannot reach it does not block the change.
func TestCheckWorkflowRoles_1538(t *testing.T) {
	swarm := &Swarm{ID: "sw", LeadRole: "boss", Roles: []SwarmRole{{Name: "boss"}, {Name: "coder"}}}
	full := &Swarm{ID: "full", LeadRole: "coder", Roles: []SwarmRole{{Name: "coder"}, {Name: "verifier"}}}
	changed := rolesWF("w", WorkflowStep{Type: "agent", Role: "verifier"})
	for name, tc := range map[string]struct {
		project *Project
		other   *Workflow
		changed *Workflow
		refused bool
	}{
		"default":       {&Project{DefaultWorkflowID: "w"}, nil, changed, true},
		"adaptive":      {&Project{DefaultWorkflowID: "d", AdaptiveCandidateWorkflows: []string{"w"}}, nil, changed, true},
		"delegated":     {&Project{DefaultWorkflowID: "d"}, rolesWF("d", WorkflowStep{Type: "agent", Role: "coder", DelegatedWorkflow: "w"}), changed, true},
		"branch":        {&Project{DefaultWorkflowID: "d"}, rolesWF("d", WorkflowStep{Type: "parallel", Branches: []WorkflowBranch{{Workflow: "w"}}}), changed, true},
		"called":        {&Project{DefaultWorkflowID: "d"}, rolesWF("caller", WorkflowStep{Type: "call_project", TargetProject: "p", TargetWorkflow: "w"}), changed, true},
		"not used":      {&Project{DefaultWorkflowID: "d"}, nil, changed, false},
		"plan has lead": {&Project{DefaultWorkflowID: "w"}, nil, rolesWF("w", WorkflowStep{Type: "plan", Role: "lead"}), false},
		"role present":  {&Project{DefaultWorkflowID: "w"}, nil, rolesWF("w", WorkflowStep{Type: "agent", Role: "coder"}), false},
	} {
		t.Run(name, func(t *testing.T) {
			tc.project.ID, tc.project.SwarmID = "p", "sw"
			wfs := map[string]*Workflow{"d": rolesWF("d", WorkflowStep{Type: "agent", Role: "coder"}), "w": tc.changed}
			if tc.other != nil {
				wfs[tc.other.ID] = tc.other
			}
			r := &Registry{swarms: map[string]*Swarm{"sw": swarm, "full": full}, workflows: wfs,
				projects: map[string]*Project{"p": tc.project, "fine": {ID: "fine", SwarmID: "full", DefaultWorkflowID: "w"}}}
			err := r.CheckWorkflowRoles(tc.changed)
			if errors.Is(err, ErrWorkflowRolesMissing) != tc.refused {
				t.Fatalf("CheckWorkflowRoles = %v, refused want %v", err, tc.refused)
			}
			if err != nil && (!strings.Contains(err.Error(), "project 'p'") || strings.Contains(err.Error(), "fine")) {
				t.Fatalf("the refusal names the wrong project: %v", err)
			}
		})
	}
}

// A workflow a project can run and has no roles for is reported, and the load
// stays clean: a command that refuses any load error keeps working. A loaded
// workflow has the hash of its parsed file: the apply compares the two.
func TestStagedMissingRoles_1538(t *testing.T) {
	dir := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wf := func(id, role string) string {
		return "---\nworkflowId: " + id + "\nentrypoint: a\nsteps:\n  a:\n    type: agent\n    role: " + role + "\n    prompt: do it\n    on_success: done\n    on_fail: done\nterminals:\n  done:\n    status: COMPLETED\n---\n"
	}
	write("workflows/good.md", wf("good", "coder"))
	write("workflows/bad.md", wf("bad", "verifier"))
	write("swarms/s.md", "---\nswarmId: s\nroles:\n  - name: coder\n    systemPrompt: x\n    model: m\n    runtime:\n      image: img\n---\n")
	write("projects/p.yaml", "projectId: p\nswarmId: s\ndefaultWorkflowId: good\nadaptiveCandidateWorkflows: [bad]\n")
	r := New()
	if err := r.Stage(dir); err != nil {
		t.Fatal(err)
	}
	got := r.StagedMissingRoles()
	if len(got) != 1 || !strings.Contains(got[0], "can run workflow 'bad'") || !strings.Contains(got[0], "'verifier'") {
		t.Fatalf("StagedMissingRoles = %v, want one line that names the workflow and the role", got)
	}
	if err := r.Load(dir); err != nil {
		t.Fatalf("Load = %v, want no error", err)
	}
	if r.GetProject("p") == nil {
		t.Fatal("the project was taken offline")
	}
	parsed, perr := ParseWorkflowMarkdown([]byte(wf("good", "coder")), "good.md")
	if perr != nil || parsed.Hash() != r.GetWorkflow("good").Hash() {
		t.Fatalf("the loaded workflow and its file have different hashes (%v)", perr)
	}
}
