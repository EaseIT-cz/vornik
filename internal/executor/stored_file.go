package executor

import (
	"context"
	"os"
	"strings"
	"time"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/persistence"
)

// localStoredFile returns a readable path for a file the artifact store holds:
// the path itself, or on S3 a temporary copy that done removes (GitHub #1424,
// 15-artifact-store.md §15).
func (e *Executor) localStoredFile(ctx context.Context, projectID, storagePath string) (path string, done func(), err error) {
	source, _ := e.artifactStore.(artifacts.FileSource)
	return artifacts.LocalFile(ctx, source, projectID, storagePath)
}

// readStoredFile is localStoredFile for a caller that wants the bytes.
func (e *Executor) readStoredFile(ctx context.Context, projectID, storagePath string) ([]byte, error) {
	path, done, err := e.localStoredFile(ctx, projectID, storagePath)
	if err != nil {
		return nil, err
	}
	defer done()
	return os.ReadFile(path)
}

// noteUnreadInputs tells the task's conversation which files a step had to run
// without. A warning in the log reaches no customer.
func (e *Executor) noteUnreadInputs(ctx context.Context, taskID, executionID, stepID string, names []string) {
	if len(names) == 0 {
		return
	}
	e.noteToTask(ctx, taskID, executionID, "Step "+stepID+" runs without these files, because the file storage could not deliver them: "+
		strings.Join(names, ", ")+".")
}

// sayNotMerged tells the task's conversation that the run stopped to wait and
// its project files did not get into the project (GitHub #1470, #1562). A task
// that ends there fails instead.
func (e *Executor) sayNotMerged(ctx context.Context, taskID, executionID string, mergeErr error) {
	e.logger.Error().Err(mergeErr).Str("task_id", taskID).Str("execution_id", executionID).
		Msg("the project files that the run changed could not be merged; the task goes on without them")
	e.noteToTask(ctx, taskID, executionID, "This run changed project files, and those could not be "+
		"merged into the project. The task goes on without them. "+recoveryNote(mergeErr))
}

// noteToTask puts a line of the system into the task's conversation.
func (e *Executor) noteToTask(ctx context.Context, taskID, executionID, text string) {
	if e.taskMessageRepo == nil {
		return
	}
	// Also when the daemon stops: the run's context has ended then.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.taskMessageRepo.Insert(ctx, &persistence.TaskMessage{
		TaskID:      taskID,
		ExecutionID: &executionID,
		AuthorKind:  persistence.TaskMessageAuthorSystem,
		MessageKind: persistence.TaskMessageKindSystem,
		Content:     text,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		e.logger.Warn().Err(err).Str("task_id", taskID).Msg("a note to the task could not be stored")
	}
}
