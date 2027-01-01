package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forge/gitlab"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/spawn"
)

type oneIssue struct {
	forge.ForgeProvider
	forge.IssueReader
	issue forge.Issue
	err   error
	asked *forge.IssueFilter
}

func (p oneIssue) ListIssues(_ context.Context, _ string, f forge.IssueFilter) (forge.IssueList, error) {
	if p.asked != nil {
		*p.asked = f
	}
	return forge.IssueList{Issues: []forge.Issue{p.issue}, Scanned: 1}, p.err
}

func (p oneIssue) Name() string                                               { return "github" }
func (p oneIssue) GetIssue(context.Context, string, int) (forge.Issue, error) { return p.issue, p.err }
func (p oneIssue) RepoHost() string                                           { return "github.com" }
func (p oneIssue) DefaultBranch(context.Context, string) (string, error)      { return "trunk", nil }

// GitHub #1260; missions design 10.15: what a mission may start a task for.
func TestMissionIssue_Refusals(t *testing.T) {
	workspace := t.TempDir()
	require.NoError(t, spawn.RegisterWorkspaceRoot(workspace))
	clone := filepath.Join(workspace, "p")
	for _, args := range [][]string{{"init", "-q", clone}, {"-C", clone, "remote", "add", "origin", "git@github.com:Acme/Shop.git"}} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	reg := registry.New()
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{
		"fix":  {ID: "fix", Steps: map[string]registry.WorkflowStep{"p": {Type: "system", Handler: openChangeRequestStep}}},
		"read": {ID: "read", Steps: map[string]registry.WorkflowStep{"p": {Type: "agent"}}},
	})
	c := &Container{Registry: reg}
	open := forge.Issue{Number: 7, State: "open", Title: "T", Body: "B", Labels: []string{"P1"}}
	for name, tc := range map[string]struct {
		off      bool
		repos    []string
		workflow string
		issue    func(*forge.Issue)
		err      error
		want     string
	}{
		"allowed":                 {},
		"switched off":            {off: true, want: "open_change_requests"},
		"a workflow without step": {workflow: "read", want: "would go nowhere"},
		"an unknown workflow":     {workflow: "gone", want: "would go nowhere"},
		"another repository":      {repos: []string{"acme/other"}, want: "one repository of forge.issues.repos"},
		"closed":                  {issue: func(i *forge.Issue) { i.State = "closed" }, want: "is not open"},
		"assigned":                {issue: func(i *forge.Issue) { i.Assignees = []string{"ann"} }, want: "is assigned"},
		"unreadable":              {err: errors.New("503"), want: "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			p := &registry.Project{ID: "p"}
			p.Forge.Issues.OpenChangeRequests, p.Forge.Issues.Repos = !tc.off, []string{"acme/shop"}
			if tc.repos != nil {
				p.Forge.Issues.Repos = tc.repos
			}
			workflow := tc.workflow
			if workflow == "" {
				workflow = "fix"
			}
			issue := open
			if tc.issue != nil {
				tc.issue(&issue)
			}
			var asked forge.IssueFilter
			resolve := func(context.Context, string) (forge.ForgeProvider, error) {
				return oneIssue{issue: issue, err: tc.err, asked: &asked}, nil
			}
			job, err := c.missionIssue(workspace, resolve)(context.Background(), p, workflow, 7)

			// GitHub #1332: the list refuses the same projects, and an issue it
			// may show is one that a task is started for.
			repo, list, listErr := missionIssues(workspace, resolve)(context.Background(), p, 2)
			if tc.workflow == "" { // the list is not asked for a workflow
				listed := listErr == nil && missions.IssueRefusal(list.Issues[0]) == ""
				require.Equal(t, err == nil, listed, "create_task: %v, list: %v", err, listErr)
			}
			if listErr == nil {
				require.Equal(t, "acme/shop", repo)
				require.Equal(t, forge.IssueFilter{State: "open", Sort: "created", Direction: "asc", Page: 2}, asked)
			}
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.Equal(t, &forge.ForgeJob{Kind: forge.KindMission, Provider: "github", Repo: "acme/shop", Number: 7,
				Title: "T", Body: "B", DefaultBranch: "trunk"}, job)
		})
	}
}

// GitHub #1137: a GitLab project in a sub-group on its own server, through the
// real provider and the clone's real address.
func TestMissionForge_GitLab1137(t *testing.T) {
	t.Setenv("GITLAB_TOKEN_1137", "glpat-test")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const project = "/gitlab/api/v4/projects/acme%2Fteam%2Fapp"
		const issue = `{"iid":7,"title":"T","description":"B","state":"opened","assignees":[],"labels":[],"created_at":"2026-12-01T10:00:00Z"}`
		w.Header().Set("X-Next-Page", "")
		switch r.URL.EscapedPath() {
		case project:
			_, _ = io.WriteString(w, `{"default_branch":"trunk"}`)
		case project + "/issues":
			_, _ = io.WriteString(w, "["+issue+"]")
		case project + "/issues/7":
			_, _ = io.WriteString(w, issue)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	provider, err := gitlab.New(forge.Config{Provider: "gitlab", GitLab: forge.GitLabConfig{BaseURL: server.URL + "/gitlab", TokenEnv: "GITLAB_TOKEN_1137"}})
	require.NoError(t, err)
	gitlab.ClientForTest(provider, server.Client())
	reg := registry.New()
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{
		"fix": {ID: "fix", Steps: map[string]registry.WorkflowStep{"p": {Type: "system", Handler: openChangeRequestStep}}}})
	c := &Container{Registry: reg}
	resolve := func(context.Context, string) (forge.ForgeProvider, error) { return provider, nil }
	for origin, allowed := range map[string]bool{
		"https://" + host + "/gitlab/acme/team/app.git": true,
		"https://" + host + "/acme/team/app.git":        false, // outside the instance
		"https://evil.example/gitlab/acme/team/app.git": false,
		"https://" + host + "/gitlab/team/app.git":      false,
	} {
		workspace := t.TempDir()
		require.NoError(t, spawn.RegisterWorkspaceRoot(workspace))
		clone := filepath.Join(workspace, "p")
		for _, args := range [][]string{{"init", "-q", clone}, {"-C", clone, "remote", "add", "origin", origin}} {
			out, err := exec.Command("git", args...).CombinedOutput()
			require.NoError(t, err, "%s", out)
		}
		p := &registry.Project{ID: "p"}
		p.Forge.Provider = "gitlab"
		p.Forge.Issues.OpenChangeRequests, p.Forge.Issues.Repos = true, []string{"acme/team/app"}
		job, err := c.missionIssue(workspace, resolve)(context.Background(), p, "fix", 7)
		if !allowed {
			require.ErrorContains(t, err, "one repository of forge.issues.repos", origin)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, &forge.ForgeJob{Kind: forge.KindMission, Provider: "gitlab", Repo: "acme/team/app", Number: 7, Title: "T", Body: "B", DefaultBranch: "trunk"}, job)
		_, list, err := missionIssues(workspace, resolve)(context.Background(), p, 1)
		require.NoError(t, err)
		require.Len(t, list.Issues, 1)
		_, repo, err := c.missionDraft(workspace, resolve)(context.Background(), p, "fix")
		require.NoError(t, err)
		require.Equal(t, "acme/team/app", repo)
	}
}
