package executor

import (
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/stepoutcome"
)

// GitHub #984, found at production (housekeeping,
// task_20261202004038_8384848ed311aa19): the project's monthly budget ran
// out; the reporter's runtime bailed on the budget tripwire before its final
// answer, and the step failed "schema violation: role "reporter" result.json
// is missing required keys", classed INVALID_OUTPUT, which sends an operator
// after a model defect. The output-file contract already leads with the
// agent's stop (output_contract_cause_test.go); the required-keys contract
// now does too, and the tripwire stop classes the task BUDGET_BLOCKED from
// the type.
func TestRequiredKeysContract984_LeadsWithTheBudgetStop(t *testing.T) {
	missing := `schema violation: role "reporter" result.json is missing required keys: [report.written:bool]`
	result := []byte(`{"status":"COMPLETED","agentOutcome":"budget_tripwire","agentOutcomeDetail":"step spent ~$0.04; projected next call ~$0.04; remaining envelope ~$0.0000"}`)
	msg, stop := requiredKeysContractError(missing, result)
	if !strings.HasPrefix(msg, "cost budget exhausted") || strings.Contains(msg, "schema violation") || strings.Contains(msg, "is missing required keys") {
		t.Fatalf("the message does not lead with the budget stop: %q", msg)
	}
	if !strings.Contains(msg, "report.written") || !strings.Contains(msg, "remaining envelope") {
		t.Fatalf("the missing keys or the agent's numbers were dropped: %q", msg)
	}
	if stop != string(stepoutcome.BudgetTripwire) {
		t.Fatalf("the stop is not recorded as the cause: %q", stop)
	}
	// A result with no recorded stop keeps the contract's own message.
	if msg, stop := requiredKeysContractError(missing, []byte(`{"status":"COMPLETED"}`)); msg != missing || stop != "" {
		t.Fatalf("a plain violation changed: %q %q", msg, stop)
	}
	// The class comes from the type.
	err := &containerExitError{agentStop: string(stepoutcome.BudgetTripwire)}
	if got := ClassifyExecutionFailure(err, msg); got != persistence.TaskFailureClassBudgetBlocked {
		t.Fatalf("a budget-tripwire stop classes %q, want BUDGET_BLOCKED", got)
	}
	if got := classFromAgentStop(errors.New("plain")); got != "" {
		t.Fatalf("an error with no stop got a class: %q", got)
	}
}
