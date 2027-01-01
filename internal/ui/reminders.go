package ui

// UI mutation surface for reminders.
//
//   POST /ui/reminders/{id}/cancel — flips status to cancelled
//                                    (row stays in the list)
//   POST /ui/reminders/{id}/delete — physically removes the row
//                                    (B-12, for stale-row cleanup)
//   POST /ui/reminders/{id}/pause  — pending -> paused (mutes it)
//   POST /ui/reminders/{id}/resume — paused -> pending, re-arms
//                                    fire_at from the cron expr
//
// All redirect to Referer or /ui/projects if the request didn't
// carry one. Listing is rendered inline on /ui/projects/{id} via
// the data loader in project_detail.go; this file owns the
// mutations.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/reminders"
)

// uiRefererDest returns a safe same-origin redirect target derived from the
// request's Referer, falling back to `fallback` when there's no usable one.
//
// r.Referer() is the browser-sent ABSOLUTE URL (scheme://host/path[?query]),
// so the previous strings.HasPrefix(ref, "/ui/") guard never matched a real
// browser request and every reminder mutation fell through to the fallback
// (the "delete sends me to /ui/projects instead of back to reminders" bug).
// We parse the Referer, keep it only when its PATH is under /ui/, and return
// just the path+query — dropping scheme/host so the redirect is always local
// (a crafted off-site Referer can't bounce the operator off the daemon).
func uiRefererDest(r *http.Request, fallback string) string {
	ref := r.Referer()
	if ref == "" {
		return fallback
	}
	u, err := url.Parse(ref)
	if err != nil || !strings.HasPrefix(u.Path, "/ui/") {
		return fallback
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery
	}
	return u.Path
}

// RemindersListData backs the /ui/reminders dashboard.
type RemindersListData struct {
	Title         string
	CurrentPage   string
	Rows          []ReminderListRow
	Available     bool   // false when the repo isn't wired (renders an empty state)
	FilterStatus  string // ?status=pending|fired|cancelled|...
	StatusOptions []string
	FilterProject string
	// Counts surfaces a small header summary so operators see
	// at-a-glance "12 pending, 4 fired, 1 cancelled" without
	// having to scroll.
	Counts ReminderListCounts
	// More says that a later page exists. It is computed on the rows this
	// person may see, so it says nothing about the others.
	More bool
	// Paginator is the shared page control.
	Paginator Paginator
	// ReadFailed says that a query failed, so the list is not complete.
	ReadFailed bool
}

// remindersPageSize is the number of rows one page shows.
const remindersPageSize = 200

// ReminderListCounts counts the rows shown, by status.
type ReminderListCounts struct {
	Total     int
	Pending   int
	Fired     int
	Cancelled int
	Other     int // firing / expired
}

// ReminderListRow is one card in the dashboard. Pre-formatted
// fire time + countdown + status badge class so the template
// doesn't do time math inline.
type ReminderListRow struct {
	ID              string
	Status          string
	StatusBadge     string // tailwind classes for the pill
	OperatorID      string
	Channel         string
	ProjectID       string
	Content         string
	FireAt          string // "2026-05-24 09:00:00 MST"
	FireAtISO       string // RFC3339 for client-side tickers
	Countdown       string // "in 6h 12m" / "due now" / "fired 3m ago" / "cancelled 1d ago"
	CreatedVia      string
	IsTerminal      bool   // drives whether the Cancel button renders
	CronExpr        string // 5-field POSIX cron; "" for one-shot
	RecurrenceUntil string // human-readable bound; "" for unbounded
	IsRecurring     bool   // drives the cron badge in the row
	Kind            string // "text" or "task" — empty Kind normalizes to "text"
	IsTaskKind      bool   // drives the last-task link + kind badge styling
	LastTaskID      string // task-kind only; "" until the first spawn
	CanPause        bool   // Status == pending — drives the Pause button
	CanResume       bool   // Status == paused — drives the Resume button
}

