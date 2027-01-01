package service

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/spawn"
)

type draftForge struct {
	oneIssue
	forge.DraftReader
}

type noIssues struct{ forge.ForgeProvider }

func (noIssues) Name() string { return "gitlab" }

// GitHub #1344; missions design 10.24: where a mission may work on its drafts.
func TestMissionDraft_Refusals(t *testing.T) {
	workspace := t.TempDir()
	require.NoError(t, spawn.RegisterWorkspaceRoot(workspace))
	clone := filepath.Join(workspace, "p")
	for _, args := range [][]string{{"init", "-q", clone}, {"-C", clone, "remote", "add", "origin", "https://github.com/acme/shop"}} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	reg := registry.New()
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{
		"fix":  {ID: "fix", Steps: map[string]registry.WorkflowStep{"p": {Type: "system", Handler: openChangeRequestStep}}},
		"read": {ID: "read", Steps: map[string]registry.WorkflowStep{"p": {Type: "agent"}}},
	})
	c := &Container{Registry: reg}
	for name, tc := range map[string]struct {
		off      bool
		workflow string
		provider forge.ForgeProvider
		want     string
	}{
		"allowed":                  {workflow: "fix", provider: draftForge{}},
		"switched off":             {off: true, workflow: "fix", provider: draftForge{}, want: "open_change_requests"},
		"a workflow without step":  {workflow: "read", provider: draftForge{}, want: "would go nowhere"},
		"a forge without issues":   {workflow: "fix", provider: noIssues{}, want: "a mission cannot work on issues or drafts of this forge (gitlab)"},
		"a forge without comments": {workflow: "fix", provider: oneIssue{}, want: "a mission cannot work on drafts of this forge (github)"},
	} {
		p := &registry.Project{ID: "p"}
		p.Forge.Issues.OpenChangeRequests, p.Forge.Issues.Repos = !tc.off, []string{"acme/shop"}
		reader, repo, err := c.missionDraft(workspace, func(context.Context, string) (forge.ForgeProvider, error) { return tc.provider, nil })(context.Background(), p, tc.workflow)
		if tc.want != "" {
			require.ErrorContains(t, err, tc.want, name)
			continue
		}
		require.NoError(t, err, name)
		require.NotNil(t, reader)
		require.Equal(t, "acme/shop", repo)
	}
}
