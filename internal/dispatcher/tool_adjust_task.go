package dispatcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
)

// adjust_task passes a person's change to a task (GitHub #1818;
// chat-tool-use-design.md, change 2027-01-01). The words are the person's typed
// words of this turn, taken by the daemon: the model names the task only, so a
// page, a mail or a tool result it read cannot write a correction.

const adjustTaskName = "adjust_task"

// TaskHints stores the changes. A stored one is read by the task's next step.
type TaskHints interface {
	Store(ctx context.Context, task *persistence.Task, text, by string) (id string, err error)
	// Pending are the task's changes that no step has read yet.
	Pending(ctx context.Context, taskID string) ([]*persistence.ExecutionHint, error)
}

type personTextKey struct{}

func withPersonText(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, personTextKey{}, strings.TrimSpace(text))
}

// personTextFrom is what the person typed in this turn, the messages that
// joined it while it ran included.
func personTextFrom(ctx context.Context) string {
	var parts []string
	if text, _ := ctx.Value(personTextKey{}).(string); text != "" {
		parts = append(parts, text)
	}
	if inbox := steeringFrom(ctx); inbox != nil {
		parts = append(parts, inbox.typedWords()...)
	}
	return strings.Join(parts, "\n")
}

func (te *ToolExecutor) adjustTask(ctx context.Context, argsJSON string, allowedProjects []string) ToolResult {
	refuse := func(why string) ToolResult { return ToolResult{Content: "Nothing was passed on: " + why} }
	var args struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return refuse("invalid arguments: " + err.Error())
	}
	if te.taskHints == nil {
		return refuse("a running task cannot be changed from chat on this deployment. Tell the user that the task's live page in the web UI can do it.")
	}
	if _, err := te.taskProjectAllowed(ctx, args.TaskID, allowedProjects); err != nil {
		return refuse(err.Error())
	}
	text := personTextFrom(ctx)
	switch {
	case text == "":
		return refuse("a change is only what the user types in this chat now, not a forwarded message, a file, a voice message or an e-mail. Ask them to type the change.")
	case len(text) > persistence.MaxHintBytes:
		return refuse(fmt.Sprintf("the user's message has %d bytes and a change may have %d. Ask for a shorter one.", len(text), persistence.MaxHintBytes))
	}
	if _, withheld := report.ScrubLines(text, te.errorScrub); withheld > 0 {
		return refuse("the message looks like it holds a password or a key, and a change is shown to the task's model. Tell the user, and do not repeat the value.")
	}

	task, err := te.taskRepo.Get(ctx, args.TaskID)
	if err != nil || task == nil {
		return refuse("the task could not be read. Tell the user to try again.")
	}
	intro := ""
	if task.Status == persistence.TaskStatusWaitingForChildren {
		children, err := te.openSubTasks(ctx, task.ID, allowedProjects)
		switch {
		case err != nil:
			return refuse("the task waits for its sub-tasks, and they could not be read. Tell the user to try again.")
		case len(children) > 1:
			return refuse("task " + task.ID + " waits for its sub-tasks, and they do the work: " + taskList(children) +
				". Call adjust_task for the one that the change is about; ask the user if that is not clear.")
		case len(children) == 1:
			intro = fmt.Sprintf("Task %s waits for its sub-task %s, which does the work, so the change went there. ", task.ID, children[0].ID)
			task = children[0]
		}
	}

	pending, err := te.taskHints.Pending(ctx, task.ID)
	if err != nil {
		return refuse("the task's changes could not be read. Tell the user to try again.")
	}
	id := ""
	for _, h := range pending {
		if h.Content == text {
			id = h.ID // said twice, or called twice in one turn
		}
	}
	if id == "" {
		by := taskPrincipalFromContext(ctx)
		if by == "" {
			by, _ = originatingChannelFromContext(ctx)
		}
		if id, err = te.taskHints.Store(ctx, task, text, by); err != nil {
			te.logger.Warn().Err(err).Str("task_id", task.ID).Msg("adjust_task: the change could not be stored")
			return refuse("the change could not be stored. Tell the user to try again.")
		}
	}
	return ToolResult{Content: intro + "Task " + task.ID + ". " + te.changeOutcome(ctx, task.ID, id)}
}

