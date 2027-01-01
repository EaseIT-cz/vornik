package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1428: a denied delegation names a swarm or a workflow, not a
// project. The doctor's summary counted projects only, so it said "0
// project(s) have a workflow they cannot run" above a real finding.
func TestWorkflowSwarmCompat1428_TheSummaryCountsDeniedDelegations(t *testing.T) {
	for _, c := range []struct{ tools, want string }{
		{"file_write", "1 role(s) or step(s) ask for subtasks that the role may not create"},
		{"file_read", "1 project(s) have a workflow they cannot run in the configured swarm; 1 role(s) or step(s) ask for subtasks that the role may not create"},
	} {
		root := outputContractConfig1123(t, c.tools)
		path := filepath.Join(root, "swarms", "s.md")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(string(body), "    permissions:\n", "    systemPrompt: \"Return delegatedTasks.\"\n    permissions:\n      delegationAllowed: false\n", 1)
		if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		got := (&DoctorHandlers{configDir: root}).checkWorkflowSwarmCompat()
		if got.Status != "WARNING" || got.Message != c.want {
			t.Errorf("tools %s: %s %q, want %q (items %q)", c.tools, got.Status, got.Message, c.want, got.Items)
		}
	}
}

// GitHub #1495: a role that leaves the setting out is named. It is a warning
// only when a prompt asks it to delegate, because only then 2027.2 changes
// what it does.
func TestWorkflowSwarmCompat1495_NamesRolesWithoutADelegationSetting(t *testing.T) {
	root := outputContractConfig1123(t, "file_write")
	h := &DoctorHandlers{configDir: root}
	if got := h.checkWorkflowSwarmCompat(); got.Status != "OK" || !strings.Contains(got.Message, "leave permissions.delegationAllowed out") || !strings.Contains(got.Message, "s/") {
		t.Errorf("nothing asks: %s %q", got.Status, got.Message)
	}
	path := filepath.Join(root, "swarms", "s.md")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(body), "    permissions:\n", "    systemPrompt: \"Return delegatedTasks.\"\n    permissions:\n", 1)
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := h.checkWorkflowSwarmCompat(); got.Status != "WARNING" || !strings.Contains(got.Message, "only until 2027.2") || len(got.Items) != 1 {
		t.Errorf("a prompt asks: %s %q %q", got.Status, got.Message, got.Items)
	}
}
