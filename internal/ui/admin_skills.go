package ui

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/skills"
	"vornik.io/vornik/internal/textutil"
)

// Knowledge-skill browser (EE UI surface — learning-loop design). Surveys
// the whole daemon-owned skill store across projects, filterable by
// maturity, and lets an authenticated operator approve/reject a skill and
// flip its cross-project (global) reach. This is an Enterprise
// convenience; the Community-Edition approval path is the Telegram review
// digest. Both route through skills.ApplyDecision so they can't diverge.

// adminSkillsPageLimit caps how many skills the browser loads per view.
const adminSkillsPageLimit = 500

// AdminSkillRow is one skill rendered to the browser table.
type AdminSkillRow struct {
	Version      int
	ProposedAt   string
	ReviewStatus string
	History      []AdminSkillRevision
	HistoryError string
	ID           string
	Name         string
	Description  string
	// Body is the FULL skill document, rendered in an expandable block so the
	// operator can read exactly what they're approving. Previously only a
	// truncated preview was shown, making informed approval impossible
	// (2026-07-08 operator report).
	Body       string
	ProjectID  string
	RepoScope  string
	Domain     string
	OriginTask string
	Maturity   string
	// Roles are the swarm roles this skill injects into (empty = any
	// role). Surfaced so the operator sees a skill's role scoping.
	Roles []string
	// IsGlobal drives the GLOBAL badge + the "affects ALL projects"
	// blast-radius label so the operator sees a skill's cross-project
	// reach before approving or while managing it.
	IsGlobal bool
	// Usage counters — let the operator watch a skill get picked up
	// (fired) and pay off (worked) across projects.
	UsageFired     int64
	UsageWorked    int64
	UsageCorrected int64
	// Rating is the human verdict on this skill's output, when a rollup could
	// be computed. Distinct from the usage counters above, which are the
	// APPLIED side only — half of a comparison, and the gap the rollup exists
	// to close. nil when no rollup repo is wired, or when it failed: an
	// optional advisory column must not take the browser down.
	Rating *AdminSkillRating
	// CanApprove/CanReject gate the action buttons by maturity.
	CanApprove bool
	CanReject  bool
}

// AdminSkillRevision renders a superseded body and its original proposal date.
type AdminSkillRevision struct {
	Version      int
	ProposedAt   string
	ReviewStatus string
	Body         string
}

// AdminSkillRating is the rollup badge for one skill.
//
// It carries the ARMS, not only the verdict, because the design refuses an
// aggregate without its counterfactual on every surface — and a badge is the
// easiest place to lose one.
type AdminSkillRating struct {
	Verdict string
	// Detail is the per-context line, one entry per (project, workflow),
	// pre-rendered because a template is the wrong place to decide when a
	// number may be shown.
	Detail []string
}

// AdminSkillTab is one maturity filter link with its live count.
type AdminSkillTab struct {
	Key    string // "" = all
	Label  string
	Count  int
	Active bool
}

// AdminSkillsData backs the admin_skills.html template.
type AdminSkillsData struct {
	adminCommonData
	Available bool
	Filter    string // the active maturity filter ("" = all)
	Tabs      []AdminSkillTab
	Rows      []AdminSkillRow
	Flash     string
	Error     string
}

// adminSkillMaturities is the tab order (besides "all").
var adminSkillMaturities = []struct{ Key, Label string }{
	{persistence.SkillMaturityDraft, "Pending review"},
	{persistence.SkillMaturityActive, "Active"},
	{persistence.SkillMaturityTrusted, "Trusted"},
	{persistence.SkillMaturityRetired, "Retired"},
}

