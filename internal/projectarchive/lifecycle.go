package projectarchive

// Lifecycle-mutation service shared by the UI handlers and the
// REST API. Owns the "write a `lifecycle:` block into the
// project YAML + reload the registry" flow so both surfaces
// (UI form POST + JSON API POST) go through one implementation
// — same audit shape, same reload semantics, same atomic write.
//
// The YAML patch step is injected via the YAMLPatcher callback
// so the projectarchive package doesn't depend on the UI
// package's surgical patcher (and vice versa — the UI keeps
// its existing patcher unchanged).

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"vornik.io/vornik/internal/atomicfile"
	"vornik.io/vornik/internal/configlock"
	"vornik.io/vornik/internal/persistence"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/safepath"
)

// projectYAMLPath validates projectID as a single safe path component and
// returns the confined <ConfigDir>/projects/<id>.yaml path. CodeQL
// go/path-injection barrier (2026-07-18): the shared builder for this service's
// project-file paths, replacing the ad-hoc strings.ContainsAny guard + raw
// filepath.Join at the call sites (which CodeQL did not recognise as barriers
// and which missed the ".." form).
func (s *LifecycleService) projectYAMLPath(projectID string) (string, error) {
	cleanID, err := safepath.CleanPathComponent(projectID)
	if err != nil {
		return "", fmt.Errorf("invalid project id %q: %w", projectID, err)
	}
	return safepath.JoinUnder(s.ConfigDir, "projects", cleanID+".yaml")
}

// DefaultGraceDuration is the archive-flow grace window when the
// caller doesn't pass a duration. Matches the operator-requested
// default from the original archive feature spec.
const DefaultGraceDuration = 7 * 24 * time.Hour

// MinGraceDuration prevents an accidental "instant delete" via
// the archive flow. delete-now is the separate path that
// shortens the window to ~now.
const MinGraceDuration = 1 * time.Minute

// MaxGraceDuration prevents an LLM-driven archive call from
// scheduling a "delete in 100 years" — defensive only; operator
// intent rarely exceeds a quarter.
const MaxGraceDuration = 365 * 24 * time.Hour

// PatchOp is one mutation against a project YAML's mapping.
// Path walks into nested mappings; Value is the new leaf scalar
// (string/bool/int); RemoveIfEmpty deletes the key when Value is
// the zero value of its type. Mirrors the UI package's yamlPatch
// shape; defined here so the API caller doesn't have to import
// the UI package.
type PatchOp struct {
	Path          []string
	Value         any
	RemoveIfEmpty bool
}

// YAMLPatcher applies a list of patches to a YAML document and
// returns the rewritten bytes. UI's applyYAMLPatches satisfies
// this contract; the service depends on the interface rather
// than the concrete UI helper to keep the package boundary
// clean.
type YAMLPatcher func(content []byte, patches []PatchOp) ([]byte, error)

// Reloader is called after a successful YAML mutation so the
// daemon's in-memory registry picks up the change. nil-tolerant
// at the call site — when no reloader is wired, the service
// returns nil and the operator restarts the daemon for the
// change to take effect.
type Reloader func(ctx context.Context) error

// LifecycleService owns the archive / unarchive / delete-now
// flow. Construct via NewLifecycleService once per daemon; the
// UI Server + API Server share the same instance.
type LifecycleService struct {
	ConfigDir string
	Patcher   YAMLPatcher
	Reload    Reloader
	// Sweeper is the heartbeat the service kicks after a
	// delete-now action so the project gets wiped within a
	// second instead of waiting for the next regular tick.
	// Nil-safe — when not wired the project is wiped on the
	// next scheduled sweep (default 1h).
	Sweeper interface{ SweepNow(ctx context.Context) }
	// RestrictedRecords counts the project's records under a restriction, so that
	// delete-now can refuse before it changes the schedule. The sweeper asks
	// again; without this function its refusal is the answer.
	RestrictedRecords func(ctx context.Context, projectID string, since time.Time) (persistence.RestrictedRecords, error)
}

