package registry

import (
	"strings"
	"testing"
)

// GitHub #1151 (found 2026-12-16 at production, operator observation): five
// companion-doc-review runs passed the CONTIN NDA v1.5 on readability, and the
// counterparty's lawyer found seven substantive problems in one read. No
// companion workflow reviewed a contract for substance. These tests pin the
// shipped companion-contract-review's rubric, its verdict rule, what its
// description promises about where the contract goes, and its role's tools.
//
// Regression test at: unit (this file). The behaviour itself (finding at least
// 5 of the 7 points on the NDA replay) is checked at production by the
// operator; the fixture is a customer's contract and does not ship.

func TestCompanionContractReview_PromptCarriesTheRubric_1151(t *testing.T) {
	wf := loadShippedWorkflow(t, "companion-contract-review.md")
	step, ok := wf.Steps["review"]
	if !ok {
		t.Fatalf("companion-contract-review has no review step")
	}
	if step.Role != "contract-reviewer" {
		t.Errorf("review step role = %q, want contract-reviewer", step.Role)
	}
	prompt := strings.ToLower(step.Prompt)
	for _, section := range []string{
		"**verdict**",
		"**the instrument**",
		"**each party's role**",
		"**data, places and recipients**",
		"**what the counterparty's lawyer would refuse**",
		"**where we over-commit**",
		"**contradictions with our own records**",
		"**missing**",
		"**changes to make**",
	} {
		if !strings.Contains(prompt, section) {
			t.Errorf("prompt lacks rubric section %s", section)
		}
	}
	// The instance run said "sign after changes" while its own instrument
	// section said the NDA did another contract's job: the verdict is tied to
	// section 2.
	if !strings.Contains(prompt, "the verdict is *wrong instrument, replace it*") {
		t.Errorf("prompt does not tie the verdict to the instrument finding")
	}
	for _, rule := range []string{
		"challenge our own commercial choices",
		"memory_search",
		"none of\nour legal records",
		"provenance is not\nverified is a lead",
		"not legal advice",
		"[redacted:<type>]",
		"human\n   counsel",
	} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("prompt lacks rule %q", rule)
		}
	}
}

func TestCompanionContractReview_DescriptionSaysWhereTheContractGoes_1151(t *testing.T) {
	wf := loadShippedWorkflow(t, "companion-contract-review.md")
	if wf.IngestOutputArtifacts == nil || *wf.IngestOutputArtifacts {
		t.Errorf("ingest_output_artifacts must be false: a review quotes clauses and names the counterparty")
	}
	desc := strings.ToLower(wf.Description)
	for _, want := range []string{"attach the contract and the context", "no network access", "may be a remote provider", "not legal advice"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description lacks %q: %q", want, wf.Description)
		}
	}
}

func TestCompanionContractReview_RoleReadsMemoryAndHasNoWebTool_1151(t *testing.T) {
	reg := New()
	if err := reg.Load("../../configs"); err != nil {
		t.Fatalf("load shipped configs: %v", err)
	}
	swarm := reg.GetSwarm("companion-example-swarm")
	if swarm == nil {
		t.Skip("companion swarm not shipped in this edition")
	}
	for _, role := range swarm.Roles {
		if role.Name != "contract-reviewer" {
			continue
		}
		if role.ModelTier != "complex" {
			t.Errorf("contract-reviewer modelTier = %q, want complex", role.ModelTier)
		}
		tools := map[string]bool{}
		for _, tool := range role.Permissions.AllowedTools {
			tools[tool] = true
			if strings.Contains(tool, "web") || strings.Contains(tool, "fetch") || tool == "run_shell" {
				t.Errorf("contract-reviewer holds %q: contracts must not reach a network tool", tool)
			}
		}
		for _, need := range []string{"read_many_files", "file_write", "memory_search", "glob"} {
			if !tools[need] {
				t.Errorf("contract-reviewer lacks %s", need)
			}
		}
		return
	}
	t.Fatalf("companion-example-swarm has no contract-reviewer role")
}
