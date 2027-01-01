package executor

import (
	"fmt"

	"vornik.io/vornik/internal/persistence"
)

// previewGate keeps a preview of a workflow that waits for approval (GitHub
// #992) and everything else apart, at every place an execution starts or goes
// on. A preview is safe because its executor was given nothing that lasts: the
// daemon's executor holds every effect, so it must never run one; and the
// preview's executor must never run an approved task, whose effects it would
// drop without a word.
// see LLD § https://docs.vornik.io, "Correction 2026-12-25 (#992)"
func (e *Executor) previewGate(task *persistence.Task) error {
	preview := task.CreationSource == persistence.TaskCreationSourcePreview
	switch {
	case preview && !e.config.PreviewOnly:
		return fmt.Errorf("task %s is a workflow preview; only its own executor may run it", task.ID)
	case !preview && e.config.PreviewOnly:
		return fmt.Errorf("task %s is not a workflow preview; this executor runs nothing else", task.ID)
	}
	return nil
}