// ArchiveInput carries the operator-supplied params for an
// archive call. Grace defaults to DefaultGraceDuration when
// zero. Reason / Principal are optional, recorded in the YAML
// for the audit trail.
type ArchiveInput struct {
	Grace     time.Duration
	Reason    string
	Principal string
}

// LifecycleSnapshot summarises the post-mutation state for the
// caller's response. The UI uses ScheduledDeleteAt for the
// redirect banner; the API echoes it back in the JSON response.
type LifecycleSnapshot struct {
	Status            string
	ArchivedAt        time.Time
	ScheduledDeleteAt time.Time
	Reason            string
	ArchivedBy        string
}

// Archive flips the project YAML's lifecycle.status to archived
// + schedules its deletion. Returns the resolved snapshot so the
// caller can render the operator-visible response.
func (s *LifecycleService) Archive(ctx context.Context, projectID string, in ArchiveInput) (LifecycleSnapshot, error) {
	if err := s.checkPrereqs(projectID); err != nil {
		return LifecycleSnapshot{}, err
	}
	grace := in.Grace
	if grace == 0 {
		grace = DefaultGraceDuration
	}
	if grace < MinGraceDuration {
		return LifecycleSnapshot{}, fmt.Errorf("grace must be at least %s (use delete-now for instant deletion)", MinGraceDuration)
	}
	if grace > MaxGraceDuration {
		return LifecycleSnapshot{}, fmt.Errorf("grace exceeds maximum %s", MaxGraceDuration)
	}

	now := time.Now().UTC()
	deleteAt := now.Add(grace)
	reason := strings.TrimSpace(in.Reason)
	principal := strings.TrimSpace(in.Principal)

	if err := s.applyPatches(ctx, projectID, []PatchOp{
		{Path: []string{"lifecycle", "status"}, Value: "archived"},
		{Path: []string{"lifecycle", "archivedAt"}, Value: now.Format(time.RFC3339)},
		{Path: []string{"lifecycle", "scheduledDeleteAt"}, Value: deleteAt.Format(time.RFC3339)},
		{Path: []string{"lifecycle", "reason"}, Value: reason, RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "archivedBy"}, Value: principal, RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "restrictedDeletionConfirmedBy"}, Value: "", RemoveIfEmpty: true},
	}); err != nil {
		return LifecycleSnapshot{}, fmt.Errorf("archive: %w", err)
	}
	if err := s.reloadIfWired(ctx); err != nil {
		return LifecycleSnapshot{}, fmt.Errorf("archive saved but reload failed: %w", err)
	}
	return LifecycleSnapshot{
		Status:            "archived",
		ArchivedAt:        now,
		ScheduledDeleteAt: deleteAt,
		Reason:            reason,
		ArchivedBy:        principal,
	}, nil
}

// Unarchive clears the lifecycle block, restoring the project
// to active. Idempotent on already-active projects.
func (s *LifecycleService) Unarchive(ctx context.Context, projectID string) error {
	if err := s.checkPrereqs(projectID); err != nil {
		return err
	}
	patches := []PatchOp{
		{Path: []string{"lifecycle", "status"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "archivedAt"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "scheduledDeleteAt"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "reason"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "archivedBy"}, Value: "", RemoveIfEmpty: true},
		{Path: []string{"lifecycle", "restrictedDeletionConfirmedBy"}, Value: "", RemoveIfEmpty: true},
	}
	if err := s.applyPatches(ctx, projectID, patches); err != nil {
		return fmt.Errorf("unarchive: %w", err)
	}
	if err := s.reloadIfWired(ctx); err != nil {
		return fmt.Errorf("unarchive saved but reload failed: %w", err)
	}
	return nil
}

