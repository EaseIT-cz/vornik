package executor

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskcancel"
)

func TestMarkAbortOption1409(t *testing.T) {
	reroute := &CheckpointOptionAction{Type: CheckpointActionRerouteWorkflow, Workflow: "w"}
	o := &LeadOutcome{Checkpoint: &CheckpointPayload{Options: []CheckpointOption{
		{ID: "a", Label: "Abort this source, take another"},
		{ID: "Abort", Label: "Ukončit"},
		{ID: "c", Label: "Abort with explanation: no source"},
		{ID: "abort", Label: "Skip", Action: &CheckpointOptionAction{Type: CheckpointActionSkip}},
		{ID: "abort", Label: "Other workflow", Action: reroute},
	}}}
	markAbortOption(o)
	for i, want := range []CheckpointOptionActionType{"", CheckpointActionAbort, CheckpointActionAbort, CheckpointActionAbort, CheckpointActionRerouteWorkflow} {
		got := CheckpointOptionActionType("")
		if a := o.Checkpoint.Options[i].Action; a != nil {
			got = a.Type
		}
		if got != want {
			t.Errorf("option %d: action %q, want %q", i, got, want)
		}
	}
	markAbortOption(nil)
	markAbortOption(&LeadOutcome{})
}

// Without the guard the parent of a failed and an aborted child is queued again
// while it has attempts left, and delegates the aborted work anew.
func TestUnblockParent1409_AnAbortedChildIsNotStartedAgain(t *testing.T) {
	aborted := taskcancel.AbortedReason("wrong month")
	cancelled := "cancelled: upstream subtask x did not complete"
	for name, tc := range map[string]struct {
		others []persistence.TaskStatus
		reason string // of the cancelled child
		want   persistence.TaskStatus
	}{
		"alone":                          {nil, aborted, persistence.TaskStatusCancelled},
		"beside a failed one":            {[]persistence.TaskStatus{persistence.TaskStatusFailed}, aborted, persistence.TaskStatusCancelled},
		"beside all kinds":               {[]persistence.TaskStatus{persistence.TaskStatusFailed, persistence.TaskStatusCompleted}, aborted, persistence.TaskStatusCancelled},
		"beside a completed one":         {[]persistence.TaskStatus{persistence.TaskStatusCompleted}, aborted, persistence.TaskStatusQueued},
		"cancelled in another way, with": {[]persistence.TaskStatus{persistence.TaskStatusFailed}, cancelled, persistence.TaskStatusQueued},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, _, _, tr := setup()
			top, parent := "top", "parent"
			tr.AddTask(&persistence.Task{ID: top, ProjectID: "p1", Status: persistence.TaskStatusWaitingForChildren, Attempt: 1, MaxAttempts: 3, CreatedAt: time.Now()})
			tr.AddTask(&persistence.Task{ID: "uncle", ProjectID: "p1", ParentTaskID: &top, Status: persistence.TaskStatusFailed, CreatedAt: time.Now()})
			tr.AddTask(&persistence.Task{ID: parent, ProjectID: "p1", ParentTaskID: &top, Status: persistence.TaskStatusWaitingForChildren, Attempt: 1, MaxAttempts: 3, CreatedAt: time.Now()})
			tr.AddTask(&persistence.Task{ID: "child", ProjectID: "p1", ParentTaskID: &parent, Status: persistence.TaskStatusCancelled, LastError: &tc.reason, CreatedAt: time.Now()})
			for i, s := range tc.others {
				tr.AddTask(&persistence.Task{ID: "other" + string(rune('0'+i)), ProjectID: "p1", ParentTaskID: &parent, Status: s, CreatedAt: time.Now()})
			}
			e.unblockParentIfChildrenDone(context.Background(), parent)
			for _, id := range []string{parent, top} {
				want := tc.want
				if id == top && want != persistence.TaskStatusCancelled {
					want = persistence.TaskStatusWaitingForChildren // its child goes on
				}
				got, err := tr.Get(context.Background(), id)
				if err != nil || got.Status != want {
					t.Fatalf("%s is %+v (%v), want %s", id, got, err, want)
				}
				if want == persistence.TaskStatusCancelled && !taskcancel.WasAborted(*got.LastError) {
					t.Errorf("%s: %q does not say that a person stopped it", id, *got.LastError)
				}
			}
		})
	}
}

func TestUnblockParent1409_ParallelJoin(t *testing.T) {
	for policy, want := range map[string]persistence.TaskStatus{"all": persistence.TaskStatusCancelled, "best_effort": persistence.TaskStatusQueued} {
		e, tr, _ := parallelWakeExecutor(t, policy, 1, []persistence.TaskStatus{persistence.TaskStatusCompleted, persistence.TaskStatusCancelled})
		reason := taskcancel.AbortedReason("")
		tr.mu.Lock()
		tr.tasks["child-1"].LastError = &reason
		tr.mu.Unlock()
		e.unblockParentIfChildrenDone(context.Background(), "par")
		if got, _ := tr.Get(context.Background(), "par"); got.Status != want || got.Attempt != 1 {
			t.Errorf("%s: parent %s, attempt %d, want %s, attempt 1", policy, got.Status, got.Attempt, want)
		}
	}
}

// Nothing applies default_if_no_response, so no prompt may ask for it.
func TestPrompts1409_PromiseNoAnswerOnTheirOwn(t *testing.T) {
	rc := &RecoveryContext{FailedStep: "s", FailureClass: "timeout"}
	for name, prompt := range map[string]string{
		"recovery":   buildPlanningPromptWithContext("x", nil, nil, nil, rc),
		"ordinary":   buildPlanningPromptWithContext("x", nil, nil, nil, nil),
		"correction": recoveryContractCorrectiveHint(rc, "continue"),
	} {
		if strings.Contains(prompt, "default_if_no_response") {
			t.Errorf("%s: the prompt asks for default_if_no_response", name)
		}
		if name != "ordinary" && !strings.Contains(prompt, `{"id":"abort","label":"abort with explanation"}`) {
			t.Errorf("%s: the prompt does not show the abort option", name)
		}
	}
}
