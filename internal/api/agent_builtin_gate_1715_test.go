package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apigateway"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// builtinGateServer loads a real registry whose worker role has roleTools and
// whose project has projectTools (YAML lists, "" for none), with an execution
// of task t1 on workflow wf.
func builtinGateServer(t *testing.T, roleTools, projectTools string, edit func(*persistence.Execution)) (*Server, *fakeQueryGateway) {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600))
	}
	list := func(indent, tools string) string {
		if tools == "" {
			return ""
		}
		return indent + "permissions:\n" + indent + "  allowedTools: " + tools + "\n"
	}
	write("swarms/s.md", "---\nswarmId: s\nleadRole: boss\nroles:\n  - name: worker\n    runtime:\n      image: i\n"+list("    ", roleTools)+
		"  - name: boss\n    runtime:\n      image: i\n    permissions:\n      allowedTools: [\"file_read\"]\n---\n")
	write("workflows/wf.md", "---\nworkflowId: wf\nentrypoint: run\nsteps:\n  run:\n    type: agent\n    prompt: p\n    role: worker\n    on_success: plan\n"+
		"  plan:\n    type: plan\n    prompt: p\n    role: boss\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
	write("projects/proj.yaml", "projectId: proj\nswarmId: s\ndefaultWorkflowId: wf\n"+list("", projectTools))
	reg := registry.New()
	require.NoError(t, reg.Load(dir))
	step := "run"
	exec := &persistence.Execution{ID: "e1", TaskID: "t1", ProjectID: "proj", WorkflowID: "wf", CurrentStepID: &step}
	if edit != nil {
		edit(exec)
	}
	gw := &fakeQueryGateway{resp: apigateway.Response{Status: 200, Body: "ok"}}
	srv := NewServer(WithLogger(zerolog.Nop()))
	srv.projectRegistry, srv.executionRepo = reg, toolListExecRepo{exec: exec}
	srv.apiGatewayClient, srv.toolAuditRepo = gw, &stubAuditRepo{}
	return srv, gw
}

// GitHub #1715 (audit #1697): a role with a shell called POST .../api/query
// itself, although neither its role nor its project listed query_api, and
// reached every provider of the gateway. The lists were checked only inside
// the container.
func TestAgentAPIRoutesNeedTheTool_1715(t *testing.T) {
	atStep := func(id string) func(*persistence.Execution) {
		return func(e *persistence.Execution) { e.CurrentStepID = &id }
	}
	for _, tc := range []struct {
		name, role, project string
		edit                func(*persistence.Execution)
		query, list         bool
	}{
		{"the role lists both", `["query_api", "list_apis"]`, "", nil, true, true},
		{"the role lists only query_api", `["query_api"]`, "", nil, true, false},
		{"both lists have them", `["query_api", "list_apis"]`, `["query_api", "list_apis"]`, nil, true, true},
		{"a role with other tools", `["file_read", "run_shell"]`, "", nil, false, false},
		{"a role with no list has the defaults only", "", "", nil, false, false},
		{"an MCP wildcard is not a built-in", `["run_shell", "mcp__*"]`, "", nil, false, false},
		{"the project narrows the role", `["query_api", "list_apis"]`, `["run_shell"]`, nil, false, false},
		{"the project gives a role nothing", `["run_shell"]`, `["query_api"]`, nil, false, false},
		{"a finished execution has no role", `["query_api"]`, "", atStep("done"), false, false},
		{"an unknown step has no role", `["query_api"]`, "", atStep("gone"), false, false},
		{"the lead of a plan step has its own list", `["query_api", "list_apis"]`, "", atStep("plan"), false, false},
		{"a planned role keeps its own list", `["query_api", "list_apis"]`, "", func(e *persistence.Execution) {
			atStep("plan")(e)
			e.StateSnapshot = []byte(`{"planSteps":["boss","worker"],"planIndex":1}`)
		}, true, true},
		{"a planned role is not widened by a later one", `["query_api"]`, "", func(e *persistence.Execution) {
			atStep("plan")(e)
			e.StateSnapshot = []byte(`{"planSteps":["boss","worker"]}`)
		}, false, false},
		// #1067: a branch's one-step workflow is in no registry, only in the
		// execution's own copy.
		{"a parallel branch keeps its role's list", `["query_api", "list_apis"]`, "", func(e *persistence.Execution) {
			atStep("branch")(e)
			e.WorkflowID = "parallel-branch:worker"
			own, err := json.Marshal(&registry.Workflow{ID: e.WorkflowID, Entrypoint: "branch",
				Steps: map[string]registry.WorkflowStep{"branch": {Type: "agent", Role: "worker"}}})
			if err != nil {
				t.Fatal(err)
			}
			e.WorkflowSnapshot = own
		}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, gw := builtinGateServer(t, tc.role, tc.project, tc.edit)
			code := func(ok bool) int {
				if ok {
					return http.StatusOK
				}
				return http.StatusForbidden
			}
			rec := httptest.NewRecorder()
			srv.AgentQueryAPI(rec, agentTaskReq(http.MethodPost, "/api/v1/projects/proj/api/query", `{"provider":"maps","path":"x"}`, "proj"))
			require.Equal(t, code(tc.query), rec.Code, rec.Body.String())
			require.Equal(t, tc.query, len(gw.calls) == 1, "a refused call must not reach the gateway")
			rec = httptest.NewRecorder()
			srv.AgentListAPIProviders(rec, agentTaskReq(http.MethodGet, "/api/v1/projects/proj/api/providers", "", "proj"))
			require.Equal(t, code(tc.list), rec.Code, rec.Body.String())
		})
	}
}

