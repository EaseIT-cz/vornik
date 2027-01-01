package main

// #938: an agent installs Vornik from one public page. The page is generated
// from AGENTS-SETUP.md (Trust & safety plus Runbook A), so AGENTS-SETUP.md stays the one
// source; Runbook A opens with a freshness check and its A4 calls
// setup/apply, handling every refusal the handler can give.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-27 (#938).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// section returns the text from the heading line `start` up to (not
// including) the next heading that begins with `stop`.
func section(t *testing.T, doc, start, stop string) string {
	t.Helper()
	i := strings.Index(doc, "\n"+start)
	if i < 0 {
		t.Fatalf("no %q in the document", start)
	}
	rest := doc[i+1:]
	if j := strings.Index(rest[len(start):], "\n"+stop); j >= 0 {
		return rest[:len(start)+j+1]
	}
	return rest
}

func TestAgentStart_GeneratesFromAgentsMD_938(t *testing.T) {
	agents := readRepoFile(t, "AGENTS-SETUP.md")
	page, err := renderAgentStart(agents)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		section(t, agents, "## Trust & safety", "## "),
		section(t, agents, "## Runbook A", "## "),
	} {
		part = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(part), "---"))
		if !strings.Contains(page, part) {
			t.Errorf("page does not hold this AGENTS-SETUP.md section verbatim:\n%.200s", part)
		}
	}
	if !strings.Contains(page, "### A0.") {
		t.Error("page lacks step A0, the freshness check")
	}
	header, _, found := strings.Cut(page, "## Trust & safety")
	if !found {
		t.Fatal("page has no Trust & safety section")
	}
	for _, want := range []string{
		"sudo", "loginctl enable-linger", // ground rule 1, human
		"LLM key",                     // ground rule 2, human
		"github.com/EaseIT-cz/vornik", // where the named paths live
		"https://docs.vornik.io/getting-started/", // ground rule 3's public URL
		"localhost", // setup/apply is called on localhost only
	} {
		if !strings.Contains(header, want) {
			t.Errorf("page header does not name %q", want)
		}
	}
	if strings.Contains(page, "## Runbook B") || strings.Contains(page, "Part 2") {
		t.Error("page carries more than Trust & safety and Runbook A")
	}

	// An AGENTS-SETUP.md without either section is an error, never an empty page.
	for _, broken := range []string{
		strings.Replace(agents, "## Trust & safety", "## Trust", 1),
		strings.Replace(agents, "## Runbook A", "## Runbook Z", 1),
	} {
		if _, err := renderAgentStart(broken); err == nil {
			t.Error("renderAgentStart accepted an AGENTS-SETUP.md missing a section")
		}
	}
}

func TestAgentStart_DriftFails_938(t *testing.T) {
	// The Enterprise Makefile's docs-gen-check diffs only GEN_PATHS, so the
	// page must be listed there. The Community tree ships its own Makefile
	// without that target; its public CI regenerates and diffs all of
	// docs/public instead (scripts/public-ce-templates/ci.yaml), which covers
	// the page already.
	makefile := readRepoFile(t, "Makefile")
	if strings.Contains(makefile, "\ndocs-gen-check:") {
		gen := regexp.MustCompile(`(?m)^docs-gen-check: GEN_PATHS = (.*)$`).FindStringSubmatch(makefile)
		if gen == nil || !strings.Contains(" "+gen[1]+" ", " "+agentStartPage+" ") {
			t.Fatalf("docs-gen-check's GEN_PATHS does not list %s, so a stale page passes lint", agentStartPage)
		}
	}
	page, err := renderAgentStart(readRepoFile(t, "AGENTS-SETUP.md"))
	if err != nil {
		t.Fatal(err)
	}
	if committed := readRepoFile(t, agentStartPage); committed != genHeader+page {
		t.Errorf("%s differs from what docs-gen agent-start writes for the committed AGENTS-SETUP.md; run `go run ./cmd/docs-gen agent-start`", agentStartPage)
	}
}

