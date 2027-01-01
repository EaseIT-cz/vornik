package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vornik.io/vornik/internal/configlock"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/modelcheck"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/safepath"
)

// Gated apply/rollback of control-plane proposals (LLD 2026-07-08-control-
// plane-phase2-apply-rollback-design v2, review green). The daemon writes an
// APPROVED proposal's new file content, hot-reloads, and auto-rolls-back if
// the reload rejects it — so the daemon never runs a bad config. Whole-file
// replace only; no diff-patching. All the risky logic lives here behind
// injected deps so it's unit-testable without the full daemon.

// applyMaxContentBytes caps the applied file (and thus the snapshot) — refuse
// a larger apply (design §Apply step 1).
//
// Tracks the whole-FILE cap, not the free-text one. It read
// ProposalMaxFieldBytes until 2026-08-05, which put a config file under the
// same 64 KiB bound as review prose: the live config.yaml reached 81 KB and
// every hub config edit became un-appliable, refused here before any write
// while Create had happily stored it (apply_content was unvalidated).
const applyMaxContentBytes = persistence.ProposalMaxContentBytes

var (
	// ErrReviewOnly means the proposal has no apply_target (it describes a
	// problem, not a specific file rewrite) — approve/action it by hand.
	ErrReviewOnly = errors.New("control-plane: proposal is review-only (no apply target)")
	// ErrBusy means a task in the affected scope is RUNNING/LEASED; retry idle.
	ErrBusy = errors.New("control-plane: tasks running in scope; retry in an idle window")
	// ErrDaemonAckRequired means a daemon-scope apply needs the second ack.
	ErrDaemonAckRequired = errors.New("control-plane: daemon-scope apply requires acknowledgement")
	// ErrPathTraversal means apply_target escapes the config dir.
	ErrPathTraversal = errors.New("control-plane: apply target escapes the config directory")

	// ErrReservedRootPath is an op whose path IS a root name with nothing
	// beneath it (design §9.2b). Root names are reserved, so such a path is
	// either a bug or an attempt to write a file where a root belongs — and it
	// is refused rather than quietly resolved under the config directory.
	ErrReservedRootPath = errors.New("control-plane: apply target names a reserved root, not a file under one")
	// ErrGitDirPath means an op path passes through a git directory. git runs
	// what .git/hooks and .git/config name on the daemon host, so no proposal
	// may write there, in any root (process-spawn law design §3, the git
	// http-backend precondition; S1b-2, 2026-09-26).
	ErrGitDirPath = errors.New("control-plane: apply target is inside a .git directory")
	// ErrContentTooLarge means the apply content exceeds the size cap.
	ErrContentTooLarge = errors.New("control-plane: apply content too large")
	// ErrApplyInProgress means another apply/rollback holds the global lock.
	ErrApplyInProgress = errors.New("control-plane: another apply or config write is in progress")
	// ErrSnapshotMissing means rollback found an empty/corrupt snapshot.
	ErrSnapshotMissing = errors.New("control-plane: pre-apply snapshot missing; restore by hand")
	// ErrScaffoldConflict means a create target already exists or a replace
	// target is missing (Phase 2b multi-op pre-flight; also the orphan/crash
	// re-apply signal). Maps to 409.
	ErrScaffoldConflict = errors.New("control-plane: scaffold conflict (create target exists or replace target missing)")
	// ErrTooManyOps means an apply carries more than scaffoldMaxOps file ops.
	ErrTooManyOps = errors.New("control-plane: too many apply ops")
	// ErrStaleBase means the on-disk config changed since the proposal was
	// drafted (its recorded base hash no longer matches) — re-draft against
	// current config. Optimistic concurrency for hub-authored config edits.
	ErrStaleBase = errors.New("control-plane: config changed since this proposal was drafted; re-draft it")
	// ErrNothingWritten joins an ErrStaleBase that Apply returns before its
	// first file write; ErrStaleBase alone may also come after one.
	ErrNothingWritten = errors.New("control-plane: nothing was written")
	// ErrRollbackTargetDrifted means the proposal's target changed since it was
	// applied — a later overlapping apply overwrote it, or it was hand-edited — so
	// restoring this proposal's snapshot would clobber that change. Roll back the
	// newer change first (design 2026-07-23 §D).
	ErrRollbackTargetDrifted = errors.New("control-plane: rollback target changed since it was applied (a later change overwrote it, or it was hand-edited); roll back the newer change first")
	// ErrTradingSwarmRefused means a cost/quality-detector proposal was refused at
	// apply time because its typed change targets a trading/broker swarm — the
	// applier-side mirror of the detector-side trading exclusion (defense in depth,
	// review-20260721-a7bf #6; design 2026-07-24-applier-trading-refusal). Produced
	// by (*Actionizer).RefuseTradingTarget via the ValidateChange hook.
	// Operator-authored proposals are NOT subject to it.
	ErrTradingSwarmRefused = errors.New("control-plane: refusing to apply a cost/quality-detector proposal to a trading swarm")
)

// AutoRetireStaleActor is the approver stamped on a proposal auto-retired
// (→ REJECTED) because its config target drifted since drafting (design
// 2026-07-23 §B). The authoring detector re-files a fresh proposal.
const AutoRetireStaleActor = "system:auto-retire-stale"

// scaffoldMaxOps caps the file ops in one apply (a project + swarm + a few
// workflows; refuse a runaway plan). Design §3.
const scaffoldMaxOps = 12

// applyFileOp is one file operation in a multi-op (scaffold) apply.
type applyFileOp struct {
	Op      string `json:"op"`   // applyOpCreate | applyOpReplace | applyOpDelete
	Path    string `json:"path"` // relative to ConfigDir (path-traversal-guarded)
	Content string `json:"content"`
}

