package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1216: the doctor's --fix subscribes an existing project to a
// daemon server, read-only, and never edits an entry that exists.
func TestPatchProjectAddMCPSubscription_1216(t *testing.T) {
	readOnly := []string{"web_fetch", "web_search"}
	parse := func(t *testing.T, b []byte) Project {
		t.Helper()
		var p Project
		if err := yaml.Unmarshal(b, &p); err != nil {
			t.Fatalf("patched file does not parse: %v\n%s", err, b)
		}
		return p
	}

	t.Run("adds the entry with the list, keeping the rest", func(t *testing.T) {
		in := []byte("projectId: p\n# kept comment\nsystemPrompt: |\n  line one: with colon\n  line two\n")
		out, changed, err := PatchProjectAddMCPSubscription(in, "scraper", readOnly)
		if err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		p := parse(t, out)
		if len(p.MCP.Servers) != 1 || p.MCP.Servers[0].Name != "scraper" ||
			strings.Join(p.MCP.Servers[0].AllowedTools, ",") != "web_fetch,web_search" {
			t.Fatalf("entry: %+v", p.MCP.Servers)
		}
		if !strings.Contains(string(out), "# kept comment") || !strings.Contains(string(out), "systemPrompt: |") {
			t.Fatalf("lost a comment or the block scalar:\n%s", out)
		}
	})

	t.Run("an existing entry is left as it is", func(t *testing.T) {
		in := []byte("projectId: p\nmcp:\n  servers:\n    - name: scraper\n")
		out, changed, err := PatchProjectAddMCPSubscription(in, "scraper", readOnly)
		if err != nil || changed || string(out) != string(in) {
			t.Fatalf("changed=%v err=%v\n%s", changed, err, out)
		}
	})

	t.Run("appends beside other servers", func(t *testing.T) {
		in := []byte("projectId: p\nmcp:\n  servers:\n    - name: broker\n")
		out, changed, err := PatchProjectAddMCPSubscription(in, "scraper", readOnly)
		if err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		if p := parse(t, out); len(p.MCP.Servers) != 2 || p.MCP.Servers[0].Name != "broker" {
			t.Fatalf("servers: %+v", p.MCP.Servers)
		}
	})

	t.Run("no list is refused: an empty one exposes every tool", func(t *testing.T) {
		if _, _, err := PatchProjectAddMCPSubscription([]byte("projectId: p\n"), "scraper", nil); err == nil {
			t.Fatal("an unrestricted subscription was written")
		}
	})
}

func TestSubscribeProjectToMCPServer_1216(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "projects", "a.yaml")
	if err := os.WriteFile(f, []byte("projectId: alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := SubscribeProjectToMCPServer(dir, "alpha", "scraper", []string{"web_fetch"})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	b, _ := os.ReadFile(f)
	if !strings.Contains(string(b), "allowed_tools: [web_fetch]") {
		t.Fatalf("not written:\n%s", b)
	}
	if changed, err = SubscribeProjectToMCPServer(dir, "alpha", "scraper", []string{"web_fetch"}); err != nil || changed {
		t.Fatalf("second run changed=%v err=%v", changed, err)
	}
	if _, err := SubscribeProjectToMCPServer(dir, "nope", "scraper", []string{"web_fetch"}); err == nil {
		t.Fatal("a missing project was not reported")
	}
}
