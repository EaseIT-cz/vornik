package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1216 (found at production 2026-12-21: the scraper ran and no
// mcp.servers entry named it). `vornikctl config mcp-server-ensure` adds a
// daemon-wide entry when none with that name exists, and never edits one.
func TestEnsureDaemonMCPServer_1216(t *testing.T) {
	in := []byte("# operator comment\nserver:\n  port: 8080\n")
	out, added, err := ensureDaemonMCPServer(in, "scraper", "sse", "http://127.0.0.1:8787/sse", 90)
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	if got, _ := config.GetYAMLListItemField(out, "mcp.servers", "name", "scraper", "url"); got != "http://127.0.0.1:8787/sse" {
		t.Fatalf("no entry:\n%s", out)
	}
	if !strings.Contains(string(out), "# operator comment") {
		t.Fatalf("lost a comment:\n%s", out)
	}
	again, added, err := ensureDaemonMCPServer(out, "scraper", "sse", "http://elsewhere/sse", 90)
	if err != nil || added || string(again) != string(out) {
		t.Fatalf("an existing entry was edited: added=%v err=%v\n%s", added, err, again)
	}
}

func TestConfigMCPServerEnsureCommand_1216(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newConfigMCPServerEnsureCmd()
	cmd.SetArgs([]string{"--config", p, "--name", "scraper", "--transport", "sse", "--url", "http://127.0.0.1:8787/sse", "--timeout-seconds", "90"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "name: scraper") || !strings.Contains(string(b), "timeout_seconds: 90") {
		t.Fatalf("not written:\n%s", b)
	}
	info, _ := os.Stat(p)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}
