package companionevents

import (
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// The mapping from a stored state change to its events (design section C,
// items 2 to 4). The repositories that make the change call these, in the
// change's transaction, so both drivers emit the same events.

// ActionEvent is the action event for a broker action entering status
// (section C.2): the §6 front name, so pending is pending_approval. ok is
// false for staged, discarded and proposal_*, which write none.
func ActionEvent(projectID, actionID, status string) (ev Event, ok bool) {
	state := status
	switch status {
	case persistence.BrokerActionPending:
		state = "pending_approval"
	case persistence.BrokerActionApproved, persistence.BrokerActionRejected, persistence.BrokerActionExpired,
		persistence.BrokerActionExecuting, persistence.BrokerActionExecuted, persistence.BrokerActionFailed,
		persistence.BrokerActionUnknown:
	default:
		return Event{}, false
	}
	return Event{Kind: KindAction, SubjectID: actionID, State: state, ProjectID: projectID}, true
}

// TaskStatusMayEmit reports whether a task entering to can write an event.
// A transition to any other status skips the read of the old row.
func TaskStatusMayEmit(to persistence.TaskStatus) bool {
	switch to {
	case persistence.TaskStatusCompleted, persistence.TaskStatusFailed, persistence.TaskStatusCancelled,
		persistence.TaskStatusAwaitingInput, persistence.TaskStatusAwaitingApproval:
		return true
	}
	return false
}

// runSources are the creation sources whose end is a run event (section
// C.3). COMPANION is not one: its creator gets the per-task push.
var runSources = map[persistence.TaskCreationSource]bool{
	persistence.TaskCreationSourceScheduled:  true,
	persistence.TaskCreationSourceAutonomous: true,
	persistence.TaskCreationSourceHandover:   true,
}

// TaskTransitionEvents is the events of a task moving from one status to
// another (sections C.3 and C.4): a run event when a scheduled, autonomous
// or hand-over task ends, and an inbox event when any task enters
// AWAITING_INPUT, AWAITING_APPROVAL or FAILED. No status change, no event: a
// rewrite of a row already in to is not an entry.
func TaskTransitionEvents(taskID, projectID string, source persistence.TaskCreationSource, from, to persistence.TaskStatus) []Event {
	if from == to || taskID == "" {
		return nil
	}
	var out []Event
	switch to {
	case persistence.TaskStatusCompleted, persistence.TaskStatusFailed, persistence.TaskStatusCancelled:
		if runSources[source] {
			out = append(out, Event{Kind: KindRun, SubjectID: taskID, State: strings.ToLower(string(to)), ProjectID: projectID})
		}
	}
	switch to {
	case persistence.TaskStatusAwaitingInput:
		out = append(out, Event{Kind: KindInbox, SubjectID: taskID, State: "input_required", ProjectID: projectID})
	case persistence.TaskStatusAwaitingApproval:
		out = append(out, Event{Kind: KindInbox, SubjectID: taskID, State: "approval_required", ProjectID: projectID})
	case persistence.TaskStatusFailed:
		out = append(out, Event{Kind: KindInbox, SubjectID: taskID, State: "run_failed", ProjectID: projectID})
	}
	return out
}
