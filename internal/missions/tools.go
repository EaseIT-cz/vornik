package missions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/actor"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/taskcreate"
)

const (
	toolCreateTask = "create_task"
	toolCancelTask = "cancel_task"
	toolWait       = "mission_wait"
	toolAsk        = "mission_ask"
	toolHistory    = "mission_history"
	toolIssues     = "mission_issues"
)

// ToolReport is the tool that tells the operator something without waiting.
const ToolReport = "report_to_operator"

// allowedTools are the dispatcher's tools a mission's turn may use: they only
// read, and only its own project. Everything that changes something outside
// goes through a task, with that task's approvals (design 10.6).
var allowedTools = map[string]bool{
	"list_tasks": true, "get_task_status": true, "list_executions": true,
	"list_artifacts": true, "read_artifact": true, "memory_search": true,
}

func (t *turn) allow(tool string) bool {
	if strings.HasPrefix(tool, "mcp__") {
		return t.s.ReadOnlyTool(t.m.ProjectID, tool)
	}
	return allowedTools[tool]
}

func ownTool(name, description, schema string) chat.Tool {
	return chat.Tool{Type: "function", Function: chat.ToolFunction{Name: name, Description: description, Parameters: json.RawMessage(schema)}}
}

// ownTools are the turn's own tools in every project.
var ownTools = []chat.Tool{
	ownTool(toolCreateTask, "Start a task in this project. A worker runs it; its end wakes this mission with the outcome. The prompt is all the worker knows: make it complete.",
		`{"type":"object","properties":{
			"type":{"type":"string","description":"A short name for the kind of work, for example research, draft-post, contact-list, document-update"},
			"prompt":{"type":"string","description":"The complete instruction for the worker"},
			"workflow_id":{"type":"string","description":"A workflow of this project; omit for its default"},
			"issue":{"type":"integer","description":"Only where the operator allowed it: the number of the open, unassigned issue the task works on. The worker gets the issue's title and text, and the workflow opens a draft change request with the result"},
			"draft":{"type":"integer","description":"Only where the operator allowed it: the number of a draft that a task of this mission opened. The worker gets its open review comments and failed checks, and the workflow adds the result to the same draft with one comment. Not together with issue"}
		},"required":["type","prompt"]}`),
	ownTool(toolCancelTask, "Cancel a task of this mission.",
		`{"type":"object","properties":{"task_id":{"type":"string"}},"required":["task_id"]}`),
	ownTool(toolWait, "End this turn and sleep. An event (a task ends, the operator writes) still wakes the mission earlier.",
		`{"type":"object","properties":{
			"until":{"type":"string","description":"When to wake, RFC 3339 in UTC, for example 2027-01-15T08:00:00Z; at least 5 minutes from now"},
			"reason":{"type":"string","description":"What you wait for"}
		},"required":["until","reason"]}`),
	ownTool(toolAsk, "Ask the operator a question and end this turn. The mission does nothing until the answer, even when tasks end meanwhile: ask only when you cannot go on without it.",
		`{"type":"object","properties":{
			"question":{"type":"string","description":"One or two sentences, at most 400 characters: what you need the operator to do or decide, and only what they need to know for that. Start with it. They did not follow your work: name an issue by number and title, and leave out task ids, what you tried, tests that ran and review notes"},
			"answers":{"type":"array","items":{"type":"string"},"maxItems":4,"description":"The answers they can give, each short, at most 100 characters, with what you then do, for example: Installed: I start issue 12 again"},
			"details":{"type":"string","description":"Only what changes the decision, in a few sentences: why you ask, an exact command or error text. Never the log of a job: its outcome stands in the conversation already"}
		},"required":["question","answers"]}`),
	ownTool(ToolReport, "Tell the operator something that needs no answer, and go on. It does not end the turn, and nobody replies to it. For news they want to know, not for progress; never the same thing twice.",
		`{"type":"object","properties":{
			"text":{"type":"string","description":"What happened, the news first, with its date and its source; at most 1,500 characters. They did not follow your work"}
		},"required":["text"]}`),
	ownTool(toolHistory, "Read earlier messages of this mission as they were written, the oldest first. Use it when the summary leaves out what you need.",
		`{"type":"object","properties":{
			"query":{"type":"string","description":"Only messages with this text; upper and lower case are alike"},
			"from":{"type":"integer","description":"Only messages from this number on"}
		}}`),
}

var issuesTool = ownTool(toolIssues, "List the open issues this mission may take with create_task, the oldest first, with title, labels and age. It leaves out issues that are assigned or that an earlier task worked on, and says how many.",
	`{"type":"object","properties":{
		"page":{"type":"integer","description":"The page a former answer named; omit to start with the oldest issue"},
		"label":{"type":"string","description":"Only issues with this label, for example bug"},
		"without_labels":{"type":"array","items":{"type":"string"},"description":"Leave out issues with any of these labels, for example parked"}
	}}`)

