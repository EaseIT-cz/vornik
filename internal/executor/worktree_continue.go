package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/runtime"
)

// goesOn reports whether running the execution again continues it where it was
// interrupted. An operator's retry from a step does not: it starts with a
// clean worktree (design 06 §9.9 W1).
func goesOn(st executionState) bool { return st.PausedReason != PauseReasonRetryFromStep }

// execTempPrefix names the temporary folder of one agent run.
const execTempPrefix = "vornik-exec-"

// isExecTempRoot reports whether a path from a checkpoint is a temporary
// folder of an agent run that is still there. The daemon reads and at the end
// deletes that folder, so nothing else may pass.
func isExecTempRoot(path string) bool {
	if filepath.Clean(path) != path || filepath.Dir(path) != filepath.Clean(os.TempDir()) ||
		!strings.HasPrefix(filepath.Base(path), execTempPrefix) {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}

// removeReattachedRoot deletes the temporary folder of a re-attached container,
// which isExecTempRoot accepted.
func (e *Executor) removeReattachedRoot(root string) {
	if err := os.RemoveAll(root); err != nil {
		e.logger.Warn().Err(err).Str("temp_root", root).Msg("re-attach: the container's temporary folder could not be removed")
	}
}

// adoptOwnWorktree reports whether a run that goes on after an interruption
// works in the worktree it left (design 06 §9.9 W1). Its finished steps are
// merged into the project only at the task's end, so a new worktree would
// lose them.
func (e *Executor) adoptOwnWorktree(execution *persistence.Execution, projectDir string) bool {
	log := e.logger.With().Str("task_id", execution.TaskID).Str("execution_id", execution.ID).Logger()
	if keptWorktreeUsable(projectDir, execution.TaskID) {
		log.Info().Str("worktree", worktreePath(projectDir, execution.TaskID)).
			Msg("the interrupted execution goes on in its own worktree")
		return true
	}
	if st := loadExecutionState(execution); len(st.CompletedSteps) > 0 || st.InFlightStepID != "" {
		log.Warn().Msg("the interrupted execution's worktree is gone or does not verify; it goes on in a new one, without the project files its steps changed so far")
	}
	return false
}

// endContainerOnWorktree ends a container of the task that is still running
// before its leftover worktree is replaced: removing the folder under it
// would take the files away from a working agent (design 06 §9.9 W4).
func (e *Executor) endContainerOnWorktree(ctx context.Context, projectDir, taskID string) error {
	if e.runtime == nil {
		return nil
	}
	if _, err := os.Lstat(worktreePath(projectDir, taskID)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	for range 5 { // more than one only if an earlier daemon left some
		c, err := e.runtime.GetContainerByTask(ctx, taskID)
		var none *runtime.ContainerNotFoundError
		switch {
		case errors.As(err, &none), err == nil && (c == nil || c.ID == ""):
			return nil
		case err != nil:
			return fmt.Errorf("look for a container of the task: %w", err)
		case c.Status != runtime.StatusRunning && c.Status != runtime.StatusPaused:
			return nil
		}
		e.logger.Warn().Str("task_id", taskID).Str("container_id", c.ID).
			Msg("ending a container of an earlier run before its worktree is replaced")
		if err := removeContainerBounded(e.runtime, c.ID, true); err != nil {
			return fmt.Errorf("end container %s: %w", c.ID, err)
		}
	}
	return errors.New("the task still has a running container after five were ended")
}
