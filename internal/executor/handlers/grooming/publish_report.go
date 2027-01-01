package grooming

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/groomingtext"
	"vornik.io/vornik/internal/persistence"
)

const (
	// draftReport is what the reporter writes; finalReport is what a person
	// reads, written by the daemon alone.
	draftReport = "triage-report-draft.md"
	finalReport = "triage-report.md"
)

// ArtifactStorer reads and stores a run's artifacts.
type ArtifactStorer interface {
	ArtifactOpener
	Store(ctx context.Context, projectID, executionID, taskID, name, sourcePath string) (*persistence.Artifact, error)
}

// PublishReportHandler is the grooming.publish_report system step (GitHub
// #1336). It writes triage-report.md from the reporter's draft, without the
// working set entries the check step did not list as candidates.
type PublishReportHandler struct {
	files runFiles
	store ArtifactStorer
}

// NewPublishReportHandler returns the handler.
func NewPublishReportHandler(artifacts ArtifactLister, store ArtifactStorer) *PublishReportHandler {
	return &PublishReportHandler{files: runFiles{artifacts, store}, store: store}
}

// Name is the workflow's handler name.
func (h *PublishReportHandler) Name() string { return "grooming.publish_report" }

// Execute stores the final report.
func (h *PublishReportHandler) Execute(ctx context.Context, in executor.SystemStepInput) (executor.SystemStepResult, error) {
	fail := func(err error) (executor.SystemStepResult, error) {
		return executor.SystemStepResult{}, fmt.Errorf("grooming.publish_report: %w", err)
	}
	if h == nil || h.files.artifacts == nil || h.store == nil {
		return fail(errors.New("missing artifact dependencies"))
	}
	if in.Execution == nil || in.Task == nil {
		return fail(errors.New("task or execution is nil"))
	}
	allowed, ok := groomingtext.Candidates(in.StepResults)
	if !ok {
		return fail(fmt.Errorf("step %q left no working set candidates", groomingtext.CheckStepID))
	}
	files, err := h.files.latestByName(ctx, in.Execution.ID)
	if err != nil {
		return fail(err)
	}
	draft, ok := files[draftReport]
	if !ok {
		return fail(fmt.Errorf("the reporter wrote no %s", draftReport))
	}
	body, err := h.files.read(ctx, draft)
	if err != nil {
		return fail(err)
	}
	report, removed := groomingtext.FilterWorkingSet(string(body), allowed)
	note := "Working set: every entry is a candidate the daemon listed."
	if len(removed) > 0 {
		note = fmt.Sprintf("Working set: the daemon took out %s, which the triage does not list as free to take.", groomingtext.IssueList(removed))
	}
	if err := h.save(ctx, in, strings.TrimRight(report, "\n")+"\n\n"+note+"\n"); err != nil {
		return fail(err)
	}
	out, _ := json.Marshal(map[string]any{
		"message":             note,
		"working_set_removed": len(removed),
	})
	return executor.SystemStepResult{Result: out}, nil
}

// save stores the report through a temporary file, since the store reads a
// path.
func (h *PublishReportHandler) save(ctx context.Context, in executor.SystemStepInput, report string) error {
	dir, err := os.MkdirTemp("", "vornik-grooming-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, finalReport)
	if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
		return err
	}
	_, err = h.store.Store(ctx, in.Task.ProjectID, in.Execution.ID, in.Task.ID, finalReport, path)
	return err
}
