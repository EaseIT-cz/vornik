// Package brokerschedule runs agent broker workflows on their approved
// schedules (agent-administered Vornik design §17).
package brokerschedule

import "errors"

// The kinds of refused fire the scheduler counts separately (design §17.3).
var (
	// ErrInputs: the approved inputs do not satisfy the live input schema.
	ErrInputs = errors.New("the schedule's inputs no longer match the workflow's input schema")
	// ErrBudget: a budget refused the run.
	ErrBudget = errors.New("a budget refused the scheduled run")
	// ErrSetupIncomplete: an integration the workflow reaches has no
	// credential set (agent-administered Vornik design §19.8 F4).
	ErrSetupIncomplete = errors.New("the workflow's setup is incomplete: a credential it needs is not set")
	// ErrBlocked: the key that proposed the schedule may not run it now
	// (§17.8, GitHub #1155).
	ErrBlocked = errors.New("the schedule's key may not run it")
)
