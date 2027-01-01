package registry

// GitHub #1123 (config-class drift detection design, amendment
// 2026-12-15): a step whose require_output_glob its role can never meet,
// because the role declares a tool list with no file-writing tool, is
// reported for each workflow a project runs (its default and its adaptive
// candidates).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agenttools"
)

// FileWritingTools and NotFileWritingTools together file every Acts tool
// of the catalogue, and name nothing else: a new Acts tool fails here until
// someone decides which table it belongs in.
func TestFileWritingTools1123_PinnedBothWaysToTheCatalogue(t *testing.T) {
	for name := range FileWritingTools {
		tool := agenttools.Get(name)
		if tool == nil || !tool.Acts {
			t.Errorf("FileWritingTools lists %q, which is not an Acts tool of the catalogue", name)
		}
		if _, both := NotFileWritingTools[name]; both {
			t.Errorf("%q is in both tables", name)
		}
	}
	for name, why := range NotFileWritingTools {
		tool := agenttools.Get(name)
		if tool == nil || !tool.Acts {
			t.Errorf("NotFileWritingTools lists %q, which is not an Acts tool of the catalogue", name)
		}
		if strings.TrimSpace(why) == "" {
			t.Errorf("NotFileWritingTools[%q] has no reason", name)
		}
	}
	for _, tool := range agenttools.Tools {
		if !tool.Acts {
			continue
		}
		_, w := FileWritingTools[tool.Name]
		_, n := NotFileWritingTools[tool.Name]
		if !w && !n {
			t.Errorf("Acts tool %q is in neither FileWritingTools nor NotFileWritingTools", tool.Name)
		}
	}
}

func contractTree1123(t *testing.T, tools string, candidates bool) *Registry {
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
	perm := ""
	if tools != "" {
		perm = "    permissions:\n      allowedTools: [" + tools + "]\n"
	}
	write("swarms/s.md", "---\nswarmId: s\nroles:\n  - name: lead\n    runtime:\n      image: test-image\n  - name: publisher\n    runtime:\n      image: test-image\n"+perm+"---\n")
	wf := func(id, glob string) string {
		g := ""
		if glob != "" {
			g = "    require_output_glob: \"" + glob + "\"\n"
		}
		return "---\nworkflowId: " + id + "\nentrypoint: publish\nsteps:\n  publish:\n    type: agent\n    role: publisher\n    prompt: \"Publish.\"\n" + g + "    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n"
	}
	write("workflows/plain.md", wf("plain", ""))
	write("workflows/publish.md", wf("publish", "artifacts/out/report.html"))
	write("workflows/unlisted.md", wf("unlisted", "artifacts/out/x.md"))
	cand := ""
	if candidates {
		cand = "adaptiveCandidateWorkflows: [publish]\n"
	}
	write("projects/p.yaml", "projectId: p\ndisplayName: P\nswarmId: s\ndefaultWorkflowId: plain\ndefaultPriority: 50\n"+cand)
	reg := New()
	if err := reg.Load(root); err != nil {
		t.Fatalf("load: %v", err)
	}
	return reg
}

func TestOutputContractViolations1123(t *testing.T) {
	got := OutputContractViolations(contractTree1123(t, "file_read, web_search", true))
	if len(got) != 1 || !strings.Contains(got[0], `workflow "publish" step "publish"`) || !strings.Contains(got[0], `role "publisher"`) || !strings.Contains(got[0], "file_write") {
		t.Fatalf("violations = %q", got)
	}
	if strings.Contains(strings.Join(got, "\n"), "unlisted") {
		t.Fatal("a workflow the project does not run is reported")
	}
	for name, tools := range map[string]string{
		"file_write": "file_read, file_write", "run_shell": "run_shell", "file_edit": "file_edit",
		"document_render": "document_render", "empty list": "",
	} {
		if got := OutputContractViolations(contractTree1123(t, tools, true)); len(got) != 0 {
			t.Errorf("%s: reported %q", name, got)
		}
	}
	if got := OutputContractViolations(contractTree1123(t, "file_read", false)); len(got) != 0 {
		t.Errorf("not a candidate: reported %q", got)
	}
}

// GitHub #1275: a project's own list can take the writing tool from a role that
// has it, with or without a list of its own. The step is then named too.
func TestOutputContractCountsTheProjectToolList_1275(t *testing.T) {
	for _, roleTools := range []string{"", "file_read, file_write"} {
		r := contractTree1123(t, roleTools, true)
		if got := OutputContractViolations(r); len(got) != 0 {
			t.Fatalf("role %q, no project list: %v", roleTools, got)
		}
		for _, p := range r.ListProjects() {
			p.Permissions.AllowedTools = []string{"file_read"}
		}
		got := OutputContractViolations(r)
		if len(got) == 0 || !strings.Contains(got[0], "permissions.allowedTools") {
			t.Fatalf("role %q, a project list without file_write: %v", roleTools, got)
		}
	}
}
