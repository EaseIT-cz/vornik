package missions

import (
	"context"

	"vornik.io/vornik/internal/persistence"
)

// neverStarted reports whether every run of the task was refused before any
// work, because the project's dependencies are not installed on the host
// (dependency provisioning design §8.15, GitHub #1365). Such a task is no try
// at its work. A failed read is logged and says no.
func (t *turn) neverStarted(ctx context.Context, taskID string) bool {
	runs, err := t.s.Executions.List(ctx, persistence.ExecutionFilter{TaskID: &taskID, PageSize: 100})
	if err != nil {
		t.s.Log.Warn().Err(err).Str("task_id", taskID).Msg("missions: a task's runs could not be read")
		return false
	}
	for _, run := range runs {
		if run.ErrorCode == nil || *run.ErrorCode != persistence.TaskFailureClassDependenciesMissing || len(run.CompletedSteps) > 0 {
			return false
		}
	}
	return len(runs) > 0
}

// gaveUpOnDependencies says what a mission does about a failed task that never
// started, "" for any other.
func (t *turn) gaveUpOnDependencies(ctx context.Context, taskID string) string {
	if !t.neverStarted(ctx, taskID) {
		return ""
	}
	told := "Vornik has told the operator."
	if !t.m.NotifyNeeds {
		told = "The operator wants no messages about it; it stands in the console."
	}
	return " It never started, so it is no try at its work: the project's dependencies are not installed on Vornik's host. A person installs them there with `vornikctl deps install " +
		t.m.ProjectID + "`, or a timer does. " + told + " Use " + toolWait +
		" for an hour, or less when the operator writes that they are installed, and then start the same work again: a new task waits half an hour for the dependencies by itself."
}
