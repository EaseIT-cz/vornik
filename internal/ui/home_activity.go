package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/textutil"
)

// Home's "What happened" (GitHub #250; ui-design-refresh-design.md §25): what
// Vornik did lately, in plain words, a burst as one row. It is read from what is
// stored already. Each source has its own gate, asked before it is read. All
// text of a task, a mission or an error is shown as text.

const (
	activityWindow = 7 * 24 * time.Hour
	activityRows   = 20
	activityGap    = time.Hour // events of one kind this close are one row
	activityTasks  = 200       // read at most
	activityOther  = 50        // of each other source
	activityText   = 140
)

// activityReader is what the feed needs from *persistence.ActivityRepository.
type activityReader interface {
	Tasks(ctx context.Context, projectIDs []string, since time.Time, limit int) ([]persistence.ActivityTask, time.Time, error)
	Missions(ctx context.Context, since, now time.Time, limit int) ([]persistence.ActivityMission, error)
	Reports(ctx context.Context, since time.Time, limit int) ([]persistence.ActivityReport, error)
	ActionDecisions(ctx context.Context, projectIDs []string, since time.Time, limit int) ([]persistence.ActivityDecision, error)
	PhoneDecisions(ctx context.Context, since time.Time, limit int) ([]persistence.ActivityDecision, error)
}

// WithActivity wires the reader of recent activity.
func WithActivity(a activityReader) ServerOption {
	return func(s *Server) { s.activity = a }
}

// homeEvent is one row. Many, with "%s" for the number, ManyText and ManyHref
// replace Word, Text and Href when the row stands for several events.
type homeEvent struct {
	At                       time.Time
	Dot, Word, Text, Href    string
	Note                     string // the mark of text from outside
	ProjectID, Age           string
	Many, ManyText, ManyHref string

	taskID string // its request is still to be read
	group  string // events with the same one may become one row
	oldest time.Time
	n      int
}

// homeActivity is the block. Partial: a source could not be read.
type homeActivity struct {
	Rows    []homeEvent
	Partial bool
}

// loadActivity reads the feed for the person who asks.
func (s *Server) loadActivity(ctx context.Context, r *http.Request, now time.Time) homeActivity {
	var out homeActivity
	failed := func(what string, err error) {
		if err != nil {
			s.logger.Warn().Err(err).Str("source", what).Msg("home: a part of the recent activity could not be read; the page says so")
			out.Partial = true
		}
	}
	if s.activity == nil {
		failed("all", errors.New("no reader of recent activity is wired"))
		return out
	}
	since := now.Add(-activityWindow)
	seesMissions := s.missions != nil && api.MissionAccess(r, s.isAdminKeyForSurface) == 0
	var events []homeEvent
	var cut time.Time

	// The projects the person may open: nil is all of them, an empty list none.
	projects := []string{}
	if requestHasAllProjectAccess(r) {
		projects = nil
	} else if scoped, ok := api.RequestScopedProjects(r); ok {
		projects = scoped
	}
	tasks, cut, err := s.activity.Tasks(ctx, projects, since, activityTasks)
	failed("tasks", err)
	for _, t := range tasks {
		if api.RequestAllowsProject(r, t.ProjectID) {
			events = append(events, taskEvent(t, seesMissions))
		}
	}
	decided, err := s.activity.ActionDecisions(ctx, projects, since, activityOther)
	failed("decisions", err)
	for _, d := range decided {
		if api.RequestAllowsProject(r, d.ProjectID) {
			events = append(events, decisionEvent(d))
		}
	}
	if api.OperatorSurfaceAccessFor(r, s.isAdminKeyForSurface, api.SurfaceApproverNotices) == api.OperatorSurfaceAllowed {
		decided, err := s.activity.PhoneDecisions(ctx, since, activityOther)
		failed("phone decisions", err)
		for _, d := range decided {
			events = append(events, decisionEvent(d))
		}
	}
	if seesMissions {
		events = append(events, s.missionEvents(ctx, r, since, now, failed)...)
	}
	if sr, ok := s.configReloader.(reloadStatusReader); ok && api.IsAdminClassRequest(r, s.isAdminKeyForSurface) {
		if e, failedReload := reloadEvent(sr.Status()); failedReload && !e.At.Before(since) {
			events = append(events, e)
		}
	}

	out.Rows = groupEvents(events, cut)
	failed("requests", s.nameTasks(ctx, out.Rows))
	for i := range out.Rows {
		out.Rows[i].Age = humanAgoAt(out.Rows[i].At, now)
	}
	return out
}

