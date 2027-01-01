package service

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
)

// GitHub #1289: the operator's statement reaches the tool client from a
// project's file, from the daemon's server a project names, and from
// broker_read_only; without one, nothing is left alone.
func TestGuardedWrites_ReachesTheClient(t *testing.T) {
	const own = "\n      transport: \"sse\"\n      url: \"http://127.0.0.1:1/sse\"\n"
	for _, tc := range []struct {
		name, entry    string
		daemon, expect bool
	}{
		{"silent", own, false, false},
		{"project", own + "      guarded_writes: true\n", false, true},
		{"read only", own + "      broker_read_only: true\n      allowed_tools: [\"news_recent\"]\n", false, true},
		{"inherited", "\n", true, true},
		{"inherited, silent", "\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Container{Logger: zerolog.Nop(),
				Registry: writeMCPInheritFixture(t, "mcp:\n  servers:\n    - name: \"s1\""+tc.entry),
				Config: &config.Config{MCP: config.MCPConfig{Servers: []config.MCPServerConfig{
					{Name: "s1", Transport: "sse", URL: "http://127.0.0.1:1/sse", GuardedWrites: tc.daemon}}}}}
			got := c.mcpDesiredServers()["test-project"]
			require.Len(t, got, 1)
			require.Equal(t, tc.expect, got[0].GuardedWrites)
		})
	}
}
