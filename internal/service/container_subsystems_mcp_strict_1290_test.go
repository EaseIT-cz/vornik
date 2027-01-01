package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcp"
)

// GitHub #1290: `require_declared_tools` was documented and enforced by the
// client, and nothing carried it there. These start from the files an operator
// writes.
const strictServerYAML = `
mcp:
  servers:
    - name: notes
      transport: stdio
      command: notes-bin
      timeout_seconds: 300
      require_declared_tools: true
      guarded_writes: true
`

func strictContainer(t *testing.T, daemonYAML, projectYAML string) *Container {
	t.Helper()
	cfg := &config.Config{}
	require.NoError(t, yaml.Unmarshal([]byte(daemonYAML), cfg))
	return &Container{Logger: zerolog.Nop(), Registry: writeMCPInheritFixture(t, projectYAML), Config: cfg}
}

func TestRequireDeclaredTools_ReachesTheClient(t *testing.T) {
	own := "mcp:\n  servers:\n    - name: notes\n      transport: stdio\n      command: notes-bin\n"
	for name, c := range map[string]struct {
		daemon, project string
		strict          bool
		timeout         int
	}{
		"subscribed by name":              {strictServerYAML, "mcp:\n  servers:\n    - name: notes\n", true, 300},
		"by name, with a timeout":         {strictServerYAML, "mcp:\n  servers:\n    - name: notes\n      timeout_seconds: 60\n", true, 60},
		"the project's own server":        {"", own + "      require_declared_tools: true\n", true, 0},
		"own server, same name, not set":  {strictServerYAML, own, false, 0},
		"set by the project for a shared": {"mcp:\n  servers:\n    - name: notes\n      transport: stdio\n      command: notes-bin\n", "mcp:\n  servers:\n    - name: notes\n      require_declared_tools: true\n", true, 0},
	} {
		got := strictContainer(t, c.daemon, c.project).mcpDesiredServers()["test-project"]
		require.Len(t, got, 1, name)
		require.Equal(t, c.strict, got[0].RequireDeclaredTools, name)
		require.Equal(t, c.timeout, got[0].TimeoutSeconds, name)
	}
	catalogue := strictContainer(t, strictServerYAML, "").daemonMCPServerConfigs()
	require.Len(t, catalogue, 1)
	require.True(t, catalogue[0].RequireDeclaredTools)
}

// With a real server that offers a delete tool.
func TestRequireDeclaredTools_RefusesTheServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		result := `{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"notes","version":"1"}}`
		if req.Method == "tools/list" {
			result = `{"tools":[{"name":"delete_note","inputSchema":{"type":"object"}}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, req.ID, result)
	}))
	defer srv.Close()
	for strict, want := range map[string]int{"true": 0, "false": 1} {
		c := strictContainer(t, "mcp:\n  servers:\n    - name: notes\n      transport: streamable-http\n      url: "+srv.URL+"\n      require_declared_tools: "+strict+"\n",
			"mcp:\n  servers:\n    - name: notes\n")
		m := mcp.NewManager(zerolog.New(zerolog.NewTestWriter(t)))
		m.StartForProject(context.Background(), "test-project", c.mcpDesiredServers()["test-project"])
		require.Len(t, m.Tools("test-project"), want, "require_declared_tools: %s", strict)
		m.Close()
	}
}

// GitHub #1383: the doctor compares secrets.tool_credentials with the tools a
// connected server really offers.
func TestToolCredentialNames_1383(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		result := `{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"notes","version":"1"}}`
		if req.Method == "tools/list" {
			result = `{"tools":[{"name":"publish_note","inputSchema":{"type":"object"}}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, req.ID, result)
	}))
	defer srv.Close()
	c := strictContainer(t, "mcp:\n  servers:\n    - name: notes\n      transport: streamable-http\n      url: "+srv.URL+"\nsecrets:\n  tool_credentials:\n    - tool: \" mcp__notes__publisher \"\n      credential_field: password\n",
		"mcp:\n  servers:\n    - name: notes\n")
	mappings, offered := c.toolCredentialNames()
	require.Equal(t, []string{"mcp__notes__publisher"}, mappings)
	require.Empty(t, offered, "no manager yet")
	c.mcpManager = mcp.NewManager(zerolog.Nop())
	defer c.mcpManager.Close()
	c.mcpManager.StartForProject(context.Background(), "test-project", c.mcpDesiredServers()["test-project"])
	_, offered = c.toolCredentialNames()
	require.Equal(t, []string{"mcp__notes__publish_note"}, offered)
}