// missionEvents is what the missions did and reported. The caller has checked
// that the person may see missions; the projects are checked here.
func (s *Server) missionEvents(ctx context.Context, r *http.Request, since, now time.Time, failed func(string, error)) []homeEvent {
	var events []homeEvent
	rows, err := s.activity.Missions(ctx, since, now, activityOther)
	failed("missions", err)
	for _, m := range rows {
		if api.RequestAllowsProject(r, m.ProjectID) {
			events = append(events, missionEvent(m))
		}
	}
	reports, err := s.activity.Reports(ctx, since, activityOther)
	failed("reports", err)
	for _, m := range reports {
		if api.RequestAllowsProject(r, m.ProjectID) {
			events = append(events, reportEvent(m))
		}
	}
	return events
}

// groupEvents puts the newest first, makes a burst one row and keeps the newest
// rows. cut, when set, is the time before which tasks are missing: a row of
// tasks that reaches it has "at least" that many.
func groupEvents(events []homeEvent, cut time.Time) []homeEvent {
	slices.SortStableFunc(events, func(a, b homeEvent) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.Href, b.Href))
	})
	var rows []homeEvent
	open := map[string]int{} // the newest row of a group that may still grow
	for _, e := range events {
		e.n, e.oldest = 1, e.At
		if i, ok := open[e.group]; ok && e.group != "" && rows[i].oldest.Sub(e.At) <= activityGap {
			rows[i].n++
			rows[i].oldest = e.At
			continue
		}
		open[e.group] = len(rows)
		rows = append(rows, e)
	}
	rows = rows[:min(len(rows), activityRows)]
	for i := range rows {
		e := &rows[i]
		if e.n == 1 {
			continue
		}
		n := fmt.Sprint(e.n)
		if e.taskID != "" && !cut.IsZero() && e.oldest.Sub(cut) <= activityGap {
			n += "+"
		}
		e.Word, e.Text, e.Href, e.taskID = fmt.Sprintf(e.Many, n), e.ManyText, e.ManyHref, ""
	}
	return rows
}

// nameTasks fills in what the single jobs were asked to do.
func (s *Server) nameTasks(ctx context.Context, rows []homeEvent) error {
	var ids []string
	for _, e := range rows {
		if e.taskID != "" {
			ids = append(ids, e.taskID)
		}
	}
	if len(ids) == 0 || s.taskRepo == nil {
		return nil
	}
	tasks, err := s.taskRepo.List(ctx, persistence.TaskFilter{IDs: ids, PageSize: len(ids)})
	if err != nil {
		return err
	}
	asked := map[string]string{}
	for _, t := range tasks {
		asked[t.ID] = taskSummary(t.Payload)
	}
	for i := range rows {
		if text := asked[rows[i].taskID]; text != "" {
			rows[i].Text = text
		}
	}
	return nil
}

func taskEvent(t persistence.ActivityTask, seesMissions bool) homeEvent {
	e := homeEvent{At: t.At, ProjectID: t.ProjectID, Href: "/ui/tasks/" + url.PathEscape(t.ID), Text: shortID(t.ID), taskID: t.ID}
	status := t.Status
	switch {
	case t.Failed:
		e.Dot, e.Word, e.Many = "danger", "Failed", "%s jobs failed"
	case status == persistence.TaskStatusCancelled:
		e.Word, e.Many = "Cancelled", "%s jobs cancelled"
	case status == persistence.TaskStatusAwaitingInput || status == persistence.TaskStatusAwaitingApproval:
		e.Dot, e.Word, e.Many = "warn", "Waits for you", "%s jobs wait for you"
	default:
		e.Dot, e.Word, e.Many = "ok", "Done", "%s jobs done"
	}
	owner := "project " + t.ProjectID + " " + string(status) // the list it links to shows one state
	e.ManyHref = "/ui/tasks?" + url.Values{"project_id": {t.ProjectID}, "status": {string(status)}}.Encode()
	if seesMissions && t.MissionID != "" {
		owner = "mission " + t.MissionID
		e.ManyText, e.ManyHref = activityLine(t.MissionGoal), missionHref(t.ProjectID, t.MissionID)
	}
	e.group = "task " + e.Many + owner
	return e
}

