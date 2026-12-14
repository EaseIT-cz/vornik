package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The grooming limits are in the project form; the switches that grant a
// write are not (lint census 2026-12-07, item 5; ui-asset-management design,
// "Grooming limits in the form").

func groomingFixture(t *testing.T, forge string) (string, *Server) {
	t.Helper()
	root := writeFormFixture(t)
	path := filepath.Join(root, "projects", "form-demo.yaml")
	if forge != "" {
		original, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, append(original, []byte(forge)...), 0600))
	}
	s, _ := formServer(t, root)
	return path, s
}

const groomingPolicy = "\nforge:\n  issues:\n    repos: [acme/service]\n    labels_enabled: true\n    allowed_labels: [bug, stale]\n    removable_labels: [stale]\n    comments_enabled: true\n    max_comments_per_run: 10\n    max_label_writes_per_run: 40\n    dry_run: true\n"

func TestGroomingLimitsForm_SavesALimitAndKeepsTheSwitches(t *testing.T) {
	_, s := groomingFixture(t, groomingPolicy)
	values := baselineSchemaValues()
	values.Set("forge.issues.max_reads_per_run", "200")
	values.Set("forge.issues.max_comments_per_run", "10")
	values.Set("forge.issues.max_label_writes_per_run", "40")
	w := httptest.NewRecorder()
	s.ProjectSchemaConfigSave(w, postSchema(values), "form-demo")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	is := s.projectReg.GetProject("form-demo").Forge.Issues
	require.Equal(t, 200, is.MaxReadsPerRun)
	require.Equal(t, 10, is.MaxCommentsPerRun)
	require.True(t, is.CommentsEnabled, "a YAML-only switch survives a form save")
	require.True(t, is.DryRun, "dry_run survives a form save")
	require.Equal(t, []string{"stale"}, is.RemovableLabels)
	require.Equal(t, []string{"acme/service"}, is.Repos)
}

func TestGroomingLimitsForm_BlankLimitWhileItsSwitchIsOnIsRefused(t *testing.T) {
	path, s := groomingFixture(t, groomingPolicy)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	values := baselineSchemaValues()
	values.Set("forge.issues.max_label_writes_per_run", "40")
	// max_comments_per_run left blank: the key is removed, so the cap is 0
	// while comments_enabled is on, which the loader refuses.
	w := httptest.NewRecorder()
	s.ProjectSchemaConfigSave(w, postSchema(values), "form-demo")
	require.NotEqual(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "max_comments_per_run")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after), "a refused save writes nothing")
}

func TestGroomingLimitsForm_OutOfRangeIsRefused(t *testing.T) {
	_, s := groomingFixture(t, groomingPolicy)
	values := baselineSchemaValues()
	values.Set("forge.issues.max_comments_per_run", "10")
	values.Set("forge.issues.max_label_writes_per_run", "40")
	values.Set("forge.issues.max_reads_per_run", "501")
	w := httptest.NewRecorder()
	s.ProjectSchemaConfigSave(w, postSchema(values), "form-demo")
	require.NotEqual(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "max_reads_per_run")
}

func TestGroomingLimitsForm_NoForgeBlockIsCreated(t *testing.T) {
	path, s := groomingFixture(t, "")
	values := baselineSchemaValues()
	values.Set("displayName", "No Forge")
	w := httptest.NewRecorder()
	s.ProjectSchemaConfigSave(w, postSchema(values), "form-demo")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(after), "forge:", "blank grooming limits must not leave an empty forge block")
}

// Review 037e F1: the save binds only schema fields, so a crafted POST that
// names a YAML-only switch or grant writes nothing to it, although the
// grooming limits put the top-level forge key in the save guard.
func TestGroomingLimitsForm_CraftedSwitchPostIsIgnored(t *testing.T) {
	_, s := groomingFixture(t, groomingPolicy)
	values := baselineSchemaValues()
	values.Set("forge.issues.max_comments_per_run", "10")
	values.Set("forge.issues.max_label_writes_per_run", "40")
	values.Set("forge.issues.dry_run", "false")
	values.Set("forge.issues.close_enabled", "true")
	values.Set("forge.issues.writes_without_approval", "true")
	values.Set("forge.issues.allowed_labels", "bug,stale,P0")
	w := httptest.NewRecorder()
	s.ProjectSchemaConfigSave(w, postSchema(values), "form-demo")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	is := s.projectReg.GetProject("form-demo").Forge.Issues
	require.True(t, is.DryRun)
	require.False(t, is.CloseEnabled)
	require.False(t, is.WritesWithoutApproval)
	require.Equal(t, []string{"bug", "stale"}, is.AllowedLabels)
}
