package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcpauth"
)

// GitHub #1216 (found at production 2026-12-21: the scraper ran and no
// mcp.servers entry named it). `vornikctl config mcp-server-ensure` adds a
// daemon-wide entry when none with that name exists, and never edits one.
func TestEnsureDaemonMCPServer_1216(t *testing.T) {
	in := []byte("# operator comment\nserver:\n  port: 8080\n")
	out, added, err := ensureDaemonMCPServer(in, "scraper", "sse", "http://127.0.0.1:8787/sse", "", 90)
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	if got, _ := config.GetYAMLListItemField(out, "mcp.servers", "name", "scraper", "url"); got != "http://127.0.0.1:8787/sse" {
		t.Fatalf("no entry:\n%s", out)
	}
	if !strings.Contains(string(out), "# operator comment") {
		t.Fatalf("lost a comment:\n%s", out)
	}
	again, added, err := ensureDaemonMCPServer(out, "scraper", "sse", "http://elsewhere/sse", "", 90)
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

// GitHub #1711: the quickstart registers the scraper with the name of its
// token, so the daemon sends it. The entry is the one the daemon's config
// decodes and accepts.
func TestEnsureDaemonMCPServer1711_NamesTheBearerSecret(t *testing.T) {
	out, added, err := ensureDaemonMCPServer([]byte("server:\n  port: 8080\n"), "scraper", "sse", "http://127.0.0.1:8787/sse", "SCRAPER_AUTH_TOKEN", 90)
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	var got struct {
		MCP struct {
			Servers []config.MCPServerConfig `yaml:"servers"`
		} `yaml:"mcp"`
	}
	if err := yaml.Unmarshal(out, &got); err != nil || len(got.MCP.Servers) != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Setenv("SCRAPER_AUTH_TOKEN", "tok")
	inj, err := mcpauth.Resolve(got.MCP.Servers[0].Auth, "sse", mcpauth.EnvSecretSource{}, mcpauth.Grants{Unrestricted: true})
	if err != nil || inj.Headers["Authorization"] != "Bearer tok" {
		t.Fatalf("headers %v, %v\n%s", inj.Headers, err, out)
	}
	if _, _, err := ensureDaemonMCPServer([]byte("a: 1\n"), "scraper", "sse", "http://127.0.0.1:8787/sse", "not a name", 90); err == nil {
		t.Fatal("a value that is no secret name was accepted")
	}
}
