package registry

// #949: the personal assistant answered "In three sentences, explain …" with
// "an implementation roadmap has been produced": every workflow it could
// route to produced a document (clean Fedora 45 VM, 2026-11-28). The answer
// workflow replies directly, on the swarm's writer.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28 (#949).

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAnswerWorkflow949_IsACandidateOfTheShippedAssistant(t *testing.T) {
	for _, path := range []string{
		"../../configs/projects/assistant-project.yaml",
		"../../configs/project-templates/personal-assistant/project.yaml.tmpl",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var p struct {
			Candidates []string `yaml:"adaptiveCandidateWorkflows"`
		}
		if err := yaml.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(p.Candidates) == 0 || p.Candidates[0] != "answer" {
			t.Errorf("%s: candidates %v, want answer first", path, p.Candidates)
		}
	}
	swarm, err := os.ReadFile("../../configs/swarms/assistant-swarm.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(swarm), `- name: "writer"`) {
		t.Fatal("the assistant swarm defines no writer, the role answer runs on")
	}
}

func TestAnswerWorkflow949_RepliesAndWritesNoFile(t *testing.T) {
	b, err := os.ReadFile("../../configs/workflows/answer.md")
	if err != nil {
		t.Fatal(err)
	}
	wf, err := ParseWorkflowMarkdown(b, "workflows/answer.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := wf.Validate("workflows/answer.md"); err != nil {
		t.Fatal(err)
	}
	if len(wf.Steps) != 1 {
		t.Fatalf("answer has %d steps, want one", len(wf.Steps))
	}
	step, ok := wf.Steps[wf.Entrypoint]
	// The writer's contract requires a non-empty message, which is the
	// answer; the researcher's has none, and on it the model returned no
	// answer (clean VM, 2026-11-28).
	if !ok || step.Role != "writer" {
		t.Fatalf("answer's step is %+v, want one agent step on the writer", step)
	}
	if step.RequireOutputGlob != "" {
		t.Errorf("answer requires an output file (%q); it must reply without one", step.RequireOutputGlob)
	}
	for _, want := range []string{"message", "produced_files", "written"} {
		if !strings.Contains(step.Prompt, want) {
			t.Errorf("answer's prompt does not mention %q", want)
		}
	}
	if !strings.Contains(wf.Description, "Do NOT route here") {
		t.Error("answer's description does not tell the router when not to pick it")
	}
}
