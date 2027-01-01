package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1428: the new binary's offline doctor, which the upgrade runs before
// it swaps anything, names a role whose delegation it will refuse. A warning,
// not a failure.
func TestOfflineDoctor1428_NamesADeniedDelegation(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	swarm := func(permissions string) {
		write("swarms/s1.md", "---\nswarmId: s1\ndisplayName: S1\nroles:\n  - name: worker\n    runtime: {image: i}\n    permissions: {"+permissions+"}\n---\n")
	}
	write("projects/p1.yaml", "projectId: p1\ndisplayName: P1\nswarmId: s1\ndefaultWorkflowId: w1\n")
	write("workflows/w1.md", "---\nworkflowId: w1\ndisplayName: W1\nentrypoint: split\nsteps:\n  split:\n    type: agent\n    role: worker\n    on_success: done\nterminals:\n  done: {status: COMPLETED}\n---\n\n## Prompts\n\n### split\n\nAnswer with delegatedTasks.\n")
	t.Setenv("VORNIK_CONFIGS_DIR", dir)

	for setting, want := range map[string]string{"delegationAllowed: false": "warn", "delegationAllowed: true": "ok", "allowedTools: [file_read]": "warn"} {
		swarm(setting)
		var r doctorReport
		offlineCheckDeniedDelegations("", &r)
		require.Len(t, r.Checks, 1)
		require.Equal(t, want, r.Checks[0].Status, r.Checks[0].Message)
	}
}
