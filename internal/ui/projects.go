// Code in this file was extracted from server.go to keep the
// per-page handlers grouped with their data types.

package ui

import (
	"context"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectarchive"
	"vornik.io/vornik/internal/registry"
)

// ProjectsData holds data for the projects list template.
type ProjectsData struct {
	Title       string
	CurrentPage string

	// Rows pairs each project with its pre-computed lifecycle
	// view (archive countdown, badge state). Pre-built so the
	// template stays declarative — no method calls / time math
	// inline.
	Rows []ProjectsListRow

	// MayCreate shows the ways to /ui/projects/new; ProjectsNew refuses the
	// others.
	MayCreate bool

	// Wizard drafts banner (Feature #2 Phase C). When the wizard
	// sessions repo is wired AND the current operator has any
	// uncommitted drafts, the page surfaces a "you have N
	// unfinished wizard drafts" banner with a deep-link to the
	// most-recent one. Zero/empty hides the banner.
	WizardDraftCount     int
	WizardLatestDraftID  string
	WizardLatestDraftAgo string // pre-rendered "5m ago"
	// ArchivedCount summarises how many of the Rows are
	// archived. The template renders a "N archived" footer
	// summary when > 0.
	ArchivedCount int
	// Delete-now outcome banners (archival design section H, 2026-10-14),
	// from the redirect's query: ?deleted=<id>, ?deleted=<id>&residue=1,
	// ?delete_pending=<id>. DeleteResidue is the sweeper's residue text,
	// shown only to a caller allowed to see that project.
	DeletedID       string
	DeletedUnused   []string // definitions kept that no project uses now (#1156)
	DeleteResidueID string
	DeleteResidue   string
	// DeleteResidueArtifacts / DeleteResidueReload say which steps the
	// residue names (?residue=artifacts,reload; section H.5).
	DeleteResidueArtifacts bool
	DeleteResidueReload    bool
	DeletePendingID        string
}

// ProjectsListRow is one card in the projects grid. Wraps the
// raw registry.Project with the pre-formatted lifecycle view
// that drives the "Archived" badge + countdown.
type ProjectsListRow struct {
	Project   *registry.Project
	Lifecycle ProjectLifecyclePanel
	// SetupComplete mirrors projectDoctor.QuickStatus(Project.ID) — a
	// cheap, non-network rollup of config_valid/secrets/schedule.
	// True (no badge) when the doctor isn't wired at all, so
	// deployments without it never show a false "incomplete".
	SetupComplete bool
}

// Projects renders the projects list page.
func (s *Server) Projects(w http.ResponseWriter, r *http.Request) {
	s.logger.Debug().
		Str("method", r.Method).
		Str("path", r.URL.Path).
		Msg("rendering projects page")

	var projects []*registry.Project
	if s.projectReg != nil {
		projects = s.projectReg.ListProjects()
	} else {
		s.logger.Warn().Msg("project registry is not configured for UI")
	}

	rows := make([]ProjectsListRow, 0, len(projects))
	archivedCount := 0
	for _, p := range projects {
		if p == nil {
			continue
		}
		if !api.RequestAllowsProject(r, p.ID) {
			continue
		}
		lc := buildProjectLifecyclePanel(p)
		if lc.IsArchived {
			archivedCount++
		}
		setupComplete := true
		if s.projectDoctor != nil {
			setupComplete = s.projectDoctor.QuickStatus(p.ID)
		}
		rows = append(rows, ProjectsListRow{Project: p, Lifecycle: lc, SetupComplete: setupComplete})
	}
	data := ProjectsData{
		Title:         "Projects",
		CurrentPage:   "projects",
		Rows:          rows,
		MayCreate:     mayCreate(r, "/projects/new"),
		ArchivedCount: archivedCount,
	}

	// Wizard drafts — best-effort, short timeout so a slow DB
	// doesn't stall the projects page. Gated on wizardEnabled so the
	// banner can't nag about drafts the operator can't resume when the
	// wizard feature is off (no chat provider).
	s.populateWizardDraftsBanner(r, &data)
	s.populateDeleteOutcomeBanner(r, &data)
	s.render(w, "projects.html", data)
}

