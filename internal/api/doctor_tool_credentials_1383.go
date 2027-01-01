package api

import (
	"fmt"
	"slices"
	"strings"

	"vornik.io/vornik/internal/secrets"
)

// toolCredentialNamesShown bounds the tool names one finding lists.
const toolCredentialNamesShown = 10

// SetToolCredentialSource wires the tools that secrets.tool_credentials names
// and the tools the connected MCP servers offer now. Nil leaves the check
// SKIPPED.
func (h *DoctorHandlers) SetToolCredentialSource(src func() (mappings, offered []string)) {
	h.toolCredentials = src
}

// checkToolCredentialNames warns for a secrets.tool_credentials entry that
// covers no tool of the server it names (GitHub #1383). Such an entry is valid
// and does nothing: one in production captured no password,
// and nothing said so.
func (h *DoctorHandlers) checkToolCredentialNames() DoctorCheck {
	const name = "tool_credential_names"
	if h.toolCredentials == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "the configured mappings are not wired"}
	}
	mappings, offered := h.toolCredentials()
	if len(mappings) == 0 {
		// doctor-vacuous: the setting was read and maps no tool.
		return DoctorCheck{Name: name, Status: "OK", Message: "secrets.tool_credentials is empty; no tool's password is delivered"}
	}
	var items, unseen []string
	for _, mapping := range mappings {
		if slices.ContainsFunc(offered, func(tool string) bool { return secrets.ToolNameMatchesPrefix(tool, mapping) }) {
			continue
		}
		var tools []string
		if server := serverFromQualifiedTool(mapping); server != "" {
			for _, tool := range offered {
				if serverFromQualifiedTool(tool) == server && !slices.Contains(tools, tool) {
					tools = append(tools, tool)
				}
			}
		}
		if len(tools) == 0 {
			unseen = append(unseen, mapping)
			continue
		}
		slices.Sort(tools)
		more := ""
		if n := len(tools) - toolCredentialNamesShown; n > 0 {
			tools, more = tools[:toolCredentialNamesShown], fmt.Sprintf(" and %d more", n)
		}
		items = append(items, fmt.Sprintf("%q covers none of the server's tools: %s%s. Correct `tool` in secrets.tool_credentials: a whole tool name, or its start up to an underscore.",
			mapping, strings.Join(tools, ", "), more))
	}
	msg := fmt.Sprintf("%d of %d mapping(s) compared with the tools of connected servers", len(mappings)-len(unseen), len(mappings))
	if len(unseen) > 0 {
		msg += "; not compared, because no connected server with that name offers a tool: " + strings.Join(unseen, ", ")
	}
	if len(items) > 0 {
		return DoctorCheck{Name: name, Status: "WARNING", Items: items,
			Message: fmt.Sprintf("%s; %d cover(s) no tool, so the password such a tool returns is redacted and not delivered", msg, len(items))}
	}
	if len(unseen) == len(mappings) {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: msg}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: msg}
}
