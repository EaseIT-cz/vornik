package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1231 item 1 (found at review): config.yaml was truncated and
// rewritten, so a daemon reloading meanwhile read half of it.
func TestConfigMCPServerEnsure1231_ReplacesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const before = "server:\n  address: 127.0.0.1:8080\n"
	require.NoError(t, os.WriteFile(path, []byte(before), 0o600))
	reader, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = reader.Close() }()
	cmd := newConfigMCPServerEnsureCmd()
	cmd.SetArgs([]string{"--config", path, "--name", "scraper", "--transport", "sse", "--url", "http://127.0.0.1:9/sse"})
	require.NoError(t, cmd.Execute())
	held := make([]byte, 256)
	n, _ := reader.Read(held)
	require.Equal(t, before, string(held[:n]), "a reader that had the file open must read all of the old content")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(got), "scraper")
}
