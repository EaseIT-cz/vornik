package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
	_ "vornik.io/vornik/internal/forge/github"
	_ "vornik.io/vornik/internal/forge/gitlab"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1138: a forge key the project's provider cannot serve did nothing, and nothing said so.
func TestDoctor_ForgeFeatures1138(t *testing.T) {
	const (
		grooming = `  issues:
    repos: [acme/app]
    labels_enabled: true
    allowed_labels: [now, next]
    removable_labels: [now]
    evidence_labels: [now]
    max_label_writes_per_run: 5
    comments_enabled: true
    max_comments_per_run: 5
    customer_lines_enabled: true
    max_customer_lines_per_run: 5
    close_batches_enabled: true
    max_close_proposals_per_run: 5
    open_change_requests: true
`
		reply   = "webhooks:\n  sources:\n    - name: hook\n      secret: s\n      repos: [acme/app]\n      reply_workflow_id: w\n"
		backlog = "autonomy:\n  enabled: true\n  mode: backlog\n"
		// A GitHub block without its key file: the check needs no credentials.
		gh = "forge:\n  provider: github\n  github: {app_id: 1, installation_id: 2, private_key_path: /nowhere.pem, repo: acme/app}\n"
		gl = "forge:\n  provider: gitlab\n"
	)
	for name, tc := range map[string]struct {
		project, status string
		items           []string
	}{
		"grooming on GitHub": {gh + grooming, "OK", nil},
		"grooming on GitLab": {gl + grooming, "WARNING", []string{
			`p (gitlab): forge.issues.customer_lines_enabled is set, but this forge does not have "` + forge.FeatureCustomerLines.Name + `"`,
		}},
		"a reply workflow on GitLab": {gl + reply, "OK", nil},
		"a reply workflow on GitHub": {gh + reply, "WARNING", []string{
			`p (github): webhooks.sources[].reply_workflow_id is set, but this forge does not have "` + forge.FeatureThreadReplies.Name + `"`}},
		"a GitHub workflow path on GitLab": {gl + "  ci: {enabled: true, workflow_paths: [.github/workflows/ci.yml]}\n", "WARNING", []string{
			"p (gitlab): forge.ci.workflow_paths matches no pipeline: on GitLab the only path is .gitlab-ci.yml"}},
		"the pipeline file on GitLab": {gl + "  ci: {enabled: true, trigger_workflow_paths: [.gitlab-ci.yml]}\n", "OK", nil},
		"backlog items to draft changes on GitLab": {gl + backlog + "  workflow_id: publish\n", "WARNING", []string{
			`p (gitlab): autonomy.mode: backlog with a workflow that opens a change request is set, but this forge does not have "` + forge.FeatureBacklogDrafts.Name + `"`}},
		"backlog items to draft changes on GitHub": {gh + backlog + "  workflow_id: publish\n", "OK", nil},
		"backlog items without a draft on GitLab":  {gl + backlog, "OK", nil},
		"no forge": {"", "OK", nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(rel, text string) {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o600))
			}
			write("swarms/s.md", "---\nswarmId: s\nleadRole: a\nroles:\n  - name: a\n    runtime:\n      image: x\n---\n")
			write("workflows/w.md", "---\nworkflowId: w\nentrypoint: fix\nsteps:\n  fix:\n    type: agent\n    role: a\n    prompt: x\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
			write("workflows/publish.md", "---\nworkflowId: publish\nentrypoint: open\nsteps:\n  open:\n    type: system\n    handler: forge.open_change_request\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
			write("projects/p.yaml", "projectId: p\nswarmId: s\ndefaultWorkflowId: w\n"+tc.project)
			reg := registry.New()
			require.NoError(t, reg.Load(dir))
			require.NotNil(t, reg.GetProject("p"))
			h := NewDoctorHandlers(nil)
			require.Equal(t, "SKIPPED", h.checkForgeFeatures().Status, "not wired")
			h.SetLiveRegistry(reg, func() string { return "" })
			got := h.checkForgeFeatures()
			require.Equal(t, tc.status, got.Status, got.Message)
			require.Equal(t, tc.items, got.Items)
			require.Contains(t, got.Message, map[bool]string{true: "1 of 1 loaded", false: "0 of 1 loaded"}[tc.project != ""])
		})
	}
}

// Every "no" of the matrix that a key can switch on has that key in the check.
func TestForgeSwitchesCoverTheMatrix1138(t *testing.T) {
	covered := map[string]bool{
		forge.FeatureCommitStatus.Name: true, // a workflow step asks for it (check_run)
		forge.FeatureReadIssues.Name:   true, // a role's tool list asks for it
	}
	for _, s := range forgeSwitches {
		covered[s.feature.Name] = true
	}
	for _, f := range forge.Features {
		for _, p := range forge.BuiltProviders() {
			if yes, known := forge.Supports(p, f); known && !yes {
				require.True(t, covered[f.Name], "%s lacks %q, and no key of the doctor check names it", p, f.Name)
			}
		}
	}
}