// changeOutcome says what happens to a stored change. It reads the task after
// the change was written: a step that began in between has it.
func (te *ToolExecutor) changeOutcome(ctx context.Context, taskID, hintID string) string {
	const noPromise = "Passed on. The next step of the task gets it, if there is one; which one could not be read. Tell the user that, and check later with get_task_status."
	task, err := te.taskRepo.Get(ctx, taskID)
	if err != nil || task == nil {
		return noPromise
	}
	run := te.currentRun(ctx, taskID)
	pending, err := te.taskHints.Pending(ctx, taskID)
	if err != nil {
		return noPromise
	}
	if !hasHint(pending, hintID) {
		return "Passed on: the step that has just started has the change."
	}
	switch {
	case task.Status.IsTerminal():
		return "Kept, but not done: task " + taskID + " has ended, so no step reads the change now. Ask the user whether to run the task again with it. " +
			"If they want that, call retry_task for this task; its first step gets the change. Do not create a new task for it."
	case task.Status != persistence.TaskStatusRunning || run == nil:
		return "Passed on: no step of the task runs now. The first step that runs next gets the change."
	}
	wf := te.runWorkflow(ctx, run)
	if wf == nil {
		return noPromise
	}
	current := wf.Entrypoint
	if run.CurrentStepID != nil && *run.CurrentStepID != "" {
		current = *run.CurrentStepID
	}
	next, mayEnd := wf.NextAgentSteps(current)
	now := fmt.Sprintf("The step that runs now (%s) started without the change and does not see it. ", current)
	switch {
	case len(next) == 0:
		return "Kept, but not done: " + now + "It is the last one. Tell the user that, and ask: let it finish, and then run the task again with the change? " +
			"If they say yes, call retry_task when the task has ended; the new run gets the change. Do not cancel it and do not create a new task."
	case mayEnd:
		return "Passed on. " + now + "If the task goes on to " + strings.Join(next, " or ") + ", that step gets it; the task may also end before. " +
			"Tell the user both. If it ends without it, get_task_status says so."
	}
	return "Passed on. " + now + "The next step (" + strings.Join(next, " or ") + ") gets it."
}

// withUnreadChange adds UnreadChange to the status of an ended task.
func (te *ToolExecutor) withUnreadChange(ctx context.Context, result ToolResult, argsJSON string, allowedProjects []string) ToolResult {
	var args struct {
		TaskID string `json:"task_id"`
	}
	if te.taskHints == nil || te.taskRepo == nil || json.Unmarshal([]byte(argsJSON), &args) != nil || args.TaskID == "" {
		return result
	}
	task, err := te.taskRepo.Get(ctx, args.TaskID)
	if err != nil || task == nil || !projectAllowed(task.ProjectID, allowedProjects) {
		return result
	}
	result.Content += te.unreadChange(ctx, task)
	return result
}

// unreadChange says that an ended task holds a change no step read, so that it
// is not lost in silence; "" otherwise.
func (te *ToolExecutor) unreadChange(ctx context.Context, task *persistence.Task) string {
	if te.taskHints == nil || !task.Status.IsTerminal() {
		return ""
	}
	if pending, err := te.taskHints.Pending(ctx, task.ID); err != nil || len(pending) == 0 {
		return ""
	}
	return "\nA change that was sent to this task was not read by any step, so the result does not have it. " +
		"Tell the user, and ask whether to run the task again with it (retry_task).\n"
}

// UnreadChange is the same for a channel that tells the model how a task ended.
func (a *Agent) UnreadChange(ctx context.Context, task *persistence.Task) string {
	if a == nil || a.toolExecutor == nil || task == nil {
		return ""
	}
	return a.toolExecutor.unreadChange(ctx, task)
}

func (te *ToolExecutor) openSubTasks(ctx context.Context, taskID string, allowedProjects []string) ([]*persistence.Task, error) {
	all, err := te.taskRepo.GetChildren(ctx, taskID)
	if err != nil {
		return nil, err
	}
	var open []*persistence.Task
	for _, c := range all {
		if !c.Status.IsTerminal() && projectAllowed(c.ProjectID, allowedProjects) {
			open = append(open, c)
		}
	}
	return open, nil
}

func (te *ToolExecutor) currentRun(ctx context.Context, taskID string) *persistence.Execution {
	if te.execRepo == nil {
		return nil
	}
	run, err := te.execRepo.GetByTaskID(ctx, taskID)
	if err != nil {
		return nil
	}
	return run
}

// runWorkflow is the workflow as it was when the run began; nil when not known.
func (te *ToolExecutor) runWorkflow(ctx context.Context, run *persistence.Execution) *registry.Workflow {
	raw := run.WorkflowSnapshot
	if len(raw) == 0 {
		raw, _ = te.execRepo.GetWorkflowSnapshot(ctx, run.ID)
	}
	wf := &registry.Workflow{}
	if json.Unmarshal(raw, wf) != nil || len(wf.Steps) == 0 {
		return nil
	}
	return wf
}

func hasHint(hints []*persistence.ExecutionHint, id string) bool {
	for _, h := range hints {
		if h.ID == id {
			return true
		}
	}
	return false
}

func taskList(tasks []*persistence.Task) string {
	parts := make([]string, 0, len(tasks))
	for _, t := range tasks {
		name := t.ID
		if t.WorkflowID != nil && *t.WorkflowID != "" {
			name += " (" + *t.WorkflowID + ")"
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, ", ")
}
