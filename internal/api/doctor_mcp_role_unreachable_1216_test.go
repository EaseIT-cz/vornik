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
		require.Contains(t, string(b), "allowed_tools: [web_fetch, ical_events, encode_image]")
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

// GitHub #1711 (audit of 2027.1.0): the scraper answered any local caller and
// nothing told the operator of an existing install.
func TestDoctorScraperToken_1711(t *testing.T) {
	const token = "Bearer right-token"
	asks := true
	var got []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		if asks && r.Header.Get("Authorization") != token {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer up.Close()
	h := &DoctorHandlers{}
	require.Equal(t, "SKIPPED", h.checkScraperToken().Status)
	entry := &ScraperEntry{URL: up.URL + "/sse", AuthHeaders: map[string]string{"Authorization": token}}
	h.SetScraperEntry(func() *ScraperEntry { return entry })

	c := h.checkScraperToken()
	require.Equal(t, "OK", c.Status, c.Message)
	require.Equal(t, []string{"POST /message ", "POST /message " + token}, got)

	// GitHub #1766: after a restore on another machine the entry sends the old
	// machine's token and the scraper has the new one's. Every call failed with
	// 401 and the check said OK.
	entry.AuthHeaders = map[string]string{"Authorization": "Bearer old-machine-token"}
	c = h.checkScraperToken()
	require.Equal(t, "WARNING", c.Status, c.Message)
	require.Contains(t, c.Message, "secrets/scraper.env")
	require.Contains(t, c.Message, "restart")
	require.NotContains(t, c.Message, "old-machine-token")

	entry.AuthHeaders = nil
	c = h.checkScraperToken()
	require.Equal(t, "WARNING", c.Status)
	require.Contains(t, c.Message, "sends none")

	asks = false
	for _, entry.AuthHeaders = range []map[string]string{nil, {"Authorization": token}} {
		got = nil
		c = h.checkScraperToken()
		require.Equal(t, "WARNING", c.Status, "a scraper that asks for nothing is open, whatever the daemon sends")
		require.Contains(t, c.Message, "any user of this machine")
		require.Len(t, got, 1, "the token goes only to a scraper that asks for one")
	}

	got = nil
	entry.AuthHeaders = map[string]string{"Authorization": token}
	entry.URL = "https://scraper.example.com/sse"
	require.Equal(t, "SKIPPED", h.checkScraperToken().Status, "only this machine is asked")
	entry.URL = up.URL
	up.Close()
	require.Equal(t, "SKIPPED", h.checkScraperToken().Status)
	require.Empty(t, got)
	entry = nil
	require.Equal(t, "SKIPPED", h.checkScraperToken().Status)
}