// readReminders walks one ordered read in chunks and returns its first need
// rows that keep accepts. An offset is safe here because this is one ordered
// query; it is not safe on the joined view (#1613). When a chunk fails, the
// rows read before it are returned with the error.
func (s *Server) readReminders(ctx context.Context, filter persistence.ReminderListFilter, need int, keep func(*persistence.Reminder) bool) ([]*persistence.Reminder, error) {
	filter.PageSize = min(need, 500) // ReminderRepository.List caps a page at 500
	var kept []*persistence.Reminder
	for {
		chunk, err := s.reminderRepo.List(ctx, filter)
		if err != nil {
			return kept, err
		}
		for _, rem := range chunk {
			if rem != nil && keep(rem) {
				kept = append(kept, rem)
			}
		}
		if len(kept) >= need || len(chunk) < filter.PageSize {
			return kept, nil
		}
		filter.Offset += filter.PageSize
	}
}

// remindersForRequest returns at least the first need rows of the view that
// keep accepts, or all of them when there are fewer, ordered by fire_at and
// id. A caller with some projects only gets one read per project plus one for
// their own reminders, which may have no project. The first need rows of the
// joined view are among the first need accepted rows of each read, so a read
// stops there. Past reminders are never deleted, and reading them all for
// every page would run into the page's time limit. A read whose rows keep
// refuses goes on until it has enough or the time limit ends it.
func (s *Server) remindersForRequest(ctx context.Context, r *http.Request, base persistence.ReminderListFilter, need int, keep func(*persistence.Reminder) bool) (merged []*persistence.Reminder, failed bool) {
	if base.ProjectID != "" && !reminderVisibleToUIRequest(r, &persistence.Reminder{ProjectID: base.ProjectID}) {
		// Every row would be refused. Reading them would cost time, and a
		// time limit reached would tell the caller that there are some.
		return nil, false
	}
	reads := []persistence.ReminderListFilter{base}
	if scoped, isScoped := api.RequestScopedProjects(r); isScoped && base.ProjectID == "" {
		reads = nil
		for _, project := range scoped {
			f := base
			f.ProjectID = project
			reads = append(reads, f)
		}
		if op := api.RequestOperatorID(r); op != "" {
			f := base
			f.OperatorID = op
			reads = append(reads, f)
		}
	}
	seen := make(map[string]bool)
	for _, f := range reads {
		rows, err := s.readReminders(ctx, f, need, keep)
		if err != nil && !postgresOnlyUnsupported(err) {
			s.logger.Warn().Err(err).Str("project_id", f.ProjectID).Bool("own", f.OperatorID != "").Msg("ui: reminders could not be listed")
			failed = true
		}
		for _, rem := range rows {
			if !seen[rem.ID] {
				seen[rem.ID] = true
				merged = append(merged, rem)
			}
		}
	}
	slices.SortFunc(merged, func(a, b *persistence.Reminder) int {
		order := cmp.Or(a.FireAt.Compare(b.FireAt), strings.Compare(a.ID, b.ID))
		if base.NewestFirst {
			return -order
		}
		return order
	})
	return merged, failed
}

