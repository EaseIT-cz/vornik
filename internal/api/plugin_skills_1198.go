package api

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// The plugins' skills, one canonical text each (GitHub #1198; companion
// RAG-first guidance design §12.2 item 3). `make plugin-skills` renders the
// Claude Code and Codex bundles from them, and the daemon serves the
// connector rendering as built-in skills through skill_search and skill_get.
//
// A canonical text opens with `<!-- targets: [client, ...] -->`. In its body,
// `{{tool:NAME}}` is a Vornik tool by the client's full name, `{{name:NAME}}`
// the same tool as prose names it (bare for Claude Code, whose naming note
// maps a bare name to any Vornik server; GitHub #1213), `{{agent}}` the
// agent's name, and lines
// between `<!-- only:client,... -->` and `<!-- end only -->` are kept only
// for the clients listed.
//
//go:embed plugin_skills
var pluginSkillsFS embed.FS

type pluginSkill struct {
	Name    string
	Targets []string
	Index   string // when to use it, one line, for the initialize index
	Text    string
}

func (p pluginSkill) targets(client string) bool {
	for _, t := range p.Targets {
		if t == client {
			return true
		}
	}
	return false
}

// pluginSkillClient is how each client names a Vornik tool and the agent.
var pluginSkillClient = map[string]struct {
	toolPrefix, agent string
	proseBare         bool // {{name:X}} renders bare (the client's prose names tools bare)
}{
	"claude-code": {"mcp__plugin_vornik-companion_vornik__", "Claude", true},
	"codex":       {"mcp__vornik__", "Codex", false},
	"connector":   {"", "the assistant", false},
}

const (
	pluginSkillTargetsOpen = "<!-- targets: ["
	pluginSkillIndexOpen   = "<!-- index: "
	pluginSkillOnlyOpen    = "<!-- only:"
	pluginSkillOnlyEnd     = "<!-- end only -->"
)

// pluginSkillSet is loaded once, when the package initialises: a malformed
// embedded text is a build defect, so it panics at startup (and in every
// test), never inside a request (code review 199f F6).
var pluginSkillSet = loadPluginSkills()

// pluginSkills returns the canonical texts, sorted by name.
func pluginSkills() []pluginSkill { return pluginSkillSet }

// checkPluginSkillText refuses a canonical text the renderer would mangle
// silently: an unterminated client block drops the rest of the skill, and an
// unterminated placeholder ships as literal text (code review 199f F3).
func checkPluginSkillText(text string) error {
	depth := 0
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, pluginSkillOnlyOpen):
			if depth > 0 {
				return errors.New("a client block opens inside another")
			}
			depth++
		case line == pluginSkillOnlyEnd:
			if depth == 0 {
				return errors.New("a client block ends without opening")
			}
			depth--
		}
	}
	if depth != 0 {
		return errors.New("a client block is not closed")
	}
	for rest := text; ; {
		i := strings.Index(rest, "{{")
		if i < 0 {
			return nil
		}
		j := strings.Index(rest[i:], "}}")
		if j < 0 {
			return errors.New("a placeholder is not closed")
		}
		if p := rest[i+2 : i+j]; p != "agent" && !strings.HasPrefix(p, "tool:") && !strings.HasPrefix(p, "name:") {
			return fmt.Errorf("unknown placeholder {{%s}}", p)
		}
		rest = rest[i+j+2:]
	}
}

