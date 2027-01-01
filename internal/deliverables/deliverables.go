// Package deliverables decides which files of a task go to a person. A
// workflow names them in deliverables: (GitHub #401; scheduled-notifications
// design §12). Every path that attaches or lists a task's files for a person
// asks this package.
package deliverables

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// Tasks reads a task, for its parent.
type Tasks interface {
	Get(ctx context.Context, id string) (*persistence.Task, error)
}

// Runs reads a task's latest run, for the workflow it was started with.
type Runs interface {
	GetByTaskID(ctx context.Context, taskID string) (*persistence.Execution, error)
}

// Files lists a task's artifacts, newest first.
type Files interface {
	List(ctx context.Context, filter persistence.ArtifactFilter) ([]*persistence.Artifact, error)
}

// Selector picks the files. Without Tasks or Runs nothing is declared.
type Selector struct {
	Tasks  Tasks
	Runs   Runs
	Files  Files
	Logger zerolog.Logger
}

// Selection is what a person gets of one task's files.
type Selection struct {
	// Declared: a workflow named the files. When false, Files holds the rows
	// as they were read, and the caller filters them as it always did.
	Declared bool
	Files    []*persistence.Artifact
	// Held counts the other output files, without step transcripts.
	Held int
	// Missing: the task was to make a named file and has none.
	Missing bool
}

// maxAncestors bounds the walk to the task a person asked for.
const maxAncestors = 32

// ForTask reads the task's files and selects from them. limit bounds the rows
// used when no workflow names files; with names every row is examined, because
// working files could fill a page.
func (s Selector) ForTask(ctx context.Context, taskID string, limit int) (Selection, error) {
	patterns, own := s.patterns(ctx, taskID)
	filter := persistence.ArtifactFilter{TaskID: &taskID}
	if len(patterns) == 0 {
		filter.PageSize = limit
	}
	rows, err := s.Files.List(ctx, filter)
	if err != nil {
		return Selection{}, err
	}
	return s.pick(taskID, patterns, own, rows), nil
}

// Select picks from rows the caller has read, newest first.
func (s Selector) Select(ctx context.Context, taskID string, rows []*persistence.Artifact) Selection {
	patterns, own := s.patterns(ctx, taskID)
	return s.pick(taskID, patterns, own, rows)
}

func (s Selector) pick(taskID string, patterns []string, own bool, rows []*persistence.Artifact) Selection {
	if len(patterns) == 0 {
		return Selection{Files: rows}
	}
	sel := Selection{Declared: true}
	seen := map[string]bool{}
	for _, a := range rows {
		if a == nil || a.ArtifactClass != persistence.ArtifactClassOutput || executor.IsTranscriptArtifact(a.Name) {
			continue
		}
		// A retry or a second draft writes the same name again: the newest counts.
		name := executor.OriginalArtifactName(a.Name)
		if seen[name] {
			continue
		}
		seen[name] = true
		if matches(patterns, name) {
			sel.Files = append(sel.Files, a)
		} else {
			sel.Held++
		}
	}
	if len(sel.Files) == 0 && own {
		sel.Missing = true
		s.Logger.Warn().Str("task_id", taskID).Strs("deliverables", patterns).Int("other_files", sel.Held).
			Msg("deliverables: the task has no file its workflow names; none is sent")
	}
	return sel
}

func matches(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, err := filepath.Match(p, name); err == nil && ok {
			return true
		}
	}
	return false
}

// patterns returns the names that count for a task: those of the topmost task
// above it whose workflow has any, else its own. own is false when they come
// from a task that delegated this one, which need not make the file itself.
func (s Selector) patterns(ctx context.Context, taskID string) (found []string, own bool) {
	if s.Runs == nil {
		return nil, false
	}
	own = true
	delegated := false
	for range maxAncestors {
		if p := s.declared(ctx, taskID); len(p) > 0 {
			found, own = p, !delegated
		}
		if s.Tasks == nil {
			break
		}
		task, err := s.Tasks.Get(ctx, taskID)
		if err != nil && !errors.Is(err, persistence.ErrNotFound) {
			s.Logger.Warn().Err(err).Str("task_id", taskID).Msg("deliverables: the task above could not be read")
		}
		// A fork repeats a run on its own; it is no part of the source's work.
		if err != nil || task == nil || task.ParentTaskID == nil || *task.ParentTaskID == "" ||
			task.CreationSource == persistence.TaskCreationSourceFork {
			break
		}
		// A continuation goes on with the same work, so the file is still its own.
		if task.CreationSource != persistence.TaskCreationSourceCheckpoint {
			delegated = true
		}
		taskID = *task.ParentTaskID
	}
	return found, own
}

// declared reads the workflow as the task's latest run started with it, so a
// workflow edited since then does not change what an ended run delivers. A run
// that cannot be read counts as one without the key: a file too many is better
// than a lost report.
func (s Selector) declared(ctx context.Context, taskID string) []string {
	run, err := s.Runs.GetByTaskID(ctx, taskID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		s.Logger.Warn().Err(err).Str("task_id", taskID).Msg("deliverables: the run could not be read; its files are treated as all meant for the reader")
	}
	if err != nil || run == nil || len(run.WorkflowSnapshot) == 0 {
		return nil
	}
	var wf registry.Workflow
	if err := json.Unmarshal(run.WorkflowSnapshot, &wf); err != nil {
		s.Logger.Warn().Err(err).Str("task_id", taskID).Msg("deliverables: the run's workflow could not be read; its files are treated as all meant for the reader")
		return nil
	}
	return wf.Deliverables
}

// Note tells the reader what was not sent and where it is, without naming the
// files. Empty when there is nothing to say.
func (s Selection) Note(taskID string) string {
	missing := ""
	if s.Missing {
		missing = taskID
	}
	return note(missing, s.Held, taskID)
}

func note(missing string, held int, at string) string {
	var parts []string
	if missing != "" {
		parts = append(parts, fmt.Sprintf("Task %s made none of the files its workflow sends.", missing))
	}
	if held == 1 {
		parts = append(parts, fmt.Sprintf("1 other file was not sent; it is on the page of task %s.", at))
	} else if held > 1 {
		parts = append(parts, fmt.Sprintf("%d other files were not sent; they are on the page of task %s.", held, at))
	}
	return strings.Join(parts, " ")
}

// Tree sums the selections of a task and the tasks below it, for a message
// that delivers them together. Add takes the root first.
type Tree struct {
	root         string
	rootDeclared bool
	sent, held   int
	heldAt       string // the task with held files; the root when more than one has them
	missing      string // the first task that made none of its files
}

// Add counts one task's selection.
func (t *Tree) Add(taskID string, sel Selection) {
	if t.root == "" {
		t.root, t.rootDeclared = taskID, sel.Declared
	}
	if sel.Declared {
		t.sent += len(sel.Files)
	}
	if sel.Missing && t.missing == "" {
		t.missing = taskID
	}
	if sel.Held > 0 {
		t.held += sel.Held
		if t.heldAt == "" {
			t.heldAt = taskID
		} else {
			t.heldAt = t.root
		}
	}
}

// Note is Selection.Note for the whole tree. A root's names cover the tasks
// below it, so any of them may have made its file.
func (t *Tree) Note() string {
	missing := t.missing
	if t.rootDeclared && t.sent > 0 {
		missing = ""
	}
	return note(missing, t.held, t.heldAt)
}
