package api

// GitHub #1123 (config-class drift detection design, amendment
// 2026-12-15): workflow_swarm_compat reports a step whose
// require_output_glob its role can never meet, for the workflows a project
// runs (default and adaptive candidates); adding file_write clears it.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func outputContractConfig1123(t *testing.T, tools string) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"projects", "swarms", "workflows"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("swarms/s.md", "---\nswarmId: s\nroles:\n  - name: publisher\n    runtime:\n      image: test-image\n    permissions:\n      allowedTools: ["+tools+"]\n---\n")
	step := func(id, glob string) string {
		g := ""
		if glob != "" {
			g = "    require_output_glob: \"" + glob + "\"\n"
		}
		return "---\nworkflowId: " + id + "\nentrypoint: go\nsteps:\n  go:\n    type: agent\n    role: publisher\n    prompt: \"Go.\"\n" + g + "    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n"
	}
	write("workflows/plain.md", step("plain", ""))
	write("workflows/research-and-publish.md", step("research-and-publish", "artifacts/out/report.html"))
	write("projects/p.yaml", "projectId: p\ndisplayName: P\nswarmId: s\ndefaultWorkflowId: plain\ndefaultPriority: 50\nadaptiveCandidateWorkflows: [research-and-publish]\n")
	return root
}

func TestWorkflowSwarmCompat1123_ReportsAnUnmeetableOutputContract(t *testing.T) {
	got := (&DoctorHandlers{configDir: outputContractConfig1123(t, "file_read")}).checkWorkflowSwarmCompat()
	if got.Status != "WARNING" || len(got.Items) != 1 || !strings.Contains(got.Items[0], `workflow "research-and-publish" step "go"`) {
		t.Fatalf("check = %+v", got)
	}
	if !strings.Contains(got.Message, "have a workflow they cannot run") {
		t.Fatalf("summary = %q", got.Message)
	}
	ok := (&DoctorHandlers{configDir: outputContractConfig1123(t, "file_read, file_write")}).checkWorkflowSwarmCompat()
	if ok.Status != "OK" || len(ok.Items) != 0 {
		t.Fatalf("with file_write: %+v", ok)
	}
	if !strings.Contains(ok.Message, "every workflow they run is runnable in their swarm") {
		t.Fatalf("OK line = %q", ok.Message)
	}
}
