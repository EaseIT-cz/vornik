package api

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1050 (found 2026-12-07 in production: a grooming run's reads ran
// out at page 4 of about 7, and the run failed): forge.issues.max_reads_per_run
// raises the forge read budget's call ceiling; the byte ceiling stays.
func TestForgeReadBudget_1050(t *testing.T) {
	seed := func() (apiTaskSpend, error) { return apiTaskSpend{}, nil }
	grooming := registry.ProjectForgeIssues{MaxReadsPerRun: 200}
	limit := forgeReadLimit(grooming)
	if limit != 200 || forgeReadLimit(registry.ProjectForgeIssues{}) != maxAgentAPICallsPerTask {
		t.Fatalf("limits: grooming %d, default %d", limit, forgeReadLimit(registry.ProjectForgeIssues{}))
	}
	what, hint := "this task's forge read budget", "; forge.issues.max_reads_per_run raises it"
	var b apiBudgetTracker
	for i := 1; i <= 200; i++ {
		if why, ok := b.reserveCallUpTo("task-g", limit, what, hint, seed); !ok {
			t.Fatalf("read %d refused under a 200 ceiling: %s", i, why)
		}
	}
	why, ok := b.reserveCallUpTo("task-g", limit, what, hint, seed)
	if ok || !strings.Contains(why, "forge read budget exhausted (200 calls; forge.issues.max_reads_per_run raises it)") {
		t.Fatalf("read 201: ok=%v %q, want a refusal naming the key and the ceiling", ok, why)
	}
	// Without the key: the 101st is refused, as before.
	var d apiBudgetTracker
	for i := 1; i <= maxAgentAPICallsPerTask; i++ {
		_, _ = d.reserveCall("task-d", seed)
	}
	why, ok = d.reserveCall("task-d", seed)
	if ok || why != "per-task API call budget exhausted (100 calls); no further query_api/list_apis calls will run for this task." {
		t.Fatalf("query_api's refusal must be unchanged (review e1f5 F3): ok=%v %q", ok, why)
	}
	// The ceiling is read on every call: lowered mid-task, it refuses at once.
	var m apiBudgetTracker
	for i := 0; i < 150; i++ {
		_, _ = m.reserveCallUpTo("task-m", 200, what, hint, seed)
	}
	if _, ok := m.reserveCallUpTo("task-m", 100, what, hint, seed); ok {
		t.Fatal("a ceiling lowered below the spend must refuse the next call (review e1f5 F7)")
	}
	// The byte ceiling still refuses under the raised call ceiling.
	var by apiBudgetTracker
	_, _ = by.reserveCallUpTo("task-b", limit, what, hint, seed)
	by.addBytes("task-b", maxAgentAPIBytesPerTask)
	if _, ok := by.reserveCallUpTo("task-b", limit, what, hint, seed); ok {
		t.Fatal("the byte ceiling must still refuse")
	}
	// The audit page holds every counted row at the raised ceiling.
	if got := forgeIssuePageSize(grooming); got < 3*200 {
		t.Fatalf("forgeIssuePageSize %d is below 3 x the read ceiling", got)
	}
}

// GitHub #1050, review 023a F1: when the forge history cannot be counted (a
// full audit page), the rebuilt budget is the project's raised ceiling, so a
// grooming task is refused, never admitted on a partial count.
func TestForgeIssueSpendFailsClosedAtTheRaisedCeiling_1050(t *testing.T) {
	s, _, a := issueServer(t)
	iss := registry.ProjectForgeIssues{MaxReadsPerRun: 200}
	for i := 0; i < forgeIssuePageSize(iss); i++ {
		a.entries = append(a.entries, &persistence.ToolAuditEntry{TaskID: "t1", ToolName: "forge_get_issue", ToolOutput: `{"status":"pending"}`})
	}
	spend, err := s.deriveForgeIssueSpend(context.Background(), "t1", iss)
	if err != nil || spend.calls != 200 {
		t.Fatalf("incomplete page: spend %+v err %v, want the raised ceiling (200 calls), exhausted", spend, err)
	}
}
