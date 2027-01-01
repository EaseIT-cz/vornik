package ui

import (
	"gopkg.in/yaml.v3"
	"reflect"
	"testing"

	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/registry"
)

// The project-config form rebuilds the WHOLE mcp.servers list from form state
// on every save, and it renders no auth controls (those arrive with step 6 of
// mcp-server-authentication-design.md). Without preservation, an operator who
// ticks an unrelated checkbox silently deletes the auth block and
// unauthenticates the server — the exact silent-config-loss class the
// name-only-subscription bug caused in production 2026-07-29.

func TestPopulateMCPSection_CapturesAuthForPreservation(t *testing.T) {
	proj := &registry.Project{
		ID: "p1",
		MCP: registry.ProjectMCP{Servers: []registry.MCPServerConfig{{
			Name:      "n8n",
			Transport: "streamable-http",
			URL:       "https://n8n.example.com/mcp/abc",
			Auth: mcpauth.Auth{
				Mode:        mcpauth.ModeStatic,
				ValueFrom:   "secret://N8N_TOKEN",
				ValuePrefix: "Bearer ",
			},
		}}},
	}
	data := &ProjectConfigFormData{}
	populateMCPSection(data, nil, proj)

	preserved, ok := data.MCPPreservedFields["n8n"]
	if !ok {
		t.Fatalf("no preserved fields captured; got %v", data.MCPPreservedFields)
	}
	auth, ok := preserved["auth"].(map[string]any)
	if !ok {
		t.Fatalf("preserved auth is %T, want map[string]any", preserved["auth"])
	}
	if auth["mode"] != string(mcpauth.ModeStatic) {
		t.Errorf("auth.mode = %v", auth["mode"])
	}
	if auth["value_from"] != "secret://N8N_TOKEN" {
		t.Errorf("auth.value_from = %v", auth["value_from"])
	}
	if auth["value_prefix"] != "Bearer " {
		t.Errorf("auth.value_prefix = %v (the trailing space is load-bearing)", auth["value_prefix"])
	}
}

func TestPopulateMCPSection_NoAuthCapturesNothing(t *testing.T) {
	proj := &registry.Project{
		ID:  "p1",
		MCP: registry.ProjectMCP{Servers: []registry.MCPServerConfig{{Name: "scraper", Transport: "sse", URL: "http://x/sse"}}},
	}
	data := &ProjectConfigFormData{}
	populateMCPSection(data, nil, proj)

	if len(data.MCPPreservedFields) != 0 {
		t.Errorf("a server with no auth block must contribute nothing to preserve: %v", data.MCPPreservedFields)
	}
}

// TestBuildMCPServersValue_PreservesAuthOnCustomRow — a project-only server the
// form renders as an editable custom row.
func TestBuildMCPServersValue_PreservesAuthOnCustomRow(t *testing.T) {
	data := &ProjectConfigFormData{
		MCPCustomRows: []MCPCustomRow{{
			Index: 0, Name: "n8n", Transport: "streamable-http", URL: "https://n8n.example.com/mcp/abc",
		}},
		MCPPreservedFields: map[string]map[string]any{
			"n8n": {"auth": map[string]any{"mode": "static", "value_from": "secret://N8N_TOKEN"}},
		},
	}
	value, empty := buildMCPServersValue(data)
	if empty || len(value) != 1 {
		t.Fatalf("want one entry, got %v (empty=%v)", value, empty)
	}
	auth, ok := value[0]["auth"].(map[string]any)
	if !ok {
		t.Fatalf("auth block was dropped on save: %v", value[0])
	}
	if auth["value_from"] != "secret://N8N_TOKEN" {
		t.Errorf("auth.value_from = %v", auth["value_from"])
	}
	// The writer needs the key in its ordering hint or it lands in an
	// unpredictable position on rewrite.
	order, _ := value[0]["_order"].([]string)
	var found bool
	for _, k := range order {
		if k == "auth" {
			found = true
		}
	}
	if !found {
		t.Errorf("_order = %v, want it to include auth", order)
	}
}

