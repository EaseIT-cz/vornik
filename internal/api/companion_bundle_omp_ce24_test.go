package api

import (
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Community issue 24 (LLD 21, "The plugin's MCP server in oh-my-pi"): oh-my-pi
// cannot expand .mcp.json's nested default, so the bundle carries its own
// entry for omp in .omp-plugin/plugin.json, which omp reads first.

// ompEnvPattern is omp 19.4.3's expandEnvVars pattern
// (src/discovery/helpers.ts). Re-copy it when omp's expander changes.
var ompEnvPattern = regexp.MustCompile(`\$\{([^}:]+)(?::-([^}]*))?\}`)

// ompExpand ports omp's single-pass expansion: an unset plain ${VAR} stays
// literal; ${VAR:-d} takes d when VAR is unset or empty.
func ompExpand(s string, env map[string]string) string {
	return ompEnvPattern.ReplaceAllStringFunc(s, func(m string) string {
		sub := ompEnvPattern.FindStringSubmatch(m)
		name, hasDefault := sub[1], strings.Contains(m, ":-")
		v, set := env[name]
		if set && (!hasDefault || v != "") {
			return v
		}
		if hasDefault {
			return sub[2]
		}
		return m
	})
}

type mcpServerEntry struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

func readServers(t *testing.T, path string) map[string]mcpServerEntry {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var servers map[string]mcpServerEntry
	if err := json.Unmarshal(raw["mcpServers"], &servers); err != nil {
		t.Fatalf("%s mcpServers: %v", path, err)
	}
	return servers
}

func TestOmpEntryExpandsInOhMyPi_CE24(t *testing.T) {
	const root = "../../contrib/claude-code-companion"
	b, err := os.ReadFile(root + "/.omp-plugin/plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || top["mcpServers"] == nil {
		t.Fatalf(".omp-plugin/plugin.json must hold only mcpServers, has %d keys", len(top))
	}
	omp := readServers(t, root+"/.omp-plugin/plugin.json")
	claude := readServers(t, root+"/.mcp.json")
	o, ok := omp["vornik"]
	if !ok || claude["vornik"].Type != o.Type {
		t.Fatalf("omp entry %+v does not match the Claude Code entry's name and type", omp)
	}

	env := map[string]string{"VORNIK_URL": "https://vornik.example", "VORNIK_COMPANION_TOKEN": "sk-vornik-test"}
	got := ompExpand(o.URL, env)
	u, err := url.Parse(got)
	if err != nil || strings.Contains(got, "}") || u.Path != "/api/v1/mcp/companion" || u.Host != "vornik.example" {
		t.Fatalf("omp expands the url to %q (%v)", got, err)
	}
	if h := ompExpand(o.Headers["Authorization"], env); h != "Bearer sk-vornik-test" {
		t.Fatalf("omp expands the header to %q", h)
	}
	if got := ompExpand(o.URL, map[string]string{}); got != "http://localhost:8080/api/v1/mcp/companion" {
		t.Fatalf("with VORNIK_URL unset omp gives %q", got)
	}

	// Neither entry may hold a key: both take it from the environment or the
	// credential store (review 39e3 F5).
	for _, p := range []string{root + "/.omp-plugin/plugin.json", root + "/.mcp.json"} {
		raw, _ := os.ReadFile(p)
		if strings.Contains(string(raw), "sk-vornik") {
			t.Fatalf("%s holds a literal companion key", p)
		}
	}

	// Why the entry exists: omp leaves a "}" in the Claude Code form. If the
	// two files' forms are ever swapped, this fails.
	if bad := ompExpand(claude["vornik"].URL, env); !strings.Contains(bad, "}") {
		t.Fatalf("the Claude Code entry now expands cleanly in omp (%q); is the omp entry still needed?", bad)
	}
}
