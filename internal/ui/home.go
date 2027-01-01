package ui

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
)

// loadHome fills the home page's own blocks (ui-design-refresh-design.md
// §14.2, #756): the greeting and the three stats. Instance-wide
// figures load only for an all-access session.
func (s *Server) loadHome(ctx context.Context, r *http.Request, data *DashboardData) {
	now := time.Now()
	data.Greeting = greetingFor(now)
	defer func() { data.StatusLine = homeStatusLine(data.NeedsYouCount, data.DoneToday, data.DoneTodayShown) }()
	allAccess := requestHasAllProjectAccess(r)
	// data.Spend is read by Dashboard with the spend spike (loadHomeSpend).
	if allAccess && s.taskRepo != nil {
		// One exact count (§20.2): the Diagnostics loader's task lists fed
		// TaskCounts, which Home never filled, so this read 0.
		if n, err := s.taskRepo.Count(ctx, persistence.TaskFilter{Statuses: []persistence.TaskStatus{
			persistence.TaskStatusRunning, persistence.TaskStatusLeased, persistence.TaskStatusQueued,
		}}); err == nil {
			data.ActiveTaskCount = int(n)
		}
	}
	data.NextScheduled = s.nextScheduledFor(ctx, r)
	if allAccess && s.execRepo != nil {
		completed := persistence.ExecutionStatusCompleted
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		if n, err := s.execRepo.Count(ctx, persistence.ExecutionFilter{Status: &completed, CompletedSince: &midnight}); err == nil {
			data.DoneToday, data.DoneTodayShown = n, true
		}
	}
}

// homeStatusLine is the sentence under the greeting: what needs you, then
// what got done.
func homeStatusLine(needs int, done int64, doneShown bool) string {
	line := "Nothing needs you right now."
	switch {
	case needs == 1:
		line = "1 thing needs you."
	case needs > 1:
		line = fmt.Sprintf("%d things need you.", needs)
	}
	switch {
	case doneShown && done == 1:
		line += " 1 job done today."
	case doneShown && done > 1:
		line += fmt.Sprintf(" %d jobs done today.", done)
	}
	return line
}

func greetingFor(t time.Time) string {
	switch h := t.Hour(); {
	case h < 12:
		return "Good morning"
	case h < 18:
		return "Good afternoon"
	default:
		return "Good evening"
	}
}

// nextScheduledFor returns the first autonomy run the request may see, or
// nil. Home and Live share it (GitHub #1089 proposal 6).
func (s *Server) nextScheduledFor(ctx context.Context, r *http.Request) *AutonomyProjectETA {
	for _, eta := range s.loadAutonomyETAs(ctx) {
		if api.RequestAllowsProject(r, eta.ProjectID) {
			e := eta
			return &e
		}
	}
	return nil
}
