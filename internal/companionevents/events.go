// Package companionevents is the event vocabulary of companion event
// subscriptions (GitHub #1115) and the one helper every write site calls.
//
// Design of record: https://docs.vornik.io
// 2026-12-16-companion-event-subscriptions-design.md, amendment 2026-12-16,
// sections B (the event table) and C (what writes an event). The table and
// its repositories are persistence.CompanionEventRepository (both drivers).
package companionevents

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Event is one companion_events row.
type Event = persistence.CompanionEvent

// The event kinds (design section B). The schema's CHECK on
// companion_events.kind lists the same six; a change here changes both.
const (
	KindApproval   = "approval"
	KindAction     = "action"
	KindRun        = "run"
	KindInbox      = "inbox"
	KindCredential = "credential"
	KindConnection = "connection"
)

// States is the closed state vocabulary per kind (design section C). Bodies
// carry only these names.
var States = map[string][]string{
	// The approval request's status (section C.1).
	KindApproval: {"approved", "rejected", "applied", "apply_failed", "withdrawn", "expired"},
	// The broker action's §6 front name (section C.2): pending is
	// pending_approval; staged, discarded and proposal_* write none.
	KindAction: {"pending_approval", "approved", "rejected", "expired", "executing", "executed", "failed", "unknown"},
	// The task's terminal status, lower case (section C.3).
	KindRun: {"completed", "failed", "cancelled"},
	// The "Needs you" items (section C.4).
	KindInbox: {"input_required", "approval_required", "run_failed", "budget_near_cap"},
	// Agent secrets (section C.5).
	KindCredential: {"set", "deleted"},
	// MCP servers and APIs (section C.6); ok is a recovery.
	KindConnection: {"needs_reconnect", "test_failed", "auth_failing", "ok"},
}

// Validate refuses an event outside the vocabulary or without a subject.
func Validate(ev Event) error {
	states, ok := States[ev.Kind]
	if !ok {
		return fmt.Errorf("companion event: unknown kind %q", ev.Kind)
	}
	if ev.SubjectID == "" {
		return fmt.Errorf("companion event %s: subject_id required", ev.Kind)
	}
	for _, s := range states {
		if s == ev.State {
			return nil
		}
	}
	return fmt.Errorf("companion event %s: unknown state %q", ev.Kind, ev.State)
}

// Record validates ev and writes it through repo on q: the caller's
// transaction, so the event commits with the change it describes, or nil
// for a standalone short transaction. Call it as the LAST statement of the
// caller's transaction: on Postgres it holds the event lock until that
// transaction ends, and every other event writer waits for it (section B).
// inserted is false when ev.DedupeKey already has its event.
func Record(ctx context.Context, repo persistence.CompanionEventRepository, q persistence.DBTX, ev Event) (id int64, inserted bool, err error) {
	if err := Validate(ev); err != nil {
		return 0, false, err
	}
	return repo.Record(ctx, q, ev)
}

// BudgetDedupeKey is the dedupe_key of a budget_near_cap inbox event: one
// per project per UTC day (section C.4).
func BudgetDedupeKey(projectID string, at time.Time) string {
	return "budget:" + projectID + ":" + at.UTC().Format("2006-01-02")
}
