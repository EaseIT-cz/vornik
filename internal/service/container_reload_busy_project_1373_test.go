package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1373 (found at: production, 2026-12-25): the displayName of a project
// with a running task was changed and a new project was added in one edit. The
// reload refused both.
//
// Regression level: integration. A NewContainer boot, its real reloader and
// database, and files on disk. Reload is called directly, so nothing waits.

const newProject1373 = "projectId: reports\ndisplayName: Reports\nswarmId: reload-test-swarm\ndefaultWorkflowId: reload-test-wf\n"

// busyProject1373 boots the reload fixture with a task of its project running.
func busyProject1373(t *testing.T) (f *slackReloadFixture, edit func(from, to string)) {
	t.Helper()
	f = newSlackReloadFixture(t, []string{"C_A"}, []string{"U_A", "U_B"})
	require.NoError(t, f.c.repos.Tasks.Create(context.Background(), &persistence.Task{
		ID: "task-busy", ProjectID: "reload-slack", Status: persistence.TaskStatusRunning,
	}))
	edit = func(from, to string) {
		t.Helper()
		raw, err := os.ReadFile(f.projectFile)
		require.NoError(t, err)
		require.Contains(t, string(raw), from)
		require.NoError(t, os.WriteFile(f.projectFile, []byte(strings.Replace(string(raw), from, to, 1)), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(f.projectFile), "reports.yaml"), []byte(newProject1373), 0o600))
	return f, edit
}

func TestReload_BusyProjectTakesANewNameAndANewProjectLoads_1373(t *testing.T) {
	f, edit := busyProject1373(t)
	edit("displayName: Reload Slack", "displayName: Renamed")

	require.NoError(t, f.c.ConfigReloader.Reload())
	require.Equal(t, "Renamed", f.c.Registry.GetProject("reload-slack").DisplayName)
	require.NotNil(t, f.c.Registry.GetProject("reports"), "the new project must load beside a busy one")
}

// A sender taken off the Slack list is refused at once, also while the project
// works: no running task reads the list, and a restriction must not wait.
func TestReload_BusyProjectTakesASlackRestriction_1373(t *testing.T) {
	f, edit := busyProject1373(t)
	edit("sender_allowlist: [U_A, U_B]", "sender_allowlist: [U_A]")

	require.NoError(t, f.c.ConfigReloader.Reload())
	require.Equal(t, []string{"U_A"}, f.c.Registry.GetProject("reload-slack").Slack.SenderAllowlist)
}

func TestReload_ARestrictionATaskReadsWaitsAndIsNamed_1373(t *testing.T) {
	f, edit := busyProject1373(t)
	edit("displayName: Reload Slack", "displayName: Renamed\npermissions:\n  allowedTools: [file_read]")

	require.Error(t, f.c.ConfigReloader.Reload())
	status := f.c.ConfigReloader.Status()
	require.True(t, status.Blocked)
	for _, want := range []string{
		"task task-busy references changed project reload-slack (permissions)",
		"the previous settings still apply",
		"Also waiting: new project reports.",
	} {
		require.Contains(t, status.BlockedReason, want)
	}
	live := f.c.Registry.GetProject("reload-slack")
	require.Equal(t, "Reload Slack", live.DisplayName, "a refused reload applies no part of the edit")
	require.Empty(t, live.Permissions.AllowedTools)
	require.Nil(t, f.c.Registry.GetProject("reports"))

	// The task ends: the same files load without another edit.
	require.NoError(t, f.c.repos.Tasks.UpdateStatus(context.Background(), "task-busy", persistence.TaskStatusCompleted))
	require.NoError(t, f.c.ConfigReloader.Reload())
	require.Equal(t, []string{"file_read"}, f.c.Registry.GetProject("reload-slack").Permissions.AllowedTools)
	require.NotNil(t, f.c.Registry.GetProject("reports"))
}
