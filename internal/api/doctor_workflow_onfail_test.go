package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// TestScanWorkflowOnFail_DirectMaskingDetected — the canonical case:
// a step's on_fail points straight at a COMPLETED terminal. That's
// the research.yaml `on_fail: done` shape that motivated the check.
func TestScanWorkflowOnFail_DirectMaskingDetected(t *testing.T) {
	wf := &registry.Workflow{
		ID: "leaky",
		Steps: map[string]registry.WorkflowStep{
			"write": {OnSuccess: "done", OnFail: "done"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"done": {Status: "COMPLETED"},
		},
	}
	got := scanWorkflowOnFail(wf)
	if len(got) != 1 {
		t.Fatalf("expected 1 finding, got %d: %v", len(got), got)
	}
	for _, want := range []string{`workflow "leaky"`, `step "write"`, "COMPLETED", "masked"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("finding missing %q: %s", want, got[0])
		}
	}
}

// TestScanWorkflowOnFail_FailedTerminalAccepted — on_fail pointing
// at a FAILED terminal is the correct contract; must NOT be flagged.
func TestScanWorkflowOnFail_FailedTerminalAccepted(t *testing.T) {
	wf := &registry.Workflow{
		ID: "tight",
		Steps: map[string]registry.WorkflowStep{
			"write": {OnSuccess: "done", OnFail: "failed"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"done":   {Status: "COMPLETED"},
			"failed": {Status: "FAILED"},
		},
	}
	if got := scanWorkflowOnFail(wf); len(got) != 0 {
		t.Fatalf("expected 0 findings, got %d: %v", len(got), got)
	}
}

// TestScanWorkflowOnFail_TransitiveMaskingDetected — on_fail routes
// to another step which then on_success-s into a COMPLETED terminal.
// The original failure is still masked; flag it.
func TestScanWorkflowOnFail_TransitiveMaskingDetected(t *testing.T) {
	wf := &registry.Workflow{
		ID: "indirect",
		Steps: map[string]registry.WorkflowStep{
			"plan":  {OnSuccess: "write", OnFail: "write"},
			"write": {OnSuccess: "done", OnFail: "failed"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"done":   {Status: "COMPLETED"},
			"failed": {Status: "FAILED"},
		},
	}
	got := scanWorkflowOnFail(wf)
	if len(got) != 1 {
		t.Fatalf("expected plan→write→done masking flagged, got %d: %v", len(got), got)
	}
	if !strings.Contains(got[0], `step "plan"`) {
		t.Errorf("expected plan to be flagged, got: %s", got[0])
	}
}

// TestScanWorkflowOnFail_RecoveryTerminalExempt — a COMPLETED terminal
// marked recovery:true reached via on_fail (through a recovery step) is
// an INTENTIONAL graceful-recovery exit (dev-pipeline's checkpoint), not
// masking — it must NOT be flagged, even though an unmarked COMPLETED
// terminal in the same shape would be.
func TestScanWorkflowOnFail_RecoveryTerminalExempt(t *testing.T) {
	wf := &registry.Workflow{
		ID: "dev-pipeline-like",
		Steps: map[string]registry.WorkflowStep{
			"implement":          {OnSuccess: "review", OnFail: "recover-checkpoint"},
			"recover-checkpoint": {OnSuccess: "checkpoint", OnFail: "failed"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"checkpoint": {Status: "COMPLETED", Recovery: true},
			"failed":     {Status: "FAILED"},
		},
	}
	if got := scanWorkflowOnFail(wf); len(got) != 0 {
		t.Errorf("recovery-marked terminal must be exempt, got: %v", got)
	}

	// Sanity: the SAME shape WITHOUT the recovery marker is still flagged.
	wf.Terminals["checkpoint"] = registry.WorkflowTerminal{Status: "COMPLETED"}
	if got := scanWorkflowOnFail(wf); len(got) != 1 {
		t.Errorf("unmarked COMPLETED terminal should still be flagged, got %d: %v", len(got), got)
	}
}

// TestScanWorkflowOnFail_NoOnFailIgnored — steps without an on_fail
// declaration are unaffected (the executor's default failure path
// kicks in, which propagates as a hard error).
func TestScanWorkflowOnFail_NoOnFailIgnored(t *testing.T) {
	wf := &registry.Workflow{
		ID: "implicit",
		Steps: map[string]registry.WorkflowStep{
			"write": {OnSuccess: "done"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"done": {Status: "COMPLETED"},
		},
	}
	if got := scanWorkflowOnFail(wf); len(got) != 0 {
		t.Fatalf("absent on_fail should not be flagged, got: %v", got)
	}
}

// TestScanWorkflowOnFail_CycleSafe — pathological case: a cycle in
// on_success transitions. The hop counter must terminate without
// crashing or false-positive.
func TestScanWorkflowOnFail_CycleSafe(t *testing.T) {
	wf := &registry.Workflow{
		ID: "loop",
		Steps: map[string]registry.WorkflowStep{
			"a": {OnSuccess: "b", OnFail: "b"},
			"b": {OnSuccess: "a", OnFail: "a"},
		},
		Terminals: map[string]registry.WorkflowTerminal{},
	}
	// No COMPLETED terminal reachable; just verify it doesn't loop.
	got := scanWorkflowOnFail(wf)
	if len(got) != 0 {
		t.Fatalf("cycle without success terminal should produce no findings, got: %v", got)
	}
}

// GitHub #1052 (found 2026-12-07 in production: a fresh CE 2026.12.2 doctor
// warned on six steps of four shipped workflows). Every finding on a shipped
// template is a false positive or a template bug, so the shipped templates
// must produce none.
func TestScanWorkflowOnFail_ShippedTemplatesAreClean_1052(t *testing.T) {
	files, err := filepath.Glob("../../configs/workflows/*.md")
	if err != nil {
		t.Fatal(err)
	}
	wfs := map[string]*registry.Workflow{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		wf, err := registry.ParseWorkflowMarkdown(b, filepath.Base(f))
		if err != nil {
			continue // not a workflow template (a README, a fragment); the registry tests own parsing
		}
		wfs[filepath.Base(f)] = wf
	}
	if len(wfs) < 10 {
		t.Fatalf("loaded %d shipped workflows: the path is wrong", len(wfs))
	}
	for id, wf := range wfs {
		for _, p := range scanWorkflowOnFail(wf) {
			t.Errorf("%s: %s", id, p)
		}
	}
}

// GitHub #1052: a system step whose failure routes exactly like its success
// is declared optional (a readability measurement, a CI fetch); an agent
// step of that shape is still the masking case.
func TestScanWorkflowOnFail_OptionalSystemStepExempt_1052(t *testing.T) {
	wf := &registry.Workflow{
		ID: "review",
		Steps: map[string]registry.WorkflowStep{
			"measure": {Type: "system", OnSuccess: "review", OnFail: "review"},
			"review":  {Type: "agent", OnSuccess: "done", OnFail: "failed"},
			"tidy":    {Type: "system", OnSuccess: "done", OnFail: "done"},
			"write":   {Type: "agent", OnSuccess: "done", OnFail: "done"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"done":   {Status: "COMPLETED"},
			"failed": {Status: "FAILED"},
		},
	}
	got := scanWorkflowOnFail(wf)
	if len(got) != 1 || !strings.Contains(got[0], `step "write"`) {
		t.Fatalf("want only the agent step flagged, got %v", got)
	}
}

// GitHub #1075 (section 1): the companion review workflows' `measure`
// (text.readability) step routed on_fail to the plain `done` terminal,
// exactly like on_success, so a failed measurement ended COMPLETED
// indistinguishably from a measured review. The #1052 declaredOptional
// exemption hides that shape from the doctor, so this test asserts the
// shipped files directly: measure.on_fail must route to a distinct
// COMPLETED terminal marked recovery:true with an explicit message, and
// the doctor must still report no findings.
func TestCompanionMeasureFailureLandsOnRecoveryTerminal_1075(t *testing.T) {
	want := map[string]string{
		"companion-architectural-review.md": "Architectural review",
		"companion-doc-review.md":           "Doc review",
	}
	for file, display := range want {
		b, err := os.ReadFile(filepath.Join("../../configs/workflows", file))
		if err != nil {
			t.Fatal(err)
		}
		wf, err := registry.ParseWorkflowMarkdown(b, file)
		if err != nil {
			t.Fatalf("%s: parse: %v", file, err)
		}
		measure, ok := wf.Steps["measure"]
		if !ok {
			t.Fatalf("%s: no measure step", file)
		}
		if measure.Type != "system" || measure.Handler != "text.readability" {
			t.Errorf("%s: measure = %+v, want system text.readability", file, measure)
		}
		if measure.OnSuccess != "done" {
			t.Errorf("%s: measure.on_success = %q, want %q", file, measure.OnSuccess, "done")
		}
		if measure.OnFail == "" || measure.OnFail == "done" {
			t.Fatalf("%s: measure.on_fail = %q, want a distinct recovery terminal, not the success terminal", file, measure.OnFail)
		}
		term, ok := wf.Terminals[measure.OnFail]
		if !ok {
			t.Fatalf("%s: measure.on_fail %q is not a terminal", file, measure.OnFail)
		}
		if !strings.EqualFold(term.Status, "COMPLETED") {
			t.Errorf("%s: terminal %q status = %q, want COMPLETED", file, measure.OnFail, term.Status)
		}
		if !term.Recovery {
			t.Errorf("%s: terminal %q recovery = false, want true", file, measure.OnFail)
		}
		if term.Message == "" || !strings.Contains(term.Message, display) || !strings.Contains(term.Message, "readability") {
			t.Errorf("%s: terminal %q message = %q, want it to name %q and the missing readability measurement", file, measure.OnFail, term.Message, display)
		}
		if got := scanWorkflowOnFail(wf); len(got) != 0 {
			t.Errorf("%s: scanWorkflowOnFail = %v, want no findings", file, got)
		}
	}
}

// GitHub #1052: a transitive finding names the step's own on_fail target and
// the terminal it reaches, not only the terminal.
func TestScanWorkflowOnFail_NamesTheOwnTarget_1052(t *testing.T) {
	wf := &registry.Workflow{
		ID: "chain",
		Steps: map[string]registry.WorkflowStep{
			"draft":  {Type: "agent", OnSuccess: "polish", OnFail: "polish"},
			"polish": {Type: "agent", OnSuccess: "done", OnFail: "failed"},
		},
		Terminals: map[string]registry.WorkflowTerminal{
			"done":   {Status: "COMPLETED"},
			"failed": {Status: "FAILED"},
		},
	}
	got := scanWorkflowOnFail(wf)
	if len(got) != 1 || !strings.Contains(got[0], `on_fail → "polish"`) || !strings.Contains(got[0], `"done"`) {
		t.Fatalf("want the own target and the terminal named, got %v", got)
	}
}