// populateWizardDraftsBanner fills the wizard-drafts banner fields on the
// projects page. Best-effort with a short timeout so a slow DB doesn't stall
// the page. Gated on wizardEnabled (chat provider wired) so the banner can't
// nag about drafts the operator can't resume when the wizard feature is off;
// nil-safe on the sessions repo. Skips committed AND cancelled sessions — the
// banner counts only genuinely-unfinished drafts (a cancelled draft that kept
// nagging would defeat the wizard's cancel).
func (s *Server) populateWizardDraftsBanner(r *http.Request, data *ProjectsData) {
	if !s.wizardEnabled || s.wizardSessions == nil {
		return
	}
	operator := s.operatorIDForRequest(r)
	if operator == "" {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	rows, err := s.wizardDrafts(ctx, r, operator, 50)
	if err != nil {
		return
	}
	count := 0
	var latest *wizardDraftSummary
	for _, row := range rows {
		if row == nil || row.CommittedProjectID != nil || row.CancelledAt != nil {
			continue
		}
		count++
		if latest == nil || row.UpdatedAt.After(latest.UpdatedAt) {
			latest = &wizardDraftSummary{ID: row.ID, UpdatedAt: row.UpdatedAt}
		}
	}
	if count == 0 {
		return
	}
	data.WizardDraftCount = count
	if latest != nil {
		data.WizardLatestDraftID = latest.ID
		data.WizardLatestDraftAgo = humanAgo(latest.UpdatedAt)
	}
}

// wizardDrafts lists the person's drafts, and for a signed-in person also those
// from before #1442, which are stored under the shared name.
func (s *Server) wizardDrafts(ctx context.Context, r *http.Request, operator string, limit int) ([]*persistence.ProjectWizardSession, error) {
	rows, err := s.wizardSessions.ListByOperator(ctx, operator, limit)
	shared := api.SharedOwnerName(r, s.singleTenantOperatorID)
	if err != nil || shared == "" {
		return rows, err
	}
	old, err := s.wizardSessions.ListByOperator(ctx, shared, limit)
	return append(rows, old...), err
}

type wizardDraftSummary struct {
	ID        string
	UpdatedAt time.Time
}

// operatorIDForRequest names the person of the request, the key, or without
// sign-in the installation's single-user name; "" when nobody was authenticated.
func (s *Server) operatorIDForRequest(r *http.Request) string {
	return api.RequestOperatorIDOrSingleTenant(r, s.singleTenantOperatorID)
}

// populateDeleteOutcomeBanner fills the delete-now outcome banners from the
// redirect's query (archival design section H). The residue text comes from
// the sweeper's last outcome for the project, never from the URL.
func (s *Server) populateDeleteOutcomeBanner(r *http.Request, data *ProjectsData) {
	q := r.URL.Query()
	data.DeletePendingID = q.Get("delete_pending")
	id := q.Get("deleted")
	if id == "" {
		return
	}
	if q.Get("residue") == "" {
		data.DeletedID = id
		if rep, ok := s.archiveSweeper.(archiveOutcomeReporter); ok && api.RequestAllowsProject(r, id) {
			if o, ok := rep.LastOutcome(id); ok {
				data.DeletedUnused = o.Unused
			}
		}
		return
	}
	data.DeleteResidueID = id
	// Which steps were left undone (section H.5). "1" (and anything without a
	// step) is the artifact wording section H first shipped.
	for _, st := range strings.Split(q.Get("residue"), ",") {
		if st == string(projectarchive.ResidueReload) {
			data.DeleteResidueReload = true
		} else {
			data.DeleteResidueArtifacts = true
		}
	}
	if !api.RequestAllowsProject(r, id) {
		return
	}
	if rep, ok := s.archiveSweeper.(archiveOutcomeReporter); ok {
		if o, ok := rep.LastOutcome(id); ok && o.Residue != nil {
			data.DeleteResidue = o.Residue.Error()
		}
	}
}