func missionEvent(m persistence.ActivityMission) homeEvent {
	goal := activityLine(m.Goal)
	e := homeEvent{At: m.At, ProjectID: m.ProjectID, Text: goal, Href: missionHref(m.ProjectID, m.ID)}
	switch {
	case m.Status == persistence.MissionStopped:
		e.Word = "Mission ended"
	case m.State.Kind == persistence.MissionStateFailing:
		e.Dot, e.Word, e.Note = "warn", "Mission held up", m.State.Failing
	case m.State.Until != nil:
		e.Word = "Mission sleeps until " + persistence.MissionClock(*m.State.Until)
	default:
		e.Dot, e.Word = "warn", "Mission asks"
		question, outside := strings.CutPrefix(m.Notice, missions.OutsideWarning)
		if outside {
			e.Note = missions.OutsideWarning
		}
		if question = activityLine(question); question != "" {
			e.Text = question
		}
	}
	return e
}

func reportEvent(m persistence.ActivityReport) homeEvent {
	e := homeEvent{At: m.At, ProjectID: m.ProjectID, Word: "Report", Text: activityLine(m.Body), Href: missionHref(m.ProjectID, m.MissionID),
		Many: "%s reports, the newest", group: "report " + m.MissionID}
	e.ManyText, e.ManyHref = e.Text, e.Href
	if m.Outside {
		e.Note = missions.ReportWarning
	}
	return e
}

func decisionEvent(d persistence.ActivityDecision) homeEvent {
	e := homeEvent{At: d.At, ProjectID: d.ProjectID, Text: activityLine(d.Text)}
	switch d.Status {
	case "rejected":
		e.Word, e.Many = "Refused", "%s requests refused"
	case "failed":
		e.Dot, e.Word, e.Many = "danger", "Approved, but it failed", "%s approved requests failed"
	case "unknown":
		e.Dot, e.Word, e.Many = "warn", "Approved, result unknown", "%s approved requests, result unknown"
	default:
		e.Dot, e.Word, e.Many = "ok", "Approved", "%s requests approved"
	}
	switch d.Kind {
	case persistence.ApprovalKindBrokerAction:
		e.Text = strings.ReplaceAll(e.Text, "_", " ")
	case persistence.ActivityWebWrite:
		e.Text = "a form sent to " + e.Text
	}
	e.ManyText = e.Text
	switch {
	case d.TaskID != "":
		e.Href = "/ui/tasks/" + url.PathEscape(d.TaskID)
		e.ManyHref = "/ui/tasks?" + url.Values{"project_id": {d.ProjectID}}.Encode()
	case d.ProjectID != "": // a web write without a task
		e.Href = "/ui/tasks?" + url.Values{"project_id": {d.ProjectID}}.Encode()
		e.ManyHref = e.Href
	case d.Kind == persistence.ApprovalKindDeviceEnrollment:
		e.Href, e.ManyHref = "/ui/settings/approvers", "/ui/settings/approvers"
	default:
		e.Href, e.ManyHref = "/ui/admin/agents", "/ui/admin/agents"
	}
	// Requests on the phone differ in their sentence, so a row of several names
	// only the number; a broker action's text is its kind.
	if d.ProjectID == "" {
		e.ManyText = ""
	}
	e.group = "decision " + e.Many + d.Kind + " " + d.ProjectID + " " + e.ManyText
	return e
}

// reloadEvent is the last reload of the configuration, when it failed.
func reloadEvent(st config.ReloadStatus) (homeEvent, bool) {
	if !st.HasErrors || len(st.Errors) == 0 {
		return homeEvent{}, false
	}
	return homeEvent{At: st.LastAttempt, Dot: "danger", Word: "Configuration not loaded", Text: activityLine(st.Errors[0]),
		Href: "/ui/fixit/failed_reload/daemon"}, true
}

// activityLine is the first line that says something, cut to a row.
func activityLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if short := textutil.TruncateRunes(line, activityText); short != line {
		return strings.TrimSpace(short) + "…"
	}
	return line
}
