package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
)

// Tasks that work for a mission (GitHub #1230; LLD
// 2026-12-23-missions-design.md, 10.5 and 10.7).

// missionLimitChecker says whether a mission may use more tokens today:
// persistence.ErrMissionDailyLimit when not.
type missionLimitChecker interface {
	CheckDailyLimit(ctx context.Context, missionID string, now time.Time) error
}

// WithMissionLimit wires the daily limit checked before each step of a
// mission's task.
func WithMissionLimit(c missionLimitChecker) Option {
	return func(e *Executor) { e.missionLimit = c }
}

// refuseInMission refuses work outside the mission's project or outside its
// tasks: neither its use nor its end would reach the mission. It is asked
// when the step runs, so a child workflow chosen later is covered.
func refuseInMission(task *persistence.Task, kind, what string) error {
	if task == nil || task.MissionID == nil {
		return nil
	}
	return fmt.Errorf("MISSION_REFUSED: a task of mission %s may not run %s %s: the mission could not count or stop that work", *task.MissionID, kind, what)
}

// refuseUnlistedCall refuses a mission's task a call into a project that its
// own project does not list (GitHub #1308; design 10.20). A task without a
// mission passes.
func (e *Executor) refuseUnlistedCall(task *persistence.Task, stepID, target string) error {
	if task == nil || task.MissionID == nil {
		return nil
	}
	if p := e.workflows.GetProject(task.ProjectID); p != nil && slices.Contains(p.Missions.CallProjects, target) {
		return nil
	}
	return fmt.Errorf("MISSION_REFUSED: a task of mission %s may not run call_project %s: project %q does not list %q in missions.call_projects",
		*task.MissionID, stepID, task.ProjectID, target)
}

// calledSourcesRepo is the part of the mission repository a returning call uses.
type calledSourcesRepo interface {
	SourcesBelow(ctx context.Context, taskID string) ([]persistence.TaintedStepRow, error)
	SubtaskSources(ctx context.Context, taskID string) ([]persistence.TaintedStepRow, error)
	InheritSources(ctx context.Context, taskID string, sources []persistence.MissionSource) error
}

// WithCalledSources wires what a mission's task takes over from a task it
// called in another project, and the mode of a project's write gate.
func WithCalledSources(repo calledSourcesRepo, mode func(projectID string) taintlineage.Mode) Option {
	return func(e *Executor) { e.calledSources, e.calledTaintMode = repo, mode }
}

// WithSubtaskSources wires taint_lineage.include_subtasks of a project
// (GitHub #1311; taint-lineage design 20). It needs WithCalledSources.
func WithSubtaskSources(on func(projectID string) bool) Option {
	return func(e *Executor) { e.subtaskSources = on }
}

// takesOverSubtasks says whether the task's project counts what tasks below it
// have read. Mode off counts nothing.
func (e *Executor) takesOverSubtasks(task *persistence.Task) bool {
	return task != nil && e.subtaskSources != nil && e.subtaskSources(task.ProjectID) &&
		(e.calledTaintMode == nil || e.calledTaintMode(task.ProjectID) != taintlineage.ModeOff)
}

// takeOverSubtaskSources gives the task the outside sources of every task below
// it, before a run can use what they brought back. As in takeOverCalledSources,
// the error is non-nil only where the mode holds writes.
func (e *Executor) takeOverSubtaskSources(ctx context.Context, task *persistence.Task) error {
	if !e.takesOverSubtasks(task) {
		return nil
	}
	return e.sourcesTakenOver(task, e.copySubtaskSources(ctx, task), "subtasks")
}

func (e *Executor) copySubtaskSources(ctx context.Context, task *persistence.Task) error {
	if e.calledSources == nil {
		return errors.New("no source repository")
	}
	root, ok := e.resolveStagingRootTask(ctx, task) // a fork uses the files of its origin's children
	if !ok {
		return errors.New("the task this one repeats could not be read")
	}
	rows, err := e.calledSources.SubtaskSources(ctx, root.ID)
	if err == nil && root.ID != task.ID { // a fork may also have subtasks of its own
		var own []persistence.TaintedStepRow
		own, err = e.calledSources.SubtaskSources(ctx, task.ID)
		rows = append(rows, own...)
	}
	if err != nil {
		return err
	}
	return e.inheritRows(ctx, task.ID, rows)
}

