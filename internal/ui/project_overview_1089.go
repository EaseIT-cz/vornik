package ui

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// The project page leads with its state (GitHub #1089, proposal 1; design
// 13, "Update — 2026-12-12: the project page leads with its state"). The
// overview opens with a status line and the tasks that need a person; the
// configuration panels are on /ui/projects/{id}/settings.

const (
	projectViewOverview = "overview"
	projectViewSettings = "settings"

	// needsYouShown is how many tasks of each kind needs-you lists; it reads
	// one more to know whether there are more.
	needsYouShown = 5
	// needsYouFailedWindow is how far back needs-you and the status line
	// count failures.
	needsYouFailedWindow = 24 * time.Hour
)

// projectStatusInput is what the status line is chosen from.
type projectStatusInput struct {
	Archived         bool
	Running, Leased  int64
	RecentFailed     int  // failures in the window, 0 to needsYouShown
	RecentFailedMore bool // more than needsYouShown failures in the window
	Total            int64
	NextRun          string // "in 12m 0s", "due now"; empty when autonomy is off or unknown
}

// projectStatusLine is one sentence, chosen by the first rule that holds:
// archived, running, recent failures, no tasks yet, idle. The next autonomy
// run follows, except on an archived project.
func projectStatusLine(in projectStatusInput) string {
	if in.Archived {
		return "Archived"
	}
	var s string
	switch {
	case in.Running+in.Leased > 0:
		s = fmt.Sprintf("Running %d", in.Running+in.Leased)
	case in.RecentFailedMore:
		s = fmt.Sprintf("More than %d failed in the last 24 hours", needsYouShown)
	case in.RecentFailed > 0:
		s = fmt.Sprintf("%d failed in the last 24 hours", in.RecentFailed)
	case in.Total == 0:
		s = "No tasks yet"
	default:
		s = "Idle"
	}
	if in.NextRun != "" {
		s += " · next run " + in.NextRun
	}
	return s
}

// NeedsYouMore is a "N more awaiting input" line under the waiting tasks.
type NeedsYouMore struct {
	Label, Href string
}

// NeedsYouPanel holds the tasks waiting on a person and the recent failures.
type NeedsYouPanel struct {
	Waiting     []*persistence.Task
	WaitingMore []NeedsYouMore
	Failed      []*persistence.Task
	FailedMore  bool
	// FailedUnread is set when the failures read failed; the status line
	// is then omitted rather than built on a count of zero.
	FailedUnread bool
}

// Show reports whether needs-you has anything to list.
func (n NeedsYouPanel) Show() bool {
	return len(n.Waiting) > 0 || len(n.WaitingMore) > 0 || len(n.Failed) > 0
}

var needsYouWaitingStatuses = []struct {
	status persistence.TaskStatus
	label  string
}{
	{persistence.TaskStatusAwaitingInput, "awaiting input"},
	{persistence.TaskStatusAwaitingApproval, "awaiting approval"},
}

// loadNeedsYou reads the project's waiting tasks and its failures of the
// last 24 hours, each capped at needsYouShown. The two awaiting statuses
// share one read and one cap; counts (the per-status counts the page
// already read) give each status's "N more" line. If the waiting read
// fails, needs-you lists no waiting tasks; if the failures read fails, it
// lists no failures and sets FailedUnread. The page still renders.
func (s *Server) loadNeedsYou(ctx context.Context, projectID string, counts map[persistence.TaskStatus]int64, now time.Time) NeedsYouPanel {
	var n NeedsYouPanel
	if s.taskRepo == nil {
		return n
	}
	pid := projectID
	statuses := make([]persistence.TaskStatus, 0, len(needsYouWaitingStatuses))
	for _, w := range needsYouWaitingStatuses {
		statuses = append(statuses, w.status)
	}
	waiting, err := s.taskRepo.List(ctx, persistence.TaskFilter{ProjectID: &pid, Statuses: statuses, PageSize: needsYouShown + 1})
	if err != nil {
		s.logger.Warn().Err(err).Str("project_id", projectID).Msg("project overview: waiting tasks read failed")
	}
	if len(waiting) > needsYouShown {
		waiting = waiting[:needsYouShown]
	}
	n.Waiting = waiting
	for _, w := range needsYouWaitingStatuses {
		shown := int64(0)
		for _, t := range waiting {
			if t.Status == w.status {
				shown++
			}
		}
		if more := counts[w.status] - shown; more > 0 {
			n.WaitingMore = append(n.WaitingMore, NeedsYouMore{
				Label: fmt.Sprintf("%d more %s", more, w.label),
				Href:  "/ui/tasks?project_id=" + url.QueryEscape(projectID) + "&status=" + string(w.status),
			})
		}
	}

	failed := persistence.TaskStatusFailed
	since := now.Add(-needsYouFailedWindow)
	recent, err := s.taskRepo.List(ctx, persistence.TaskFilter{ProjectID: &pid, Status: &failed, UpdatedSince: &since, PageSize: needsYouShown + 1})
	if err != nil {
		s.logger.Warn().Err(err).Str("project_id", projectID).Msg("project overview: recent failures read failed")
		n.FailedUnread = true
	}
	if len(recent) > needsYouShown {
		recent, n.FailedMore = recent[:needsYouShown], true
	}
	n.Failed = recent
	return n
}

// statusInput gathers the status line's inputs from what the page loaded.
func (d *ProjectDetailData) statusInput(autonomyOn bool) projectStatusInput {
	in := projectStatusInput{
		Archived:         d.Lifecycle.IsArchived,
		Running:          d.TaskCounts[persistence.TaskStatusRunning],
		Leased:           d.TaskCounts[persistence.TaskStatusLeased],
		RecentFailed:     len(d.NeedsYou.Failed),
		RecentFailedMore: d.NeedsYou.FailedMore,
		Total:            d.TaskTotal,
	}
	if autonomyOn {
		in.NextRun = d.NextAutonomyTickETA
	}
	return in
}

func projectPageTitle(view, projectID string) string {
	if view == projectViewSettings {
		return "Project settings: " + projectID
	}
	return "Project: " + projectID
}
