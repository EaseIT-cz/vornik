package persistence

import "context"

// Companion push outbox — https://docs.vornik.io
// 2026-09-29-broker-write-actions-and-push-design.md §7a.
//
// The state to push is already stored: a companion task's status, and a
// broker action's status. A pushed_state column beside each (on
// a2a_push_configs and on broker_actions) records the name last delivered,
// and the pusher loop sends the difference. Both kinds are for
// companion-created tasks only.

// TaskPushDue is a companion task whose current state was not yet pushed:
// terminal, or waiting (#1114 part 1, push design amendment 2026-12-15).
type TaskPushDue struct {
	TaskID    string
	ProjectID string
	// State is what the body says: the terminal status, or input-required /
	// approval-required for a waiting task.
	State string
	// PushedName is what the row is due against, what MarkTaskPushed records
	// and what the retry count is keyed on: the status for a terminal row,
	// input-required:<checkpoint id> for a question, input-required for a
	// park without one, approval-required for an approval wait.
	PushedName string
	// CheckpointID is the open question's id, "" for none.
	CheckpointID string
	URL          string
	Token        string
	PushedState  *string // the value to compare-and-set against
	// WorkflowID is the task's workflow; the body names it as schedule
	// for a SCHEDULED task (#1114 part 3).
	WorkflowID string
	// Source is the task's creation_source (COMPANION or SCHEDULED).
	Source string
}

// ActionPushDue is a broker action whose front state (§6 names) was not yet
// pushed. URL is empty when the action's task has no push config: the row
// is then marked without sending.
type ActionPushDue struct {
	TaskID      string
	ProjectID   string
	ActionID    string
	Action      string
	State       string // the §6 front state to push
	URL         string
	Token       string
	PushedState *string
}

// CompanionPushOutbox reads what is due and records what was delivered.
// PushAbandonedPrefix marks a push the pusher gave up on after 10 failed
// passes: pushed_state = PushAbandonedPrefix + name. The outbox no longer
// lists it as due, so it stays abandoned across restarts; a new name (a new
// state or question) is due again (GitHub #1149).
const PushAbandonedPrefix = "abandoned:"

// AbandonedPush is one push the pusher gave up on (GitHub #1149): a task
// push when ActionID is empty, else an action push. URL is the target, for
// naming its host only.
type AbandonedPush struct {
	TaskID, ActionID, Name, URL string
}

// AbandonedPushLister lists abandoned pushes for the doctor (GitHub #1149):
// at most limit rows, task id order, and the total across both tables.
type AbandonedPushLister interface {
	AbandonedPushes(ctx context.Context, limit int) ([]AbandonedPush, int, error)
}

type CompanionPushOutbox interface {
	// DueTaskPushes lists companion and scheduled tasks with a push config,
	// terminal (COMPLETED, FAILED, CANCELLED, CLOSED) or waiting
	// (AWAITING_INPUT, AWAITING_APPROVAL), whose pushed_state is neither their
	// PushedName nor its abandoned form; waiting rows first, then oldest config
	// first. A task closed after its end was pushed or abandoned is not listed.
	DueTaskPushes(ctx context.Context, limit int) ([]TaskPushDue, error)
	// ClearResumedSteeringPushes sets pushed_state to NULL, sending nothing,
	// for companion and scheduled tasks whose pushed_state is a steering name and whose
	// status is neither waiting nor terminal (they resumed), so a later park
	// is pushed again (#1114, step 1b). Returns how many it cleared.
	ClearResumedSteeringPushes(ctx context.Context) (int64, error)
	// ClearSteeringPush sets one task's pushed_state to NULL when it holds
	// a steering name, pushed or abandoned, so its new park is pushed even
	// when no pass saw it resume (GitHub #1150 B3-F4).
	ClearSteeringPush(ctx context.Context, taskID string) error
	// MarkTaskPushed sets the config's pushed_state to state if it still
	// equals prev (nil = NULL). True when this call set it.
	MarkTaskPushed(ctx context.Context, taskID string, prev *string, state string) (bool, error)
	// DueActionPushes lists actions of companion tasks whose front state is
	// pushable (pending_approval, approved, rejected, expired, executed,
	// failed, unknown) and differs from pushed_state, oldest first.
	DueActionPushes(ctx context.Context, limit int) ([]ActionPushDue, error)
	// MarkActionPushed is MarkTaskPushed for an action.
	MarkActionPushed(ctx context.Context, actionID string, prev *string, state string) (bool, error)
}