// AdminSkills renders /ui/admin/skills (GET) and applies an
// approve/reject/set-reach decision (POST form).
func (s *Server) AdminSkills(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.adminSkillDecide(w, r)
		return
	}
	filter := normalizeSkillFilter(r.URL.Query().Get("maturity"))
	data := AdminSkillsData{
		adminCommonData: adminCommonData{Title: "Skills", CurrentPage: "admin-skills", IsAdmin: true},
		Available:       s.skillRepo != nil,
		Filter:          filter,
		Flash:           skillReviewFlash(r.URL.Query().Get("done")),
	}
	if !data.Available {
		s.render(w, "admin_skills.html", data)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	// One survey of the whole store powers both the per-maturity counts
	// (tabs) and the filtered rows — cheaper than a query per tab.
	all, err := s.skillRepo.ListAcrossProjects(ctx, nil, adminSkillsPageLimit)
	if err != nil {
		s.logger.Warn().Err(err).Msg("admin skills: list failed")
		data.Error = "Skills could not be loaded (the database did not answer in time). Reload the page."
		s.render(w, "admin_skills.html", data)
		return
	}

	counts := map[string]int{}
	for _, sk := range all {
		counts[sk.Maturity]++
	}
	data.Tabs = append(data.Tabs, AdminSkillTab{Key: "", Label: "Current", Count: len(all) - counts[persistence.SkillMaturityRetired], Active: filter == ""})
	for _, m := range adminSkillMaturities {
		data.Tabs = append(data.Tabs, AdminSkillTab{
			Key: m.Key, Label: m.Label, Count: counts[m.Key], Active: filter == m.Key,
		})
	}

	for _, sk := range all {
		if filter == "" && sk.Maturity == persistence.SkillMaturityRetired {
			continue
		}
		if filter != "" && sk.Maturity != filter {
			continue
		}
		row := AdminSkillRow{
			Version: sk.Version, ProposedAt: skills.ProposalDate(sk.ProposedAt, sk.ProposalDateEstimated),
			ReviewStatus: sk.Maturity,
			ID:           sk.ID, Name: sk.Name, Description: sk.Description,
			Body:      strings.TrimSpace(sk.Body),
			ProjectID: sk.ProjectID, RepoScope: sk.RepoScope, Domain: sk.Domain,
			OriginTask: sk.OriginTask, Maturity: sk.Maturity, IsGlobal: sk.IsGlobal,
			Roles:      sk.Roles,
			UsageFired: sk.UsageFired, UsageWorked: sk.UsageWorked, UsageCorrected: sk.UsageCorrected,
			// Approve promotes draft/retired → active; Reject/retire is a
			// no-op-to-show on an already-retired skill.
			CanApprove: sk.Maturity != persistence.SkillMaturityActive && sk.Maturity != persistence.SkillMaturityTrusted,
			CanReject:  sk.Maturity != persistence.SkillMaturityRetired,
			Rating:     s.skillRatingBadge(r.Context(), sk.ID),
		}
		if sk.Maturity == persistence.SkillMaturityDraft {
			row.ReviewStatus = "Pending review"
		}
		history, historyErr := s.skillRepo.ListVersions(ctx, sk.ID)
		if historyErr != nil {
			row.HistoryError = "Revision history unavailable"
		} else {
			for _, v := range history {
				status := "Archived (" + v.Maturity + ")"
				if v.Maturity == persistence.SkillMaturityDraft {
					status = "Superseded by v" + strconv.Itoa(sk.Version)
				}
				row.History = append(row.History, AdminSkillRevision{Version: v.Version, ProposedAt: skills.ProposalDate(v.ProposedAt, v.ProposalDateEstimated), ReviewStatus: status, Body: v.Body})
			}
		}
		data.Rows = append(data.Rows, row)
	}
	s.render(w, "admin_skills.html", data)
}

// normalizeSkillFilter maps a query value to a known maturity or "" (all).
func normalizeSkillFilter(v string) string {
	switch strings.TrimSpace(v) {
	case persistence.SkillMaturityDraft, persistence.SkillMaturityActive,
		persistence.SkillMaturityTrusted, persistence.SkillMaturityRetired:
		return v
	default:
		return ""
	}
}

// adminSkillDecide handles the approve/reject/set-reach form POST.
func (s *Server) adminSkillDecide(w http.ResponseWriter, r *http.Request) {
	if s.skillRepo == nil {
		http.Error(w, "skill store not wired", http.StatusNotImplemented)
		return
	}
	_ = r.ParseForm()
	// Preserve the operator's current tab across the redirect.
	back := "/ui/admin/skills"
	if f := normalizeSkillFilter(r.FormValue("maturity")); f != "" {
		back += "?maturity=" + url.QueryEscape(f)
	}
	redirect := func(done string) {
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		http.Redirect(w, r, back+sep+"done="+done, http.StatusSeeOther)
	}

	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	// set-global / set-project flip cross-project reach without touching
	// maturity (LLD 2026-07-07-cross-project-global-skills). Routes through
	// the same SkillRepository.SetGlobal the CLI/companion use, so the
	// surfaces can't diverge.
	switch r.FormValue("action") {
	case "set-global", "set-project":
		if err := s.skillRepo.SetGlobal(ctx, id, r.FormValue("action") == "set-global"); err != nil {
			redirect("error")
			return
		}
		redirect("reach-updated")
		return
	}

	decision := skills.Approve
	if r.FormValue("action") == "reject" {
		decision = skills.Reject
	}
	version, parseErr := strconv.Atoi(r.FormValue("version"))
	if parseErr != nil || version <= 0 {
		redirect("review-current-proposal")
		return
	}
	outcome, err := skills.ApplyDecisionForVersion(ctx, s.skillRepo, id, version, decision)
	if err != nil {
		if errors.Is(err, persistence.ErrSkillRevisionConflict) {
			redirect("superseded")
			return
		}
		s.logger.Warn().Err(err).Str("skill_id", id).Int("version", version).Str("action", r.FormValue("action")).Msg("skill review: decision failed")
		redirect("review-failed")
		return
	}
	redirect(outcome)
}

func skillBodyPreview(body string, n int) string {
	body = strings.TrimSpace(body)
	if len(body) <= n {
		return body
	}
	return textutil.TruncateBytes(body, n) + "…"
}

func skillReviewFlash(done string) string {
	switch done {
	case "review-failed":
		return "Skill review could not be saved; no approval was confirmed. Refresh and retry."
	case "superseded":
		return "Superseded by a newer revision; review its version and proposal date below."
	case "review-current-proposal":
		return "This review has no revision; open the current proposal before approving."
	default:
		return done
	}
}