// Reminders renders /ui/reminders — the per-operator dashboard
// listing every reminder across the daemon. Filters: status,
// project.
func (s *Server) Reminders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	data := RemindersListData{
		Title:         "Reminders",
		CurrentPage:   "reminders",
		Available:     s.reminderRepo != nil,
		FilterStatus:  strings.TrimSpace(q.Get("status")),
		FilterProject: strings.TrimSpace(q.Get("project")),
		StatusOptions: []string{"", "pending", "paused", "firing", "awaiting_task", "fired", "cancelled", "expired"},
	}
	if !data.Available {
		s.render(w, "reminders.html", data)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page := parsePageParam(q)
	start := (page - 1) * remindersPageSize
	need := start + remindersPageSize + 1 // one more row says that a later page exists

	// Every page is cut from one fixed order of the rows this person may see.
	// An offset on the reads themselves would skip or repeat rows (#1613).
	filter := persistence.ReminderListFilter{
		Status:      persistence.ReminderStatus(data.FilterStatus),
		ProjectID:   data.FilterProject,
		NewestFirst: data.FilterStatus != string(persistence.ReminderStatusPending),
	}
	keep := func(rem *persistence.Reminder) bool { return reminderVisibleToUIRequest(r, rem) }
	var ordered []*persistence.Reminder
	if data.FilterStatus == "" {
		// What is still to come first, the soonest on top: past reminders are
		// never deleted, and 200 of them hid it (#1499).
		pending := filter
		pending.Status = persistence.ReminderStatusPending
		pending.NewestFirst = false
		ordered, data.ReadFailed = s.remindersForRequest(ctx, r, pending, need, keep)
		// The rest leaves out what is pending, and what was pending a moment
		// ago: a reminder that fires between the two reads is listed once.
		listed := make(map[string]bool, len(ordered))
		for _, rem := range ordered {
			listed[rem.ID] = true
		}
		keep = func(rem *persistence.Reminder) bool {
			return rem.Status != persistence.ReminderStatusPending && !listed[rem.ID] && reminderVisibleToUIRequest(r, rem)
		}
	}
	if len(ordered) < need {
		rest, failed := s.remindersForRequest(ctx, r, filter, need-len(ordered), keep)
		ordered = append(ordered, rest...)
		data.ReadFailed = data.ReadFailed || failed
	}
	data.More = len(ordered) >= need
	var rows []*persistence.Reminder
	if data.More || data.ReadFailed {
		rows = ordered[min(start, len(ordered)):min(start+remindersPageSize, len(ordered))]
		data.Paginator = NewUnknownTotalPaginator(page, remindersPageSize, len(rows), uiPathPrefix+"/reminders", q)
	} else {
		// Every row was read, so the total is known; a page past the end shows the last one.
		data.Paginator = NewPaginator(len(ordered), page, remindersPageSize, uiPathPrefix+"/reminders", q)
		rows = pageWindow(ordered, data.Paginator.Page, remindersPageSize)
	}
	data.Paginator.Label, data.Paginator.Noun = "Reminders", "reminders"
	now := time.Now()
	for _, rem := range rows {
		if rem == nil {
			continue
		}
		if !reminderVisibleToUIRequest(r, rem) {
			continue
		}
		row := ReminderListRow{
			ID:          rem.ID,
			Status:      string(rem.Status),
			StatusBadge: reminderStatusBadge(rem.Status),
			OperatorID:  rem.OperatorID,
			Channel:     rem.Channel,
			ProjectID:   rem.ProjectID,
			Content:     rem.Content,
			FireAt:      rem.FireAt.Local().Format("2006-01-02 15:04:05 MST"),
			FireAtISO:   rem.FireAt.UTC().Format(time.RFC3339),
			CreatedVia:  rem.CreatedVia,
			IsTerminal:  rem.Status.IsTerminal(),
			Countdown:   reminderCountdown(rem, now),
			CronExpr:    rem.CronExpr,
			IsRecurring: rem.IsRecurring(),
			Kind:        reminderKindLabel(rem.Kind),
			IsTaskKind:  rem.IsTaskKind(),
			LastTaskID:  rem.LastTaskID,
			CanPause:    rem.Status == persistence.ReminderStatusPending,
			CanResume:   reminderCanResume(rem, now),
		}
		if rem.RecurrenceUntil != nil {
			row.RecurrenceUntil = rem.RecurrenceUntil.Local().Format("2006-01-02 15:04 MST")
		}
		switch rem.Status {
		case persistence.ReminderStatusPending, persistence.ReminderStatusFiring:
			data.Counts.Pending++
		case persistence.ReminderStatusFired:
			data.Counts.Fired++
		case persistence.ReminderStatusCancelled:
			data.Counts.Cancelled++
		default:
			data.Counts.Other++
		}
		data.Counts.Total++
		data.Rows = append(data.Rows, row)
	}
	s.render(w, "reminders.html", data)
}