// ScheduleDeleteNow rewinds scheduledDeleteAt to ~now so the
// next sweeper tick (or the synchronous Kick) wipes the project.
// Refuses when the project isn't already archived — operators
// must go through the archive flow first.
func (s *LifecycleService) ScheduleDeleteNow(ctx context.Context, projectID string, isArchived bool) error {
	return s.scheduleDeleteNow(ctx, projectID, isArchived, "")
}

// scheduleDeleteNow is ScheduleDeleteNow with who confirmed that records under a
// restriction go too. Empty: not confirmed, and a project with such records
// is refused with a RestrictedError (GitHub #1474).
func (s *LifecycleService) scheduleDeleteNow(ctx context.Context, projectID string, isArchived bool, confirmedBy string) error {
	if err := s.checkPrereqs(projectID); err != nil {
		return err
	}
	if !isArchived {
		return fmt.Errorf("delete-now requires project to be archived first")
	}
	if confirmedBy == "" && s.RestrictedRecords != nil {
		held, err := s.RestrictedRecords(ctx, projectID, time.Time{})
		if err != nil {
			return fmt.Errorf("delete-now: %w", err)
		}
		if held.Records > 0 {
			return &RestrictedError{RestrictedRecords: held}
		}
	}
	// With fractions of a second: the confirmation covers the restrictions in
	// force at this moment and none that is set later in the same second.
	now := time.Now().UTC()
	if err := s.applyPatches(ctx, projectID, []PatchOp{
		{Path: []string{"lifecycle", "scheduledDeleteAt"}, Value: now.Format(time.RFC3339Nano)},
		{Path: []string{"lifecycle", "restrictedDeletionConfirmedBy"}, Value: confirmedBy, RemoveIfEmpty: true},
	}); err != nil {
		return fmt.Errorf("delete-now: %w", err)
	}
	if err := s.reloadIfWired(ctx); err != nil {
		return fmt.Errorf("delete-now saved but reload failed: %w", err)
	}
	if s.Sweeper != nil {
		// Asynchronous so the caller doesn't block on the
		// full DB+blob+YAML wipe.
		go s.Sweeper.SweepNow(context.Background())
	}
	return nil
}

// DeleteNowState is what DeleteNowAndWait can say about the wipe it kicked.
type DeleteNowState string

const (
	// DeleteNowDeleted means the sweeper finished every step for the project.
	DeleteNowDeleted DeleteNowState = "deleted"
	// DeleteNowFailed means the sweeper attempted the project and failed; Err says
	// why. The project stays archived and the next tick retries.
	DeleteNowFailed DeleteNowState = "failed"
	// DeleteNowDeletedWithErrors means the project was removed (DB rows and
	// YAML gone) but a later step was not done; Err is that residue (archival
	// design section H), and ResidueSteps(Err) says which: artifact blobs may
	// remain under the project's prefix (nothing retries them), and/or the
	// registry reload failed (the next tick completes the deletion). The
	// project.delete.partial audit row records it. Word it with
	// ResidueWarning.
	DeleteNowDeletedWithErrors DeleteNowState = "deleted_with_errors"
	// DeleteNowPending means no outcome within the wait (a long wipe, a replica
	// that is not the leader, or a sweeper that cannot report). Never
	// "deleted".
	DeleteNowPending DeleteNowState = "pending"
)

// DeleteNowResult is DeleteNowAndWait's answer.
type DeleteNowResult struct {
	State DeleteNowState
	Err   error
	// Unused is DeleteOutcome.Unused.
	Unused []string
}

// DefaultDeleteNowWait bounds how long a delete-now request waits for the
// sweeper's outcome before answering pending.
const DefaultDeleteNowWait = 20 * time.Second

// outcomeWaiter is the part of *Sweeper that reports outcomes; a Sweeper
// without it (a test double, an older wiring) yields pending.
type outcomeWaiter interface {
	OutcomeSeq() uint64
	WaitOutcome(ctx context.Context, projectID string, afterSeq uint64) (DeleteOutcome, bool)
}