var statusByName = map[string]string{
	"StatusConflict":            "409",
	"StatusServiceUnavailable":  "503",
	"StatusInternalServerError": "500",
}

func TestAgentsMD_A4UsesSetupApply_938(t *testing.T) {
	a4 := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "### A4.", "### ")
	for _, want := range []string{
		"-X POST http://localhost:8080/api/v1/setup/apply",
		"systemctl --user restart vornik", // the fallback stays
		"journalctl --user -u vornik -e",  // the timeout action
	} {
		if !strings.Contains(a4, want) {
			t.Errorf("A4 lacks %q", want)
		}
	}

	// Every refusal in SetupApply goes through respondError(w, http.Status…,
	// "CODE", …) or refuse(http.Status…, "CODE", …); a refusal written any
	// other way is invisible to this pattern (review 300f F3).
	handler := readRepoFile(t, "internal/api/setup_apply_758.go")
	emitted := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:respondError\(w, |refuse\()http\.(\w+), "([A-Z_]+)"`).FindAllStringSubmatch(handler, -1) {
		if m[2] == "METHOD_NOT_ALLOWED" { // the runbook only POSTs
			continue
		}
		status, ok := statusByName[m[1]]
		if !ok {
			t.Fatalf("handler uses %s for %s; add it to statusByName", m[1], m[2])
		}
		emitted["`"+m[2]+"` ("+status+")"] = true
	}
	if len(emitted) < 7 {
		t.Fatalf("read %d refusal codes from the handler, want at least 7: the pattern no longer matches it", len(emitted))
	}
	named := map[string]bool{}
	for _, m := range regexp.MustCompile("`[A-Z_]+` \\(\\d{3}\\)").FindAllString(a4, -1) {
		named[m] = true
	}
	if diff := symmetricDiff(emitted, named); len(diff) > 0 {
		t.Errorf("A4's refusal codes and the handler's differ (code and status): %v", diff)
	}
}

func symmetricDiff(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, "handler only: "+k)
		}
	}
	for k := range b {
		if !a[k] {
			out = append(out, "runbook only: "+k)
		}
	}
	sort.Strings(out)
	return out
}

func TestAgentsMD_RunbookAStartsWithTheFreshnessCheck_938(t *testing.T) {
	runbook := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "## Runbook A", "## ")
	first := regexp.MustCompile(`(?m)^### .*$`).FindString(runbook)
	if !strings.HasPrefix(first, "### A0.") {
		t.Fatalf("Runbook A's first step is %q, want A0 (the freshness check)", first)
	}
	call := regexp.MustCompile(`http://localhost:8080/\S+`).FindString(runbook)
	if !strings.HasSuffix(call, "/api/v1/setup/status") {
		t.Errorf("Runbook A's first call is %q, want setup/status", call)
	}
	a0 := section(t, runbook, "### A0.", "### ")
	for _, answer := range []string{"connection refused", "`\"fresh_install\":true`", "`\"fresh_install\":false`", "anything else"} {
		if !strings.Contains(a0, answer) {
			t.Errorf("A0 does not say what to do on %s", answer)
		}
	}
}

func TestAgentStart_NavAndLLMs_938(t *testing.T) {
	// The Community export removes mkdocs.yml, the Enterprise-owned
	// publication config, and llms.txt is generated only where it exists
	// (llmsForAll).
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "mkdocs.yml")); os.IsNotExist(err) {
		t.Skip("no mkdocs.yml in this tree (Community export): the nav and llms.txt are published from Enterprise")
	}
	nav := section(t, readRepoFile(t, "mkdocs.yml"), "  - Getting Started:", "  - ")
	entries := regexp.MustCompile(`(?m)^\s+- (\S+\.md)$`).FindAllStringSubmatch(nav, -1)
	if len(entries) == 0 || entries[0][1] != "getting-started/agent.md" {
		t.Errorf("Getting Started does not list getting-started/agent.md first: %v", entries)
	}
	if !strings.Contains(readRepoFile(t, llmsPage), "getting-started/agent") {
		t.Error("llms.txt does not list the agent start page")
	}
}

