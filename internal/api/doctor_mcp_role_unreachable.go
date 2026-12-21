package api

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/registry"
)

// SetDaemonMCPServerNames wires the live daemon-wide MCP server names
// (config.yaml mcp.servers, after reloads) for mcp_role_unreachable.
func (h *DoctorHandlers) SetDaemonMCPServerNames(fn func() []string) {
	if h == nil {
		return
	}
	h.daemonMCPServerNames = fn
}

// checkMCPRoleUnreachable is GitHub #1216 (control-plane hub design,
// amendment 2026-12-21, item 2): a project whose swarm's roles name
// mcp__<server>__* in their allowedTools (a mention in prose is not a grant)
// while the project's mcp.servers does not name <server>. Those roles cannot
// call the tool. It warns when the daemon has <server>, because then a
// subscription fixes it; otherwise the install lacks the capability and the
// check only counts it. The built-in vornik server needs no subscription.
//
// With fix, a project missing the bundled scraper is subscribed to it with
// registry.ScraperReadOnlyTools and the configuration is reloaded. An entry
// that exists is never edited; other servers are reported, not fixed,
// because their safe tool list is not known here.
func (h *DoctorHandlers) checkMCPRoleUnreachable(fix bool) DoctorCheck {
	name := "mcp_role_unreachable"
	if h.configDir == "" || h.daemonMCPServerNames == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no config dir or daemon MCP list; skipping"}
	}
	reg := registry.New()
	if err := reg.Load(h.configDir); err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v; skipping", err)}
	}
	daemon := map[string]bool{}
	for _, n := range h.daemonMCPServerNames() {
		daemon[n] = true
	}

	fixable, absent, examined := mcpRoleGaps(reg, daemon)
	items, notes := h.reportOrFixMCPGaps(fixable, fix)
	if len(absent) > 0 {
		var parts []string
		for s, n := range absent {
			parts = append(parts, fmt.Sprintf("%s (%d project(s))", s, n))
		}
		sort.Strings(parts)
		notes = append(notes, "roles name servers this daemon does not have, so a subscription cannot help: "+strings.Join(parts, ", "))
	}
	head := fmt.Sprintf("%d project(s) examined", examined)
	if len(items) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: strings.Join(append([]string{head + "; every role's MCP server the daemon has is subscribed"}, notes...), "; ")}
	}
	msg := fmt.Sprintf("%s; %d project(s) have roles that cannot reach a server the daemon has", head, len(items))
	if !fix {
		msg += " (vornikctl doctor --fix subscribes them to scraper, read-only)"
	}
	return DoctorCheck{Name: name, Status: "WARNING", Message: strings.Join(append([]string{msg}, notes...), "; "), Items: items}
}

// rolesMCPServers returns the MCP servers a swarm's roles name in their
// allowedTools (mcp__<server>__<tool>), sorted, each once.
func rolesMCPServers(sw *registry.Swarm) []string {
	if sw == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, role := range sw.Roles {
		for _, tool := range role.Permissions.AllowedTools {
			rest, ok := strings.CutPrefix(tool, "mcp__")
			if !ok {
				continue
			}
			server, _, ok := strings.Cut(rest, "__")
			if !ok || server == "" || seen[server] {
				continue
			}
			seen[server] = true
			out = append(out, server)
		}
	}
	sort.Strings(out)
	return out
}

// defaultScraperBaseURL is where the quickstart and the managed image run
// the bundled scraper (loopback only).
const defaultScraperBaseURL = "http://127.0.0.1:8787"

// checkScraperUnregistered is GitHub #1216 item 4: the bundled scraper
// answers on its loopback port, but no daemon-wide mcp.servers entry names
// it, so no project can subscribe to it. Only loopback is dialled, with a
// 2-second bound, and no body is read.
func (h *DoctorHandlers) checkScraperUnregistered() DoctorCheck {
	name := "scraper_registered"
	if h.daemonMCPServerNames == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no daemon MCP list; skipping"}
	}
	for _, n := range h.daemonMCPServerNames() {
		if n == "scraper" {
			return DoctorCheck{Name: name, Status: "OK", Message: "the daemon registers the scraper"}
		}
	}
	base := h.scraperBaseURL
	if base == "" {
		base = defaultScraperBaseURL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return DoctorCheck{Name: name, Status: "OK", Message: "no scraper to register"}
	}
	// No redirect is followed: only the loopback origin is ever dialled (code
	// review 574c F2).
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return DoctorCheck{Name: name, Status: "OK", Message: "no scraper answers at " + base + "; nothing to register"}
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return DoctorCheck{Name: name, Status: "OK", Message: "no scraper answers at " + base + "; nothing to register"}
	}
	return DoctorCheck{Name: name, Status: "WARNING", Message: "a scraper answers at " + base +
		" but config.yaml's mcp.servers does not name it, so no project can use it. Register it: vornikctl config mcp-server-ensure --name scraper --transport sse --url " +
		base + "/sse --timeout-seconds 90, then vornikctl config reload"}
}

// mcpGap is a project whose roles name a server it does not subscribe to.
type mcpGap struct{ project, server string }

// mcpRoleGaps finds the gaps the daemon could close (it has the server) and
// counts, per server, the projects it cannot (it lacks the server).
func mcpRoleGaps(reg *registry.Registry, daemon map[string]bool) (fixable []mcpGap, absent map[string]int, examined int) {
	absent = map[string]int{}
	for _, p := range reg.ListProjects() {
		examined++
		subscribed := map[string]bool{}
		for _, s := range p.MCP.Servers {
			subscribed[s.Name] = true
		}
		for _, server := range rolesMCPServers(reg.GetSwarm(p.SwarmID)) {
			switch {
			case server == "vornik" || subscribed[server]:
			case daemon[server]:
				fixable = append(fixable, mcpGap{p.ID, server})
			default:
				absent[server]++
			}
		}
	}
	return fixable, absent, examined
}

// reportOrFixMCPGaps turns each fixable gap into a report line, or, with fix
// and the bundled scraper, subscribes the project read-only and reloads once.
func (h *DoctorHandlers) reportOrFixMCPGaps(fixable []mcpGap, fix bool) (items, notes []string) {
	fixed := 0
	for _, g := range fixable {
		if fix && g.server == "scraper" {
			changed, err := registry.SubscribeProjectToMCPServer(h.configDir, g.project, g.server, registry.ScraperReadOnlyTools)
			if err != nil {
				items = append(items, fmt.Sprintf("%s: subscribing to %s failed: %v", g.project, g.server, err))
				continue
			}
			if changed {
				fixed++
				continue
			}
		}
		hint := "add `- name: " + g.server + "` with allowed_tools under mcp.servers"
		if g.server != "scraper" {
			hint += "; --fix subscribes only to the scraper, whose read-only tools are known"
		}
		items = append(items, fmt.Sprintf("%s: roles name mcp__%s__* but the project does not subscribe to %s (%s)", g.project, g.server, g.server, hint))
	}
	if fixed > 0 {
		notes = append(notes, fmt.Sprintf("subscribed %d project(s) to scraper, read-only (%s)", fixed, strings.Join(registry.ScraperReadOnlyTools, ", ")))
		if h.configReloader != nil {
			if _, err := h.configReloader.TryReload(30 * time.Second); err != nil {
				notes = append(notes, fmt.Sprintf("reload failed: %v; run vornikctl config reload", err))
			}
		}
	}
	return items, notes
}
