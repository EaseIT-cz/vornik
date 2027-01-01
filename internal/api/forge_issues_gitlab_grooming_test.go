package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forge/gitlab"
)

// GitHub #1137 (forge-provider-design.md §10.5b): grooming moves a GitLab
// project's scoped release labels through the gate's rules and the real provider.
func TestGroomingLabels_GitLab1137(t *testing.T) {
	t.Setenv("GITLAB_TOKEN_1137", "glpat-test")
	const full = "abc1234000000000000000000000000000000000"
	labels, message := `"release::next"`, "fix: #1 the tap"
	var writes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4/projects/acme%2Fteam%2Fapp")
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Next-Page", "")
		switch {
		case r.Method != http.MethodGet:
			writes = append(writes, r.Method+" "+path+" "+string(body))
			_, _ = io.WriteString(w, `{}`)
		case strings.HasPrefix(path, "/repository/"):
			_, _ = io.WriteString(w, `{"id":"`+full+`","message":"`+message+`"}`)
		case path == "":
			_, _ = io.WriteString(w, `{"default_branch":"main"}`)
		default:
			_, _ = io.WriteString(w, `{"iid":1,"state":"opened","labels":[`+labels+`]}`)
		}
	}))
	defer server.Close()
	provider, err := gitlab.New(forge.Config{Provider: "gitlab", GitLab: forge.GitLabConfig{BaseURL: server.URL, TokenEnv: "GITLAB_TOKEN_1137"}})
	require.NoError(t, err)
	gitlab.ClientForTest(provider, server.Client())

	s, _, audit := issueServer(t)
	s.forgeIssueResolver = gitLabClassifier{provider}
	project := s.projectRegistry.GetProject("p")
	project.Forge.Provider, project.Forge.GitHub.Repo = "gitlab", ""
	iss := &project.Forge.Issues
	iss.Repos = []string{"acme/team/app"}
	iss.AllowedLabels = []string{"bug", "release::next", "release::current"}
	iss.RemovableLabels = []string{"release::next", "release::current"}
	iss.EvidenceLabels = []string{"release::current"}
	iss.MaxLabelWritesPerRun = 2
	s.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
		return agenttools.Allowlist{Role: []string{"forge_add_labels", "forge_move_label"}}, mcpGapNone
	}
	refusal := func(body string) string { return decodeQueryResp(t, issueCall(s, body)).Refusal }

	// The workflow says release:next; the project has release::next.
	const move = `{"operation":"move_label","repo":"acme/team/app","number":1,"from":"release:next","to":"release:current"`
	require.Contains(t, refusal(move+`}`), "needs a commit sha", "the other spelling went around the evidence rule")
	message = "fix: #12 another"
	require.Contains(t, refusal(move+`,"sha":"abc1234"}`), "does not cite #1")
	message = "fix: #1 the tap"
	require.Contains(t, refusal(`{"operation":"add_labels","repo":"acme/team/app","number":1,"labels":["release:other"]}`), "outside allowlist")
	require.Empty(t, writes)

	require.Empty(t, refusal(move+`,"sha":"abc1234"}`))
	require.Equal(t, []string{`PUT /issues/1 {"add_labels":"release::current","remove_labels":"release::next"}`}, writes)
	require.Contains(t, audit.entries[len(audit.entries)-1].ToolInput, `"to":"release::current"`, "the record has another name than GitLab")

	// An add that would take somebody's label off is refused, says why, and is not counted as a write.
	labels = `"release::frozen"`
	require.Contains(t, refusal(`{"operation":"add_labels","repo":"acme/team/app","number":1,"labels":["release::next"]}`), "the same scope")
	require.Contains(t, audit.entries[len(audit.entries)-1].ToolOutput, "refused")
	require.Len(t, writes, 1)

	labels = ""
	require.Empty(t, refusal(`{"operation":"add_labels","repo":"acme/team/app","number":1,"labels":["bug"]}`))
	require.Contains(t, refusal(`{"operation":"add_labels","repo":"acme/team/app","number":1,"labels":["bug"]}`), "max_label_writes_per_run")
	require.Len(t, writes, 2)
}