// DeleteNowAndWait is ScheduleDeleteNow followed by a bounded wait for the
// sweeper's outcome for this project, so the caller is told whether the wipe
// worked (GitHub #365: a failed wipe used to be answered "scheduled" on every
// surface).
//
// The outcome sequence is read BEFORE the YAML rewind and the kick: a wipe
// fast enough to finish before this function reads it again is then still an
// outcome "after" the captured point. Reading it after the kick would miss
// that outcome and answer pending for a finished wipe (review F3).
//
// confirmedBy names the person who confirmed that records under a restriction
// go too; empty is no confirmation (GitHub #1474).
func (s *LifecycleService) DeleteNowAndWait(ctx context.Context, projectID string, isArchived bool, wait time.Duration, confirmedBy string) (DeleteNowResult, error) {
	var w outcomeWaiter
	var after uint64
	if s != nil {
		if ow, ok := s.Sweeper.(outcomeWaiter); ok {
			w = ow
			after = w.OutcomeSeq()
		}
	}
	if err := s.scheduleDeleteNow(ctx, projectID, isArchived, confirmedBy); err != nil {
		return DeleteNowResult{}, err
	}
	if w == nil || wait <= 0 {
		return DeleteNowResult{State: DeleteNowPending}, nil
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	o, ok := w.WaitOutcome(wctx, projectID, after)
	switch {
	case !ok:
		return DeleteNowResult{State: DeleteNowPending}, nil
	case o.Err != nil:
		return DeleteNowResult{State: DeleteNowFailed, Err: o.Err}, nil
	case o.Residue != nil:
		return DeleteNowResult{State: DeleteNowDeletedWithErrors, Err: o.Residue, Unused: o.Unused}, nil
	}
	return DeleteNowResult{State: DeleteNowDeleted, Unused: o.Unused}, nil
}

// ParseGraceDuration accepts "<N>d" (days), any
// time.ParseDuration shape, "" / "default" → DefaultGraceDuration.
// Centralised here so the UI form parser and the JSON API parser
// share the same rules.
func ParseGraceDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "default" {
		return DefaultGraceDuration, nil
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

// checkPrereqs validates the bits the LifecycleService needs to
// do its job. Surfaces missing wiring as an explicit error so
// callers know to wire ConfigDir / Patcher.
func (s *LifecycleService) checkPrereqs(projectID string) error {
	if s == nil {
		return fmt.Errorf("lifecycle service not wired")
	}
	if s.ConfigDir == "" {
		return fmt.Errorf("config directory not configured")
	}
	if s.Patcher == nil {
		return fmt.Errorf("yaml patcher not wired")
	}
	path, err := s.projectYAMLPath(projectID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("project %q not found", projectID)
		}
		return fmt.Errorf("stat project yaml: %w", err)
	}
	return nil
}

// applyPatches reads + patches + writes the project YAML
// atomically. Uses os.Rename for the swap so a crash mid-write
// leaves either the old or the new content — never a partial.
func (s *LifecycleService) applyPatches(ctx context.Context, projectID string, patches []PatchOp) error {
	// The process's one config-write lock (GitHub #584,
	// operations-api-contract-design.md §6.6): the read, patch and write of
	// the project's config, like every other config writer.
	// Refused on a daemon that is not the config writer (GitHub #681).
	unlock, err := configlock.LockAsWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	path, err := s.projectYAMLPath(projectID)
	if err != nil {
		return err
	}
	if err := registry.CheckProjectFile(s.ConfigDir, projectID); err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read project yaml: %w", err)
	}
	patched, err := s.Patcher(existing, patches)
	if err != nil {
		return fmt.Errorf("apply patches: %w", err)
	}
	return atomicfile.Write(path, patched)
}

// reloadIfWired calls the configured reloader; nil is a no-op.
func (s *LifecycleService) reloadIfWired(ctx context.Context) error {
	if s.Reload == nil {
		return nil
	}
	return s.Reload(ctx)
}
