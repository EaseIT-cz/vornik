package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Found at e2e-lane (a package install, 2026-12-26): the unit sets
// VORNIK_DATA_DIR, root's shell does not, and a config from before 2026.12.7
// names no workspace folder. `sudo vornikctl backup` then wrote an archive
// without the workspaces, said nothing and exited 0.
func TestBackup_SaysThatTheWorkspacesAreNotInTheArchive(t *testing.T) {
	out, err := captureStdoutFunc(t, func() error { return stageWorkspaces("", "/etc/vornik/vornik.yaml", t.TempDir(), false) })
	require.NoError(t, err)
	require.Contains(t, out, "NOT in this archive: the project workspaces")
	require.Contains(t, out, "runtime.project_workspace_path")
}