const (
	applyOpCreate  = "create"
	applyOpReplace = "replace"
	// applyOpDelete removes an existing file (agent-administered Vornik plan
	// P3.4b, the agent's `remove` verb). Content is ignored. The expectation
	// of the bytes being deleted travels in the proposal's read set, and
	// rollback restores the pre-image through the snapshot envelope.
	applyOpDelete = "delete"
)

// writePost puts an op's target into its intended post-state: written, or,
// for a delete, absent.
func writePost(ro resolvedOp) error {
	if ro.op.Op == applyOpDelete {
		if err := os.Remove(ro.target); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return atomicWrite(ro.target, []byte(ro.op.Content))
}

// atIntended reports whether a target is in the op's intended post-state.
func atIntended(op applyFileOp, cur []byte, existed bool) bool {
	if op.Op == applyOpDelete {
		return !existed
	}
	return existed && hashBytes(cur) == hashBytes([]byte(op.Content))
}

// snapshotEntry / snapshotEnvelope are the multi-op rollback record (design §3,
// F4/S4): existed=false ⇒ delete on rollback; existed=true ⇒ restore Content.
type snapshotEntry struct {
	Existed bool   `json:"existed"`
	Content string `json:"content,omitempty"`
}

type snapshotEnvelope struct {
	Version int                      `json:"version"`
	Entries map[string]snapshotEntry `json:"entries"`
}

const snapshotEnvelopeVersion = 1

// resolvedOp is an op after path-resolution + pre-image capture.
type resolvedOp struct {
	op       applyFileOp
	target   string // absolute, guarded
	existed  bool
	preImage []byte
}

// ApplyEngine applies + rolls back proposals against the deployed config tree.
// Deps are funcs/interfaces so tests can drive every path.
type ApplyEngine struct {
	Proposals persistence.ProposalRepository
	// ModelCheck checks the role models an apply changes (GitHub #881,
	// registry design §12.2 C2) and returns its warnings, or an error that
	// refuses the apply. Nil: models are not checked.
	ModelCheck func(ctx context.Context, changed []string) (warnings []string, err error)
	// ConfigDir is the deployed config tree root; apply_target is resolved
	// relative to it (path-traversal-guarded).
	ConfigDir string
	// Reload performs a synchronous config reload; a non-nil error means the
	// new config was rejected (→ auto-rollback).
	Reload func() error
	// ReloadTimeout bounds each reload; zero is DefaultReloadTimeout (#859).
	ReloadTimeout time.Duration
	// ReloadGuard is the reload state shared by every engine of the daemon
	// (reload_bound.go, #859). Nil gives the engine its own.
	ReloadGuard *ReloadGuard
	guardOnce   sync.Once
	// Validate parses + lints the proposed content for its target BEFORE any
	// write; a non-nil error aborts the apply with no file touched.
	Validate func(relTarget, content string) error
	// HasActiveTasks reports whether the given project (""=any project, for
	// daemon-scope) has a RUNNING/LEASED task.
	HasActiveTasks func(ctx context.Context, projectID string) (bool, error)
	// ValidateChange semantically re-validates a proposal's typed Evidence
	// "change" against CURRENT state before any write (actionable-proposals
	// §4.5: e.g. a model deprecated between draft and apply). Nil → skipped.
	// Distinct from Validate (per-file syntax): this one sees the proposal.
	ValidateChange func(ctx context.Context, p *persistence.ControlPlaneProposal) error
	// Mirror best-effort propagates the final on-disk state of every path
	// this proposal touched to the source config tree + git (two-trees
	// discipline, actionable-proposals §4.7). Called ONCE per successful
	// apply/rollback, after the ledger write; a nil byte slice means the
	// path was deleted (rollback of a create). Errors only WARN — the
	// deployed tree is the daemon's source of truth. Nil → no mirroring.
	Mirror func(proposalID string, files map[string][]byte) error
	Logger zerolog.Logger

	// Roots maps a ROOT NAME to an absolute path an op may resolve under,
	// beside ConfigDir (design §9.2b).
	//
	// It exists so a write outside the config tree can go through the JOURNAL
	// rather than around it. The workspace-context write was a KindApplier for
	// exactly one reason — resolveTarget joined every op under a single
	// ConfigDir — and that bypass took durable recovery with it, leaving a
	// second recovery protocol beside the journal. Two mechanisms for one
	// invariant is the shape this repository's tenet warns about.
	//
	// Root names are RESERVED: the registry validator refuses a config subtree
	// whose top-level name matches one, because a silent shadow here would
	// write a config file into a workspace.
	Roots map[string]string

	// KindAppliers routes proposal Kinds that mutate application state
	// directly (rather than a deployed config file) to a registered
	// KindApplier — see kind_applier.go. Nil/absent-kind falls through to
	// the file-based apply path unchanged.
	KindAppliers map[string]KindApplier

	// Journal, when set, switches FILE applies to the durable journaled path
	// of apply_journal.go (LLD 2026-09-13-config-apply-journal-design): a
	// PREPARED row with every pre-image is committed before the first write
	// and APPLIED lands with the ledger in one transaction. Nil keeps the
	// legacy in-memory reverse path below byte-for-byte.
	Journal persistence.ApplyJournalRepository
	// OnDrift and OnResolved are optional, best-effort hooks (config-apply
	// journal design §13.3, GitHub #302): OnDrift runs after a row parks in
	// DRIFT, OnResolved after every ResolveJournal that returns a result
	// (the idempotent repeat included). OnResolved runs outside the engine's
	// locks. OnDrift runs INSIDE them: parkInDrift calls it with the config
	// write lock and the engine lock held (#334 audit 2026-10-14 corrected
	// the earlier "both outside" text), so an OnDrift hook must not block
	// and must not re-enter the engine; hand slow work off (the wired hook
	// in internal/service/journal_cards.go files its card on a goroutine).
	// They return nothing: a hook cannot change a park or a resolve; it logs
	// its own failures, and the 5-minute card sweep is the backstop.
	OnDrift    func(ctx context.Context, journalID string)
	OnResolved func(ctx context.Context, journalID string)
	// LeaderGate is the config-writer lease (§1.2), consulted through
	// leaderelection.DangerousWriteAllowed before write #1, before each
	// subsequent write and before the terminal transition. Nil proceeds.
	LeaderGate any
	// WriterEpoch reports the lease epoch stored on the journal row at
	// PREPARE. Nil → 0.
	WriterEpoch func() int64
	// VerifyGeneration confirms, after a successful Reload, that the
	// resolved runtime carries the intended content (§1.3: a reload that
	// returns nil but leaves the old generation active is NOT applied). Nil
	// accepts reload success.
	//
	// It is handed the generation recorded at PREPARE so it can check the
	// second half of that sentence as well as the first: bytes on disk prove
	// the write survived, and only a moved generation proves the running
	// registry re-parsed them (§9.2, CA-19).
	VerifyGeneration func(ctx context.Context, ops []JournaledOp, generationBefore string) error
	// RestartOnly reports whether every changed key is restart-only (the
	// featuredoctor RestartRequired classification), in which case the
	// journal ends PENDING_RESTART with the ledger APPLIED (§3). Nil → never.
	RestartOnly func(ctx context.Context, ops []JournaledOp) (bool, error)
	// Generation returns the registry's current generation id for
	// generation_before/after. Nil → "".
	Generation func() string

	// crashAfter is the test-only crash point (§7): when it returns true for
	// a stage ("prepared", "write:<path>", "progress:<path>", "verifying",
	// "reverting") the engine stops exactly there, as a process crash would.
	crashAfter func(stage string) bool
	// pendingRestart is the process-local PENDING_RESTART marker.
	pendingRestart atomic.Bool

	mu sync.Mutex // global apply lock (serialises all applies + rollbacks)
}

// Every config mutation in this PROCESS, across all ApplyEngine instances,
// is serialised by internal/configlock, the process's one config-write lock
// (re-audit 2026-09-15, CA-06; GitHub #584 made it the one lock every writer
// holds, not one of two). See Apply for why the per-engine mutex is not
// sufficient.

// resolveTarget joins + cleans apply_target under ConfigDir and rejects any
// path that escapes it.
func (e *ApplyEngine) resolveTarget(rel string) (string, error) {
	// Route through the canonical symlink-resolving guard (audit 2026-07-09
	// LOW-4 / F-1): JoinUnder resolves symlinks in the deepest existing
	// prefix and re-checks containment, so a pre-existing symlink inside the
	// config tree pointing outside it can't be written through — the lexical
	// Clean+HasPrefix guard this replaces did not resolve symlinks.
	//
	// rel is proposal-authored, so absolute paths must be rejected rather than
	// silently re-targeted under ConfigDir. JoinUnderRel keeps that input-shape
	// contract while preserving JoinUnder's containment checks.
	//
	// NAMED ROOTS (design §9.2b) are checked FIRST, and only on an exact match
	// of the first segment. An unknown first segment resolves under ConfigDir
	// exactly as it always has — otherwise registering a root would silently
	// re-target every op whose path happened to begin with that word.
	// A path that IS a root name, with nothing under it, is refused rather than
	// resolved under ConfigDir: root names are reserved, so such an op is
	// either a bug or an attempt to write a file where a root should be.
	if e.isReservedRootName(rel) {
		return "", ErrReservedRootPath
	}
	// Checked on the proposal-authored path, before any root resolves it, so
	// it holds for the workspace root and the config tree alike. A symlink
	// planted to reach a .git directory is JoinUnder's to refuse (it resolves
	// symlinks and re-checks containment), not this lexical check's.
	if safepath.HasGitDirSegment(rel) {
		return "", ErrGitDirPath
	}
	if root, rest, ok := e.namedRoot(rel); ok {
		full, err := safepath.JoinProjectRel(root, rest)
		if err != nil {
			return "", ErrPathTraversal
		}
		return full, nil
	}
	full, err := safepath.JoinUnderRel(e.ConfigDir, rel)
	if err != nil {
		return "", ErrPathTraversal
	}
	return full, nil
}

// isReservedRootName reports whether rel names a root and nothing beneath it.
func (e *ApplyEngine) isReservedRootName(rel string) bool {
	trimmed := strings.TrimSuffix(strings.TrimSpace(rel), "/")
	if trimmed == "" {
		return false
	}
	_, ok := e.Roots[trimmed]
	return ok
}

// namedRoot splits rel into (root path, remainder) when its first segment names
// a configured root, a folder with one folder per project. The remainder must be non-empty: a bare root name is a
// directory, and an op that writes one is a bug rather than a file.
func (e *ApplyEngine) namedRoot(rel string) (string, string, bool) {
	if len(e.Roots) == 0 {
		return "", "", false
	}
	name, rest, found := strings.Cut(rel, "/")
	if !found || strings.TrimSpace(rest) == "" {
		return "", "", false
	}
	root, ok := e.Roots[name]
	if !ok || root == "" {
		return "", "", false
	}
	return root, rest, true
}

// Apply applies an APPROVED proposal. Returns nil only after the new config
// reloaded cleanly and the ledger recorded APPLIED.
func (e *ApplyEngine) Apply(ctx context.Context, id, actor string, ackDaemon bool) error {
	// GitHub #881: check every role model the proposal changes BEFORE the
	// config lock, so no model call runs under it. An approved proposal's
	// content is fixed, so the check still holds when the lock is taken.
	if err := e.checkProposalModels(ctx, id); err != nil {
		return err
	}
	// PROCESS-WIDE first, then per-engine. ApplyEngine.mu only ever
	// serialised ONE engine, and the daemon builds several — the API surface
	// and the UI surface each construct their own (container_http.go). The
	// config-writer lease does not close the gap either: it fences OTHER
	// daemons and is held by this one for all of them at once. So two
	// concurrent applies inside one process interleaved read-check-write on
	// the same path, and both reached APPLIED (re-audit 2026-09-15, CA-06).
	//
	// "One writer" has to mean one writer per PROCESS as well as per
	// deployment, so the lock lives on the package rather than the struct.
	// TryLock keeps the existing contract: a concurrent apply is refused
	// with ErrApplyInProgress rather than queued behind an operation that
	// may take minutes.
	unlockConfig, ok := configlock.TryLock()
	if !ok {
		return ErrApplyInProgress
	}
	defer unlockConfig()
	if !e.mu.TryLock() {
		return ErrApplyInProgress
	}
	defer e.mu.Unlock()

	p, err := e.Proposals.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if p.Status != persistence.ProposalStatusApproved {
		return persistence.ErrProposalNotApproved
	}
	// A retry that finds an open journal for this proposal resumes its
	// reconciliation instead of preparing a second one (R8) — checked BEFORE
	// the pre-flight below, whose create-target-exists refusal would
	// otherwise read a half-landed bundle as a conflict.
	if e.Journal != nil {
		open, oerr := e.Journal.OpenForProposal(ctx, id)
		if oerr == nil {
			return e.resumeOpenJournal(ctx, open)
		}
		if !errors.Is(oerr, persistence.ErrNotFound) {
			return fmt.Errorf("journal: %w", oerr)
		}
	}
	if ka := e.kindApplier(p.Kind); ka != nil {
		// Same daemon-ack gate as the file path below (apply.go's
		// ProposalScopeDaemon/ProposalScopeSwarm check) — a kind-applier
		// proposal is still subject to the blast-radius acknowledgement.
		if (p.BlastRadius == persistence.ProposalScopeDaemon || p.BlastRadius == persistence.ProposalScopeSwarm) && !ackDaemon {
			return ErrDaemonAckRequired
		}
		snap, aerr := ka.Apply(ctx, p)
		if aerr != nil {
			return aerr
		}
		if merr := e.Proposals.MarkApplied(ctx, id, actor, snap); merr != nil {
			return fmt.Errorf("apply recorded failed: %w", merr)
		}
		e.Logger.Info().Str("proposal_id", id).Str("kind", p.Kind).
			Msg("control-plane: kind-applier proposal applied")
		return nil
	}
	ops, err := e.buildOps(p)
	if err != nil {
		return err
	}
	if len(ops) == 0 {
		return ErrReviewOnly
	}
	if len(ops) > scaffoldMaxOps {
		return ErrTooManyOps
	}
	// Daemon scope affects every project; swarm scope affects every project
	// referencing the swarm file (actionable-proposals §4.5) — both demand
	// the explicit second ack.
	if (p.BlastRadius == persistence.ProposalScopeDaemon || p.BlastRadius == persistence.ProposalScopeSwarm) && !ackDaemon {
		return ErrDaemonAckRequired
	}
	total := 0
	for _, op := range ops {
		total += len(op.Content)
	}
	if total > applyMaxContentBytes {
		return ErrContentTooLarge
	}
	// One op per path (review 20261002-f66a F6): two ops on one path would
	// be reordered against each other (a create sorts before a delete) and
	// the drift and read-set maps keep only one of them.
	seenPath := map[string]bool{}
	for _, op := range ops {
		clean := filepath.ToSlash(filepath.Clean(op.Path))
		if seenPath[clean] {
			return fmt.Errorf("%w: two operations on %s in one change", ErrScaffoldConflict, op.Path)
		}
		seenPath[clean] = true
	}
	// Deterministic ordering (design §4): creates first, then replaces, with
	// config.yaml replaced LAST so a crash leaves referenced files already on
	// disk (orphans inert). Enforced by the engine, not the generator.
	orderOps(ops)
	// Busy check: daemon-scope looks across all projects (""), else the
	// proposal's project. SKIPPED when the proposer declared the change
	// live-apply (non-disruptive to in-flight tasks) — the all-projects gate
	// never opens on a busy daemon, so a daemon-scope MCP add/remove would
	// otherwise be un-appliable in production. Everything else below (base-hash,
	// validate, atomic write, reload+rollback) still runs unchanged. See
	// https://docs.vornik.io
	if !p.LiveApply && e.HasActiveTasks != nil {
		scope := p.ProjectID
		if p.BlastRadius == persistence.ProposalScopeDaemon {
			scope = ""
		}
		busy, berr := e.HasActiveTasks(ctx, scope)
		if berr != nil {
			return fmt.Errorf("busy check failed: %w", berr)
		}
		if busy {
			return ErrBusy
		}
	}
	// Resolve + pre-flight + validate every op BEFORE any write.
	resolved := make([]resolvedOp, 0, len(ops))
	for _, op := range ops {
		target, terr := e.resolveTarget(op.Path)
		if terr != nil {
			return terr
		}
		pre, existed, rerr := readIfExists(target)
		if rerr != nil {
			return fmt.Errorf("read %s for snapshot: %w", op.Path, rerr)
		}
		switch op.Op {
		case applyOpCreate:
			if existed {
				return fmt.Errorf("%w: create target %s already exists", ErrScaffoldConflict, op.Path)
			}
		case applyOpReplace:
			if !existed {
				return fmt.Errorf("%w: replace target %s does not exist", ErrScaffoldConflict, op.Path)
			}
		case applyOpDelete:
			if !existed {
				return fmt.Errorf("%w: delete target %s does not exist", ErrScaffoldConflict, op.Path)
			}
			// Nothing to parse or validate: the file stops existing. The
			// registry reload decides whether what remains is still coherent.
			resolved = append(resolved, resolvedOp{op: op, target: target, existed: existed, preImage: pre})
			continue
		default:
			return fmt.Errorf("unknown apply op %q for %s", op.Op, op.Path)
		}
		// Process-spawn law, reading 3: no proposal may add or alter a stdio
		// MCP server; the daemon would launch its program on reload.
		if isYAMLPath(op.Path) {
			if serr := stdioMCPChange(pre, []byte(op.Content)); serr != nil {
				return serr
			}
		}
		if e.Validate != nil {
			if verr := e.Validate(op.Path, op.Content); verr != nil {
				return fmt.Errorf("validation failed for %s: %w", op.Path, verr)
			}
		}
		resolved = append(resolved, resolvedOp{op: op, target: target, existed: existed, preImage: pre})
	}
	// Optimistic concurrency: if the proposal recorded a base hash (hub-authored
	// config edit), refuse when the on-disk file has changed since drafting.
	if berr := verifyBaseHash(p, resolved); berr != nil {
		if errors.Is(berr, ErrStaleBase) {
			if serr := e.Proposals.SetStatus(ctx, id, persistence.ProposalStatusRejected, AutoRetireStaleActor); serr != nil {
				e.Logger.Warn().Err(serr).Str("proposal_id", id).
					Msg("control-plane: stale proposal auto-retire failed")
			} else {
				e.Logger.Info().Str("proposal_id", id).
					Msg("control-plane: stale proposal auto-retired (config drifted since drafted)")
			}
		}
		return fmt.Errorf("%w: %w", ErrNothingWritten, berr)
	}
	// Semantic re-validation of the typed change against current state
	// (actionable-proposals §4.5) — after all preconditions, before any write.
	if e.ValidateChange != nil {
		if verr := e.ValidateChange(ctx, p); verr != nil {
			return fmt.Errorf("change re-validation failed: %w", verr)
		}
	}
	// Durable path (apply_journal.go): PREPARED committed before write #1,
	// APPLIED with the ledger in one transaction, crash-recoverable.
	if e.Journal != nil {
		// §4 pass 1: before PREPARED is committed. No row exists yet, so drift
		// here is the plain ErrStaleBase auto-retire.
		readSet := parseReadSet(p.Evidence)
		if drifted, cerr := e.checkReadSet(readSet); cerr != nil {
			return cerr
		} else if drifted != "" {
			e.autoRetireStale(ctx, p.ID)
			return fmt.Errorf("%w: %w: read dependency %s changed", ErrNothingWritten, ErrStaleBase, drifted)
		}
		return e.applyJournaled(ctx, p, actor, resolved, readSet)
	}
	// Snapshot: single legacy replace keeps the bare pre-image string (Phase-2a
	// back-compat); multi-op uses the versioned JSON envelope (§3).
	snapshot := buildSnapshot(p, resolved)
	// Write every op; on any write failure reverse what we wrote and abort.
	written := make([]resolvedOp, 0, len(resolved))
	for _, ro := range resolved {
		if werr := writePost(ro); werr != nil {
			e.reverseWrites(written)
			_ = e.restoreReload(id)
			return fmt.Errorf("apply write failed for %s (reversed): %w", ro.op.Path, werr)
		}
		written = append(written, ro)
	}
	// Reload; on failure reverse every write, restore known-good, stay APPROVED.
	if rerr := e.reload(id); rerr != nil {
		e.reverseWrites(written)
		_ = e.restoreReload(id)
		e.Logger.Warn().Err(rerr).Str("proposal_id", id).
			Msg("control-plane: apply reload rejected; reversed all writes, proposal stays APPROVED")
		return fmt.Errorf("apply reload rejected (reversed): %w", rerr)
	}
	// Reload OK — persist APPLIED + snapshot. On DB failure reverse the writes
	// so file+ledger never diverge.
	if merr := e.Proposals.MarkApplied(ctx, id, actor, snapshot); merr != nil {
		e.reverseWrites(written)
		_ = e.restoreReload(id)
		return fmt.Errorf("apply recorded failed, reversed writes: %w", merr)
	}
	e.Logger.Info().Str("proposal_id", id).Int("ops", len(written)).Str("applied_by", actor).
		Msg("control-plane: proposal applied")
	// Two-trees mirror (§4.7): once per proposal, final state only, after the
	// ledger write. Best-effort — a failure leaves the deployed apply intact.
	e.mirror(id, mirrorSetFromWritten(written))
	return nil
}

// mirror invokes the Mirror hook nil-safely, demoting errors to a WARN.
func (e *ApplyEngine) mirror(proposalID string, files map[string][]byte) {
	if e.Mirror == nil || len(files) == 0 {
		return
	}
	if err := e.Mirror(proposalID, files); err != nil {
		e.Logger.Warn().Err(err).Str("proposal_id", proposalID).
			Msg("control-plane: applied to deployed tree; source-tree mirror failed — sync by hand")
	}
}

// mirrorSetFromWritten maps each written op's rel path to its final content.
func mirrorSetFromWritten(written []resolvedOp) map[string][]byte {
	files := make(map[string][]byte, len(written))
	for _, ro := range written {
		if ro.op.Op == applyOpDelete {
			files[ro.op.Path] = nil // the mirror's "deleted"
			continue
		}
		files[ro.op.Path] = []byte(ro.op.Content)
	}
	return files
}

// buildOps derives the ordered op list from a proposal: the multi-op ApplyOps
// JSON when present, else the single (ApplyTarget, ApplyContent) as a one-op
// replace (Phase-2a back-compat). Empty ⇒ review-only.
func (e *ApplyEngine) buildOps(p *persistence.ControlPlaneProposal) ([]applyFileOp, error) {
	if strings.TrimSpace(p.ApplyOps) != "" {
		var ops []applyFileOp
		if err := json.Unmarshal([]byte(p.ApplyOps), &ops); err != nil {
			return nil, fmt.Errorf("apply_ops parse: %w", err)
		}
		return ops, nil
	}
	if strings.TrimSpace(p.ApplyTarget) == "" {
		return nil, nil
	}
	return []applyFileOp{{Op: applyOpReplace, Path: p.ApplyTarget, Content: p.ApplyContent}}, nil
}

// orderOps sorts creates before replaces, with a config.yaml replace last so a
// crash mid-write leaves referenced files present (orphans inert; §4).
func orderOps(ops []applyFileOp) {
	// Creates, then replaces, then deletes (a file something referenced
	// disappears last), and config.yaml after everything.
	rank := func(o applyFileOp) int {
		if filepath.Base(o.Path) == "config.yaml" {
			return 3
		}
		switch o.Op {
		case applyOpCreate:
			return 0
		case applyOpDelete:
			return 2
		}
		return 1
	}
	sort.SliceStable(ops, func(i, j int) bool { return rank(ops[i]) < rank(ops[j]) })
}

// buildSnapshot returns the rollback snapshot string: a bare pre-image for a
// single legacy replace (Phase-2a), else the versioned JSON envelope.
func buildSnapshot(p *persistence.ControlPlaneProposal, resolved []resolvedOp) string {
	if strings.TrimSpace(p.ApplyOps) == "" && len(resolved) == 1 {
		return string(resolved[0].preImage)
	}
	env := snapshotEnvelope{Version: snapshotEnvelopeVersion, Entries: map[string]snapshotEntry{}}
	for _, ro := range resolved {
		e := snapshotEntry{Existed: ro.existed}
		if ro.existed {
			e.Content = string(ro.preImage)
		}
		env.Entries[ro.op.Path] = e
	}
	b, _ := json.Marshal(env)
	return string(b)
}

// reverseWrites undoes applied writes in reverse order: delete created files,
// restore replaced files from their pre-image. A reverse failure is CRITICAL
// (file+ledger may diverge) but never panics.
func (e *ApplyEngine) reverseWrites(written []resolvedOp) {
	for i := len(written) - 1; i >= 0; i-- {
		ro := written[i]
		var err error
		if ro.existed {
			err = atomicWrite(ro.target, ro.preImage)
		} else {
			err = os.Remove(ro.target)
			if os.IsNotExist(err) {
				err = nil
			}
		}
		if err != nil {
			e.Logger.Error().Err(err).Str("target", ro.target).
				Msg("control-plane: CRITICAL reverse-write failed; file+ledger may diverge — free the resource and re-apply")
		}
	}
}

// verifyBaseHash enforces optimistic concurrency for hub-authored config edits.
// If the proposal's Evidence carries {"base_hash":"<sha256>"}, the op editing
// that path must find the on-disk pre-image hashing to the same value — else the
// file changed since the proposal was drafted (ErrStaleBase). Proposals without
// a base hash (workers, scaffold, legacy) skip the check entirely.
func verifyBaseHash(p *persistence.ControlPlaneProposal, resolved []resolvedOp) error {
	base, ok := parseBaseHash(p.Evidence)
	if !ok {
		return nil // Evidence isn't a base-hash envelope — not a hub config edit
	}
	// The base hash covers the (single) config-target file this proposal edits.
	for _, ro := range resolved {
		if !ro.existed {
			continue
		}
		if hashBytes(ro.preImage) == base {
			return nil
		}
	}
	return ErrStaleBase
}

// parseBaseHash extracts a proposal Evidence's optional {"base_hash":"..."}.
// ok=false when Evidence is empty, not JSON, or carries no base_hash.
func parseBaseHash(evidence string) (string, bool) {
	if strings.TrimSpace(evidence) == "" {
		return "", false
	}
	var ev struct {
		BaseHash string `json:"base_hash"`
	}
	if err := json.Unmarshal([]byte(evidence), &ev); err != nil || ev.BaseHash == "" {
		return "", false
	}
	return ev.BaseHash, true
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// readIfExists returns (bytes, true, nil) if the file exists, (nil, false, nil)
// if absent, or an error for any other read failure.
func readIfExists(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is guarded by resolveTarget
	if err == nil {
		return b, true, nil
	}
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return nil, false, err
}

// proposalTargets returns the rel target paths a proposal writes (multi-op ops,
// else the single ApplyTarget; empty for review-only / kind-applier proposals).
func proposalTargets(p *persistence.ControlPlaneProposal) []string {
	if strings.TrimSpace(p.ApplyOps) != "" {
		var ops []applyFileOp
		if err := json.Unmarshal([]byte(p.ApplyOps), &ops); err == nil {
			out := make([]string, 0, len(ops))
			for _, o := range ops {
				out = append(out, o.Path)
			}
			return out
		}
	}
	if strings.TrimSpace(p.ApplyTarget) != "" {
		return []string{p.ApplyTarget}
	}
	return nil
}

// TargetsOverlap reports whether two rel-path sets share any path.
// Shared by the daemon rollback guard and the web console's
// superseded-rollback marking (#1601) so the page and the daemon
// agree on which proposals collide.
func TargetsOverlap(a, b []string) bool {
	set := make(map[string]struct{}, len(a))
	for _, x := range a {
		set[x] = struct{}{}
	}
	for _, y := range b {
		if _, ok := set[y]; ok {
			return true
		}
	}
	return false
}

// expectedContentByPath maps each rel path a proposal touches to the op that
// set its post-state (content byte-exact as written, or absent for a delete).
func expectedContentByPath(p *persistence.ControlPlaneProposal) map[string]applyFileOp {
	m := map[string]applyFileOp{}
	if strings.TrimSpace(p.ApplyOps) != "" {
		var ops []applyFileOp
		if err := json.Unmarshal([]byte(p.ApplyOps), &ops); err == nil {
			for _, o := range ops {
				m[o.Path] = o
			}
		}
		return m
	}
	if strings.TrimSpace(p.ApplyTarget) != "" {
		m[p.ApplyTarget] = applyFileOp{Op: applyOpReplace, Path: p.ApplyTarget, Content: p.ApplyContent}
	}
	return m
}

// rollbackUnsafe reports whether rolling P back would clobber a later change:
// ordering (a later-or-equal overlapping APPLIED proposal exists) or drift (disk
// no longer matches what P applied). Returns an error only for infra failures
// (list/read); the bool is the safety verdict.
func (e *ApplyEngine) rollbackUnsafe(ctx context.Context, p *persistence.ControlPlaneProposal) (bool, error) {
	// A non-empty ApplyOps that won't parse means we can't reason about this
	// proposal's targets — fail closed (refuse the rollback) rather than proceed
	// unguarded.
	if s := strings.TrimSpace(p.ApplyOps); s != "" {
		var ops []applyFileOp
		if err := json.Unmarshal([]byte(s), &ops); err != nil {
			return true, nil
		}
	}
	targets := proposalTargets(p)
	if len(targets) == 0 {
		return false, nil
	}
	// Ordering: is any OTHER applied proposal that overlaps P's targets applied
	// at-or-after P? If so, P is not the live top — refuse (content-independent,
	// closes the identical-content case).
	applied, err := e.Proposals.List(ctx, persistence.ProposalListFilter{Statuses: []string{persistence.ProposalStatusApplied}})
	if err != nil {
		return false, fmt.Errorf("rollback safety: list applied: %w", err)
	}
	for _, q := range applied {
		if q == nil || q.ID == p.ID {
			continue
		}
		if !TargetsOverlap(targets, proposalTargets(q)) {
			continue
		}
		// q supersedes p if it applied strictly later, or at the same instant with a
		// higher ID (stable tie-break → exactly one of an equal-timestamp pair is the
		// live top). Unknown timestamps can't be ordered: fail closed (treat p as not
		// top when an overlapping APPLIED q exists) rather than risk clobbering q.
		if p.AppliedAt == nil || q.AppliedAt == nil {
			return true, nil
		}
		if q.AppliedAt.After(*p.AppliedAt) || (q.AppliedAt.Equal(*p.AppliedAt) && q.ID > p.ID) {
			return true, nil
		}
	}
	// Drift: disk must still equal exactly what P applied.
	for rel, op := range expectedContentByPath(p) {
		full, terr := e.resolveTarget(rel)
		if terr != nil {
			return false, terr
		}
		cur, existed, rerr := readIfExists(full)
		if rerr != nil {
			return false, fmt.Errorf("rollback safety: read %s: %w", rel, rerr)
		}
		// A delete applied leaves the path absent; anything else must hold
		// exactly the bytes P wrote.
		if !atIntended(op, cur, existed) {
			return true, nil
		}
	}
	return false, nil
}

// Rollback restores an APPLIED proposal's pre-apply snapshot.
func (e *ApplyEngine) Rollback(ctx context.Context, id string) error {
	// A rollback is a config mutation, so it takes the same process-wide
	// writer lock Apply does (CA-06).
	unlockConfig, ok := configlock.TryLock()
	if !ok {
		return ErrApplyInProgress
	}
	defer unlockConfig()
	if !e.mu.TryLock() {
		return ErrApplyInProgress
	}
	defer e.mu.Unlock()

	p, err := e.Proposals.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if p.Status != persistence.ProposalStatusApplied {
		return persistence.ErrProposalNotApplied
	}
	// A ROLLBACK IS A WRITE, and this one was the only writer in the engine
	// that never consulted the config-writer lease (GitHub #447, 2026-10-21;
	// journal design §14.3). The canary guard calls it under a DIFFERENT
	// lease, so in a two-daemon deployment the daemon that is not the config
	// writer restored pre-images over a tree the writer owns, with no journal
	// row for the writer to recover from. The rule is §10.1's: a process
	// without the lease does not write in either direction. Checked before
	// any mutation, kind-applier and file paths alike.
	if isFenced, reason := e.fenced(ctx); isFenced {
		return fmt.Errorf("%w: %s (rollback refused; nothing was written, the proposal stays APPLIED)", ErrWriterFenced, reason)
	}
	if ka := e.kindApplier(p.Kind); ka != nil {
		if err := ka.Rollback(ctx, p); err != nil {
			return err
		}
		if err := e.Proposals.MarkRolledBack(ctx, id); err != nil {
			return fmt.Errorf("rollback recorded failed: %w", err)
		}
		e.Logger.Info().Str("proposal_id", id).Str("kind", p.Kind).
			Msg("control-plane: kind-applier proposal rolled back")
		return nil
	}
	if unsafe, uerr := e.rollbackUnsafe(ctx, p); uerr != nil {
		return uerr
	} else if unsafe {
		e.Logger.Warn().Str("proposal_id", id).
			Msg("control-plane: rollback refused — target overwritten by a later change or hand-edited")
		return ErrRollbackTargetDrifted
	}
	if p.PreApplySnapshot == "" {
		return ErrSnapshotMissing
	}
	// Again immediately before the first file write, after rollbackUnsafe's
	// ledger reads, so the check-to-write window is as short as the forward
	// path's (§14.3). The ledger write after the restore is deliberately not
	// fenced: there is no journal row to leave for the writer, and refusing it
	// would leave APPLIED over a tree at the pre-image (stated residual).
	if isFenced, reason := e.fenced(ctx); isFenced {
		return fmt.Errorf("%w: %s (rollback refused; nothing was written, the proposal stays APPLIED)", ErrWriterFenced, reason)
	}
	if err := e.restoreSnapshot(p); err != nil {
		return err
	}
	if rerr := e.restoreReload(id); rerr != nil {
		// The restored snapshot itself failed to reload — leave it on disk
		// (last-known-good); restoreReload logged it and recorded it (#859).
		return fmt.Errorf("rollback reload failed: %w", rerr)
	}
	if err := e.Proposals.MarkRolledBack(ctx, id); err != nil {
		return fmt.Errorf("rollback recorded failed: %w", err)
	}
	e.Logger.Info().Str("proposal_id", id).Msg("control-plane: proposal rolled back")
	e.mirror(id, mirrorSetFromSnapshot(p))
	return nil
}

// mirrorSetFromSnapshot maps each restored path to its restored content
// (nil = the rollback deleted a created file).
func mirrorSetFromSnapshot(p *persistence.ControlPlaneProposal) map[string][]byte {
	if strings.TrimSpace(p.ApplyOps) == "" {
		return map[string][]byte{p.ApplyTarget: []byte(p.PreApplySnapshot)}
	}
	var env snapshotEnvelope
	if err := json.Unmarshal([]byte(p.PreApplySnapshot), &env); err != nil {
		return nil
	}
	files := make(map[string][]byte, len(env.Entries))
	for rel, entry := range env.Entries {
		if entry.Existed {
			files[rel] = []byte(entry.Content)
		} else {
			files[rel] = nil
		}
	}
	return files
}

// restoreSnapshot restores a proposal's pre-apply state. A single legacy
// replace (no ApplyOps) restores the bare pre-image to ApplyTarget; a multi-op
// proposal parses the JSON envelope and, per entry, deletes created files
// (existed=false) or restores replaced files (existed=true).
func (e *ApplyEngine) restoreSnapshot(p *persistence.ControlPlaneProposal) error {
	if strings.TrimSpace(p.ApplyOps) == "" {
		target, err := e.resolveTarget(p.ApplyTarget)
		if err != nil {
			return err
		}
		if err := atomicWrite(target, []byte(p.PreApplySnapshot)); err != nil {
			return fmt.Errorf("rollback write failed: %w", err)
		}
		return nil
	}
	var env snapshotEnvelope
	if err := json.Unmarshal([]byte(p.PreApplySnapshot), &env); err != nil || env.Version == 0 {
		return ErrSnapshotMissing
	}
	for relPath, entry := range env.Entries {
		target, err := e.resolveTarget(relPath)
		if err != nil {
			return err
		}
		if entry.Existed {
			if err := atomicWrite(target, []byte(entry.Content)); err != nil {
				return fmt.Errorf("rollback restore %s failed: %w", relPath, err)
			}
			continue
		}
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("rollback delete %s failed: %w", relPath, err)
		}
	}
	return nil
}

// atomicWrite writes data to a temp file in the target's dir (0600), fsyncs,
// and renames it over the target (atomic on POSIX). The temp file is removed
// on every error path — no .bak, no stray copy left behind.
func atomicWrite(target string, data []byte) error {
	dir := filepath.Dir(target)
	// CREATE THE PARENT. The config tree's directories always exist, so this
	// was never needed there — but a named root can point at a tree where they
	// do not, and the workspace root is exactly that: a project's
	// `.autonomy/` may not exist before its first context write. The applier
	// this path replaced did the same MkdirAll, and dropping it in the move
	// would have turned a working write into "no such file or directory"
	// (caught by the writer-lease test, 2026-09-19).
	//
	// 0o700: the parent of a file we write 0600 should not be wider than the
	// file.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cp-apply-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("sync parent dir: %w", err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

// ErrStdioMCPChange refuses a proposal that adds or alters a stdio MCP server
// (process-spawn law, https://docs.vornik.io).
var ErrStdioMCPChange = config.ErrStdioMCPChange

var stdioMCPChange = config.StdioMCPChange

func isYAMLPath(p string) bool {
	return strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")
}

// checkProposalModels runs ModelCheck over the models an approved proposal's
// swarm writes add: those in the new content that the file on disk does not
// already name. It reads only.
func (e *ApplyEngine) checkProposalModels(ctx context.Context, id string) error {
	if e.ModelCheck == nil {
		return nil
	}
	p, err := e.Proposals.GetByID(ctx, id)
	if err != nil || p.Status != persistence.ProposalStatusApproved {
		return nil // Apply reports these itself
	}
	ops, err := e.buildOps(p)
	if err != nil {
		return nil
	}
	var changed []string
	for _, op := range ops {
		if op.Op == applyOpDelete || !isSwarmFile(op.Path) {
			continue
		}
		before := map[string]bool{}
		if abs, rerr := e.resolveTarget(op.Path); rerr == nil {
			if raw, ferr := os.ReadFile(abs); ferr == nil {
				for _, m := range modelcheck.SwarmFileModels(raw, op.Path) {
					before[m] = true
				}
			}
		}
		for _, m := range modelcheck.SwarmFileModels([]byte(op.Content), op.Path) {
			if !before[m] && !slices.Contains(changed, m) {
				changed = append(changed, m)
			}
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	warnings, err := e.ModelCheck(ctx, changed)
	if err != nil {
		return fmt.Errorf("the proposal's models were checked before applying, and one did not answer; nothing was applied: %w", err)
	}
	for _, w := range warnings {
		e.Logger.Warn().Str("proposal_id", id).Msg("control-plane: model check: " + w)
	}
	return nil
}

func isSwarmFile(rel string) bool {
	return strings.HasSuffix(rel, ".md") && (strings.HasPrefix(rel, "swarms/") || strings.Contains(rel, "/swarms/"))
}
