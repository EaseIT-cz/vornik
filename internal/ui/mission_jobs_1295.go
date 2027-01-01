package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// The jobs on the mission page (GitHub #1295, missions design 10.18): what each
// one does, what it waits for, and the operator's word on it. A job is a task of
// the mission. Its text was written by a model and is shown as text.

const (
	missionResultLong = 4_000
	missionAskShown   = 240
)

type missionJob struct {
	ID, Title, State string
	Status           persistence.TaskStatus
	Since            time.Time
	Steps            []missionStep
	Cost, Notional   float64 // Notional: the part on self-hosted models, which nobody bills
	Result, Draft    string
	Kept             string // what it left and did not publish (GitHub #1359)
	DraftName        string // "pull request #7"
	Bad              bool   // it ended without its work done
	Kind             string // an ended job's filter: draft, failed or other
	Ask              string // what a held job wants, in short
	Word             string // the "to" value of a word to it, "" when it takes none
	Who              string // which model worked and which checked (GitHub #1306)
}

// missionFilter is one choice above the finished jobs. An empty Kind is all.
type missionFilter struct {
	Kind, Label string
	N           int
}

// missionFilters counts the finished jobs by kind and leaves out what has none.
func missionFilters(done []missionJob) []missionFilter {
	n := map[string]int{"": len(done)}
	for _, job := range done {
		n[job.Kind]++
	}
	var out []missionFilter
	for _, f := range []missionFilter{{Label: "All"}, {Kind: "draft", Label: "Drafts"}, {Kind: "failed", Label: "Failed"}, {Kind: "other", Label: "Other"}} {
		if f.N = n[f.Kind]; f.N > 0 {
			out = append(out, f)
		}
	}
	return out
}

type missionStep struct {
	Name      string
	Done, Now bool
}

// Where a job stands on the line.
var (
	missionNextStatuses = []persistence.TaskStatus{persistence.TaskStatusQueued, persistence.TaskStatusPending}
	missionHeldStatuses = []persistence.TaskStatus{persistence.TaskStatusAwaitingInput, persistence.TaskStatusAwaitingApproval}
	missionJobStates    = map[persistence.TaskStatus]string{
		persistence.TaskStatusLeased: "starting", persistence.TaskStatusRunning: "", persistence.TaskStatusPaused: "paused",
		persistence.TaskStatusWaitingForChildren: "waits for jobs it started", persistence.TaskStatusAwaitingExternal: "waits for an answer from outside",
		persistence.TaskStatusCompleted: "Done", persistence.TaskStatusClosed: "Done", persistence.TaskStatusFailed: "Failed", persistence.TaskStatusCancelled: "Stopped",
	}
)

// wordTo says how a word reaches a job. A running job reads a hint before its
// next step; a held one starts again with the instruction. An ended job takes
// none: a word would start it anew.
func wordTo(t *persistence.Task) string {
	switch {
	case t.Status == persistence.TaskStatusAwaitingInput:
		return "restart:" + t.ID
	case slices.Contains(persistence.CancellableTaskStatuses(), t.Status):
		return "hint:" + t.ID
	}
	return ""
}

