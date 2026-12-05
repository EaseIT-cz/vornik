package api

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/mcp"
)

// GitHub #1010 (MCP failed-connect recovery design, amendment 2026-12-04):
// mcp_call_failures warns for a connected server whose calls keep failing.
// Incident 2026-12-04 (#1008): 35 scraper call timeouts, no finding.

func TestMCPCallFailures1010(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	h := &DoctorHandlers{}
	if c := h.checkMCPCallFailures(now); c.Status != "SKIPPED" || c.Name != "mcp_call_failures" {
		t.Fatalf("no source: %+v", c)
	}
	rows := []mcp.CallHealth{
		{ProjectID: "assistant", Server: "scraper", ConsecutiveFailures: 3, LastCause: "timeout", LastFailure: now.Add(-time.Minute)},
		{ProjectID: "family", Server: "gmail", ConsecutiveFailures: 2, LastCause: "timeout", LastFailure: now.Add(-time.Minute)},
		{ProjectID: "home", Server: "ha", ConsecutiveFailures: 5, LastCause: "connection", LastFailure: now.Add(-16 * time.Minute),
			LastSuccess: now.Add(-time.Hour)},
	}
	h.SetMCPCallHealthSource(func() []mcp.CallHealth { return rows })
	c := h.checkMCPCallFailures(now)
	if c.Status != "WARNING" || len(c.Items) != 1 {
		t.Fatalf("got %+v, want one WARNING item (scraper)", c)
	}
	item := c.Items[0]
	for _, want := range []string{"assistant", "scraper", "3", "timeout", "never", "restart"} {
		if !strings.Contains(strings.ToLower(item), strings.ToLower(want)) {
			t.Errorf("item %q lacks %q", item, want)
		}
	}
	if !strings.Contains(c.Message, "3 server") {
		t.Errorf("message %q does not state how many servers were examined", c.Message)
	}
	rows = rows[1:]
	if c := h.checkMCPCallFailures(now); c.Status != "OK" || !strings.Contains(c.Message, "2 server") {
		t.Fatalf("under the threshold, or stale: %+v", c)
	}
}
