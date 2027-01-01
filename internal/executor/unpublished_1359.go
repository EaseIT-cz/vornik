package executor

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// noteUnpublishedWork stores in the run what of the work just kept for a
// mission's job is in no draft and not on the branch it is for (GitHub #1359,
// missions design 10.15). registry.UnpublishedNote says it to the mission and
// to a person.
func (e *Executor) noteUnpublishedWork(ctx context.Context, projectDir string, task *persistence.Task, execution *persistence.Execution) {
	job := missionJob(task)
	work := &registry.UnpublishedWork{Base: "origin/" + job.DefaultBranch, Ref: missionWorkRef + task.ID}
	if job.IsRound() {
		work.Base = "origin/" + job.Branch
	}
	var err error
	if work.Commits, err = e.unpublishedCommits(ctx, projectDir, task); err != nil {
		work.Uncounted = true
		e.logger.Warn().Err(err).Str("task_id", task.ID).Str("project_dir", projectDir).
			Msg("mission: the commits of the task's kept work could not be counted; its end says so")
	}
	st := loadExecutionState(execution)
	st.UnpublishedWork = work
	if err := e.recordFinished(ctx, func() error { return e.saveExecutionState(ctx, execution, st) }); err != nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).Int("commits", work.Commits).
			Msg("mission: what the task kept and did not publish was not noted; its end does not say it")
	}
}

// unpublishedCommits counts the commits of the task's kept work that its base
// lacks and that no run of the task, or of a task it continues, published.
func (e *Executor) unpublishedCommits(ctx context.Context, projectDir string, task *persistence.Task) (int, error) {
	args := []string{"-C", projectDir, "rev-list", "--count", missionWorkRef + task.ID, "--not", taskBaseBranch(task)}
	if job := missionJob(task); job.IsRound() {
		// Also what a push sent there when the step stopped after it (10.24).
		args = append(args, "refs/remotes/origin/"+job.Branch)
	}
	for {
		runs, err := e.execRepo.List(ctx, persistence.ExecutionFilter{TaskID: &task.ID})
		if err != nil {
			return 0, fmt.Errorf("read the runs of %s: %w", task.ID, err)
		}
		for _, run := range runs {
			if draft, _ := registry.DraftOf(run); draft.SHA != "" {
				args = append(args, draft.SHA)
			}
		}
		if task.ParentTaskID == nil {
			break
		}
		parent := *task.ParentTaskID
		if task, err = e.taskRepo.Get(ctx, parent); err != nil {
			return 0, fmt.Errorf("read the continued task %s: %w", parent, err)
		}
	}
	out, err := gitExec.output(ctx, args...)
	if err != nil {
		return 0, fmt.Errorf("git rev-list: %w", err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}