// Review 300f F1: a "---" or "## " line inside a code fence is content, not
// the end of the section.
func TestH2Section_IgnoresHeadingsInsideFences_938(t *testing.T) {
	doc := "## Runbook A\n\n```yaml\n---\n## not a heading\n```\n\nafter the fence\n\n## Runbook B\n"
	got, ok := h2Section(doc, "## Runbook A")
	if !ok || !strings.Contains(got, "after the fence") || strings.Contains(got, "Runbook B") {
		t.Errorf("h2Section cut the section at a line inside a fence:\n%s", got)
	}
}

// #938 clean-VM run (2026-11-27): a quickstart install has authentication
// on, and Runbook A's API calls carried no key, so every one answered 401
// "Missing API key", and vornikctl, with no key in its environment, 401
// "Invalid API key". The runbook sources the installer's shell-env.sh
// (which exports VORNIK_API_KEY) in each block and sends the key on each
// call.
func TestAgentsMD_RunbookASendsTheInstallKey_938(t *testing.T) {
	runbook := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "## Runbook A", "## ")
	for _, line := range strings.Split(runbook, "\n") {
		if strings.Contains(line, "curl ") && strings.Contains(line, "/api/v1/") && !strings.Contains(line, "X-API-Key") {
			t.Errorf("an API call in Runbook A sends no key: %s", strings.TrimSpace(line))
		}
	}
	a1 := strings.Index(runbook, "### A2.")
	if a1 < 0 {
		t.Fatal("Runbook A has no A2 step")
	}
	// The local install's blocks end where "Connect to an existing Vornik"
	// begins: that section talks to someone else's instance, where there is
	// no local shell-env.sh or operator key (#1207).
	local := runbook[a1:]
	if i := strings.Index(local, connectExistingHeading); i >= 0 {
		local = local[:i]
	}
	blocks := regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(local, -1)
	if len(blocks) == 0 {
		t.Fatal("no command blocks after A1")
	}
	for _, b := range blocks {
		body := b[1]
		if (strings.Contains(body, "/api/v1/") || strings.Contains(body, "vornikctl ")) && !strings.HasPrefix(body, ". ~/.config/vornik/shell-env.sh") {
			t.Errorf("a block that calls the daemon does not start by sourcing shell-env.sh:\n%.160s", body)
		}
	}
}

// #947: Runbook A3 created project "assistant" from personal-assistant,
// colliding with the assistant-project the installer seeds; the dispatcher
// call then answered PROJECT_UNKNOWN and A5 submitted to a missing project.
func TestAgentsMD947_RunbookUsesTheSeededAssistant(t *testing.T) {
	const seeded = "assistant-project"
	if _, err := os.Stat(filepath.Join("..", "..", "configs", "projects", seeded+".yaml")); err != nil {
		t.Fatalf("the installer seeds no %s: %v", seeded, err)
	}
	runbook := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "## Runbook A", "## ")
	_, after, found := strings.Cut(runbook, "### A3.")
	if !found {
		t.Fatal("no A3 in Runbook A")
	}
	steps := "### A3." + after
	ids := regexp.MustCompile(`(?:-p |"project_id":"|init project --template personal-assistant |/ui/projects/)([a-z0-9-]+)`).FindAllStringSubmatch(steps, -1)
	if len(ids) < 5 {
		t.Fatalf("found %d project references in A3 to A5, want the init, the dispatcher, three task commands and the chat URL", len(ids))
	}
	for _, m := range ids {
		if m[1] != seeded {
			t.Errorf("A3 to A5 name project %q in %q, want the seeded %s", m[1], m[0], seeded)
		}
	}
	// The seeded project is created only when it is missing (review b4a3 F4).
	if !strings.Contains(steps, "vornikctl project list | grep -qw "+seeded+" ||") {
		t.Error("A3 runs init project unconditionally; on a quickstart install it collides with the seeded files")
	}
}