// reminderStatusBadge returns theme-aware semantic pill classes (see the .pill
// primitive in _partials.html). The consuming span adds only font-mono.
func reminderStatusBadge(s persistence.ReminderStatus) string {
	switch s {
	case persistence.ReminderStatusFired:
		return "pill pill-ok"
	case persistence.ReminderStatusCancelled:
		return "pill pill-neutral"
	case persistence.ReminderStatusExpired:
		return "pill pill-danger"
	case persistence.ReminderStatusFiring:
		return "pill pill-info"
	case persistence.ReminderStatusPending:
		return "pill pill-warn"
	default:
		return "pill pill-neutral"
	}
}

// reminderKindLabel normalizes a Reminder.Kind for display: empty
// (pre-migration-130 rows, or zero-value in tests that don't stamp
// Kind) reads as the shipped default "text" rather than a blank cell.
func reminderKindLabel(k persistence.ReminderKind) string {
	if k == "" {
		return string(persistence.ReminderKindText)
	}
	return string(k)
}

// reminderCountdown renders the human-readable status-dependent
// duration label. Pending → "in 6h 12m" / "due now"; fired →
// "fired 3m ago"; cancelled → "cancelled 1d ago".
func reminderCountdown(rem *persistence.Reminder, now time.Time) string {
	switch rem.Status {
	case persistence.ReminderStatusFired:
		if rem.FiredAt != nil {
			return "fired " + humanDuration(now.Sub(*rem.FiredAt)) + " ago"
		}
		return "fired"
	case persistence.ReminderStatusCancelled:
		if rem.CancelledAt != nil {
			return "cancelled " + humanDuration(now.Sub(*rem.CancelledAt)) + " ago"
		}
		return "cancelled"
	case persistence.ReminderStatusExpired:
		return "expired"
	default:
		// Pending / firing: countdown to fire_at.
		remaining := rem.FireAt.Sub(now)
		if remaining <= 0 {
			return "due now"
		}
		return "in " + humanDuration(remaining)
	}
}