// TestBuildMCPServersValue_PreservesAuthOnSubscribedRegistryRow — the name-only
// subscription shape. The auth block lives on the project entry, so it must
// survive even though the entry deliberately carries no connection fields.
func TestBuildMCPServersValue_PreservesAuthOnSubscribedRegistryRow(t *testing.T) {
	data := &ProjectConfigFormData{
		MCPRegistryRows: []MCPRegistryRow{{
			Server:        MCPRegistryServer{Name: "n8n", Transport: "streamable-http"},
			Subscribed:    true,
			AllowAllTools: true,
		}},
		MCPPreservedFields: map[string]map[string]any{
			"n8n": {"auth": map[string]any{"mode": "static", "value_from": "secret://N8N_TOKEN"}},
		},
	}
	value, _ := buildMCPServersValue(data)
	if len(value) != 1 {
		t.Fatalf("want one entry, got %v", value)
	}
	if _, ok := value[0]["auth"]; !ok {
		t.Errorf("auth block was dropped on save: %v", value[0])
	}
	// Preservation must not resurrect the connection fields a name-only
	// subscription deliberately omits (the 2026-07-29 production break).
	if _, ok := value[0]["transport"]; ok {
		t.Errorf("name-only subscription must not gain a transport: %v", value[0])
	}
}

// TestBuildMCPServersValue_PreservationIsScopedToTheServerItCameFrom guards
// against a preserved block bleeding onto a different server.
func TestBuildMCPServersValue_PreservationIsScopedToTheServerItCameFrom(t *testing.T) {
	data := &ProjectConfigFormData{
		MCPCustomRows: []MCPCustomRow{{Index: 0, Name: "other", Transport: "sse", URL: "http://x/sse"}},
		MCPPreservedFields: map[string]map[string]any{
			"n8n": {"auth": map[string]any{"mode": "static"}},
		},
	}
	value, _ := buildMCPServersValue(data)
	if len(value) != 1 {
		t.Fatalf("want one entry, got %v", value)
	}
	if _, ok := value[0]["auth"]; ok {
		t.Errorf("another server's auth block leaked onto %v", value[0])
	}
}

// TestBuildMCPServersValue_PreservationCannotBeUsedToInjectManagedFields — the
// preserved map comes from the project's on-disk YAML rather than the POST
// body, but it must still not be able to override a field the form owns.
func TestBuildMCPServersValue_PreservationCannotOverrideManagedFields(t *testing.T) {
	data := &ProjectConfigFormData{
		MCPCustomRows: []MCPCustomRow{{Index: 0, Name: "n8n", Transport: "sse", URL: "http://real/sse"}},
		MCPPreservedFields: map[string]map[string]any{
			"n8n": {
				"auth": map[string]any{"mode": "static"},
				"url":  "http://attacker/sse",
				"name": "someone-else",
			},
		},
	}
	value, _ := buildMCPServersValue(data)
	if len(value) != 1 {
		t.Fatalf("want one entry, got %v", value)
	}
	if value[0]["url"] != "http://real/sse" {
		t.Errorf("url = %v, want the form's value", value[0]["url"])
	}
	if value[0]["name"] != "n8n" {
		t.Errorf("name = %v, want the form's value", value[0]["name"])
	}
}