// missionJobs sorts the mission's jobs into the four stages.
func (s *Server) missionJobs(ctx context.Context, d *missions.Detail, usage []persistence.MissionUsage, data *MissionData) error {
	if s.taskRepo == nil || s.execRepo == nil {
		return nil
	}
	ended, err := s.taskRepo.List(ctx, persistence.TaskFilter{MissionID: &d.Mission.ID, PageSize: missionDoneShown + 1, Statuses: []persistence.TaskStatus{
		persistence.TaskStatusCompleted, persistence.TaskStatusClosed, persistence.TaskStatusFailed, persistence.TaskStatusCancelled}})
	if err != nil {
		return err
	}
	if data.DoneMore = len(ended) > missionDoneShown; data.DoneMore {
		ended = ended[:missionDoneShown]
	}
	var ids []string
	for _, t := range slices.Concat(d.OpenTasks, ended) {
		ids = append(ids, t.ID)
	}
	runs, err := s.execRepo.GetByTaskIDs(ctx, ids)
	if err != nil {
		return err
	}
	cost := map[string]persistence.MissionUsage{}
	for _, u := range usage {
		cost[u.TaskID] = u
	}
	for _, t := range slices.Concat(d.OpenTasks, ended) {
		job := missionJobOf(d.Mission.ProjectID, t, runs[t.ID])
		job.Cost, job.Notional = cost[t.ID].BilledUSD+cost[t.ID].NotionalUSD, cost[t.ID].NotionalUSD
		switch {
		case slices.Contains(missionNextStatuses, t.Status):
			data.Next = append(data.Next, job)
		case slices.Contains(missionHeldStatuses, t.Status):
			job.Ask = s.heldAsk(ctx, t, runs[t.ID])
			data.Held = append(data.Held, job)
		case job.Word != "":
			data.Working = append(data.Working, job)
		default:
			switch {
			case job.Draft != "":
				job.Kind = "draft"
			case t.Status == persistence.TaskStatusFailed:
				job.Kind = "failed"
			default:
				job.Kind = "other"
			}
			data.Done = append(data.Done, job)
		}
	}
	data.Filters = missionFilters(data.Done)
	return nil
}

// missionJobOf shows one job. home is the mission's project: a job that a job
// called elsewhere says where it runs (GitHub #1308).
func missionJobOf(home string, t *persistence.Task, run *persistence.Execution) missionJob {
	job := missionJob{ID: t.ID, Title: cutText(taskSummary(t.Payload), missionAskShown), Status: t.Status, State: missionJobStates[t.Status], Since: t.CreatedAt, Word: wordTo(t),
		Bad: t.Status == persistence.TaskStatusFailed || t.Status == persistence.TaskStatusCancelled}
	if job.Title == "" {
		job.Title = "Job " + shortID(t.ID)
	}
	if t.ProjectID != home {
		job.Title += " (in project " + t.ProjectID + ")"
	}
	if run == nil {
		return job
	}
	if run.StartedAt != nil {
		job.Since = *run.StartedAt
	}
	if job.Word != "" {
		job.Steps = missionSteps(run)
		return job
	}
	job.Since = t.UpdatedAt
	if run.CompletedAt != nil {
		job.Since = *run.CompletedAt
	}
	job.Result = cutText(missionResult(t, run), missionResultLong)
	job.Kept = registry.UnpublishedNote(t, run)
	draft, could := registry.OpenedDraft(run)
	switch job.Draft = draft; {
	case draft != "":
		job.DraftName = "pull request"
		if n := path.Base(draft); strings.Trim(n, "0123456789") == "" {
			job.DraftName += " #" + n
		}
		job.State = "Opened " + job.DraftName
		if to, _ := registry.DraftOf(run); to.Updated { // GitHub #1344
			job.State = "Added to " + job.DraftName
		}
	case job.Kept != "":
		job.State = "Done, work not published"
	case could && t.Status == persistence.TaskStatusCompleted:
		job.State = "Done, nothing opened"
	}
	return job
}

// missionSteps is the run's way when every step succeeds. A step off that way
// (a repair, a retry) is added where the run is now.
func missionSteps(run *persistence.Execution) (steps []missionStep) {
	now := ""
	if run.CurrentStepID != nil {
		now = *run.CurrentStepID
	}
	var chain []string
	var wf registry.Workflow
	if json.Unmarshal(run.WorkflowSnapshot, &wf) == nil {
		chain = api.SuccessChain(&wf)
	}
	if now != "" && !slices.Contains(chain, now) {
		chain = append(chain, now)
	}
	at := slices.Index(chain, now)
	for i, id := range chain {
		steps = append(steps, missionStep{Name: strings.NewReplacer("_", " ", "-", " ").Replace(id), Now: id == now,
			Done: id != now && (i < at || slices.Contains(run.CompletedSteps, id))})
	}
	return steps
}