// takeOverCalledSources gives a mission's task the outside sources of the task
// it called and of every task below that, before it sees the result (GitHub
// #1308; design 10.20, point 6). The error is non-nil only where the mode of
// the caller's project holds writes: there a result without its sources would
// pass a gate that should hold it.
func (e *Executor) takeOverCalledSources(ctx context.Context, task *persistence.Task, cpc *persistence.CrossProjectCall) error {
	if e.takesOverSubtasks(task) { // the called task is one of them
		return e.takeOverSubtaskSources(ctx, task)
	}
	if task == nil || task.MissionID == nil {
		return nil
	}
	return e.sourcesTakenOver(task, e.copyCalledSources(ctx, task.ID, cpc), "called task")
}

// sourcesTakenOver logs a failed copy, and returns it as an error where the
// project's mode holds writes.
func (e *Executor) sourcesTakenOver(task *persistence.Task, err error, whose string) error {
	if err == nil {
		return nil
	}
	e.logger.Error().Err(err).Str("task_id", task.ID).
		Msgf("taint: the outside sources of the %s could not be taken over", whose)
	if e.calledTaintMode != nil && !e.calledTaintMode(task.ProjectID).Holds() {
		return nil
	}
	return fmt.Errorf("the outside sources of the %s could not be taken over, so the result is not used", whose)
}

func (e *Executor) copyCalledSources(ctx context.Context, taskID string, cpc *persistence.CrossProjectCall) error {
	if e.calledSources == nil {
		return errors.New("no source repository")
	}
	if cpc.CalleeTaskID == nil {
		return fmt.Errorf("call %s does not name its task", cpc.ID)
	}
	rows, err := e.calledSources.SourcesBelow(ctx, *cpc.CalleeTaskID)
	if err != nil {
		return err
	}
	return e.inheritRows(ctx, taskID, rows)
}

// inheritRows stores each record whole, as a row of its own: what a step's
// record dropped stays counted.
func (e *Executor) inheritRows(ctx context.Context, taskID string, rows []persistence.TaintedStepRow) error {
	var sources []persistence.MissionSource
	for _, row := range rows {
		if src, counts := taintlineage.MissionSourceFromRow(row); counts {
			sources = append(sources, src)
		}
	}
	return e.calledSources.InheritSources(ctx, taskID, sources)
}

// enforceMissionLimit parks a mission's task before its next step when the
// mission has used its tokens for today. A limit that cannot be read parks
// too, and so does a missing check: an unattended loop does not spend on a guess.
func (e *Executor) enforceMissionLimit(ctx context.Context, task *persistence.Task, execution *persistence.Execution, stepID string) error {
	if task.MissionID == nil {
		return nil
	}
	err := errors.New("the mission limit is not wired")
	if e.missionLimit != nil {
		err = e.missionLimit.CheckDailyLimit(ctx, *task.MissionID, time.Now().UTC())
	}
	if err == nil {
		return nil
	}
	question, reason := "The mission this task works for has used its tokens for today (UTC). Resume the task tomorrow, or cancel it. Resuming runs it again from its first step.", "mission_daily_limit"
	if !errors.Is(err, persistence.ErrMissionDailyLimit) {
		question, reason = "The mission's token use for today could not be read, so this task was paused. Resume it to try again, or cancel it.", "mission_limit_unavailable"
	}
	e.logger.Warn().Err(err).Str("task_id", task.ID).Str("mission_id", *task.MissionID).Str("step_id", stepID).
		Msg("mission limit: task parked AWAITING_INPUT before its next step")
	return e.parkForLimit(ctx, task, execution, "mission_limit", reason, question)
}
