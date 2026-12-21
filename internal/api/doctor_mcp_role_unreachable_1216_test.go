package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1216 (found at production, 2026-12-21: three projects' roles named
// mcp__scraper__* and none was subscribed). mcp_role_unreachable names the
// projects whose roles' allowedTools name a server the project does not
// subscribe to. It warns only when the daemon has that server (the gap is
// fixable); a mention in a role's prose is not counted; --fix subscribes to
// the scraper read-only.
func roleUnreachableTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600))
	}
	swarm := func(id, tools, prose string) string {
		return "---\nswarmId: " + id + "\nroles:\n  - name: collector\n    model: m\n    runtime:\n      image: img\n    permissions:\n      allowedTools: [" + tools + "]\n---\n# " + id + "\n\n### collector\n\n" + prose + "\n"
	}
	write("swarms/s-named.md", swarm("s-named", `"file_read", "mcp__scraper__web_fetch", "mcp__vornik__grant_step_tools"`, "Fetch."))
	write("swarms/s-prose.md", swarm("s-prose", `"file_read"`, "Use mcp__scraper__web_fetch when the daemon provides one."))
	write("swarms/s-other.md", swarm("s-other", `"mcp__gmail__search"`, "Mail."))
	write("workflows/wf.md", "---\nworkflowId: wf\nentrypoint: work\nsteps:\n  work:\n    type: agent\n    prompt: \"Work.\"\n    role: collector\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
	write("projects/named.yaml", "projectId: named\nswarmId: s-named\ndefaultWorkflowId: wf\n")
	write("projects/subscribed.yaml", "projectId: subscribed\nswarmId: s-named\ndefaultWorkflowId: wf\nmcp:\n  servers:\n    - name: scraper\n")
	write("projects/prose.yaml", "projectId: prose\nswarmId: s-prose\ndefaultWorkflowId: wf\n")
	write("projects/other.yaml", "projectId: other\nswarmId: s-other\ndefaultWorkflowId: wf\n")
	return dir
}

func TestDoctorMCPRoleUnreachable_1216(t *testing.T) {
	t.Run("warns on the fixable gap only", func(t *testing.T) {
		h := &DoctorHandlers{configDir: roleUnreachableTree(t)}
		h.SetDaemonMCPServerNames(func() []string { return []string{"scraper"} })
		c := h.checkMCPRoleUnreachable(false)
		require.Equal(t, "WARNING", c.Status, c.Message)
		joined := strings.Join(c.Items, "\n")
		require.Contains(t, joined, "named")
		require.NotContains(t, joined, "subscribed")
		require.NotContains(t, joined, "prose", "a prose mention was counted")
		require.NotContains(t, joined, "vornik", "the built-in vornik server was counted")
		require.Contains(t, c.Message, "gmail", "the server the daemon does not have is not counted in the message")
	})

	t.Run("no daemon entry: counted, not a warning", func(t *testing.T) {
		h := &DoctorHandlers{configDir: roleUnreachableTree(t)}
		h.SetDaemonMCPServerNames(func() []string { return nil })
		c := h.checkMCPRoleUnreachable(false)
		require.Equal(t, "OK", c.Status, c.Message)
		require.Contains(t, c.Message, "scraper")
	})

	t.Run("--fix subscribes read-only and the next run is clean", func(t *testing.T) {
		dir := roleUnreachableTree(t)
		h := &DoctorHandlers{configDir: dir}
		h.SetDaemonMCPServerNames(func() []string { return []string{"scraper"} })
		c := h.checkMCPRoleUnreachable(true)
		require.Contains(t, c.Message, "subscribed", c.Message)
		b, err := os.ReadFile(filepath.Join(dir, "projects", "named.yaml"))
		require.NoError(t, err)
		require.Contains(t, string(b), "allowed_tools: [web_fetch, web_search, ical_events, encode_image]")
		require.Equal(t, "OK", h.checkMCPRoleUnreachable(false).Status)
	})
}

// Item 4: a scraper answering on its port with no daemon entry is named,
// with the command that registers it.
func TestDoctorScraperUnregistered_1216(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	h := &DoctorHandlers{scraperBaseURL: up.URL}
	h.SetDaemonMCPServerNames(func() []string { return nil })
	c := h.checkScraperUnregistered()
	require.Equal(t, "WARNING", c.Status, c.Message)
	require.Contains(t, c.Message, "vornikctl config mcp-server-ensure")

	h.SetDaemonMCPServerNames(func() []string { return []string{"scraper"} })
	require.Equal(t, "OK", h.checkScraperUnregistered().Status)

	up.Close()
	h.SetDaemonMCPServerNames(func() []string { return nil })
	require.Equal(t, "OK", h.checkScraperUnregistered().Status, "no scraper answering is not a gap")
}