// The gate is for agents: an operator's key and an install without
// authentication pass it, whatever the running role lists. An agent key bound
// to no task (a warm-pool key from before 2027.1.0) has no role and does not.
func TestAgentBuiltinGateIsForAgents_1715(t *testing.T) {
	srv, _ := builtinGateServer(t, `["file_read"]`, "", nil)
	keyed := func(name string) *http.Request {
		r := agentTaskReq(http.MethodPost, "/x", "", "proj")
		id := &auth.Identity{Extra: map[string]any{auth.ExtraDBKeyRow: &persistence.APIKey{Name: name, ProjectID: "proj"}}}
		return r.WithContext(context.WithValue(r.Context(), identityKey, id))
	}
	for _, tool := range []string{"backlog_deposit", "get_conversation_window", "summarize_thread", "forge_diff_part", "query_api"} {
		require.Empty(t, srv.agentBuiltinRefusal(keyed("operator"), "proj", tool))
		require.Empty(t, srv.agentBuiltinRefusal(httptest.NewRequest(http.MethodPost, "/x", nil), "proj", tool))
		require.NotEmpty(t, srv.agentBuiltinRefusal(keyed("agent:warm_proj:worker"), "proj", tool))
		require.NotEmpty(t, srv.agentBuiltinRefusal(keyed(persistence.TaskKeyNamePrefix+"t1"), "proj", tool))
	}
	require.Empty(t, srv.agentBuiltinRefusal(keyed(persistence.TaskKeyNamePrefix+"t1"), "proj", "memory_search"), "every role has it")
}

// A saved state that does not parse does not make a planned role the lead,
// whose list is usually the wider one (review f948).
func TestExecutionStepRole1715_AnUnreadableStateNamesNoRole(t *testing.T) {
	own, err := json.Marshal(&registry.Workflow{ID: "w", Entrypoint: "plan",
		Steps: map[string]registry.WorkflowStep{"plan": {Type: "plan", Role: "boss"}}})
	if err != nil {
		t.Fatal(err)
	}
	step := "plan"
	exec := &persistence.Execution{WorkflowID: "w", CurrentStepID: &step, WorkflowSnapshot: own}
	for snapshot, want := range map[string]string{"": "boss", `{"planSteps":["worker"]}`: "worker", `{"planSteps":`: ""} {
		exec.StateSnapshot = []byte(snapshot)
		if got := ExecutionStepRole(registry.New(), exec, ""); got != want {
			t.Errorf("state %q: role %q, want %q", snapshot, got, want)
		}
	}
}
