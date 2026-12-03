package scheduler

import (
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #980 (permanent-failure design, amendment 2026-12-03). Found at
// production, observable there: the scheduler re-classified a task the
// executor left unclassified, and the word "budget" in the agent's log tail
// stamped BUDGET_BLOCKED. Lower because: the class is this function's
// return on the stored text; production adds only the release around it.
func TestClassifySchedulerFailure_980_ALogLineDoesNotDecideTheClass(t *testing.T) {
	stored := "Issue triage failed (last step: triage, reason: agent reported FAILED status: Output cap: the model's response was cut off at its output token limit 3 times in this step)" +
		"\n\n--- Container Log (last 400 lines) ---\n" +
		"[vornik-agent] budget warning: 5 tool calls remaining (16/20 used)\n" +
		"[vornik-agent] request timed out, retrying\n" +
		"[vornik-agent] cancel signal ignored\n"
	if got := classifySchedulerFailure(&persistence.Task{}, stored); got != persistence.TaskFailureClassUnknown {
		t.Fatalf("class = %s, want %s (nothing the scheduler owns matched)", got, persistence.TaskFailureClassUnknown)
	}
	// No scheduler message has the word "budget": the rule is gone.
	if got := classifyByMessage("over budget"); got == persistence.TaskFailureClassBudgetBlocked {
		t.Fatal("the scheduler classed free text as BUDGET_BLOCKED")
	}
	// Its own shapes still classify, before the log tail.
	if got := classifyByMessage("lease expired for task x\n\n--- Container Log (last 1 lines) ---\nok"); got != persistence.TaskFailureClassLeaseExpired {
		t.Fatalf("lease shape = %s", got)
	}
}

// A precise class already on the row is kept (review dfdd finding 5).
func TestClassifySchedulerFailure_980_APreciseClassIsKept(t *testing.T) {
	cls := persistence.TaskFailureClassOutputCap
	if got := classifySchedulerFailure(&persistence.Task{LastErrorClass: &cls}, "budget warning"); got != "" {
		t.Fatalf("got %q, want \"\" (keep the row's class)", got)
	}
	// The scheduler's own timeout shape, before any log, still classifies.
	if got := classifyByMessage("context deadline exceeded"); got != persistence.TaskFailureClassTimeout {
		t.Fatalf("timeout shape = %s", got)
	}
}
