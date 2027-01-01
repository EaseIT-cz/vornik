package persistence

import "testing"

// GitHub #1418: every task status has one answer here, for the scheduler and
// for a run that a restart resumed.
func TestAfterRun(t *testing.T) {
	for status, want := range map[TaskStatus][2]RunEnd{ // not paused, paused
		TaskStatusPending:            {RunUnfinished, RunWaits},
		TaskStatusLeased:             {RunUnfinished, RunWaits},
		TaskStatusRunning:            {RunUnfinished, RunWaits},
		TaskStatusQueued:             {RunWaits, RunWaits},
		TaskStatusWaitingForChildren: {RunWaits, RunWaits},
		TaskStatusAwaitingInput:      {RunWaits, RunWaits},
		TaskStatusAwaitingExternal:   {RunWaits, RunWaits},
		TaskStatusAwaitingApproval:   {RunWaits, RunWaits},
		TaskStatusPaused:             {RunWaits, RunWaits},
		TaskStatusCompleted:          {RunSettled, RunSettled},
		TaskStatusFailed:             {RunSettled, RunSettled},
		TaskStatusCancelled:          {RunSettled, RunSettled},
		TaskStatusClosed:             {RunSettled, RunSettled},
	} {
		for i, paused := range []bool{false, true} {
			if got := AfterRun(status, paused); got != want[i] {
				t.Errorf("AfterRun(%s, paused %v) = %d, want %d", status, paused, got, want[i])
			}
		}
	}
}
