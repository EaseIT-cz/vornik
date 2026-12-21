package registry

import (
	"strings"
	"testing"
)

// GitHub #1225: a project user's prompt edit lands where the prompt is
// defined, and a prompt that would change the file's sections is refused.
func TestReplacePromptWhereDefined_1225(t *testing.T) {
	section := []byte("---\nworkflowId: w\nentrypoint: a\nsteps:\n  a:\n    type: agent\n    role: r\n    on_success: done\n  b:\n    type: agent\n    role: r\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n\n## Prompts\n\n### a\n\nOld a.\n\n### b\n\nOld b.\n")
	out, err := ReplaceWorkflowStepPrompt(section, "w.md", "a", "New a.")
	if err != nil {
		t.Fatal(err)
	}
	wf, err := ParseWorkflowMarkdown(out, "w.md")
	if err != nil || wf.Steps["a"].Prompt != "New a." || wf.Steps["b"].Prompt != "Old b." {
		t.Fatalf("section edit: err=%v\n%s", err, out)
	}
	if _, err := ReplaceWorkflowStepPrompt(section, "w.md", "a", "fine\n  ## Sneaky"); err == nil || !strings.Contains(err.Error(), "## Sneaky") {
		t.Errorf("a heading line was not refused: %v", err)
	}

	inline := []byte("---\nworkflowId: w\nentrypoint: a\nsteps:\n  a:\n    type: agent\n    role: r\n    prompt: \"Old.\"\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
	out, err = ReplaceWorkflowStepPrompt(inline, "w.md", "a", "Line one.\nLine two.")
	if err != nil {
		t.Fatal(err)
	}
	if wf, err := ParseWorkflowMarkdown(out, "w.md"); err != nil || wf.Steps["a"].Prompt != "Line one.\nLine two." {
		t.Fatalf("front-matter edit: err=%v\n%s", err, out)
	}

	both := append(append([]byte{}, inline...), []byte("\n## Prompts\n\n### a\n\nShadowed.\n")...)
	if _, err := ReplaceWorkflowStepPrompt(both, "w.md", "a", "x"); err == nil || !strings.Contains(err.Error(), "both") {
		t.Errorf("a prompt in both places was not refused: %v", err)
	}

	swarm := []byte("---\nswarmId: s\nroles:\n  - name: lead\n    model: m\n    systemPrompt: lead\n    runtime:\n      image: i\n---\n")
	out, err = ReplaceSwarmRolePrompt(swarm, "s.md", "lead", "Lead with care.")
	if err != nil {
		t.Fatal(err)
	}
	if sw, err := ParseSwarmMarkdown(out, "s.md"); err != nil || sw.Roles[0].SystemPrompt != "Lead with care." {
		t.Fatalf("swarm edit: err=%v\n%s", err, out)
	}
}