// runTool runs one of the turn's own tools and returns what the model reads.
func (t *turn) runTool(ctx context.Context, call chat.ToolCall) string {
	var a struct {
		Type       string   `json:"type"`
		Prompt     string   `json:"prompt"`
		WorkflowID string   `json:"workflow_id"`
		TaskID     string   `json:"task_id"`
		Until      string   `json:"until"`
		Query      string   `json:"query"`
		From       int64    `json:"from"`
		Issue      int      `json:"issue"`
		Draft      int      `json:"draft"`
		Page       int      `json:"page"`
		Label      string   `json:"label"`
		Without    []string `json:"without_labels"`
		Text       string   `json:"text"`
	}
	if call.Function.Name == toolCreateTask {
		t.creates++ // counted even when refused: recovery counts the stored calls
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &a); err != nil {
		return "Not done: the arguments are not valid JSON: " + err.Error()
	}
	switch call.Function.Name {
	case toolCreateTask:
		return t.createTask(ctx, a.Type, a.Prompt, a.WorkflowID, a.Issue, a.Draft)
	case toolCancelTask:
		return t.cancelTask(ctx, a.TaskID)
	case toolWait:
		until, err := time.Parse(time.RFC3339, a.Until)
		if err != nil {
			return "Not done: until has to be a time like 2027-01-15T08:00:00Z"
		}
		until = until.UTC()
		if first := t.s.Now().Add(minSelfWake); until.Before(first) {
			until = first
		}
		// The call ends the turn, so a slip in the date is never read back: a
		// weekly mission once chose a day a year too late (GitHub #1361).
		if now := t.s.Now(); until.Sub(now) > longWait+time.Hour && !until.Equal(t.askedBack) {
			t.askedBack = until
			return fmt.Sprintf("Not done yet: %s is %d days from now. If you mean that, call %s with the same time again; if not, with the right one.",
				until.Format(dayAndTime), int(until.Sub(now).Hours()/24+0.5), toolWait)
		}
		t.wakeAt, t.isLate = &until, true
		return "The mission sleeps until " + until.Format(dayAndTime) + " or an earlier event."
	case toolHistory:
		return t.history(ctx, a.Query, a.From)
	case toolIssues:
		return t.listIssues(ctx, a.Page, labelPick{with: a.Label, without: a.Without})
	case ToolReport:
		if t.overLimit { // else the question arrives as a report (GitHub #720)
			return "Not done: the day's questions are used up, and a report does not take the place of one."
		}
		return t.report(ctx, a.Text)
	default: // mission_ask
		question := askedText(call.Function.Arguments)
		if question == "" {
			return "Not done: the question is empty"
		}
		if why := t.refuseQuestion(ctx, question); why != "" {
			return "Not done: " + why
		}
		t.question, t.isLate = question, true
		return askPassedOn
	}
}

// askedText is a question as the operator reads it: what is needed, the answers
// they can give, then the reasons (GitHub #1323). "" when nothing is asked.
func askedText(arguments string) string {
	var a struct {
		Question string   `json:"question"`
		Answers  []string `json:"answers"`
		Details  string   `json:"details"`
	}
	if json.Unmarshal([]byte(arguments), &a) != nil || strings.TrimSpace(a.Question) == "" {
		return ""
	}
	text := strings.TrimSpace(a.Question)
	var answers string
	for _, s := range a.Answers {
		if s = strings.TrimSpace(s); s != "" {
			answers += "\n- " + s
		}
	}
	if answers != "" {
		text += answersMark + answers
	}
	if s := strings.TrimSpace(a.Details); s != "" {
		text += moreMark + s
	}
	return text
}

const (
	answersMark = "\n\nYou can answer:"
	moreMark    = "\n\nMore: "
)

// Question is a question in its parts: the need, the answers the mission
// offers, and its reasons.
type Question struct {
	Words, More string
	Answers     []string
}

// QuestionOf reads back what askedText wrote. A text of another form, such as
// the daemon's own questions, is all words.
func QuestionOf(text string) (q Question) {
	text, q.More, _ = strings.Cut(text, moreMark)
	words, answers, _ := strings.Cut(text, answersMark+"\n- ")
	q.Words = strings.TrimSpace(words)
	if answers != "" {
		q.Answers = strings.Split(answers, "\n- ")
	}
	return q
}

// SplitCalls reads a stored answer's tool calls for a person: the question it
// asked, "" for none, and the names of the other tools.
func SplitCalls(toolCalls string) (asked string, others []string) {
	var calls []chat.ToolCall
	if toolCalls == "" || json.Unmarshal([]byte(toolCalls), &calls) != nil {
		return "", nil
	}
	for _, c := range calls {
		if c.Function.Name == toolAsk {
			asked = askedText(c.Function.Arguments)
			continue
		}
		others = append(others, c.Function.Name)
	}
	return asked, others
}

