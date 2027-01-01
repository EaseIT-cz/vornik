package ui

// Project archive / unarchive / delete-now handlers. The lifecycle
// state lives in the project YAML's `lifecycle:` block (status,
// archivedAt, scheduledDeleteAt, reason, archivedBy). Archive sets
// the block; unarchive removes it; delete-now zeroes the grace
// period so the sweeper picks the project up on its next tick.
//
// See https://docs.vornik.io

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/configlock"
	"vornik.io/vornik/internal/fieldguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectarchive"
	"vornik.io/vornik/internal/safepath"
)

// defaultArchiveGraceDuration is the per-project grace window
// when the operator doesn't pass an explicit ?grace= override.
// Seven days matches the requested default; the form on the
// project-detail page offers a small set of presets but the
// backend accepts any positive duration.
const defaultArchiveGraceDuration = 7 * 24 * time.Hour

// minArchiveGraceDuration prevents an accidental "instant delete"
// via the archive form. delete-now is a separate endpoint with its
// own confirmation prompt — archive itself always gives a window.
const minArchiveGraceDuration = 1 * time.Minute

// archiveGracePresets drives the UI's select widget so operators
// can pick a sensible window without typing a duration. The
// archive form accepts free-form input too (?grace=14d / 336h /
// 90m); the parser below handles the suffix list.
var archiveGracePresets = []ArchiveGracePreset{
	{Label: "1 day", Value: "1d"},
	{Label: "7 days (default)", Value: "7d"},
	{Label: "30 days", Value: "30d"},
	{Label: "90 days", Value: "90d"},
}

// ArchiveGracePreset is one option in the archive form's grace
// selector. Exposed via project_detail data so the template
// stays declarative.
type ArchiveGracePreset struct {
	Label string
	Value string
}

// ProjectArchive flips a project's lifecycle to archived and
// schedules its deletion. POST /ui/projects/{id}/archive with
// form fields: grace (e.g. "7d"), reason (optional).
//
// On success: writes the YAML with the new lifecycle block,
// reloads the registry, and redirects back to the project detail
// page so the operator sees the banner immediately.
func (s *Server) ProjectArchive(w http.ResponseWriter, r *http.Request, projectID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireOwnerSurface(w, r, api.SurfaceProjectLifecycle, api.LifecycleRefusal) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "failed to parse form: "+err.Error(), http.StatusBadRequest)
		return
	}

	graceRaw := strings.TrimSpace(r.FormValue("grace"))
	grace, err := parseGraceDuration(graceRaw)
	if err != nil {
		http.Error(w, "invalid grace duration: "+err.Error(), http.StatusBadRequest)
		return
	}
	if grace < minArchiveGraceDuration {
		http.Error(w, "grace must be at least 1 minute — use delete-now for instant deletion", http.StatusBadRequest)
		return
	}

	reason := strings.TrimSpace(r.FormValue("reason"))
	principal := adminPrincipal(r)
	if principal == "" || principal == "unknown" {
		// Best-effort fallback — the YAML field captures provenance
		// for the audit trail; a blank value is acceptable.
		principal = ""
	}

	// Preferred path: delegate to the shared lifecycle service so
	// UI + REST API land identical mutations. Falls back to the
	// legacy inline path when the service isn't wired (keeps the
	// existing test fixtures working).
	if s.archiveLifecycle != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		snap, err := s.archiveLifecycle.Archive(ctx, projectID, ArchiveLifecycleInput{
			Grace: grace, Reason: reason, Principal: principal,
		})
		if err != nil {
			http.Error(w, "failed to archive project: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.writeProjectLifecycleAudit(r, "project.archive", projectID, map[string]any{
			"grace":               grace.String(),
			"scheduled_delete_at": snap.ScheduledDeleteAt.Format(time.RFC3339),
			"reason":              reason,
		})
		http.Redirect(w, r, "/ui/projects/"+projectID+"?archived=1", http.StatusSeeOther)
		return
	}

	now := time.Now().UTC()
	deleteAt := now.Add(grace)
	if err := s.applyLifecyclePatches(r.Context(), projectID, []yamlPatch{
		{Path: []string{"lifecycle", "status"}, Value: "archived"},
		{Path: []string{"lifecycle", "archivedAt"}, Value: now.Format(time.RFC3339)},
		{Path: []string{"lifecycle", "scheduledDeleteAt"}, Value: deleteAt.Format(time.RFC3339)},
		{Path: []string{"lifecycle", "reason"}, Value: reason, RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "archivedBy"}, Value: principal, RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "restrictedDeletionConfirmedBy"}, Value: "", RemoveIfEmpty: true},
	}); err != nil {
		http.Error(w, "failed to archive project: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.writeProjectLifecycleAudit(r, "project.archive", projectID, map[string]any{
		"grace":               grace.String(),
		"scheduled_delete_at": deleteAt.Format(time.RFC3339),
		"reason":              reason,
	})

	http.Redirect(w, r, "/ui/projects/"+projectID+"?archived=1", http.StatusSeeOther)
}