// ReminderCancel cancels one reminder and redirects back. POST
// /ui/reminders/{id}/cancel. Mirrors the API endpoint shape so
// future GitOps tooling can hit either surface.
func (s *Server) ReminderCancel(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.reminderRepo == nil {
		http.Error(w, "reminders not configured", http.StatusServiceUnavailable)
		return
	}
	if id == "" || strings.ContainsAny(id, `/\`) {
		http.Error(w, "invalid reminder id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	rem, err := s.reminderRepo.Get(ctx, id)
	if s.storeFailed(w, err, "load reminder before cancel", id) {
		return
	}
	if err != nil || !reminderVisibleToUIRequest(r, rem) {
		http.Error(w, "reminder not found", http.StatusNotFound) // one answer (GitHub #1400)
		return
	}
	if err := s.reminderRepo.Cancel(ctx, id); err != nil {
		s.logger.Warn().Err(err).Str("reminder_id", id).Msg("ui: cancel reminder failed")
		http.Error(w, "cancel failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// Audit so /ui/admin/audit reflects the full reminder
	// lifecycle (set → fire → cancel). Best-effort.
	if s.adminAuditRepo != nil {
		principal := adminPrincipal(r)
		if principal == "" || principal == "unknown" {
			principal = "ui-anonymous"
		}
		afterJSON, _ := json.Marshal(map[string]any{"reminder_id": id})
		_ = s.adminAuditRepo.Insert(ctx, &persistence.AdminAuditEntry{
			Principal: principal,
			Source:    "ui",
			Action:    "reminder.cancelled",
			Target:    id,
			After:     string(afterJSON),
			IP:        clientIP(r),
			UserAgent: r.UserAgent(),
		})
	}
	// Return to the page the operator was on (safe-listed to local /ui/
	// paths), else the projects dashboard.
	http.Redirect(w, r, uiRefererDest(r, "/ui/projects"), http.StatusSeeOther)
}

// ReminderPause mutes a pending reminder and redirects back. POST
// /ui/reminders/{id}/pause. Mirrors ReminderCancel's shape; the
// interesting case is repo.Pause returning ErrNotFound, which means
// the row wasn't in 'pending' state (mid-run, already paused,
// terminal, etc.) — surfaced as a friendly error rather than the
// generic "not found" cancel/delete use, since the row does exist.
func (s *Server) ReminderPause(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.reminderRepo == nil {
		http.Error(w, "reminders not configured", http.StatusServiceUnavailable)
		return
	}
	if id == "" || strings.ContainsAny(id, `/\`) {
		http.Error(w, "invalid reminder id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	rem, err := s.reminderRepo.Get(ctx, id)
	if s.storeFailed(w, err, "load reminder before pause", id) {
		return
	}
	if err != nil || !reminderVisibleToUIRequest(r, rem) {
		http.Error(w, "reminder not found", http.StatusNotFound) // one answer (GitHub #1400)
		return
	}
	if err := s.reminderRepo.Pause(ctx, id); err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			http.Error(w, "can't pause — mid-run or not pending", http.StatusConflict)
			return
		}
		s.logger.Warn().Err(err).Str("reminder_id", id).Msg("ui: pause reminder failed")
		http.Error(w, "pause failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if s.adminAuditRepo != nil {
		principal := adminPrincipal(r)
		if principal == "" || principal == "unknown" {
			principal = "ui-anonymous"
		}
		afterJSON, _ := json.Marshal(map[string]any{"reminder_id": id})
		_ = s.adminAuditRepo.Insert(ctx, &persistence.AdminAuditEntry{
			Principal: principal,
			Source:    "ui",
			Action:    "reminder.paused",
			Target:    id,
			After:     string(afterJSON),
			IP:        clientIP(r),
			UserAgent: r.UserAgent(),
		})
	}
	http.Redirect(w, r, uiRefererDest(r, "/ui/projects"), http.StatusSeeOther)
}

// ReminderResume re-arms a paused reminder and redirects back. POST
// /ui/reminders/{id}/resume. reminders.ResumeAt says when it fires; the page
// offers no Resume for a one-shot reminder whose time has passed.
func (s *Server) ReminderResume(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.reminderRepo == nil {
		http.Error(w, "reminders not configured", http.StatusServiceUnavailable)
		return
	}
	if id == "" || strings.ContainsAny(id, `/\`) {
		http.Error(w, "invalid reminder id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	rem, err := s.reminderRepo.Get(ctx, id)
	if s.storeFailed(w, err, "load reminder before resume", id) {
		return
	}
	if err != nil || !reminderVisibleToUIRequest(r, rem) {
		http.Error(w, "reminder not found", http.StatusNotFound) // one answer (GitHub #1400)
		return
	}
	next, err := reminders.ResumeAt(rem, time.Now())
	if errors.Is(err, reminders.ErrTimePassed) {
		http.Error(w, "This reminder can't be resumed: "+err.Error()+".", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "cannot compute next fire time: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.reminderRepo.Resume(ctx, id, next); err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			http.Error(w, "reminder is not paused", http.StatusConflict)
			return
		}
		s.logger.Warn().Err(err).Str("reminder_id", id).Msg("ui: resume reminder failed")
		http.Error(w, "resume failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if s.adminAuditRepo != nil {
		principal := adminPrincipal(r)
		if principal == "" || principal == "unknown" {
			principal = "ui-anonymous"
		}
		afterJSON, _ := json.Marshal(map[string]any{"reminder_id": id, "next_fire_at": next.UTC().Format(time.RFC3339)})
		_ = s.adminAuditRepo.Insert(ctx, &persistence.AdminAuditEntry{
			Principal: principal,
			Source:    "ui",
			Action:    "reminder.resumed",
			Target:    id,
			After:     string(afterJSON),
			IP:        clientIP(r),
			UserAgent: r.UserAgent(),
		})
	}
	http.Redirect(w, r, uiRefererDest(r, "/ui/projects"), http.StatusSeeOther)
}

// ReminderDelete physically removes one reminder and redirects
// back. POST /ui/reminders/{id}/delete. Mirrors the API's
// DELETE /api/v1/reminders/{id} shape, just with a POST form
// because browsers can't issue real DELETE from a <form>.
//
// Distinct from Cancel: cancel flips status to "cancelled" but
// keeps the row visible in the list; delete actually removes it.
// Operators need delete to clean up the stale-cancelled /
// stale-fired rows that accumulate over weeks. Available on
// every row regardless of terminal status — that's the whole
// point of having it.
func (s *Server) ReminderDelete(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.reminderRepo == nil {
		http.Error(w, "reminders not configured", http.StatusServiceUnavailable)
		return
	}
	if id == "" || strings.ContainsAny(id, `/\`) {
		http.Error(w, "invalid reminder id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	rem, err := s.reminderRepo.Get(ctx, id)
	if s.storeFailed(w, err, "load reminder before delete", id) {
		return
	}
	if err != nil || !reminderVisibleToUIRequest(r, rem) {
		// Idempotent on 404 — operator likely clicked Delete twice
		// or another tab already removed it. Redirect rather than
		// surfacing an error; the row will be gone from the list
		// on the next render either way.
		if dest := uiRefererDest(r, ""); dest != "" {
			http.Redirect(w, r, dest, http.StatusSeeOther)
			return
		}
		http.Error(w, "reminder not found", http.StatusNotFound)
		return
	}
	if err := s.reminderRepo.Delete(ctx, id); err != nil {
		s.logger.Warn().Err(err).Str("reminder_id", id).Msg("ui: delete reminder failed")
		http.Error(w, "delete failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// Audit row so /ui/admin/audit reflects the deletion (B-12 API
	// handler does the same; mirror here for UI-driven deletes).
	if s.adminAuditRepo != nil {
		principal := adminPrincipal(r)
		if principal == "" || principal == "unknown" {
			principal = "ui-anonymous"
		}
		// Capture pre-delete snapshot so the audit trail keeps the
		// deleted reminder's content even after the row is gone.
		beforeJSON, _ := json.Marshal(map[string]any{
			"reminder_id": id,
			"status":      string(rem.Status),
			"channel":     rem.Channel,
			"operator_id": rem.OperatorID,
			"project_id":  rem.ProjectID,
			"fire_at":     rem.FireAt.UTC().Format(time.RFC3339),
			"content":     rem.Content,
		})
		_ = s.adminAuditRepo.Insert(ctx, &persistence.AdminAuditEntry{
			Principal: principal,
			Source:    "ui",
			Action:    "reminder.deleted",
			Target:    id,
			Before:    string(beforeJSON),
			IP:        clientIP(r),
			UserAgent: r.UserAgent(),
		})
	}
	http.Redirect(w, r, uiRefererDest(r, "/ui/projects"), http.StatusSeeOther)
}

func reminderCanResume(rem *persistence.Reminder, now time.Time) bool {
	_, err := reminders.ResumeAt(rem, now)
	return rem.Status == persistence.ReminderStatusPaused && !errors.Is(err, reminders.ErrTimePassed)
}

func reminderVisibleToUIRequest(r *http.Request, rem *persistence.Reminder) bool {
	if rem == nil {
		return false
	}
	// Admin-class requests see every reminder. admin.Middleware stamps
	// IsAdmin on EVERY /ui page (not just /ui/admin) for admin keys
	// AND session-admins, so this is the one check that covers both.
	// Regression 2026-06-06 (post auth-flip): without it, global
	// operator-owned rows (telegram:…) were invisible to the admin —
	// the dashboard rendered "No reminders" over a populated table.
	if admin.IsAdminFromContext(r.Context()) {
		return true
	}
	if rem.ProjectID != "" {
		return api.RequestAllowsProject(r, rem.ProjectID)
	}
	return api.RequestAllowsOperator(r, rem.OperatorID)
}
