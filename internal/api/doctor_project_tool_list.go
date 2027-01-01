package api

// project_tool_list (GitHub #1275; control-plane hub design, amendment
// 2026-12-24): a role may use a tool only when its own list and its project's
// permissions.allowedTools both allow it. This names the projects whose list
// takes a tool from a role, and (GitHub #1497) the lists of either kind with a
// name that is no built-in tool. WARNING only: whether that is wanted is the
// operator's to say.

import (
	"fmt"

	"vornik.io/vornik/internal/registry"
)

func (h *DoctorHandlers) checkProjectToolList() DoctorCheck {
	const name = "project_tool_list"
	if h.configDir == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "config dir unknown; projects not examined"}
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v", err)}
	}

	total := len(reg.ListProjects())
	items, examined := registry.ProjectToolListLosses(reg)
	unknown, lists := registry.UnknownToolNames(reg)
	if examined == 0 && lists == 0 {
		return DoctorCheck{Name: name, Status: "SKIPPED",
			Message: fmt.Sprintf("no role and none of %d project(s) has an allowedTools list; nothing to examine", total)}
	}
	check := DoctorCheck{Name: name, Status: "OK"}
	switch {
	case examined == 0:
		check.Message = fmt.Sprintf("none of %d project(s) has a permissions.allowedTools list and a loaded swarm", total)
	case len(items) == 0:
		check.Message = fmt.Sprintf("%d of %d project(s) have a permissions.allowedTools list; it takes no tool from any of their roles", examined, total)
	default:
		check.Status, check.Items = "WARNING", items
		check.Message = fmt.Sprintf("%d of %d project(s) have a permissions.allowedTools list; in %d of them it takes tools from the roles named here, and calls to those tools are refused. "+
			"If a role needs one, add it to the project's permissions.allowedTools, or remove that list to leave the choice to the roles; if you meant to take them away, nothing is to be done", examined, total, len(items))
	}
	if len(unknown) == 0 {
		check.Message += fmt.Sprintf(". %d allowedTools list(s) name only known tools", lists)
		return check
	}
	check.Status = "WARNING"
	for _, l := range unknown {
		check.Items = append(check.Items, "no built-in tool: "+l)
	}
	check.Message += fmt.Sprintf(". %d of %d allowedTools list(s) name something that is no built-in tool, which grants nothing unless a connected server has a tool of that name. "+
		"Correct the name, or write the server's tool as mcp__<server>__<tool>", len(unknown), lists)
	return check
}