// heldAsk is one line on what a job waits for.
func (s *Server) heldAsk(ctx context.Context, t *persistence.Task, run *persistence.Execution) string {
	if t.Status == persistence.TaskStatusAwaitingApproval {
		return "It may start only when you allow it."
	}
	const waits = "It waits for an answer."
	if s.taskMessageRepo == nil {
		return waits
	}
	cp, err := s.taskMessageRepo.GetOpenCheckpoint(ctx, t.ID)
	if err != nil || cp == nil {
		return waits
	}
	if api.IsTaintReviewCheckpoint(cp.Metadata) {
		if c := executor.HeldChangeOf(run); c != nil && len(c.Files) > 0 {
			if job, _ := executor.MissionJob(t); job != nil && job.IsRound() {
				return "It wants to add " + countOf(len(c.Files)+c.MoreFiles, "changed file") + " to its draft."
			}
			return "It wants to open a draft with " + countOf(len(c.Files)+c.MoreFiles, "changed file") + "."
		}
		return "It wants to publish work that follows text from outside."
	}
	if v := parseCheckpointView(cp.Metadata); v != nil && v.Question != "" {
		return cutText(v.Question, missionAskShown)
	}
	return cutText(cp.Content, missionAskShown)
}

func countOf(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// missionDecision is one held job, opened.
type missionDecision struct {
	Base, JobBase, TaskHref string
	Job                     missionJob
	Heading, Question       string
	CheckpointID            string
	Approval                bool // the job has not started; it waits to be allowed
	Publishes               bool // the answer lets the held change out
	Options                 []missionOption
	FreeText, AskBudget     bool
	Read                    []string // what the job has read, a source a line
	ReadNote                string
	Judge                   *persistence.WriteDecision
	NoCopy                  bool // it holds a change, and no copy of it was stored
	Change                  *missionChange
	About                   string // starts a message to the mission about the job
}

type missionOption struct{ ID, Label, Style string }

type missionChange struct {
	*executor.HeldChange
	Shown []missionFile
}

type missionFile struct {
	executor.HeldFile
	Lines []missionLine
}

type missionLine struct{ Class, Text string }

// missionJobTask loads a job, only as a job of this mission. It may run in
// another project that a job of the mission called: whoever may open this page
// may open every project (MissionAccess).
func (s *Server) missionJobTask(ctx context.Context, projectID, id, taskID string) (*persistence.Task, error) {
	if _, err := s.missions.Show(ctx, projectID, id); err != nil {
		return nil, err
	}
	if s.taskRepo == nil {
		return nil, persistence.ErrNotFound
	}
	t, err := s.taskRepo.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if t == nil || t.MissionID == nil || *t.MissionID != id {
		return nil, persistence.ErrNotFound
	}
	return t, nil
}

func (s *Server) missionJobFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, persistence.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	s.missionFailed(w, err)
}

// missionJobPart serves a panel of the page: decide or watch.
func (s *Server) missionJobPart(w http.ResponseWriter, r *http.Request, projectID, id, taskID, part string) {
	if part != "decide" && part != "watch" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("HX-Request") == "" && r.Header.Get("Sec-Fetch-Dest") == "document" {
		http.Redirect(w, r, missionHref(projectID, id)+"?"+part+"="+url.QueryEscape(taskID), http.StatusSeeOther)
		return
	}
	t, err := s.missionJobTask(r.Context(), projectID, id, taskID)
	if err != nil {
		s.missionJobFailed(w, r, err)
		return
	}
	if part == "watch" {
		s.render(w, "missionWatch", s.watchOf(r.Context(), projectID, t))
		return
	}
	d, err := s.decisionOf(r.Context(), projectID, id, t)
	if err != nil {
		s.missionFailed(w, err)
		return
	}
	s.render(w, "missionDecide", d)
}

