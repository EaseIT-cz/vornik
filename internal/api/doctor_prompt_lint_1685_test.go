package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1685 (after #1650): a role without a prompt passes when a step of
// any workflow gives one to that role name, and the OK message says so. The
// same role is a finding when no workflow does.
func Test1685RolePromptSanityNamesItsLimit(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "projects"), 0o755))
	write("swarms/s1.md", `---
swarmId: "s1"
roles:
  - name: "coder"
    runtime:
      image: "test:latest"
---
`)
	h := &DoctorHandlers{configDir: dir}
	got := h.checkRolePromptSanity()
	require.Equal(t, "WARNING", got.Status, "%+v", got)

	write("workflows/wf.md", `---
workflowId: "wf"
entrypoint: "run"
steps:
  run:
    type: "agent"
    prompt: "do work"
    role: "coder"
    on_success: "done"
terminals:
  done:
    status: "COMPLETED"
---
`)
	got = h.checkRolePromptSanity()
	require.Equal(t, "OK", got.Status, "%+v", got)
	require.Contains(t, got.Message, "a step of any workflow gives one to that role name")
}
