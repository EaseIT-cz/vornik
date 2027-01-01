package registry

import (
	"fmt"
	"sort"
	"strings"

	"vornik.io/vornik/internal/agenttools"
)

// At most this many roles per project and tools per role are named; the rest
// are counted, so a project stays one line.
const (
	toolListMaxRoles = 5
	toolListMaxTools = 3
)

// ProjectToolListLosses names, one line per project, the roles that a
// project's permissions.allowedTools takes tools from (GitHub #1275), sorted.
// examined counts the projects that have the list and a loaded swarm: with 0,
// no lines means "nothing to examine", not "clean". The doctor's
// project_tool_list check and the daemon's log at load report the same lines.
func ProjectToolListLosses(r *Registry) (lines []string, examined int) {
	for _, p := range r.ListProjects() {
		sw := r.GetSwarm(p.SwarmID)
		if len(p.Permissions.AllowedTools) == 0 || sw == nil {
			continue
		}
		examined++
		if roles := p.RolesLosingTools(sw); len(roles) > 0 {
			lines = append(lines, p.ID+": "+firstAndCount(roles, toolListMaxRoles, " role(s)"))
		}
	}
	sort.Strings(lines)
	return lines, examined
}

// RolesLosingTools names each role of the swarm that the project's list takes
// tools from, as "role (tool, tool)".
func (p *Project) RolesLosingTools(sw *Swarm) []string {
	var roles []string
	for _, role := range sw.Roles {
		if lost := toolsLost(p.ToolAllowlist(role)); len(lost) > 0 {
			roles = append(roles, role.Name+" ("+firstAndCount(lost, toolListMaxTools, "")+")")
		}
	}
	return roles
}

// toolsLost is what the project's list takes from a role. A role with no list
// of its own may otherwise call every MCP tool of the project's servers, which
// cannot be named here.
func toolsLost(a agenttools.Allowlist) []string {
	lost := a.Lost()
	if len(a.Role) == 0 && !a.ProjectAdmits("mcp__*") {
		lost = append(lost, "MCP tools not on the project's list")
	}
	return lost
}

// firstAndCount joins the first limit names and counts the rest.
func firstAndCount(names []string, limit int, unit string) string {
	if len(names) <= limit {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more%s", strings.Join(names[:limit], ", "), len(names)-limit, unit)
}

// UnknownToolNames names, one line per role or project, the entries of an
// allowedTools list that are no tool (GitHub #1497): a misspelt name grants
// nothing, and nothing else says so. An entry is known when it is a built-in
// tool, has the shape mcp__<server>__<tool> or mcp__*, or is on the
// allowed_tools of a server that a project of the swarm has. Another MCP
// tool's bare name also works but cannot be told from a misspelling here, so it
// is named too. examined counts the lists.
func UnknownToolNames(r *Registry) (lines []string, examined int) {
	served := map[string]map[string]bool{} // by swarm, the tools its projects' servers list
	check := func(where, swarmID string, tools []string) {
		if len(tools) == 0 {
			return
		}
		examined++
		var unknown []string
		for _, t := range tools {
			if !agenttools.IsBuiltin(t) && !mcpToolShape(t) && !served[swarmID][t] {
				unknown = append(unknown, fmt.Sprintf("%q", t))
			}
		}
		if len(unknown) > 0 {
			lines = append(lines, where+": "+firstAndCount(unknown, toolListMaxTools, ""))
		}
	}
	projects := r.ListProjects()
	for _, p := range projects {
		if served[p.SwarmID] == nil {
			served[p.SwarmID] = map[string]bool{}
		}
		for _, s := range p.MCP.Servers {
			for _, t := range s.AllowedTools {
				served[p.SwarmID][t] = true
			}
		}
	}
	for _, p := range projects {
		check("project "+p.ID, p.SwarmID, p.Permissions.AllowedTools)
	}
	for _, sw := range r.ListSwarms() {
		for _, role := range sw.Roles {
			check("swarm "+sw.ID+", role "+role.Name, sw.ID, role.Permissions.AllowedTools)
		}
	}
	sort.Strings(lines)
	return lines, examined
}

// mcpToolShape reports whether an entry can match an MCP tool's full name.
func mcpToolShape(entry string) bool {
	rest, ok := strings.CutPrefix(entry, "mcp__")
	if !ok {
		return false
	}
	server, tool, cut := strings.Cut(rest, "__")
	return rest == "*" || cut && server != "" && tool != ""
}