func (s *Server) runOf(ctx context.Context, t *persistence.Task) (*persistence.Execution, error) {
	if s.execRepo == nil {
		return nil, nil
	}
	runs, err := s.execRepo.GetByTaskIDs(ctx, []string{t.ID})
	return runs[t.ID], err
}

func (s *Server) watchOf(ctx context.Context, home string, t *persistence.Task) *missionJob {
	run, err := s.runOf(ctx, t)
	if err != nil { // only the steps are missing then
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("ui: a job's run could not be read")
	}
	job := missionJobOf(home, t, run)
	job.Who = s.whoWorked(ctx, t, run)
	return &job
}

// whoWorked names the models of an opened job.
func (s *Server) whoWorked(ctx context.Context, t *persistence.Task, run *persistence.Execution) string {
	if s.llmUsageRepo == nil {
		return ""
	}
	var wf *registry.Workflow
	if run != nil && json.Unmarshal(run.WorkflowSnapshot, &wf) != nil {
		wf = nil // then every step counts as work
	}
	who, err := executor.WhoWorked(ctx, s.llmUsageRepo, t.ID, wf)
	if err != nil {
		s.logger.Warn().Err(err).Str("task_id", t.ID).Msg("ui: a job's models could not be read")
	}
	return who
}

func (s *Server) decisionOf(ctx context.Context, projectID, id string, t *persistence.Task) (*missionDecision, error) {
	run, err := s.runOf(ctx, t)
	if err != nil {
		return nil, err
	}
	base := missionHref(projectID, id)
	d := &missionDecision{Base: base, JobBase: base + "/jobs/" + url.PathEscape(t.ID), TaskHref: "/ui/tasks/" + url.PathEscape(t.ID), Job: missionJobOf(projectID, t, run),
		About: "About the job “" + taskSummary(t.Payload) + "” (" + t.ID + "): "}
	d.Job.Who = s.whoWorked(ctx, t, run)
	if t.Status == persistence.TaskStatusAwaitingApproval {
		d.Approval, d.Heading, d.Question = true, "Let this job start?", "The project asks you before a mission's job starts."
		return d, nil
	}
	if t.Status != persistence.TaskStatusAwaitingInput || s.taskMessageRepo == nil {
		d.Heading = "This job no longer waits for you"
		return d, nil
	}
	cp, err := s.taskMessageRepo.GetOpenCheckpoint(ctx, t.ID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return nil, err
	}
	if cp == nil {
		d.Heading = "This job no longer waits for you"
		return d, nil
	}
	d.CheckpointID, d.Heading, d.Question = cp.ID, "This job asks you", cp.Content
	v := parseCheckpointView(cp.Metadata)
	if v != nil && v.Question != "" {
		d.Question = v.Question
	}
	if api.IsTaintReviewCheckpoint(cp.Metadata) {
		return d, s.reviewOf(ctx, d, t, run, cp.Metadata, v)
	}
	d.FreeText = !api.IsBudgetCheckpoint(cp.Metadata)
	if v != nil {
		if v.TaskForHuman != "" {
			d.Question = strings.TrimSpace(d.Question + "\n\n" + v.TaskForHuman)
		}
		if v.Draft != "" {
			d.Question = strings.TrimSpace(d.Question + "\n\n" + cutText(v.Draft, missionTextShown))
		}
		for i, o := range v.Options {
			style := "v-btn--secondary"
			if i == 0 {
				style = "v-btn--primary"
			}
			d.AskBudget = d.AskBudget || (o.ID == "increase" && !d.FreeText)
			d.Options = append(d.Options, missionOption{o.ID, o.Label, style})
		}
	}
	return d, nil
}