func loadPluginSkills() []pluginSkill {
	dirs, err := fs.ReadDir(pluginSkillsFS, "plugin_skills")
	if err != nil {
		panic("plugin_skills: " + err.Error())
	}
	out := make([]pluginSkill, 0, len(dirs))
	for _, d := range dirs {
		raw, err := fs.ReadFile(pluginSkillsFS, path.Join("plugin_skills", d.Name(), "SKILL.md"))
		if err != nil {
			panic("plugin_skills: " + err.Error())
		}
		text := string(raw)
		first, _, _ := strings.Cut(text, "\n")
		if !strings.HasPrefix(first, pluginSkillTargetsOpen) || !strings.HasSuffix(first, "] -->") {
			panic("plugin_skills/" + d.Name() + ": the first line must be <!-- targets: [...] -->")
		}
		list := strings.TrimSuffix(strings.TrimPrefix(first, pluginSkillTargetsOpen), "] -->")
		var targets []string
		for _, t := range strings.Split(list, ",") {
			targets = append(targets, strings.TrimSpace(t))
		}
		sk := pluginSkill{Name: d.Name(), Targets: targets, Text: text}
		if _, rest, ok := strings.Cut(text, "\n"); ok {
			second, _, _ := strings.Cut(rest, "\n")
			if strings.HasPrefix(second, pluginSkillIndexOpen) {
				sk.Index = strings.TrimSuffix(strings.TrimPrefix(second, pluginSkillIndexOpen), " -->")
			}
		}
		if sk.targets("connector") && sk.Index == "" {
			panic("plugin_skills/" + d.Name() + ": a served skill needs <!-- index: ... --> on its second line")
		}
		if err := checkPluginSkillText(text); err != nil {
			panic("plugin_skills/" + d.Name() + ": " + err.Error())
		}
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// renderPluginSkill renders a canonical text for one client: the targets
// line dropped, client blocks kept or removed, placeholders filled.
func renderPluginSkill(text, client string) string {
	c := pluginSkillClient[client]
	var b strings.Builder
	keep := true
	for i, line := range strings.SplitAfter(text, "\n") {
		bare := strings.TrimRight(line, "\n")
		switch {
		case i == 0 && strings.HasPrefix(bare, pluginSkillTargetsOpen),
			i == 1 && strings.HasPrefix(bare, pluginSkillIndexOpen):
			continue
		case strings.HasPrefix(bare, pluginSkillOnlyOpen):
			list := strings.TrimSuffix(strings.TrimPrefix(bare, pluginSkillOnlyOpen), " -->")
			keep = false
			for _, t := range strings.Split(list, ",") {
				if strings.TrimSpace(t) == client {
					keep = true
				}
			}
			continue
		case bare == pluginSkillOnlyEnd:
			keep = true
			continue
		}
		if keep {
			b.WriteString(line)
		}
	}
	out := strings.ReplaceAll(b.String(), "{{agent}}", c.agent)
	out = replaceToolPlaceholders(out, "{{tool:", c.toolPrefix)
	namePrefix := c.toolPrefix
	if c.proseBare {
		namePrefix = ""
	}
	return replaceToolPlaceholders(out, "{{name:", namePrefix)
}

// replaceToolPlaceholders writes prefix+NAME for each open+NAME+"}}".
func replaceToolPlaceholders(out, open, prefix string) string {
	for {
		start := strings.Index(out, open)
		if start < 0 {
			return out
		}
		end := strings.Index(out[start:], "}}") // checkPluginSkillText guarantees one
		if end < 0 {
			return out
		}
		name := out[start+len(open) : start+end]
		out = out[:start] + prefix + name + out[start+end+2:]
	}
}

// builtinSkillPrefix marks a plugin skill served by skill_search and
// skill_get (§12.2 item 1): product documentation, readable by every key the
// gate lets reach the two tools.
const builtinSkillPrefix = "builtin:"

// servedPluginSkill is one built-in as served: the connector rendering.
type servedPluginSkill struct {
	Name, Description, Body string
}

// builtinSkillSet is the served set, rendered once.
var builtinSkillSet = renderBuiltinSkills()

// builtinSkills returns the skills served to connectors, rendered.
func builtinSkills() []servedPluginSkill { return builtinSkillSet }

func renderBuiltinSkills() []servedPluginSkill {
	var out []servedPluginSkill
	for _, sk := range pluginSkills() {
		if !sk.targets("connector") {
			continue
		}
		body := renderPluginSkill(sk.Text, "connector")
		out = append(out, servedPluginSkill{Name: sk.Name, Description: frontmatterDescription(body), Body: body})
	}
	return out
}

// frontmatterDescription returns a SKILL.md's description, folded to one
// line: the plain value or the indented block after "description: |".
func frontmatterDescription(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		v, ok := strings.CutPrefix(l, "description:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v != "|" && v != ">" {
			return v
		}
		var parts []string
		for _, next := range lines[i+1:] {
			if !strings.HasPrefix(next, "  ") {
				break
			}
			parts = append(parts, strings.TrimSpace(next))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// builtinSkillIndex is the index appended to initialize's instructions
// (§12.2 item 2): one line per built-in the key may use. Per role to save
// context, not to confine: every key can still fetch every built-in with
// skill_get.
func builtinSkillIndex(agentAdmin bool) string {
	var b strings.Builder
	b.WriteString("## Vornik skills\n\nProcedures for working with Vornik. When one fits, read it with `skill_get` and its id:\n")
	for _, sk := range pluginSkills() {
		if !sk.targets("connector") || (sk.Name == "vornik-admin" && !agentAdmin) {
			continue
		}
		b.WriteString("- `" + builtinSkillPrefix + sk.Name + "`: " + sk.Index + "\n")
	}
	b.WriteString("\nIn Claude Code or Codex, the vornik-companion plugin adds session hooks and slash commands on top of these.")
	return b.String()
}
