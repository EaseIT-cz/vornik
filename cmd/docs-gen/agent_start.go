package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// agentStartPage is the public page a user's coding agent follows to install
// Vornik (#938). It is generated from AGENTS-SETUP.md, the one source: its "Trust &
// safety" section and Runbook A, verbatim, under a header written here.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-27.
const agentStartPage = "docs/public/getting-started/agent.md"

const agentStartHeader = `# Install Vornik with your coding agent

This page is for your coding agent: Claude Code, Codex, Cursor or any agent
that runs shell commands. Ask it: "Install Vornik by following
https://docs.vornik.io/getting-started/agent/". It runs each step below, checks
the result, and stops when a check fails.

**Agents: read the whole page, not a summary.** A fetch tool that summarises
drops steps. This prints the full text:

` + "```bash" + `
curl -fsSL https://raw.githubusercontent.com/EaseIT-cz/vornik/main/docs/public/getting-started/agent.md
` + "```" + `

**The job is steps A0 to A5.** The installer is only A1. You are done when a
first task shows ` + "`COMPLETED`" + ` (A5), or when a step tells you to stop.

Some steps stay with you:

- **Installing prerequisites.** Missing packages need ` + "`sudo`" + `, and
  ` + "`loginctl enable-linger`" + ` changes the system. Your agent asks you first
  (ground rule 1 below). If sudo needs your password, you run the command the
  agent gives you in your own terminal.
- **Your LLM key.** You paste it in your own terminal, with the command in step
  A2, never in the chat (ground rule 2 below).

If you already have a Vornik (a managed instance, or one on another machine),
your agent asks you first and connects to it instead of installing ("Connect
to an existing Vornik", at the end of Runbook A).

Every setup call below targets your own daemon on ` + "`localhost`" + `, never a public
hostname: with authentication off an install answers any caller that reaches
it.

Paths such as ` + "`deployments/podman/quickstart.sh`" + ` are in the public repository,
[github.com/EaseIT-cz/vornik](https://github.com/EaseIT-cz/vornik). On macOS or
Windows, follow https://docs.vornik.io/getting-started/ instead.

This page is generated from the repository's ` + "`AGENTS-SETUP.md`" + `. Edit that file, not
this page.

`

// renderAgentStart builds the page from AGENTS-SETUP.md. A missing section is an
// error: an empty page would publish an install guide with no steps.
func renderAgentStart(agentsMD string) (string, error) {
	var b strings.Builder
	b.WriteString(agentStartHeader)
	for i, heading := range []string{"## Trust & safety", "## Runbook A"} {
		body, ok := h2Section(agentsMD, heading)
		if !ok {
			return "", fmt.Errorf("agent-start: AGENTS-SETUP.md has no %q section", heading)
		}
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(strings.TrimSpace(body))
		b.WriteString("\n")
	}
	return b.String(), nil
}

// h2Section returns the text from the "## " heading line that starts with
// heading up to the next "## " heading or a "---" rule line, whichever comes
// first. Lines inside a ``` code fence are content, never a boundary.
func h2Section(doc, heading string) (string, bool) {
	lines := strings.SplitAfter(doc, "\n")
	start := -1
	inFence := false
	for i, l := range lines {
		if start < 0 {
			if strings.HasPrefix(l, heading) {
				start = i
			}
			continue
		}
		t := strings.TrimRight(l, "\n")
		if strings.HasPrefix(strings.TrimSpace(t), "```") {
			inFence = !inFence
			continue
		}
		if !inFence && (strings.HasPrefix(t, "## ") || t == "---") {
			return strings.Join(lines[start:i], ""), true
		}
	}
	if start < 0 {
		return "", false
	}
	return strings.Join(lines[start:], ""), true
}

// writeAgentStart regenerates the page. Both editions ship AGENTS-SETUP.md, so a
// tree without it is an error, not a skip.
func writeAgentStart(root string, deny []string) {
	raw, err := os.ReadFile(filepath.Join(root, "AGENTS-SETUP.md"))
	if err != nil {
		fatal(err)
	}
	page, err := renderAgentStart(string(raw))
	if err != nil {
		fatal(err)
	}
	writePage(filepath.Join(root, agentStartPage), genHeader+page, deny)
}