// #947 run on the clean VM: A5's greeting was refused ROUTE_NO_FIT (the
// assistant's workflows research and write), and its check read the answer
// from `task get`, which never shows it; `task tail` prints it after
// "--- persisted ---".
func TestAgentsMD947_A5AsksAQuestionAndReadsTheAnswerFromTail(t *testing.T) {
	a5 := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "### A5.", "---")
	if strings.Contains(a5, "Say hello") {
		t.Error("A5 submits a greeting, which the assistant's router refuses with ROUTE_NO_FIT")
	}
	if !strings.Contains(a5, "--- persisted ---") || !strings.Contains(a5, "task tail") {
		t.Error("A5's check does not read the answer from task tail")
	}
}

// #940: A2 committed memory disabled, so B4's remember/recall smoke test
// could never pass ("memory subsystem not wired"). A2 turns keyword-only
// memory on.
func TestAgentsMD940_A2TurnsOnKeywordOnlyMemory(t *testing.T) {
	a2 := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "### A2.", "### ")
	if !strings.Contains(a2, `memory/commit`) || !strings.Contains(a2, `{"enabled":true,"keyword_only":true}`) {
		t.Error(`A2's memory commit does not send {"enabled":true,"keyword_only":true}`)
	}
	if strings.Contains(a2, `{"enabled":false}`) {
		t.Error("A2 still commits memory disabled")
	}
}

const connectExistingHeading = "### Connect to an existing Vornik"

// #1207 (found at review, 2026-12-20: before the first managed customer's
// onboarding): Runbook A installed whenever localhost had no daemon, so an
// agent for a customer with a managed instance would install a second
// Vornik. A0 asks first, and the connect section never touches setup or the
// operator's key.
func TestAgentsMD_AsksAboutAnExistingVornikBeforeInstalling_1207(t *testing.T) {
	runbook := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "## Runbook A", "## ")
	ask := strings.Index(runbook, "Do you already have a Vornik")
	local := strings.Index(runbook, "localhost:8080/api/v1/setup/status")
	if ask < 0 || local < 0 || ask > local {
		t.Fatalf("A0 must ask whether a Vornik already exists before it checks localhost (ask at %d, local check at %d)", ask, local)
	}
	i := strings.Index(runbook, connectExistingHeading)
	if i < 0 {
		t.Fatalf("Runbook A has no %q section, so the agent page has no connect path", connectExistingHeading)
	}
	connect := runbook[i:]
	for _, forbidden := range []string{"shell-env.sh", "VORNIK_API_KEY", "/setup/", "quickstart.sh", "sk-vornik-"} {
		if strings.Contains(connect, forbidden) {
			t.Errorf("the connect section names %q: it must not use the local install's key, setup calls or the installer against someone else's instance", forbidden)
		}
	}
	page, err := renderAgentStart(readRepoFile(t, "AGENTS-SETUP.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, connectExistingHeading) {
		t.Error("the agent page (agents.vornik.io) does not carry the connect section")
	}
}

// #1212 (found at production, 2026-12-21: /ui/companion redirected the
// operator to the dashboard): the connect section must name both ways to a
// key. Since the console fix (operations-API design §7.2.3c), the page serves
// anyone who can sign in to the console, so it is tied to signing in, not to
// a managed instance's owner.
func TestAgentsMD_ConnectNamesBothWaysToAKey_1212(t *testing.T) {
	runbook := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "## Runbook A", "## ")
	i := strings.Index(runbook, connectExistingHeading)
	if i < 0 {
		t.Fatalf("Runbook A has no %q section", connectExistingHeading)
	}
	connect := runbook[i:]
	for _, want := range []string{"/ui/companion", "sign in", "vornikctl companion grant"} {
		if !strings.Contains(connect, want) {
			t.Errorf("the connect section does not name %q", want)
		}
	}
	page := strings.Index(connect, "/ui/companion")
	signIn := strings.LastIndex(connect[:page], "sign in")
	if signIn < 0 || page-signIn > 200 {
		t.Error("the connect section names /ui/companion without tying it to signing in to the console")
	}
}

