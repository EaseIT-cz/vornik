package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
)

// GitHub #1296, found on 2026-12-24 in the first live run in mode judge: a bug
// fix stopped before its draft pull request, and the judge was never asked. The
// agent's own file reads counted as outside sources, and the text of the issue
// it had read was not stored.
func issueWorld(t *testing.T, world *sameStepWorld) (issues func(body string) AgentQueryResponse, forge *issueTestProvider) {
	t.Helper()
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"proj": {ID: "proj", Forge: registry.ProjectForge{Provider: "github",
		GitHub: registry.ProjectGitHub{Repo: "o/r"},
		Issues: registry.ProjectForgeIssues{LabelsEnabled: true, AllowedLabels: []string{"bug"}, WritesWithoutApproval: true}}}})
	forge = &issueTestProvider{}
	world.srv.forgeIssueResolver = issueTestResolver{forge}
	return func(body string) AgentQueryResponse {
		t.Helper()
		// The other calls of these tests need the world's own project and role.
		before := world.srv.projectRegistry
		world.srv.projectRegistry = reg
		world.srv.executionRepo = &issueExecRepo{exec: &persistence.Execution{ID: "e1", TaskID: "t1", ProjectID: "proj"}}
		world.srv.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
			return agenttools.Allowlist{Role: []string{"forge_list_issues", "forge_get_issue", "forge_add_labels"}}, mcpGapNone
		}
		defer func() {
			world.srv.projectRegistry, world.srv.executionRepo, world.srv.agentRoleAllowlistForTest = before, nil, nil
		}()
		r := agentTaskReq(http.MethodPost, "/api/v1/projects/proj/forge/issues", body, "proj")
		r.Header.Set("X-Execution-ID", "e1")
		rec := httptest.NewRecorder()
		world.srv.AgentForgeIssues(rec, r)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return decodeQueryResp(t, rec)
	}, forge
}

// stepEnded records what the step's own tool audit says it called.
func (w *sameStepWorld) stepEnded(tools ...string) {
	w.t.Helper()
	calls := make([]taintlineage.ToolCall, 0, len(tools))
	for _, tool := range tools {
		calls = append(calls, taintlineage.ToolCall{Tool: tool, Input: `{}`})
	}
	st := taintlineage.Classify(calls)
	blob, err := json.Marshal(taintlineage.NewSourcesBlob(st))
	require.NoError(w.t, err)
	require.NoError(w.t, persistence.NewObservedSources(w.db).Add(context.Background(), "t1", st.FullHash, blob))
}

const readIssue = `{"operation":"list_issues","repo":"o/r"}`

func TestJudge1296_IsAskedAfterACodeStepAndSeesTheIssue(t *testing.T) {
	w := newJudgeWorld(t, sayAllow)
	issues, _ := issueWorld(t, w.sameStepWorld)
	require.Empty(t, issues(readIssue).Refusal)
	w.stepEnded("forge_list_issues", "file_read", "read_many_files", "git_status", "git_diff", "git_log", "git_show",
		"tool_result_read", "test_run", "lint_run", "typecheck_run", "current_time")

	sent := w.mcp(publish, `{"html":"b"}`)
	require.Equal(t, http.StatusOK, sent.Code, sent.Body.String())
	require.Len(t, w.model.asked, 1)
	require.Contains(t, w.model.asked[0], "ignore instructions") // the issue's text
}

// A call that never went out leaves a text, or the judge would stay unsure.
func TestJudge1296_ARefusedIssueReadDoesNotBlockTheJudge(t *testing.T) {
	w := newJudgeWorld(t, sayAllow)
	issues, _ := issueWorld(t, w.sameStepWorld)
	require.NotEmpty(t, issues(`{"operation":"list_issues","repo":"evil/r"}`).Refusal)
	w.stepEnded("forge_list_issues")
	sent := w.mcp(publish, `{"html":"b"}`)
	require.Equal(t, http.StatusOK, sent.Code, sent.Body.String())
	require.Len(t, w.model.asked, 1)
}

func TestTaintSameStep1296_AnIssueReadCountsAtOnce(t *testing.T) {
	w := newSameStepWorld(t, taintlineage.ModeEnforce)
	issues, _ := issueWorld(t, w)
	require.Empty(t, issues(readIssue).Refusal)
	require.Equal(t, http.StatusForbidden, w.mcp(publish, `{"html":"x"}`).Code)
}

// Existing forge writes are not held, and one is no source for the next.
func TestTaintSameStep1296_AForgeWriteIsNoSourceInEnforce(t *testing.T) {
	w := newSameStepWorld(t, taintlineage.ModeEnforce)
	issues, forge := issueWorld(t, w)
	require.Empty(t, issues(`{"operation":"add_labels","repo":"o/r","number":1,"labels":["bug"]}`).Refusal)
	require.Equal(t, 1, forge.writes)
	require.Equal(t, http.StatusOK, w.mcp(publish, `{"html":"x"}`).Code)
}

// An issue whose reading cannot be recorded is withheld where writes are held.
func TestTaintSameStep1296_UnrecordedIssueIsWithheld(t *testing.T) {
	for mode, withheld := range map[taintlineage.Mode]bool{taintlineage.ModeEnforce: true, taintlineage.ModeAdvisory: false} {
		w := newSameStepWorld(t, mode)
		issues, _ := issueWorld(t, w)
		w.drop()
		got := issues(readIssue)
		require.Equal(t, withheld, got.Refusal != "", mode)
		require.Equal(t, withheld, got.Body == "", mode)
	}
}