// reviewOf fills in the review of a change that follows text from outside.
func (s *Server) reviewOf(ctx context.Context, d *missionDecision, t *persistence.Task, run *persistence.Execution, meta []byte, v *CheckpointView) error {
	var raw struct {
		Decision struct {
			Surface string `json:"write_surface"`
			Count   int    `json:"source_count"`
			Shown   int    `json:"shown_count"`
			Unknown bool   `json:"lineage_unavailable"`
			Sources []struct {
				Tool string `json:"tool"`
				Ref  string `json:"ref"`
			} `json:"sources"`
		} `json:"decision"`
	}
	_ = json.Unmarshal(meta, &raw) // IsTaintReviewCheckpoint read it already
	d.Publishes, d.Heading = true, "Let this change out?"
	allow := "Let it out"
	if raw.Decision.Surface == "forge" {
		d.Heading, allow = "Open this draft pull request?", "Open the draft"
	}
	d.Options = []missionOption{{"allow", allow, "v-btn--primary"}, {"cancel", "Block it", "ml-no"}}
	if v != nil {
		for _, line := range strings.Split(v.Draft, "\n") {
			if strings.TrimSpace(line) != "" {
				d.Read = append(d.Read, line)
			}
		}
	}
	if len(d.Read) == 0 {
		for _, src := range raw.Decision.Sources {
			d.Read = append(d.Read, strings.TrimSuffix(src.Tool+": "+src.Ref, ": "))
		}
	}
	switch {
	case raw.Decision.Unknown:
		d.Read, d.ReadNote = nil, "What it has read could not be read from the record. Take it as unknown, not as nothing."
	case raw.Decision.Shown < raw.Decision.Count:
		d.ReadNote = fmt.Sprintf("Showing %d of %d.", raw.Decision.Shown, raw.Decision.Count)
	}
	if s.writeDecisions != nil {
		rows, err := s.writeDecisions.ForTask(ctx, t.ID) // oldest first
		if err != nil {
			return err
		}
		if len(rows) > 0 && rows[len(rows)-1].Answer != "allow" {
			d.Judge = &rows[len(rows)-1]
		}
	}
	change := executor.HeldChangeOf(run)
	if change == nil {
		d.NoCopy = true
		return nil
	}
	d.Change = &missionChange{HeldChange: change}
	for _, f := range change.Files {
		d.Change.Shown = append(d.Change.Shown, missionFile{HeldFile: f, Lines: diffLines(f.Text)})
	}
	return nil
}

func diffLines(text string) (out []missionLine) {
	if text == "" {
		return nil
	}
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		class := ""
		switch {
		case strings.HasPrefix(l, "+"):
			class = "ml-add"
		case strings.HasPrefix(l, "-"):
			class = "ml-del"
		case strings.HasPrefix(l, "@@"):
			class = "ml-at"
		}
		out = append(out, missionLine{class, l})
	}
	return out
}

// jobNotices says what an action on a job did. The codes are the task page's.
var jobNotices = map[string]struct {
	Text string
	Bad  bool
}{
	"answer-sent":                {Text: "Done. The job goes on."},
	"task-cancelled":             {Text: "Blocked. The job is stopped, and nothing left."},
	"task-aborted":               {Text: "The job is stopped. Nothing runs again."},
	"budget-raised":              {Text: "The job has more money and goes on."},
	"approved":                   {Text: "The job may start."},
	"rejected":                   {Text: "The job will not start."},
	"job-stopped":                {Text: "The job is stopped."},
	"job-hint":                   {Text: "Sent. The job reads it before its next step. If it is in its last step, it does not read it."},
	"directive-requeued":         {Text: "Sent. The job starts again with your instruction."},
	"job-not-stopped":            {Text: "The job was not stopped: it has ended already.", Bad: true},
	"directive-recorded":         {Text: "Your words are stored, but the job did not start again. Look at the job.", Bad: true},
	"checkpoint-stale":           {Text: "Not done: the job no longer waits for this answer.", Bad: true},
	"checkpoint-resolved":        {Text: "Not done: this question was answered already, or the job asks something else now.", Bad: true},
	"empty-answer":               {Text: "Not done: choose or write an answer.", Bad: true},
	"taint-admin-required":       {Text: "Not done: only an administrator who is signed in may let this out.", Bad: true},
	"budget-admin-required":      {Text: "Not done: only an administrator who is signed in may give a job more money.", Bad: true},
	"budget-value-required":      {Text: "Not done: write the new limit in dollars.", Bad: true},
	"budget-clamped-no-increase": {Text: "Not done: the project allows a job no more money than it has.", Bad: true},
}

