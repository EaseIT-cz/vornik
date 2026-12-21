package api

import (
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// updatePluginSkills rewrites the bundles from the canonical texts
// (`make plugin-skills`). Without it the test only compares.
var updatePluginSkills = flag.Bool("update-plugin-skills", false, "rewrite the plugin bundles' skills from internal/api/plugin_skills")

// pluginBundleSkillsDir is where each plugin client's bundle keeps its skills.
var pluginBundleSkillsDir = map[string]string{
	"claude-code": filepath.Join("..", "..", "contrib", "claude-code-companion", "skills"),
	"codex":       filepath.Join("..", "..", "contrib", "codex-companion", "skills"),
}

// GitHub #1198 (companion RAG-first guidance design §12.2 item 3): the two
// bundles' skills are renderings of one canonical text each. Before this,
// the copies had drifted (delegate by 435 lines). Found at: review (the
// as-built record, §12.1), observed at production (a connector-only client
// had none of the plugins' know-how).
func TestPluginSkillBundlesAreRenderings_1198(t *testing.T) {
	for client, dir := range pluginBundleSkillsDir {
		var want []string
		for _, sk := range pluginSkills() {
			if !sk.targets(client) {
				continue
			}
			want = append(want, sk.Name)
			path := filepath.Join(dir, sk.Name, "SKILL.md")
			rendered := renderPluginSkill(sk.Text, client)
			if *updatePluginSkills {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Errorf("%s: %v (run `make plugin-skills`)", path, err)
				continue
			}
			if string(got) != rendered {
				t.Errorf("%s differs from the rendering of internal/api/plugin_skills/%s/SKILL.md for %s: edit the canonical text, then run `make plugin-skills`", path, sk.Name, client)
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var have []string
		for _, e := range entries {
			if e.IsDir() {
				have = append(have, e.Name())
			}
		}
		sort.Strings(want)
		if strings.Join(have, ",") != strings.Join(want, ",") {
			t.Errorf("%s holds skills %v; the canonical texts that target %s are %v", dir, have, client, want)
		}
	}
	if len(pluginSkills()) != 10 {
		t.Errorf("%d canonical skills, want 10 (§12.2 item 3)", len(pluginSkills()))
	}
}

// What a connector client is served carries nothing that belongs to a
// plugin harness: no client block, no placeholder, no plugin-qualified tool
// name, no slash command, no hook.
func TestPluginSkillConnectorRendering_1198(t *testing.T) {
	served := 0
	for _, sk := range pluginSkills() {
		if !sk.targets("connector") {
			continue
		}
		served++
		body := renderPluginSkill(sk.Text, "connector")
		for _, bad := range []string{"<!-- only:", "<!-- end only", "<!-- targets:", "{{", "mcp__", "/vornik-companion:", "SessionStart"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: the connector rendering contains %q", sk.Name, bad)
			}
		}
		if !strings.HasPrefix(body, "---\n") {
			t.Errorf("%s: the connector rendering does not open with its frontmatter", sk.Name)
		}
	}
	if served != 9 {
		t.Errorf("%d skills served to connectors, want 9 (all but backlog-deposit)", served)
	}
}

func TestRenderPluginSkill_1198(t *testing.T) {
	text := "<!-- targets: [claude-code, codex, connector] -->\n---\nname: x\n---\nTeaches {{agent}} to call {{tool:recall}}.\n" +
		"<!-- only:claude-code -->\nUse /vornik-companion:upload.\n<!-- end only -->\n" +
		"<!-- only:codex,connector -->\nDelegate with inputArtifacts.\n<!-- end only -->\nEnd.\n"
	cases := map[string]string{
		"claude-code": "---\nname: x\n---\nTeaches Claude to call mcp__plugin_vornik-companion_vornik__recall.\nUse /vornik-companion:upload.\nEnd.\n",
		"codex":       "---\nname: x\n---\nTeaches Codex to call mcp__vornik__recall.\nDelegate with inputArtifacts.\nEnd.\n",
		"connector":   "---\nname: x\n---\nTeaches the assistant to call recall.\nDelegate with inputArtifacts.\nEnd.\n",
	}
	for client, want := range cases {
		if got := renderPluginSkill(text, client); got != want {
			t.Errorf("%s:\n got %q\nwant %q", client, got, want)
		}
	}
}

// {{name:X}} renders bare for Claude Code and by the client's full name
// elsewhere (GitHub #1213: one delegate text, each client's naming rule).
func TestPluginSkillNamePlaceholder_1213(t *testing.T) {
	text := "x {{name:recall}} y {{tool:recall}}"
	for client, want := range map[string]string{
		"claude-code": "x recall y mcp__plugin_vornik-companion_vornik__recall",
		"codex":       "x mcp__vornik__recall y mcp__vornik__recall",
		"connector":   "x recall y recall",
	} {
		if got := renderPluginSkill(text, client); got != want {
			t.Errorf("%s: %q, want %q", client, got, want)
		}
	}
	if err := checkPluginSkillText("{{name:recall}}"); err != nil {
		t.Errorf("{{name:}} refused: %v", err)
	}
}