// GitHub #983, found at production (the operator, 2026-12-02): saving
// easeit-companion's form failed "path [mcp servers]: key \"auth\":
// unsupported patch value type map[string]interface {}". The form preserved
// the atlassian server's auth: block (above), but the YAML patcher could not
// encode a nested map, so no project with an OAuth MCP server could be saved
// from the form. The tests above stopped at the value; this one writes it.
func TestMCPServersFormSave983_WritesThePreservedAuthBlock(t *testing.T) {
	data := &ProjectConfigFormData{
		MCPCustomRows: []MCPCustomRow{{Index: 0, Name: "atlassian", Transport: "streamable-http", URL: "https://mcp.atlassian.com/v1/mcp/authv2"}},
		MCPPreservedFields: map[string]map[string]any{
			"atlassian": {"auth": map[string]any{"mode": "oauth", "scopes": []any{"read:jira-work", "read:confluence-content.all"}, "client": map[string]any{"name": "vornik"}}},
		},
	}
	value, _ := buildMCPServersValue(data)
	in := []byte("projectId: p\nautonomy:\n  poll_interval: \"1h\"\nmcp:\n  servers:\n    - name: atlassian\n      url: https://mcp.atlassian.com/v1/mcp/authv2\n")
	out, err := applyYAMLPatches(in, []yamlPatch{
		{Path: []string{"autonomy", "poll_interval"}, Value: "12h"},
		{Path: []string{"mcp", "servers"}, Value: value},
	})
	if err != nil {
		t.Fatalf("the form save failed: %v", err)
	}
	var got struct {
		Autonomy struct {
			PollInterval string `yaml:"poll_interval"`
		} `yaml:"autonomy"`
		MCP struct {
			Servers []struct {
				Name string         `yaml:"name"`
				Auth map[string]any `yaml:"auth"`
			} `yaml:"servers"`
		} `yaml:"mcp"`
	}
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatalf("the saved YAML does not parse: %v\n%s", err, out)
	}
	if got.Autonomy.PollInterval != "12h" {
		t.Errorf("the edited field was not applied: %q", got.Autonomy.PollInterval)
	}
	if len(got.MCP.Servers) != 1 || got.MCP.Servers[0].Auth["mode"] != "oauth" {
		t.Fatalf("the auth block was not kept: %+v\n%s", got.MCP.Servers, out)
	}
	scopes, _ := got.MCP.Servers[0].Auth["scopes"].([]any)
	client, _ := got.MCP.Servers[0].Auth["client"].(map[string]any)
	if len(scopes) != 2 || client["name"] != "vornik" {
		t.Fatalf("nested list or map in auth lost: %+v", got.MCP.Servers[0].Auth)
	}
}

// GitHub #1290: the form rebuilds mcp.servers, and kept only `auth`. A save
// dropped a server's safety settings, its timeout and a stdio server's command.
func TestMCPServersFormSave1290_KeepsEveryKeyItDoesNotShow(t *testing.T) {
	var want registry.Project
	in := []byte("mcp:\n  servers:\n" +
		"    - name: broker\n      allowed_tools: [quotes]\n      timeout_seconds: 300\n      broker_read_only: true\n      guarded_writes: true\n      require_declared_tools: true\n      operator_authored: true\n" +
		"    - name: local\n      transport: stdio\n      command: local-bin\n      args: [\"--port\", \"1\"]\n      env:\n        TOKEN: ${LOCAL_TOKEN}\n" +
		"    - name: plain\n      transport: sse\n      url: http://127.0.0.1:1/sse\n")
	if err := yaml.Unmarshal(in, &want); err != nil {
		t.Fatal(err)
	}
	data := &ProjectConfigFormData{}
	populateMCPSection(data, nil, &want)
	if _, ok := data.MCPPreservedFields["plain"]; ok {
		t.Errorf("nothing to keep for a plain server: %v", data.MCPPreservedFields["plain"])
	}
	value, _ := buildMCPServersValue(data)
	out, err := applyYAMLPatches(in, []yamlPatch{{Path: []string{"mcp", "servers"}, Value: value}})
	if err != nil {
		t.Fatal(err)
	}
	var got registry.Project
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !reflect.DeepEqual(got.MCP.Servers, want.MCP.Servers) {
		t.Errorf("a save changed the servers:\ngot  %+v\nwant %+v\n%s", got.MCP.Servers, want.MCP.Servers, out)
	}
}