// GitHub #1242: CLAUDE.md imports AGENTS.md, so its text is sent with every
// request of an agent that changes the code. The runbooks were two thirds of
// it. They stay in AGENTS-SETUP.md, and AGENTS.md says where they are.
func TestAgentsMD1242_HoldsTheRulesAndNotTheRunbooks(t *testing.T) {
	rules := readRepoFile(t, "AGENTS.md")
	if strings.Contains(rules, "\n## Runbook") || !strings.Contains(rules, "(AGENTS-SETUP.md)") {
		t.Error("AGENTS.md holds a runbook, or no longer points to AGENTS-SETUP.md")
	}
	const limit = 12000 // about 3k tokens; 10.2k characters when written
	if len(rules) > limit {
		t.Errorf("AGENTS.md is %d characters, over %d: every request pays for it. Shorten a rule or move its history to https://docs.vornik.io", len(rules), limit)
	}
	for n := 1; n <= 10; n++ { // code comments cite the sections by number
		if !strings.Contains(rules, fmt.Sprintf("\n## %d. ", n)) {
			t.Errorf("AGENTS.md has no section %d", n)
		}
	}
}

// #944, the acceptance run (2026-12-25): Claude Code read the page through a
// summarising fetch, ran the installer and stopped, because its summary held
// only A1. Both agents then met a sudo they could not answer, twice, and
// neither had a private way to take the LLM key.
func TestAgentStart_SaysWhereTheJobEndsAndHowToReadIt_944(t *testing.T) {
	header, _, _ := strings.Cut(agentStartHeader, "Some steps stay with you")
	for _, want := range []string{
		"https://raw.githubusercontent.com/EaseIT-cz/vornik/main/" + agentStartPage,
		"steps A0 to A5", "COMPLETED",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("the page's opening does not name %q", want)
		}
	}
}

func TestAgentsMD_TheUserTypesTheSecrets_944(t *testing.T) {
	doc := readRepoFile(t, "AGENTS-SETUP.md")
	a1 := section(t, doc, "### A1.", "### ")
	packages := strings.Index(a1, "apt-get install -y podman podman-compose git curl")
	installer := strings.Index(a1, "bash quickstart.sh")
	if packages < 0 || installer < 0 || packages > installer {
		t.Errorf("A1 must give the user the package command before it runs the installer (packages at %d, installer at %d)", packages, installer)
	}
	a2 := section(t, doc, "### A2.", "### ")
	if strings.Contains(a2, "<KEY>") {
		t.Error("A2 has the agent put the LLM key in a command")
	}
	if !strings.Contains(a2, "read -rsp") || strings.Count(a2, "${VORNIK_CHAT_API_KEY:-}") != 2 {
		t.Error("A2 must have the user enter the key hidden, and validate and commit read it from the environment")
	}
}

// #944: the page said the install sends nothing to us, while telemetry is on
// by default and a run without a terminal never asks.
func TestAgentsMD_NamesTelemetryAndItsSwitch_944(t *testing.T) {
	trust := section(t, readRepoFile(t, "AGENTS-SETUP.md"), "## Trust & safety", "## ")
	for _, want := range []string{"telemetry.vornik.io", "on by default", "VORNIK_TELEMETRY=off"} {
		if !strings.Contains(trust, want) {
			t.Errorf("Trust & safety does not name %q", want)
		}
	}
}
