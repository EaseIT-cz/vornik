package api

// GitHub #1010 (MCP failed-connect recovery design, amendment 2026-12-04):
// mcp_call_failures reports a connected MCP server whose calls keep failing
// for a transport reason, which mcp_project_connections (connect state only)
// and the registry's reachability (connect and refresh only) both call
// healthy. The 2026-12-04 scraper wedge logged 35 timeouts in three hours and
// raised nothing.

import (
	"fmt"
	"time"

	"vornik.io/vornik/internal/mcp"
)

const (
	// mcpCallFailuresWarnAt: three in a row ignores one slow site.
	mcpCallFailuresWarnAt = 3
	// mcpCallFailuresFresh: a server that failed and then saw no calls stops
	// warning after this long.
	mcpCallFailuresFresh = 15 * time.Minute
)

// SetMCPCallHealthSource wires the MCP manager's call record. Nil leaves the
// check SKIPPED.
func (h *DoctorHandlers) SetMCPCallHealthSource(src func() []mcp.CallHealth) {
	h.mcpCallHealth = src
}

// checkMCPCallFailures warns for each server with three or more consecutive
// transport failures, the last under 15 minutes old. Diagnostic only: the
// remedy is restarting the server, which the daemon does not own.
func (h *DoctorHandlers) checkMCPCallFailures(now time.Time) DoctorCheck {
	const name = "mcp_call_failures"
	if h.mcpCallHealth == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "the MCP manager is not wired"}
	}
	rows := h.mcpCallHealth()
	var items []string
	for _, r := range rows {
		if r.ConsecutiveFailures < mcpCallFailuresWarnAt || now.Sub(r.LastFailure) > mcpCallFailuresFresh {
			continue
		}
		last := "never since the daemon started"
		if !r.LastSuccess.IsZero() {
			last = r.LastSuccess.UTC().Format(time.RFC3339)
		}
		items = append(items, fmt.Sprintf("%s/%s: %d calls in a row failed (%s), the last at %s; last success: %s. "+
			"Restart the server (its unit or container); a stdio server is re-dialled on its next call.",
			r.ProjectID, r.Server, r.ConsecutiveFailures, r.LastCause, r.LastFailure.UTC().Format(time.RFC3339), last))
	}
	if len(items) == 0 {
		return DoctorCheck{Name: name, Status: "OK",
			Message: fmt.Sprintf("%d server(s) with recorded calls examined; none is failing repeatedly", len(rows))}
	}
	return DoctorCheck{Name: name, Status: "WARNING", Items: items,
		Message: fmt.Sprintf("%d of %d server(s) examined have calls that keep failing", len(items), len(rows))}
}