// taskKey names a creation by the stored answer that asked for it and the
// call's place in it. A retry after a restart finds the task by it.
func (t *turn) taskKey() string {
	return fmt.Sprintf("mission:%s:m%d:%d", t.m.ID, t.answerSeq, t.creates)
}

func (t *turn) createTask(ctx context.Context, taskType, prompt, workflowID string, issue, draft int) string {
	if strings.TrimSpace(prompt) == "" || strings.TrimSpace(taskType) == "" {
		return "Not done: type and prompt are required"
	}
	project := t.s.Project(t.m.ProjectID)
	if project == nil {
		return "Not done: the project is no longer active"
	}
	if workflowID == "" {
		workflowID = project.DefaultWorkflowID
	}
	if allowed := project.Missions.Workflows; len(allowed) > 0 && !slices.Contains(allowed, workflowID) {
		return "Not done: missions of this project may start only these workflows: " + strings.Join(allowed, ", ")
	}
	recent, err := t.s.Tasks.List(ctx, persistence.TaskFilter{ProjectID: &t.m.ProjectID, PageSize: 50})
	if err != nil {
		return "Not done: the project's recent tasks could not be read"
	}
	if reason, open := t.s.CircuitOpen(project, recent, t.s.Now()); open {
		return "Not done: autonomous tasks are stopped in this project: " + reason
	}
	params := taskcreate.Params{
		ProjectID: t.m.ProjectID, TaskType: t.s.clean(taskType), Prompt: t.s.clean(prompt), WorkflowID: workflowID,
		CreationSource: persistence.TaskCreationSourceAutonomous, GoalOrigin: persistence.TaskGoalOriginMission,
		Actor: actor.Mission, IdempotencyKey: t.taskKey(),
		MissionID: t.m.ID, MissionTurn: t.m.TurnNo, MissionOpenLimit: project.Missions.MaxOpenTasks, AwaitApproval: project.Autonomy.RequireApproval,
	}
	if issue != 0 && draft != 0 {
		return "Not done: a task works on an issue or on a draft, not on both"
	}
	if issue != 0 {
		if err := t.addIssue(ctx, project, workflowID, issue, &params); err != nil {
			return "Not done: " + err.Error()
		}
	}
	note := ""
	if draft != 0 {
		if note, err = t.addDraft(ctx, project, workflowID, draft, &params); err != nil {
			return "Not done: " + err.Error()
		}
	}
	if t.s.beforeCreate != nil {
		t.s.beforeCreate()
	}
	task, err := t.s.CreateTask(ctx, params)
	if t.s.afterCreate != nil {
		t.s.afterCreate()
	}
	if err != nil {
		if refused := taskcreate.AsError(err); refused != nil {
			return "Not done: " + refused.Message
		}
		return "Not done: " + err.Error()
	}
	t.active = true
	return createdText(task) + note
}

func createdText(task *persistence.Task) string {
	text := fmt.Sprintf("Task %s was created.", task.ID)
	if task.Status == persistence.TaskStatusAwaitingApproval {
		return text + " It starts after the operator approves it."
	}
	return text + " Its end wakes this mission."
}

// recoverCreate is the result of a create_task call that was interrupted. The
// old turn is fenced, so a task that does not exist now never will.
func (t *turn) recoverCreate(ctx context.Context) (string, error) {
	task, err := t.s.Tasks.GetByIdempotencyKey(ctx, t.m.ProjectID, t.taskKey())
	if errors.Is(err, persistence.ErrNotFound) || (err == nil && task == nil) {
		return "Not done: the turn was interrupted before the task was created. Create it again if it is still needed.", nil
	}
	if err != nil {
		return "", err
	}
	t.active = true
	return createdText(task), nil
}

func (t *turn) cancelTask(ctx context.Context, id string) string {
	task, err := t.s.Tasks.Get(ctx, id)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return "Not done: the task could not be read"
	}
	if task == nil || task.MissionID == nil || *task.MissionID != t.m.ID {
		return "Not done: this mission has no task " + id
	}
	// The cancel itself is not a write on the mission: ask the fence first.
	if err := t.s.Missions.RenewLease(ctx, t.m.ID, t.m.TurnNo, t.s.Now().Add(leaseFor)); err != nil {
		return "Not done: " + err.Error()
	}
	from := persistence.ClientCancellableTaskStatuses()
	out, err := taskcancel.Cancel(ctx, t.s.Tasks, t.s.Teardown, id, from)
	switch {
	case err != nil:
		return "Not done: the task could not be cancelled"
	case !out.Transitioned:
		return "Not done: " + taskcancel.RefusalReason(task.Status, from)
	}
	return "Task " + id + " was cancelled."
}