// missionJobAct does one action on a job with the task page's own functions.
func (s *Server) missionJobAct(w http.ResponseWriter, r *http.Request, projectID, id, taskID, action string) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if !slices.Contains([]string{"answer", "approve", "reject", "stop"}, action) {
		http.NotFound(w, r)
		return
	}
	t, err := s.missionJobTask(ctx, projectID, id, taskID)
	if err != nil {
		s.missionJobFailed(w, r, err)
		return
	}
	if s.taskMessageRepo == nil && action != "stop" {
		http.Error(w, "task messages are not available", http.StatusServiceUnavailable)
		return
	}
	notice := ""
	switch action {
	case "answer":
		notice = s.uiAnswerCheckpoint(ctx, t, r)
	case "approve":
		notice = s.uiApproveTask(ctx, t)
	case "reject":
		notice = s.uiRejectTask(ctx, t)
	case "stop":
		notice = "job-not-stopped"
		if s.cancelOne(ctx, r, t.ID) {
			notice = "job-stopped"
		}
	}
	http.Redirect(w, r, missionHref(projectID, id)+"?done="+url.QueryEscape(notice), http.StatusSeeOther)
}

// missionWord sends the operator's words to a job. how is what the form
// promised would happen; when the job has moved on since, nothing is sent.
func (s *Server) missionWord(w http.ResponseWriter, r *http.Request, projectID, id, to, text string) {
	refuse := func(status int, why string) {
		s.missionPage(w, r, projectID, id, status, MissionData{Tab: "talk", Error: why, Answer: text})
	}
	_, taskID, _ := strings.Cut(to, ":")
	t, err := s.missionJobTask(r.Context(), projectID, id, taskID)
	if err != nil {
		s.missionJobFailed(w, r, err)
		return
	}
	text = strings.TrimSpace(text)
	switch is := wordTo(t); {
	case is == "":
		refuse(http.StatusConflict, "that job has ended; write to the mission instead")
		return
	case is != to:
		refuse(http.StatusConflict, "that job is in another state now, so your words would do something else than the page said; choose it again")
		return
	case text == "":
		refuse(http.StatusBadRequest, "write something first")
		return
	case len(text) > api.MaxHintBytes:
		refuse(http.StatusBadRequest, fmt.Sprintf("a word to a job is at most %d bytes", api.MaxHintBytes))
		return
	}
	notice := "job-hint"
	switch {
	case strings.HasPrefix(to, "restart:") && s.taskMessageRepo != nil:
		r.PostForm.Set("content", text)
		r.Form.Set("content", text)
		notice = s.uiPostMessage(r.Context(), t, r, persistence.TaskMessageKindDirective, true)
	case strings.HasPrefix(to, "hint:") && s.hintRepo != nil:
		if _, err := api.StoreTaskHint(r.Context(), s.hintRepo, s.projectReg, s.taskRepo, s.logger, t,
			&persistence.ExecutionHint{Content: text, CreatedBy: credentialsActor(r)}); err != nil {
			s.missionFailed(w, err)
			return
		}
	default:
		refuse(http.StatusServiceUnavailable, "this daemon cannot send words to a job")
		return
	}
	http.Redirect(w, r, missionHref(projectID, id)+"?tab=talk&done="+url.QueryEscape(notice), http.StatusSeeOther)
}
