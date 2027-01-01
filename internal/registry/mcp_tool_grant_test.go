package registry

import (
	"os"
	"path/filepath"
	"testing"
)

// pagesTools are the four namespaced tools the assistant + family projects
// record in permissions.allowedTools. That list narrows roles (GitHub #1275);
// the role's list decides what an agent may call.
var pagesTools = []string{
	"mcp__pages__pages_publish_page",
	"mcp__pages__pages_publish_doc",
	"mcp__pages__pages_republish",
	"mcp__pages__pages_list",
}

// pagesServerTools are the raw tool names that must be set as allowed_tools
// on each project's pages mcp.servers entry. This is a SEPARATE gate from
// permissions.allowedTools: it narrows what the server EXPOSES at discovery.
// A name-only entry (no allowed_tools) inherits the daemon connection but NOT
// its allowed_tools (container_subsystems.go copies the project entry's
// AllowedTools), so it would surface all six upstream tools — including
// publish_deck/search — to the dispatcher even though calls are gated. This
// list guards that regression (see the design doc's Implementation Notes #3).
var pagesServerTools = []string{
	"pages_publish_page",
	"pages_publish_doc",
	"pages_republish",
	"pages_list",
}

func writeProject(t *testing.T, dir, name, body string) {
	t.Helper()
	// LoadProjects reads project YAML files from a "projects" subdirectory
	// of the directory it is given, not from the directory itself.
	projectsDir := filepath.Join(dir, "projects")
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", projectsDir, err)
	}
	if err := os.WriteFile(filepath.Join(projectsDir, name+".yaml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func hasAll(got, want []string) bool {
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func hasAny(got, want []string) bool {
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if set[w] {
			return true
		}
	}
	return false
}

// TestMCPToolGrant_ScopedToTwoProjects holds a project-scoped MCP grant:
// assistant + family grant the four pages tools via permissions.allowedTools
// plus a name-only mcp.servers entry; a third project grants none.
func TestMCPToolGrant_ScopedToTwoProjects(t *testing.T) {
	dir := t.TempDir()

	granted := `projectId: %s
swarmId: %s-swarm
defaultWorkflowId: adaptive
mcp:
  servers:
    - name: pages
permissions:
  allowedTools:
    - "mcp__pages__pages_publish_page"
    - "mcp__pages__pages_publish_doc"
    - "mcp__pages__pages_republish"
    - "mcp__pages__pages_list"
`
	writeProject(t, dir, "assistant", "projectId: assistant\nswarmId: assistant-swarm\ndefaultWorkflowId: adaptive\nmcp:\n  servers:\n    - name: pages\n      allowed_tools:\n        - pages_publish_page\n        - pages_publish_doc\n        - pages_republish\n        - pages_list\npermissions:\n  allowedTools:\n    - \"mcp__pages__pages_publish_page\"\n    - \"mcp__pages__pages_publish_doc\"\n    - \"mcp__pages__pages_republish\"\n    - \"mcp__pages__pages_list\"\n")
	writeProject(t, dir, "family", "projectId: family\nswarmId: family-swarm\ndefaultWorkflowId: adaptive\nmcp:\n  servers:\n    - name: pages\n      allowed_tools:\n        - pages_publish_page\n        - pages_publish_doc\n        - pages_republish\n        - pages_list\npermissions:\n  allowedTools:\n    - \"mcp__pages__pages_publish_page\"\n    - \"mcp__pages__pages_publish_doc\"\n    - \"mcp__pages__pages_republish\"\n    - \"mcp__pages__pages_list\"\n")
	writeProject(t, dir, "ibkr-trader", "projectId: ibkr-trader\nswarmId: ibkr-trader-swarm\ndefaultWorkflowId: adaptive\npermissions:\n  allowedTools:\n    - \"place_order\"\n")
	_ = granted

	projects, err := LoadProjects(dir)
	if err != nil {
		t.Fatalf("LoadProjects: %v", err)
	}

	for _, name := range []string{"assistant", "family"} {
		p := projects[name]
		if p == nil {
			t.Fatalf("project %q not loaded", name)
		}
		if !hasAll(p.Permissions.AllowedTools, pagesTools) {
			t.Errorf("%s: missing pages tools; got %v", name, p.Permissions.AllowedTools)
		}
		var pagesSrv *MCPServerConfig
		for i := range p.MCP.Servers {
			if p.MCP.Servers[i].Name == "pages" {
				pagesSrv = &p.MCP.Servers[i]
			}
		}
		if pagesSrv == nil {
			t.Errorf("%s: missing pages mcp.servers entry", name)
		} else if !hasAll(pagesSrv.AllowedTools, pagesServerTools) {
			// Guards the rollout regression (design Implementation Notes #3):
			// without per-server allowed_tools, discovery leaks publish_deck/search.
			t.Errorf("%s: pages mcp.servers entry must set allowed_tools to narrow discovery to %v; got %v",
				name, pagesServerTools, pagesSrv.AllowedTools)
		}
	}

	if other := projects["ibkr-trader"]; other == nil {
		t.Fatal("ibkr-trader not loaded")
	} else if hasAny(other.Permissions.AllowedTools, pagesTools) {
		t.Errorf("ibkr-trader must NOT grant pages tools; got %v", other.Permissions.AllowedTools)
	}
}
