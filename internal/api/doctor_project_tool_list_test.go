package api

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1275 (found at review, 2026-12-24): a role may use a tool only when
// its own list and its project's both allow it. project_tool_list names the
// projects whose list takes tools from a role, before a task runs into it.
func TestDoctorProjectToolList_1275(t *testing.T) {
	// check writes one swarm s with the given roles (name → allowedTools, "" for
	// none) and one project per entry of lists ("" for no list).
	check := func(t *testing.T, roles [][2]string, lists map[string]string) DoctorCheck {
		t.Helper()
		dir := t.TempDir()
		write := func(rel, body string) {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600))
		}
		swarm := "---\nswarmId: s\nroles:\n"
		prompts := ""
		for _, r := range roles {
			swarm += "  - name: " + r[0] + "\n    model: m\n    runtime:\n      image: img\n"
			if r[1] != "" {
				swarm += "    permissions:\n      allowedTools: [" + r[1] + "]\n"
			}
			prompts += "\n### " + r[0] + "\n\nWork.\n"
		}
		write("swarms/s.md", swarm+"---\n# s\n"+prompts)
		write("workflows/wf.md", "---\nworkflowId: wf\nentrypoint: work\nsteps:\n  work:\n    type: agent\n    prompt: \"Work.\"\n    role: "+roles[0][0]+"\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
		for id, list := range lists {
			body := "projectId: " + id + "\nswarmId: s\ndefaultWorkflowId: wf\n"
			if list != "" {
				body += "permissions:\n  allowedTools: [" + list + "]\n"
			}
			write("projects/"+id+".yaml", body)
		}
		c := (&DoctorHandlers{configDir: dir}).checkProjectToolList()
		require.Equal(t, "project_tool_list", c.Name)
		return c
	}

	t.Run("names the roles and the tools they lose", func(t *testing.T) {
		c := check(t, [][2]string{
			{"inside", `file_read, memory_search, "mcp__scraper__web_fetch"`}, // memory_search: every role has it
			{"shell", `file_read, run_shell`},
			{"wide", `"mcp__scraper__*"`}, // wider than the one tool the project lists
			{"open", ""},
		}, map[string]string{"listed": `file_read, "mcp__scraper__web_fetch"`, "unlisted": ""})
		require.Equal(t, "WARNING", c.Status, c.Message)
		require.Len(t, c.Items, 1)
		require.Contains(t, c.Items[0], "listed: ")
		require.Contains(t, c.Items[0], "shell (run_shell)")
		require.Contains(t, c.Items[0], "wide (mcp__scraper__*)")
		require.Contains(t, c.Items[0], "open (file_write, run_shell, MCP tools not on the project's list)")
		require.NotContains(t, c.Items[0], "inside")
		require.Contains(t, c.Message, "1 of 2 project(s)")
		require.Contains(t, c.Message, "calls to those tools are refused")
	})

	t.Run("a wildcard in the project's list covers the role's tool", func(t *testing.T) {
		c := check(t, [][2]string{{"r", `"mcp__scraper__web_fetch"`}}, map[string]string{"p": `"mcp__scraper__*"`})
		require.Equal(t, "OK", c.Status, c.Items)
		require.Contains(t, c.Message, "1 of 1 project(s)")
	})

	t.Run("nothing has a list: not examined, not clean", func(t *testing.T) {
		c := check(t, [][2]string{{"r", ""}}, map[string]string{"p": ""})
		require.Equal(t, "SKIPPED", c.Status, c.Message)
	})

	t.Run("an item stays one short line", func(t *testing.T) {
		var tools []string
		for i := range 30 {
			tools = append(tools, fmt.Sprintf("tool_%02d", i))
		}
		var roles [][2]string
		for i := range 20 {
			roles = append(roles, [2]string{fmt.Sprintf("role%02d", i), strings.Join(tools, ", ")})
		}
		c := check(t, roles, map[string]string{"p": "file_read"})
		require.Len(t, c.Items, 21) // the project's, and one per role with unknown names (GitHub #1497)
		require.Contains(t, c.Items[0], "and 27 more")
		require.Contains(t, c.Items[0], "and 15 more role(s)")
		require.Less(t, len(c.Items[0]), 400)
		require.NotContains(t, c.Items[0], "\n")
	})

	t.Run("no config dir", func(t *testing.T) {
		require.Equal(t, "SKIPPED", (&DoctorHandlers{}).checkProjectToolList().Status)
	})
}

// GitHub #1497 (found at review): a tool name in allowedTools that no tool has
// grants nothing, and neither the load nor the doctor said so.
func TestDoctorProjectToolList_NamesAToolThatDoesNotExist_1497(t *testing.T) {
	check := func(t *testing.T, role, project string) DoctorCheck {
		t.Helper()
		dir := t.TempDir()
		for rel, body := range map[string]string{
			"swarms/s.md":     "---\nswarmId: s\nroles:\n  - name: writer\n    model: m\n    runtime:\n      image: img\n    permissions:\n      allowedTools: [" + role + "]\n---\n# s\n\n### writer\n\nWork.\n",
			"workflows/wf.md": "---\nworkflowId: wf\nentrypoint: work\nsteps:\n  work:\n    type: agent\n    prompt: \"Work.\"\n    role: writer\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
			"projects/p.yaml": "projectId: p\nswarmId: s\ndefaultWorkflowId: wf\nmcp:\n  servers:\n    - name: web\n      transport: sse\n      url: http://127.0.0.1:1/sse\n      allowed_tools: [web_fetch]\n" + project,
		} {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600))
		}
		return (&DoctorHandlers{configDir: dir}).checkProjectToolList()
	}
	c := check(t, `file_read, web_fetch, "mcp__web__*", "mcp__*", file_raed, "mcp__web"`, "")
	require.Equal(t, "WARNING", c.Status, c.Message)
	require.Equal(t, []string{`no built-in tool: swarm s, role writer: "file_raed", "mcp__web"`}, c.Items)
	require.Contains(t, c.Message, "mcp__<server>__<tool>")

	c = check(t, `file_read`, "permissions:\n  allowedTools: [file_read, File_Write]\n")
	require.Equal(t, "WARNING", c.Status, c.Message)
	require.Equal(t, []string{`no built-in tool: project p: "File_Write"`}, c.Items)

	c = check(t, `file_read, web_fetch`, "")
	require.NotEqual(t, "WARNING", c.Status, c.Items)
	require.Contains(t, c.Message, "1 allowedTools list(s) name only known tools")
}
