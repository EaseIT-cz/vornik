package companionevents

import (
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// Design amendment section C.2: every status change writes the §6 front
// name; staged, discarded and proposal_* write none.
func TestActionEvent_FrontNamesAndSilentStatuses(t *testing.T) {
	for status, want := range map[string]string{
		persistence.BrokerActionPending: "pending_approval", persistence.BrokerActionApproved: "approved",
		persistence.BrokerActionRejected: "rejected", persistence.BrokerActionExpired: "expired",
		persistence.BrokerActionExecuting: "executing", persistence.BrokerActionExecuted: "executed",
		persistence.BrokerActionFailed: "failed", persistence.BrokerActionUnknown: "unknown",
	} {
		ev, ok := ActionEvent("p", "bact_1", status)
		if !ok || ev.State != want || ev.Kind != KindAction || ev.SubjectID != "bact_1" || ev.ProjectID != "p" {
			t.Errorf("ActionEvent(%s) = %+v, %v; want state %s", status, ev, ok, want)
		}
		if err := Validate(ev); err != nil {
			t.Errorf("ActionEvent(%s) is outside the vocabulary: %v", status, err)
		}
	}
	for _, status := range []string{persistence.BrokerActionStaged, persistence.BrokerActionDiscarded,
		persistence.BrokerActionProposalMissing, persistence.BrokerActionProposalInvalid} {
		if ev, ok := ActionEvent("p", "bact_1", status); ok {
			t.Errorf("ActionEvent(%s) = %+v, want none", status, ev)
		}
	}
}

// Sections C.3 and C.4: run events for scheduled, autonomous and hand-over
// ends only; inbox events for any task entering an awaiting state or FAILED.
func TestTaskTransitionEvents(t *testing.T) {
	type ev struct{ kind, state string }
	cases := []struct {
		name     string
		source   persistence.TaskCreationSource
		from, to persistence.TaskStatus
		want     []ev
	}{
		{"scheduled completed", persistence.TaskCreationSourceScheduled, persistence.TaskStatusRunning, persistence.TaskStatusCompleted, []ev{{KindRun, "completed"}}},
		{"autonomous failed", persistence.TaskCreationSourceAutonomous, persistence.TaskStatusRunning, persistence.TaskStatusFailed, []ev{{KindRun, "failed"}, {KindInbox, "run_failed"}}},
		{"handover cancelled", persistence.TaskCreationSourceHandover, persistence.TaskStatusQueued, persistence.TaskStatusCancelled, []ev{{KindRun, "cancelled"}}},
		{"companion completed", persistence.TaskCreationSourceCompanion, persistence.TaskStatusRunning, persistence.TaskStatusCompleted, nil},
		{"companion failed", persistence.TaskCreationSourceCompanion, persistence.TaskStatusRunning, persistence.TaskStatusFailed, []ev{{KindInbox, "run_failed"}}},
		{"user awaiting input", persistence.TaskCreationSourceUser, persistence.TaskStatusRunning, persistence.TaskStatusAwaitingInput, []ev{{KindInbox, "input_required"}}},
		{"user awaiting approval", persistence.TaskCreationSourceUser, persistence.TaskStatusRunning, persistence.TaskStatusAwaitingApproval, []ev{{KindInbox, "approval_required"}}},
		{"no change", persistence.TaskCreationSourceScheduled, persistence.TaskStatusFailed, persistence.TaskStatusFailed, nil},
		{"running", persistence.TaskCreationSourceScheduled, persistence.TaskStatusLeased, persistence.TaskStatusRunning, nil},
	}
	for _, c := range cases {
		got := TaskTransitionEvents("task_1", "p", c.source, c.from, c.to)
		if len(got) != len(c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
			continue
		}
		for i, w := range c.want {
			if got[i].Kind != w.kind || got[i].State != w.state || got[i].SubjectID != "task_1" || got[i].ProjectID != "p" {
				t.Errorf("%s: event %d = %+v, want %+v", c.name, i, got[i], w)
			}
			if err := Validate(got[i]); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		if len(c.want) > 0 && !TaskStatusMayEmit(c.to) {
			t.Errorf("%s: TaskStatusMayEmit(%s) = false for a status with events", c.name, c.to)
		}
	}
}
