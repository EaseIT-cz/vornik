package agent

import (
	"os"
	"regexp"
	"testing"
)

// The tool discovery wrote its errors to /tmp/mcp_discover_err. On a machine
// with two CI runners the file belonged to the other one's user, the write was
// refused, and the agent went on without its MCP tools (CI run 52474082500,
// 2026-12-29). A temporary file of the entrypoint comes from mktemp.
func TestEntrypointHasNoFixedTemporaryFile(t *testing.T) {
	src, err := os.ReadFile("../../images/vornik-agent/entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	if hits := regexp.MustCompile(`/tmp/[A-Za-z0-9_.-]+`).FindAllString(string(src), -1); len(hits) > 0 {
		t.Errorf("fixed temporary files in entrypoint.sh, use mktemp: %v", hits)
	}
}