// ProjectUnarchive clears the lifecycle block, returning the
// project to the active state. POST /ui/projects/{id}/unarchive.
// No-op (still redirects) if the project wasn't archived — easier
// than a separate guard, and the UI only renders the button when
// the project IS archived.
func (s *Server) ProjectUnarchive(w http.ResponseWriter, r *http.Request, projectID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireOwnerSurface(w, r, api.SurfaceProjectLifecycle, api.LifecycleRefusal) {
		return
	}
	if s.archiveLifecycle != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := s.archiveLifecycle.Unarchive(ctx, projectID); err != nil {
			http.Error(w, "failed to unarchive project: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.writeProjectLifecycleAudit(r, "project.unarchive", projectID, nil)
		http.Redirect(w, r, "/ui/projects/"+projectID+"?unarchived=1", http.StatusSeeOther)
		return
	}
	if err := s.applyLifecyclePatches(r.Context(), projectID, []yamlPatch{
		{Path: []string{"lifecycle", "status"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "archivedAt"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "scheduledDeleteAt"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "reason"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "archivedBy"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "restrictedDeletionConfirmedBy"}, Value: "", RemoveIfEmpty: true},
	}); err != nil {
		http.Error(w, "failed to unarchive project: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// Also remove the now-empty `lifecycle:` key so the YAML stays
	// tidy for projects that have never been archived.
	if err := s.removeEmptyLifecycleMap(r.Context(), projectID); err != nil {
		s.logger.Warn().Err(err).Str("project_id", projectID).Msg("unarchive: failed to prune empty lifecycle map")
	}

	s.writeProjectLifecycleAudit(r, "project.unarchive", projectID, nil)
	http.Redirect(w, r, "/ui/projects/"+projectID+"?unarchived=1", http.StatusSeeOther)
}

// ProjectDeleteNow shortens the grace window to ~now so the
// sweeper picks the project up on its next tick. POST
// /ui/projects/{id}/delete-now. Requires the project to already be
// archived — instant deletion of an active project would skip the
// "are you sure" moment the archive flow gives the operator.
//
// We don't synchronously call the deleter here; the sweeper is the
// single point of deletion so audit, reload, and error handling
// share one code path.
func (s *Server) ProjectDeleteNow(w http.ResponseWriter, r *http.Request, projectID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireOwnerSurface(w, r, api.SurfaceProjectLifecycle, api.LifecycleRefusal) {
		return
	}
	if s.projectReg == nil {
		http.Error(w, "registry not wired", http.StatusServiceUnavailable)
		return
	}
	p := s.projectReg.GetProject(projectID)
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if !p.IsArchived() {
		http.Error(w, "project must be archived before delete-now (use /archive first)", http.StatusConflict)
		return
	}

	// Wait for the wipe's outcome when the lifecycle service can report it,
	// so a failed wipe lands the operator on the project page — whose banner
	// names the error — instead of the list as if it had worked (GitHub #365).
	if waiter, ok := s.archiveLifecycle.(archiveDeleteWaiter); ok {
		wait := projectarchive.DefaultDeleteNowWait
		ctx, cancel := context.WithTimeout(r.Context(), wait+5*time.Second)
		defer cancel()
		confirmedBy := ""
		if r.FormValue("confirm_restricted") == "true" {
			confirmedBy = lifecyclePrincipal(r)
		}
		res, err := waiter.DeleteNowAndWait(ctx, projectID, p.IsArchived(), wait, confirmedBy)
		if held := projectarchive.Restricted(err, res.Err); held != nil {
			// The archived banner says how many and offers the confirmation.
			s.writeProjectLifecycleAudit(r, "project.delete-now", projectID, map[string]any{
				"outcome": "restricted", "restricted_people": held.People, "restricted_records": held.Records,
			})
			http.Redirect(w, r, "/ui/projects/"+projectID+"?delete_restricted=1", http.StatusSeeOther)
			return
		}
		if err != nil {
			http.Error(w, "failed to shorten grace: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.writeProjectLifecycleAudit(r, "project.delete-now", projectID, map[string]any{
			"scheduled_delete_at": time.Now().UTC().Format(time.RFC3339),
			"outcome":             string(res.State),
			"confirm_restricted":  confirmedBy != "",
		})
		switch res.State {
		case projectarchive.DeleteNowFailed:
			http.Redirect(w, r, "/ui/projects/"+projectID+"?delete_failed=1", http.StatusSeeOther)
		case projectarchive.DeleteNowDeletedWithErrors:
			// The project's YAML is gone, so its page would 404: the list
			// carries the residue banner, worded per step (archival design
			// section H, H.5).
			http.Redirect(w, r, "/ui/projects?deleted="+url.QueryEscape(projectID)+"&residue="+residueQuery(res.Err), http.StatusSeeOther)
		case projectarchive.DeleteNowPending:
			http.Redirect(w, r, "/ui/projects?delete_pending="+url.QueryEscape(projectID), http.StatusSeeOther)
		default:
			http.Redirect(w, r, "/ui/projects?deleted="+url.QueryEscape(projectID), http.StatusSeeOther)
		}
		return
	}

	if s.archiveLifecycle != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := s.archiveLifecycle.ScheduleDeleteNow(ctx, projectID, p.IsArchived()); err != nil {
			http.Error(w, "failed to shorten grace: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.writeProjectLifecycleAudit(r, "project.delete-now", projectID, map[string]any{
			"scheduled_delete_at": time.Now().UTC().Format(time.RFC3339),
		})
		http.Redirect(w, r, "/ui/projects?deleted="+projectID, http.StatusSeeOther)
		return
	}

	now := time.Now().UTC()
	if err := s.applyLifecyclePatches(r.Context(), projectID, []yamlPatch{
		{Path: []string{"lifecycle", "scheduledDeleteAt"}, Value: now.Format(time.RFC3339)},
	}); err != nil {
		http.Error(w, "failed to shorten grace: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.writeProjectLifecycleAudit(r, "project.delete-now", projectID, map[string]any{
		"scheduled_delete_at": now.Format(time.RFC3339),
	})

	// Best-effort: kick the sweeper if wired, so the operator
	// doesn't sit through up to one tick interval. The sweeper is
	// idempotent so a redundant nudge is safe.
	if s.archiveSweeper != nil {
		go s.archiveSweeper.SweepNow(r.Context())
	}

	http.Redirect(w, r, "/ui/projects?deleted="+projectID, http.StatusSeeOther)
}

// applyLifecyclePatches reads the project YAML, applies the given
// patches via the surgical yaml.Node patcher (preserves comments
// + sibling keys), writes the result atomically, and reloads the
// registry. Used by archive / unarchive / delete-now.
func (s *Server) applyLifecyclePatches(ctx context.Context, projectID string, patches []yamlPatch) error {
	return s.applyProjectPatches(ctx, projectID, lifecyclePatchGuard, patches)
}

// applyProjectPatches is the shared project-YAML mutation primitive: it
// validates the patch set against a field-allowlist guard, reads the
// project YAML, applies the patches via the surgical yaml.Node patcher
// (preserving comments + sibling keys), writes the result atomically, and
// reloads the registry. The guard is the per-caller chokepoint — a lifecycle
// caller passes lifecyclePatchGuard, the git toggle passes gitPatchGuard —
// so a stray patch can never ride one path into another path's fields.
func (s *Server) applyProjectPatches(ctx context.Context, projectID string, guard *fieldguard.Guard, patches []yamlPatch) error {
	// Field-allowlist guard: refuse before touching the file so a stray
	// patch can't corrupt a protected field.
	if err := guard.Check(topLevelPatchKeys(patches)); err != nil {
		return fmt.Errorf("project patch refused: %w", err)
	}
	res, err := s.rewriteProjectYAML(ctx, projectID, "project "+projectID+" lifecycle", func(existing []byte) ([]byte, error) {
		return applyYAMLPatches(existing, patches)
	})
	if err != nil {
		return err
	}
	if res.Level == "error" {
		return fmt.Errorf("reload registry: %s", res.Message)
	}
	return nil
}

// rewriteProjectYAML changes one project file: it reads it, lets edit return the
// new text, backs the old one up, writes and reloads, all under the process's
// config-write lock (operations design §6.9, GitHub #676). What edit reads is
// therefore what gets replaced. A caller must not hold the lock: configlock is a
// plain mutex, and a second Lock would deadlock. After an error nothing was
// written; a failed reload is in the result.
func (s *Server) rewriteProjectYAML(ctx context.Context, projectID, reason string, edit func(existing []byte) ([]byte, error)) (reloadResult, error) {
	var none reloadResult
	unlock, err := configlock.LockAsWriter(ctx) // refused on a non-writer daemon (#681)
	if err != nil {
		return none, err
	}
	defer unlock()
	// CodeQL go/path-injection (2026-07-18): confine the user-supplied id under
	// the config tree via the safepath primitive, replacing the old
	// strings.Contains guard which was not a recognised barrier (missed
	// backslash / ".." cases).
	cleanID, err := safepath.CleanPathComponent(projectID)
	if err != nil {
		return none, fmt.Errorf("invalid project id")
	}
	configDir := s.configDir()
	if configDir == "" {
		return none, fmt.Errorf("registry config directory not configured")
	}
	path, err := projectFilePath(configDir, cleanID)
	if err != nil {
		return none, err
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return none, fmt.Errorf("read project yaml: %w", err)
	}
	next, err := edit(existing)
	if err != nil {
		return none, fmt.Errorf("apply patches: %w", err)
	}
	if _, err := writeProjectConfigAtomic(path, next); err != nil {
		return none, fmt.Errorf("write project yaml: %w", err)
	}
	return s.applyConfigEdit(reason), nil
}

// removeEmptyLifecycleMap deletes a `lifecycle:` key with no
// remaining children — keeps the YAML diff small after an
// unarchive (which removes every sub-field). Best-effort: a failed
// prune doesn't fail the unarchive (the registry already treats
// an empty lifecycle as active).
func (s *Server) removeEmptyLifecycleMap(ctx context.Context, projectID string) error {
	// The read, write and reload hold the process's config-write lock
	// (operations design §6.9, GitHub #676). A caller must not hold it:
	// configlock is a plain mutex, and a second Lock would deadlock.
	unlock, err := configlock.LockAsWriter(ctx) // refused on a non-writer daemon (#681)
	if err != nil {
		return err
	}
	defer unlock()
	// CodeQL go/path-injection (2026-07-18): validate the id before joining it
	// into the config tree; this best-effort prune had no guard of its own.
	cleanID, err := safepath.CleanPathComponent(projectID)
	if err != nil {
		return fmt.Errorf("invalid project id")
	}
	configDir := s.configDir()
	path, err := projectFilePath(configDir, cleanID)
	if err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	patched, err := applyYAMLPatches(existing, []yamlPatch{
		// Cheap heuristic: if lifecycle.status is removable
		// (empty), and we've already removed every leaf, the
		// patcher's RemoveIfEmpty on the parent path itself
		// would be the cleanest expression — but the current
		// patcher only operates on leaves. Re-set lifecycle.x
		// to empty and the leaf removal step prunes them; the
		// parent mapping may stay empty. Cleanup-on-empty would
		// need a richer patcher. For now the empty `lifecycle: {}`
		// is harmless and operator-readable as "no archive
		// state".
		{Path: []string{"lifecycle", "_placeholder"}, Value: "", RemoveIfEmpty: true},
	})
	if err != nil {
		return err
	}
	if _, err := writeProjectConfigAtomic(path, patched); err != nil {
		return err
	}
	return nil
}

// lifecyclePrincipal names who archives or deletes, for the audit log.
func lifecyclePrincipal(r *http.Request) string {
	if p := adminPrincipal(r); p != "" && p != "unknown" {
		return p
	}
	return "ui-admin"
}

// writeProjectLifecycleAudit best-effort writes an admin-audit row
// for archive / unarchive / delete-now. Nil-safe when the audit
// repo isn't wired.
func (s *Server) writeProjectLifecycleAudit(r *http.Request, action, projectID string, extras map[string]any) {
	if s.adminAuditRepo == nil {
		return
	}
	principal := lifecyclePrincipal(r)
	after := `{"project_id":"` + projectID + `"`
	for k, v := range extras {
		after += `,"` + k + `":` + strconv.Quote(fmt.Sprint(v))
	}
	after += `}`
	_ = s.adminAuditRepo.Insert(r.Context(), &persistence.AdminAuditEntry{
		Principal: principal,
		Source:    "ui",
		Action:    action,
		Target:    projectID,
		After:     after,
		IP:        clientIP(r),
		UserAgent: r.UserAgent(),
	})
}

// parseGraceDuration parses operator-supplied grace strings. Accepts:
//
//   - empty / "default" → defaultArchiveGraceDuration (7d).
//   - "<n>d" → n days.
//   - any duration time.ParseDuration accepts (1h, 30m, 168h, ...).
//
// Days aren't a standard time.ParseDuration unit so we handle them
// explicitly — operators think in days when archiving.
func parseGraceDuration(raw string) (time.Duration, error) {
	if raw == "" || raw == "default" {
		return defaultArchiveGraceDuration, nil
	}
	if strings.HasSuffix(raw, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil {
			return 0, fmt.Errorf("expected <N>d, got %q", raw)
		}
		if n < 0 {
			return 0, fmt.Errorf("negative grace not allowed")
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("negative grace not allowed")
	}
	return d, nil
}

// residueQuery is the residue redirect parameter: the residue's steps,
// comma-joined ("artifacts", "reload", "artifacts,reload"), or "1" when the
// residue names no step (the value section H first shipped).
func residueQuery(err error) string {
	steps := projectarchive.ResidueSteps(err)
	if len(steps) == 0 {
		return "1"
	}
	names := make([]string, 0, len(steps))
	for _, st := range steps {
		names = append(names, string(st))
	}
	return strings.Join(names, ",")
}
