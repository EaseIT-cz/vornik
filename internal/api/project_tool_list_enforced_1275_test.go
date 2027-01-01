package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type toolListExecRepo struct {
	persistence.ExecutionRepository
	exec *persistence.Execution
}

func (r toolListExecRepo) GetByTaskID(context.Context, string) (*persistence.Execution, error) {
	return r.exec, nil
}

// listingExecutor is mockMCPExecutor with a catalogue.
type listingExecutor struct {
	mockMCPExecutor
	tools []chat.Tool
}

func (e *listingExecutor) Tools(string) []chat.Tool { return e.tools }

// GitHub #1275 (found at review, 2026-12-24): a project's allowedTools gated
// nothing. Through the real handlers and a real registry: what the agent's
// bridge is offered and what /mcp/call admits is the overlap of both lists.
func TestProjectToolListIsEnforced_1275(t *testing.T) {
	all := []string{"mcp__scraper__web_fetch", "mcp__scraper__web_submit", "mcp__broker__place_order"}
	for _, tc := range []struct {
		name, role, project string
		want                []string
	}{
		{"no project list: the role decides", `["mcp__scraper__*"]`, "", all[:2]},
		{"an empty project list: the role decides", `["mcp__scraper__*"]`, `[]`, all[:2]},
		{"the project narrows a role's wildcard", `["mcp__*"]`, `["mcp__scraper__web_fetch"]`, all[:1]},
		{"the project narrows a role with no list", "", `["file_read", "mcp__scraper__*"]`, all[:2]},
		{"the project gives a role nothing", `["mcp__scraper__web_fetch"]`, `["mcp__*"]`, all[:1]},
		{"no overlap is nothing, not everything", `["mcp__broker__place_order"]`, `["file_read"]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			write("swarms/s.md", "---\nswarmId: s\nroles:\n  - name: worker\n    runtime:\n      image: i\n"+list("    ", tc.role)+"---\n")
			write("workflows/wf.md", "---\nworkflowId: wf\nentrypoint: run\nsteps:\n  run:\n    type: agent\n    prompt: p\n    role: worker\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
			write("projects/proj.yaml", "projectId: proj\nswarmId: s\ndefaultWorkflowId: wf\n"+list("", tc.project))
			reg := registry.New()
			require.NoError(t, reg.Load(dir))

			var sent []string
			exec := &listingExecutor{mockMCPExecutor: mockMCPExecutor{executed: func(_ context.Context, _, name, _ string) (string, error) {
				sent = append(sent, name)
				return "ok", nil
			}}}
			for _, n := range all {
				exec.tools = append(exec.tools, chat.Tool{Type: "function", Function: chat.ToolFunction{Name: n}})
			}
			step := "run"
			srv := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(exec))
			srv.projectRegistry = reg
			srv.executionRepo = toolListExecRepo{exec: &persistence.Execution{ID: "e1", TaskID: "t1", ProjectID: "proj", WorkflowID: "wf", CurrentStepID: &step}}

			req := agentTaskReq(http.MethodGet, "/api/v1/projects/proj/mcp/tools", "", "proj")
			req.SetPathValue("id", "proj")
			rec := httptest.NewRecorder()
			srv.ListMCPTools(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var offered struct{ Tools []chat.Tool }
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &offered))
			require.Equal(t, tc.want, toolNamesOrNil(offered.Tools))

			for _, n := range all {
				req := agentTaskReq(http.MethodPost, "/api/v1/projects/proj/mcp/tools/call", `{"name":"`+n+`","arguments":{}}`, "proj")
				req.SetPathValue("id", "proj")
				rec := httptest.NewRecorder()
				srv.CallMCPTool(rec, req)
				want := http.StatusForbidden
				if slices.Contains(tc.want, n) {
					want = http.StatusOK
				}
				require.Equal(t, want, rec.Code, "%s: %s", n, rec.Body.String())
			}
			require.Equal(t, tc.want, sent, "a refused call must not reach the server")
		})
	}
}

func toolNamesOrNil(tools []chat.Tool) []string {
	var out []string
	for _, t := range tools {
		out = append(out, t.Function.Name)
	}
	return out
}

// The audit row of a tool grant tells two project lists apart, and a grant
// outside the project list is refused.
func TestCeilingHashCountsTheProjectList_1275(t *testing.T) {
	role := (&registry.Project{}).ToolAllowlist(registry.SwarmRole{Permissions: registry.SwarmRolePermissions{AllowedTools: []string{"x", "y"}}})
	narrowed := role
	narrowed.Project = []string{"x"}
	require.NotEqual(t, CeilingHash(role), CeilingHash(narrowed))
	require.Equal(t, []string{"y"}, EvaluateToolGrant([]string{"x", "y"}, narrowed).RefusedNames)
}
