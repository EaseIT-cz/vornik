package registry

import (
	"strings"
	"testing"
	"time"
)

// GitHub #606 (collaborative-steps design §2.1): `attempts` expands into N
// branches of one role and prompt, one model each; `type: decide` is valid
// only as a parallel step's join.

const attemptsWorkflowMD = `---
workflowId: "fix-best-of"
entrypoint: "attempt"
resume_after_children: true
steps:
  attempt:
    type: "parallel"
    attempts:
      role: "implementer"
      models: ["qwen3.6:35b", "gemma4:31b", "glm-5"]
    join: "decide"
    join_policy: "best_effort"
  decide:
    type: "decide"
    decide:
      candidate: "candidate.patch"
      command: "go test ./..."
      timeout: "10m"
    on_success: "done"
terminals:
  done:
    status: "COMPLETED"
---

## Prompts

### attempt

Fix the bug. Write your change as artifacts/out/candidate.patch.
`

func TestAttempts_ExpandsIntoBranchesWithModels_606(t *testing.T) {
	wf, err := ParseWorkflowMarkdown([]byte(attemptsWorkflowMD), "fix-best-of.md")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := wf.Validate("fix-best-of.md"); err != nil {
		t.Fatalf("validate: %v", err)
	}
	step := wf.Steps["attempt"]
	if len(step.Branches) != 3 {
		t.Fatalf("branches %+v, want 3", step.Branches)
	}
	for i, want := range []string{"qwen3.6:35b", "gemma4:31b", "glm-5"} {
		b := step.Branches[i]
		if b.ID != "attempt-"+string(rune('1'+i)) || b.Role != "implementer" || b.Model != want {
			t.Errorf("branch %d = %+v, want attempt-%d on %s", i, b, i+1, want)
		}
		if !strings.Contains(b.Prompt, "candidate.patch") {
			t.Errorf("branch %d prompt %q, want the step prompt", i, b.Prompt)
		}
	}
	d := wf.Steps["decide"].Decide
	if d == nil || d.EffectiveTimeout() != 10*time.Minute || d.EffectiveMaxTotal(3) != 30*time.Minute {
		t.Fatalf("decide %+v, want 10m per candidate and 30m in all", d)
	}
}

func attemptsWF(mutate func(s *WorkflowStep, d *WorkflowStep)) *Workflow {
	att := WorkflowStep{Type: "parallel", Join: "decide", Attempts: &WorkflowAttempts{Role: "implementer", Prompt: "fix it", Count: 3}}
	dec := WorkflowStep{Type: "decide", OnSuccess: "done", Decide: &WorkflowDecide{Candidate: "candidate.patch", Command: "go test ./..."}}
	mutate(&att, &dec)
	return &Workflow{ID: "w", Entrypoint: "attempt", ResumeAfterChildren: true,
		Steps:     map[string]WorkflowStep{"attempt": att, "decide": dec},
		Terminals: map[string]WorkflowTerminal{"done": {Status: "COMPLETED"}}}
}

func TestAttempts_Refusals_606(t *testing.T) {
	cases := map[string]struct {
		mutate func(s *WorkflowStep, d *WorkflowStep)
		want   string
	}{
		"models and count": {func(s, _ *WorkflowStep) { s.Attempts.Models = []string{"a", "b"} }, "models or count"},
		"neither":          {func(s, _ *WorkflowStep) { s.Attempts.Count = 0 }, "models or count"},
		"more than 5":      {func(s, _ *WorkflowStep) { s.Attempts.Count = 6 }, "at most 5"},
		"with branches":    {func(s, _ *WorkflowStep) { s.Branches = []WorkflowBranch{{ID: "x", Role: "r", Prompt: "p"}} }, "attempts or branches"},
		"no role":          {func(s, _ *WorkflowStep) { s.Attempts.Role = "" }, "role"},
		"no candidate":     {func(_, d *WorkflowStep) { d.Decide.Candidate = "" }, "candidate"},
		"candidate path":   {func(_, d *WorkflowStep) { d.Decide.Candidate = "../x.patch" }, "candidate"},
		"no evidence":      {func(_, d *WorkflowStep) { d.Decide.Command = "" }, "verifier_role"},
		"no decide block":  {func(_, d *WorkflowStep) { d.Decide = nil }, "decide"},
		"bad timeout":      {func(_, d *WorkflowStep) { d.Decide.Timeout = "soon" }, "timeout"},
		"max_total below":  {func(_, d *WorkflowStep) { d.Decide.Timeout = "10m"; d.Decide.MaxTotal = "20m" }, "max_total"},
		"over two hours":   {func(_, d *WorkflowStep) { d.Decide.Timeout = "50m" }, "2h"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wf := attemptsWF(tc.mutate)
			err := wf.expandAttempts("w.md")
			if err == nil {
				err = wf.Validate("w.md")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestDecide_OnlyAsAParallelJoin_606(t *testing.T) {
	wf := attemptsWF(func(_, d *WorkflowStep) { d.OnSuccess = "stray" })
	wf.Steps["stray"] = WorkflowStep{Type: "decide", OnSuccess: "done", Decide: &WorkflowDecide{Candidate: "c.patch", Command: "true"}}
	if err := wf.expandAttempts("w.md"); err != nil {
		t.Fatal(err)
	}
	if err := wf.Validate("w.md"); err == nil || !strings.Contains(err.Error(), "join of a parallel step") {
		t.Fatalf("a decide step outside a parallel join: %v", err)
	}
}

func TestAttempts_CountUsesTheRoleModel_606(t *testing.T) {
	wf := attemptsWF(func(_, _ *WorkflowStep) {})
	if err := wf.expandAttempts("w.md"); err != nil {
		t.Fatal(err)
	}
	if err := wf.Validate("w.md"); err != nil {
		t.Fatal(err)
	}
	for _, b := range wf.Steps["attempt"].Branches {
		if b.Model != "" {
			t.Fatalf("count without models set a model: %+v", b)
		}
	}
	d := wf.Steps["decide"].Decide
	if d.EffectiveTimeout() != 10*time.Minute || len(d.EffectiveProtected()) == 0 {
		t.Fatalf("defaults: timeout %v, protected %v", d.EffectiveTimeout(), d.EffectiveProtected())
	}
}

// The verifier path: no command, a verifier role.
func TestDecide_VerifierWithoutCommand_606(t *testing.T) {
	wf := attemptsWF(func(_, d *WorkflowStep) { d.Decide.Command = ""; d.Decide.VerifierRole = "reviewer" })
	if err := wf.expandAttempts("w.md"); err != nil {
		t.Fatal(err)
	}
	if err := wf.Validate("w.md"); err != nil {
		t.Fatalf("a verifier decide step: %v", err)
	}
}
