package executor

import (
	"context"
	"errors"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectdeps"
)

// A task whose project's dependencies are not installed waits for them: the
// daemon never installs, but `vornikctl deps install --all` on a timer may be
// about to (dependency provisioning design §8.15, GitHub #1365).
const (
	dependencyWait     = 5 * time.Minute
	maxDependencyWaits = 6
	dependencyWaitWhy  = "the project's dependencies are not installed yet, and the task starts by itself once they are"
)

// refusedBeforeWork reports whether err refused the run's first step because
// the project's dependencies are not installed. After a completed step the
// task's own work may have changed the lock file, which no install covers.
func refusedBeforeWork(err error, completedSteps []string) bool {
	return errors.Is(err, projectdeps.ErrNotInstalled) && len(completedSteps) == 0
}

// waitsForDependencies reports whether the run that err ended is one of the
// maxDependencyWaits that cost the task no attempt. They are counted from the
// task's earlier executions, so a restart does not begin again. This run's own
// failure is not recorded yet.
func (e *Executor) waitsForDependencies(ctx context.Context, task *persistence.Task, execution *persistence.Execution, err error) bool {
	if !refusedBeforeWork(err, execution.CompletedSteps) {
		return false
	}
	runs, listErr := e.execRepo.List(ctx, persistence.ExecutionFilter{TaskID: &task.ID, PageSize: 100})
	if listErr != nil {
		e.logger.Warn().Err(listErr).Str("task_id", task.ID).
			Msg("the task's earlier runs could not be read; it does not wait for the project's dependencies")
		return false
	}
	waited := 0
	for _, run := range runs {
		if run.ErrorCode != nil && *run.ErrorCode == persistence.TaskFailureClassDependenciesMissing {
			waited++
		}
	}
	return waited < maxDependencyWaits
}
