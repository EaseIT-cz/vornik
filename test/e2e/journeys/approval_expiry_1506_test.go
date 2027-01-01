//go:build e2e_journeys

package journeys

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// A task that waited for its approval longer than the limit is cancelled and
// says why, also when the limit passed while the daemon was down. One within
// the limit stays, and so does an approval step inside a workflow: it has no
// limit, and it can still be approved. Not examined before on a real daemon
// (GitHub #1506).
func TestLimitsAnApprovalExpires(t *testing.T) {
	t.Parallel()
	w := testbed.Start(t, testbed.Options{Config: func(c string) string {
		return c + "\nwatchdog:\n  interval: 2s\nautonomy:\n  approval_timeout_hours: 1\n"
	}, Scripts: []testbed.Script{{Marker: paint, Final: testbed.Answer("The fence is blue.")}}})
	old := func(id string) {
		t.Helper()
		if _, err := w.DB(t).Exec("UPDATE tasks SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-2*time.Hour).Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
	}
	parked := func(prompt string) string {
		t.Helper()
		id := w.CreateTask(t, testbed.Shop, prompt, testbed.WorkflowRelease)
		waitApproval(t, w, id)
		return id
	}
	inWorkflow, late, whileDown, fresh := parked(paint+"."), parked("Late."), parked("Late too."), parked("Fresh.")
	for _, id := range []string{late, whileDown, fresh} {
		putBack(t, w, id, "AWAITING_APPROVAL")
	}
	old(inWorkflow)
	old(late)
	expired := func(id string) {
		t.Helper()
		w.WaitTask(t, id, "CANCELLED")
		if _, why := w.TaskStatus(t, id); !strings.Contains(why, "approval timed out") || !strings.Contains(why, "within 1h") {
			t.Errorf("task %s does not say why it was cancelled: %q", id, why)
		}
	}
	expired(late)

	w.Kill()
	old(whileDown)
	w.StartAgain(t)
	expired(whileDown)
	if got, _ := w.TaskStatus(t, fresh); got != "AWAITING_APPROVAL" {
		t.Errorf("the task within the limit is %s", got)
	}
	waitApproval(t, w, inWorkflow)
	approve(t, w, inWorkflow)
	w.WaitTask(t, inWorkflow, "COMPLETED")
}
