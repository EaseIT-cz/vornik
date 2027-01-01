package approverdevice

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"
)

// The Scheduled runs page: every live schedule a broker key proposed and a
// person approved, each with Stop (agent-administered design §17.8, GitHub
// #1155). Stopping narrows, so it needs no approval request.

// ScheduleView is one live schedule.
type ScheduleView struct {
	ID, Workflow, Project, Key, When, NotifyURL string
	// Blocked says why it does not run now, "" when it does.
	Blocked string
	Inputs  string
	NextRun *time.Time
	Until   *time.Time
}

// SchedulePages backs the page.
type SchedulePages interface {
	List(ctx context.Context) ([]ScheduleView, error)
	// Stop ends a schedule; false when it was not live.
	Stop(ctx context.Context, id, deviceID string) (bool, error)
}

// SetSchedulePages installs the page's backend; nil: the page is not found.
func (s *Service) SetSchedulePages(p SchedulePages) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.schedules = p
}

func (s *Service) schedulePages() SchedulePages {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.schedules
}

// liveSchedules is for the Approvals page's link: a read error is logged and
// hides the link, never the page.
func (s *Service) liveSchedules(ctx context.Context) []ScheduleView {
	p := s.schedulePages()
	if p == nil {
		return nil
	}
	views, err := p.List(ctx)
	if err != nil {
		log.Printf("approverdevice: approvals page: the schedules could not be read; their link is hidden: %v", err)
	}
	return views
}

type schedulesData struct {
	Schedules []ScheduleView
	Flash     string
}

// schedulesPage serves GET /ui/approve/schedules and
// POST /ui/approve/schedules/<id>/stop. RequireDevice has already checked the
// device and, for the POST, the origin.
func (s *Service) schedulesPage(w http.ResponseWriter, r *http.Request, rest string) {
	p := s.schedulePages()
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if rest == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		views, err := p.List(r.Context())
		if err != nil {
			s.renderStatus(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
			return
		}
		s.render(w, http.StatusOK, "schedules.html", schedulesData{Schedules: views, Flash: doneFlash(r.URL.Query().Get("done"))})
		return
	}
	id, ok := strings.CutSuffix(rest, "/stop")
	if !ok || id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	d, _ := FromRequest(r)
	stopped, err := p.Stop(r.Context(), id, d.ID)
	switch {
	case err != nil:
		s.renderStatus(w, http.StatusInternalServerError, "Something went wrong", "The schedule may still run. Try again in a moment.")
	case !stopped:
		s.renderStatus(w, http.StatusConflict, "Not changed", "This schedule is not running. Reload the page.")
	default:
		http.Redirect(w, r, "/ui/approve/schedules?done=stopped", http.StatusSeeOther)
	}
}
