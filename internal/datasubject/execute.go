package datasubject

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Art 17 erasure — execution (design §4.6 steps 2-3), increment 5 slice 5b.
//
// PlanErasure decided; this performs. The split is deliberate: the decision is
// pure and exhaustively tested because it is the part that is irreversible if
// wrong, and this layer stays thin enough that its only real judgement is which
// store to route a row to.
//
// This slice performs DELETIONS ONLY. Redaction — removing one subject's data
// from a row that also concerns somebody else, and re-deriving the embedding —
// needs an LLM pass over the memory pipeline and is slice 5c. Until it lands, a
// redact action is reported as DEFERRED with its reason and is never counted as
// erased. That is the single most important property in this file: an erasure
// report that tallies an untouched row as erased tells a data subject their data
// is gone when it is not, which is worse than reporting honest partial progress.

// RowDeleter deletes one row of a linkable table. Table names come from the
// closed set, never from user input.
type RowDeleter interface {
	DeleteRow(ctx context.Context, table LinkableTable, rowID string) error
}

// ArtifactEraser runs the full artifact cascade — extraction rows, derived memory
// chunks, and the on-disk storage directory — returning how many chunks went.
//
// Artifacts are NOT deleted as plain rows. `extracted_documents` has no foreign
// key on `source_artifact_id`, and `project_memory_chunks.artifact_id` is
// ON DELETE SET NULL, so a plain row delete orphans the extraction, leaves the
// derived embedding in the vector store, and destroys the provenance that would
// let anyone find it later. internal/erasure exists for exactly this and has the
// containment and filesystem-before-rows properties already tested.
type ArtifactEraser interface {
	EraseArtifact(ctx context.Context, artifactID string) (ArtifactErasureCounts, error)
	// EraseDocument removes the text taken from an upload: its folder, its chunks
	// with what they derived, and its row (GitHub #1435). sourceKept names the
	// source artifact when it still exists.
	EraseDocument(ctx context.Context, documentID string) (counts ArtifactErasureCounts, sourceKept string, err error)
}

// DerivedRowDeleter is a RowDeleter that says what a memory chunk took along.
type DerivedRowDeleter interface {
	DeleteRowDerived(ctx context.Context, table LinkableTable, rowID string) (ArtifactErasureCounts, error)
}

// SourceFileKept is an upload whose extracted text was erased while the file
// itself stays, because it is not linked to the subject.
type SourceFileKept struct {
	DocumentID string `json:"document_id"`
	ArtifactID string `json:"artifact_id"`
}

// TraceCacheEvictor evicts the assembled black-box traces (blackbox_trace_cache)
// after an erasure has changed their source rows.
//
// GitHub #415 item 3 (design 2026-07-29-art17-redact-and-reembed §15.12): each
// cached trace is a JSONB copy of a task's messages and audit rows, served for
// 24 h and kept until the retention sweep (indefinitely with retention off), and
// no erasure reached it. The subject's data reaches a trace through rows that
// carry no subject link, so no query can name the affected traces; the evictor
// therefore removes them all. They are memoization: a later view re-assembles.
//
// applicable is false on a driver that has no such table (SQLite), which is not
// a failure.
type TraceCacheEvictor interface {
	EvictAssembledTraces(ctx context.Context) (evicted int, applicable bool, err error)
}

// Values of ErasureResult.AssembledTraceCache.
const (
	TraceCacheEvicted       = "evicted"
	TraceCacheNotApplicable = "not_applicable"
	TraceCacheNotWired      = "not_wired"
	TraceCacheFailed        = "failed"
)

// TableBlackboxTraceCache names the derived cache in a FailedAction. It is not a
// linkable table: nothing links a subject to a cached trace.
const TableBlackboxTraceCache LinkableTable = "blackbox_trace_cache"

// ArtifactErasureCounts is what one artifact's cascade removed.
//
// It carries the DERIVED-graph counts alongside the chunk count because an
// erasure report that lists chunks and silently omits what those chunks derived
// is how 3,795 knowledge-graph entities accumulated in production behind
// erasures reported as complete. Once those rows are gone the report is the only
// evidence they were covered, so the subject-facing report has to be able to
// state them.
type ArtifactErasureCounts struct {
	ChunksDeleted int
	// GraphEntitiesDeleted are knowledge_entities no surviving chunk mentions.
	GraphEntitiesDeleted int
	// GraphEdgesDeleted are knowledge_edges left without evidence, plus those
	// removed with their entity by foreign key.
	GraphEdgesDeleted int
	// QuarantinedCopiesDeleted are project_memory_quarantine rows: the chunk's
	// full text, held because an ingest gate REJECTED it. Its foreign key is
	// ON DELETE SET NULL, so erasing the chunk alone left this copy behind.
	QuarantinedCopiesDeleted int
}

// Executor performs a decided erasure plan.
type Executor struct {
	Rows      RowDeleter
	Artifacts ArtifactEraser
	// Redact carries the stores needed for DispositionRedact (slice 5c). Nil on an
	// executor wired for deletion only, in which case a planned redaction is
	// DEFERRED with the capability-missing reason — never silently skipped, and
	// never treated as an error, because a missing capability is not a fault.
	Redact *RedactDeps
	// Traces evicts the assembled-trace cache once the actions have run. Nil
	// falls back to Rows when Rows implements TraceCacheEvictor (the subject
	// store does), so the production executor cannot be wired without it by
	// omission; an executor with neither reports TraceCacheNotWired.
	Traces TraceCacheEvictor
	// Sessions erases channel sessions through the fence (slice 5d-2,
	// §15.18). Nil (SQLite, where sessions live only in the daemon's memory)
	// defers every channel_sessions action with reasonLiveSession.
	Sessions ChannelSessionStore
	// Person reaches the records found by the person's accounts, keys and chats
	// (GitHub #1397). PostgreSQL only.
	Person PersonRecords
	// Access takes the access of an account away whose name was replaced
	// (GitHub #1397).
	Access AccessRemover
	// TelegramSaves reaches the bot's named saves (§15.18.1). Nil: none.
	TelegramSaves *TelegramSaves
}

// DeferredAction is a planned action this slice could not perform.
type DeferredAction struct {
	Table       LinkableTable `json:"table"`
	RowID       string        `json:"row_id"`
	Disposition Disposition   `json:"disposition"`
	Reason      string        `json:"reason"`
	// LiveTaskID names the running task a transcript row waits on (5d-1), so
	// the escalation pass can re-check it before the Art 12(3) deadline.
	LiveTaskID string `json:"live_task_id,omitempty"`
}

// DeletedRecord identifies one row actually removed.
type DeletedRecord struct {
	Table LinkableTable `json:"table"`
	RowID string        `json:"row_id"`
	// Kind says why a record was deleted when it is not the plain case:
	// SessionUnattributed for a shared channel session (§15.19).
	Kind string `json:"kind,omitempty"`
}

// FailedAction is a planned action that was attempted and errored.
type FailedAction struct {
	Table LinkableTable `json:"table"`
	RowID string        `json:"row_id"`
	Err   string        `json:"error"`
}

// ErasureResult is what an execution actually did — as distinct from what the
// plan intended, which is the distinction a subject-facing report lives or dies
// on.
type ErasureResult struct {
	SubjectID string `json:"subject_id"`
	RequestID string `json:"request_id"`

	// UnlinkableResiduals are the recall queries and autonomy decisions that
	// mention the subject (GitHub #990, GDPR design §4.28.2 item 4). They
	// cannot be linked, so erasure does not reach them; each is named here
	// and in the narrative, and they are purged on tool_audit_log's window
	// (180-day floor) or removed by hand. Not a failure: Complete ignores them.
	UnlinkableResiduals []UnlinkableResidual `json:"unlinkable_residuals,omitempty"`

	// RowsDeleted counts rows actually removed. Deferred and failed rows are
	// never included.
	RowsDeleted int `json:"rows_deleted"`
	// Deleted lists them. The count alone cannot produce a per-record
	// subject-facing narrative, and the subject is entitled to know WHICH records
	// were removed, not just how many.
	Deleted []DeletedRecord `json:"deleted,omitempty"`
	// ArtifactsErased counts source artifacts put through the cascade.
	ArtifactsErased int `json:"artifacts_erased"`
	// DocumentsErased counts extracted documents put through their cascade.
	DocumentsErased int `json:"documents_erased"`
	// SourceFilesKept lists the uploads behind them that still exist. Not a
	// failure, but the subject must be told (GitHub #1435).
	SourceFilesKept []SourceFileKept `json:"source_files_kept,omitempty"`
	// DerivedChunksDeleted counts memory chunks the cascade removed.
	DerivedChunksDeleted int `json:"derived_chunks_deleted"`
	// DerivedGraphRowsDeleted counts what those chunks had DERIVED: knowledge
	// entities and edges, and the pre-ingest copies in the quarantine table.
	// Separate from the chunk count because they are a different claim — the
	// chunks were the data, these are what the system built out of it, and an
	// erasure that removed one and not the other was still reported as
	// complete until 2026-08-21.
	DerivedGraphEntitiesDeleted int `json:"derived_graph_entities_deleted"`
	DerivedGraphEdgesDeleted    int `json:"derived_graph_edges_deleted"`
	QuarantinedCopiesDeleted    int `json:"quarantined_copies_deleted"`

	// AssembledTracesEvicted counts blackbox_trace_cache rows removed after the
	// actions ran (design §15.12). AssembledTraceCache says whether that ran:
	// TraceCacheEvicted, TraceCacheNotApplicable (no such table on this
	// driver), TraceCacheNotWired, or TraceCacheFailed (also in Failed).
	AssembledTracesEvicted int    `json:"assembled_traces_evicted"`
	AssembledTraceCache    string `json:"assembled_trace_cache"`

	// Redacted are shared rows rewritten to remove the subject while preserving
	// the other subjects the row concerns.
	Redacted []RedactedAction `json:"redacted,omitempty"`
	// CollisionDeleted are rows deleted because their redacted form duplicated an
	// existing row. Separate from RowsDeleted because the subject is told a
	// different thing about them.
	CollisionDeleted []CollisionDeletion `json:"collision_deleted,omitempty"`

	// AccountNames is what happened to the name on each of the subject's
	// accounts, a name that was kept included (GitHub #1346).
	AccountNames []AccountNameOutcome `json:"account_names,omitempty"`

	// PersonRows counts what was deleted or masked without a link, because it
	// belongs to the person's accounts, keys or chats (GitHub #1397).
	PersonRows []PersonRowsOutcome `json:"person_rows,omitempty"`

	// NotSearched counts the identifiers too short to search texts by, and
	// LongerForms the texts where an identifier is left inside a longer word: an
	// inflected form of the person's name, or somebody else's (GitHub #1521).
	NotSearched int `json:"identifiers_not_searched,omitempty"`
	LongerForms int `json:"texts_with_longer_forms,omitempty"`
	// SmallLetters counts the texts that nothing ties to the person and that hold
	// a one-word name in small letters only ("will"): they are left as they are.
	SmallLetters int `json:"texts_with_name_in_small_letters,omitempty"`

	// Deferred are rows that could not be actioned — a failed verification, a
	// declined review, a fired version guard, or a missing capability.
	Deferred []DeferredAction `json:"deferred,omitempty"`
	// Failed are rows that were attempted and errored.
	Failed []FailedAction `json:"failed,omitempty"`
}

// Complete reports whether every planned action was actually carried out.
//
// The caller MUST consult this before moving a request to StateActioned. A
// request marked actioned while rows are deferred or failed would put a false
// completion in the accountability ledger — and the ledger is the evidence that
// the right was honoured.
func (r *ErasureResult) Complete() bool {
	return len(r.Deferred) == 0 && len(r.Failed) == 0
}

// ErrPartialErasure signals that one or more planned rows ERRORED. It does not
// fire for a deferred redaction, which is a missing capability rather than a
// fault — see Execute.
var ErrPartialErasure = errors.New("datasubject: erasure failed for one or more planned rows")

// Execute carries out a decided plan.
//
// FAILURE POLICY: a failing row does NOT abandon the rest. Stopping at the first
// error would leave more of the subject's data in place than continuing does, and
// the subject's interest is in maximal erasure. But every failure is recorded and
// the call returns an error, so a caller cannot mistake partial progress for
// success — the result is returned ALONGSIDE the error, because "what did happen"
// is exactly what the operator needs when an erasure half-completes.
func (e *Executor) Execute(ctx context.Context, plan *ErasurePlan) (*ErasureResult, error) {
	if plan == nil {
		return nil, errors.New("datasubject: no erasure plan to execute")
	}
	// Refuse before touching anything: a half-wired executor part-way through an
	// irreversible operation is the worst possible time to discover the wiring.
	if e == nil || e.Rows == nil || e.Artifacts == nil {
		return nil, errors.New("datasubject: executor is missing required stores " +
			"(row deleter and artifact eraser) — refusing to begin an irreversible erasure")
	}

	res := &ErasureResult{SubjectID: plan.SubjectID, RequestID: plan.RequestID}

	// Identifiers are re-queried HERE, at execution, not carried from planning
	// (§5 step 2): a plan-time snapshot can be stale, and verifying a rewrite
	// against a stale set would report success while a newly-recorded identifier
	// survives in the text. Read once for the whole plan — the set belongs to the
	// request and is stable for its duration.
	var (
		ids     []string
		idErr   error
		retries []collisionRetry
	)
	if e.Redact != nil && e.Redact.Identifiers != nil {
		ids, idErr = e.Redact.Identifiers.Identifiers(ctx, plan.SubjectID)
	} else if e.Redact != nil {
		idErr = errors.New("no identifier source is wired")
	}

	// Before the actions: they delete the sign-ins that say what is whose.
	var scope PersonScope
	if e.Person != nil {
		var err error
		if scope, err = e.Person.PersonScope(ctx, plan.SubjectID); err != nil {
			return nil, fmt.Errorf("datasubject: read what belongs to the person: %w", err)
		}
	}

	for _, a := range plan.Actions {
		// Store-level deferrals come first, before any store is touched and
		// whatever the disposition (design §15.10).
		if reason := e.deferredStoreReason(a); reason != "" {
			res.Deferred = append(res.Deferred, DeferredAction{
				Table: a.Table, RowID: a.RowID, Disposition: a.Disposition, Reason: reason,
			})
			continue
		}
		if a.Table == TableChannelSessions {
			e.applySessionErase(ctx, a, ids, idErr, res)
			continue
		}
		switch a.Disposition {
		case DispositionDelete:
			e.applyDelete(ctx, a, res)
		case DispositionRedact:
			if e.profileRedactable(a.Table) {
				if idErr != nil {
					e.deferRedaction(a, res, fmt.Sprintf("the subject's identifiers could not be read (%v), so no "+
						"masking could be verified; this row has NOT been changed", idErr))
					break
				}
				e.applyProfileRedact(ctx, a, ids, res)
				break
			}
			if e.transcriptRedactable(a.Table) {
				if idErr != nil {
					e.deferRedaction(a, res, fmt.Sprintf("the subject's identifiers could not be read (%v), so no "+
						"masking could be verified; this row has NOT been changed", idErr))
					break
				}
				e.applyTranscriptRedact(ctx, a, ids, slices.Concat(scope.Authors(), scope.TurnSpeakers(), scope.Handles), plan, res)
				break
			}
			if e.Redact == nil || e.Redact.Redactor == nil || e.Redact.Rewriter == nil {
				// Reported, never silently passed over.
				res.Deferred = append(res.Deferred, DeferredAction{
					Table: a.Table, RowID: a.RowID, Disposition: a.Disposition,
					Reason: "row also concerns other subjects and the recorded ground permits " +
						"redaction, but this executor has no redaction capability wired — this " +
						"row has NOT been erased",
				})
				break
			}
			if idErr != nil {
				// Without the subject's identifiers there is nothing to verify a
				// rewrite against, so proceeding would mean writing a generated
				// replacement on an unverifiable basis. Defer the whole redaction set.
				res.Deferred = append(res.Deferred, DeferredAction{
					Table: a.Table, RowID: a.RowID, Disposition: a.Disposition,
					Reason: fmt.Sprintf("the subject's identifiers could not be read (%v), so no "+
						"rewrite could be verified; this row has NOT been changed", idErr),
				})
				break
			}
			if retry := e.applyRedact(ctx, a, ids, plan, res); retry != nil {
				retries = append(retries, *retry)
			}
		case DispositionAnonymise:
			e.applyAnonymise(ctx, a, res)
		default:
			// An unknown disposition is a programming error, and treating it as
			// a no-op would silently drop a row from the erasure.
			res.Failed = append(res.Failed, FailedAction{
				Table: a.Table, RowID: a.RowID,
				Err: fmt.Sprintf("unknown disposition %q", a.Disposition),
			})
		}
	}

	// Second pass for collision deferrals (§4.2). A chunk whose redacted form
	// duplicated a chunk that was ITSELF awaiting redaction could not be resolved on
	// the first pass: deleting into that survivor would have preserved a chunk still
	// containing the subject. By now the survivor has been redacted or has failed, so
	// the collision can be re-evaluated once. Once only — a chunk still unresolved
	// after this is reported deferred and needs a human, not an unbounded retry loop.
	for _, r := range retries {
		if next := e.applyRedact(ctx, r.action, ids, plan, res); next != nil {
			e.deferRedaction(r.action, res, fmt.Sprintf(
				"after redaction this record duplicated record %s, which is itself still "+
					"unresolved, so it was left untouched and needs manual handling",
				next.survivorID))
		}
	}

	if e.Person != nil {
		e.erasePersonRecords(ctx, scope, ids, idErr, res)
	}

	res.dropErasedSources()

	// After every action, whatever its outcome: a partial erasure still changed
	// rows a cached trace may hold (design §15.12, GitHub #415 item 3).
	e.evictAssembledTraces(ctx, res)

	// An error means something WENT WRONG. A deferred redaction did not go wrong
	// — it is a capability this slice does not have yet, and erroring on it would
	// make every shared-row erasure look like a malfunction. The guard against
	// mistaking it for success is Complete(), which the caller must consult
	// before moving the request to StateActioned.
	if len(res.Failed) > 0 {
		return res, fmt.Errorf("%w: %d of %d planned row(s) failed",
			ErrPartialErasure, len(res.Failed), len(plan.Actions))
	}
	return res, nil
}

// Reasons for the store-level deferrals (design §15.10). This text is what
// the subject-facing report carries as the deferral detail.
const (
	// reasonNoRedactionPath: slice 5d-0. Only project_memory_chunks have a
	// redaction path; a shared transcript row handed to the chunk redactor used
	// to end FAILED ("memory chunk … not found") instead of deferred.
	reasonNoRedactionPath = "no redaction path for this record type is configured (removing one " +
		"participant from a shared conversation needs the transcript store, slice 5d-1); it has NOT been changed"
	// reasonLiveSession: no fenced session store is wired (SQLite keeps
	// channel sessions only in the daemon's memory, which this process cannot
	// reach), so a session is never erased from here (§15.10 item 5, §15.18).
	reasonLiveSession = "this is live conversation state held only in the daemon's memory " +
		"(no fenced session store, as on SQLite), which this command cannot reach; this record " +
		"has NOT been changed; it ends when the daemon restarts, or clear it through its channel"
)

// deferredStoreReason reports why an action must be deferred before any store is
// touched, or "" when it may proceed.
func (e *Executor) deferredStoreReason(a Action) string {
	if a.Table == TableChannelSessions {
		if !e.sessionErasable() {
			return reasonLiveSession
		}
		return "" // 5d-2 handles both dispositions (applySessionErase)
	}
	if a.Disposition == DispositionRedact && !redactableTable(a.Table) && !e.transcriptRedactable(a.Table) && !e.profileRedactable(a.Table) {
		return reasonNoRedactionPath
	}
	return ""
}

// redactableTable reports whether a table has the chunk redaction path (slice
// 5c). Transcripts have their own (transcriptRedactable, 5d-1).
func redactableTable(t LinkableTable) bool { return t == TableProjectMemoryChunks }

// transcriptRedactable reports whether a shared transcript row can be
// redacted: a transcript table with the 5d-1 store wired.
func (e *Executor) transcriptRedactable(t LinkableTable) bool {
	if t != TableChatAuditLog && t != TableTaskMessages {
		return false
	}
	return e != nil && e.Redact != nil && e.Redact.Transcripts != nil
}

// evictAssembledTraces runs the trace-cache evictor and records what it did. A
// failure is a FailedAction: the cache still holds a copy of erased data, so the
// erasure is incomplete exactly as if a row had failed.
func (e *Executor) evictAssembledTraces(ctx context.Context, res *ErasureResult) {
	ev := e.Traces
	if ev == nil {
		ev, _ = e.Rows.(TraceCacheEvictor)
	}
	if ev == nil {
		res.AssembledTraceCache = TraceCacheNotWired
		return
	}
	n, applicable, err := ev.EvictAssembledTraces(ctx)
	switch {
	case err != nil:
		res.AssembledTraceCache = TraceCacheFailed
		res.Failed = append(res.Failed, FailedAction{
			Table: TableBlackboxTraceCache, RowID: "*",
			Err: "evicting the cached black-box traces, which may hold copies of the erased " +
				"records, failed: " + err.Error(),
		})
	case !applicable:
		res.AssembledTraceCache = TraceCacheNotApplicable
	default:
		res.AssembledTraceCache = TraceCacheEvicted
		res.AssembledTracesEvicted = n
	}
}

// applyDelete routes one delete to the right store and records the outcome.
func (e *Executor) applyDelete(ctx context.Context, a Action, res *ErasureResult) {
	if a.Table == TableArtifacts {
		counts, err := e.Artifacts.EraseArtifact(ctx, a.RowID)
		if err != nil {
			res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID, Err: err.Error()})
			return
		}
		res.ArtifactsErased++
		res.addDerived(counts)
		res.Deleted = append(res.Deleted, DeletedRecord{Table: a.Table, RowID: a.RowID})
		return
	}
	if a.Table == TableExtractedDocuments {
		counts, source, err := e.Artifacts.EraseDocument(ctx, a.RowID)
		res.addDerived(counts) // what went before a failure is gone too
		if err != nil {
			res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID, Err: err.Error()})
			return
		}
		res.DocumentsErased++
		if source != "" {
			res.SourceFilesKept = append(res.SourceFilesKept, SourceFileKept{DocumentID: a.RowID, ArtifactID: source})
		}
		res.RowsDeleted++
		res.Deleted = append(res.Deleted, DeletedRecord{Table: a.Table, RowID: a.RowID})
		return
	}
	var counts ArtifactErasureCounts
	var err error
	if rows, ok := e.Rows.(DerivedRowDeleter); ok {
		counts, err = rows.DeleteRowDerived(ctx, a.Table, a.RowID)
	} else {
		err = e.Rows.DeleteRow(ctx, a.Table, a.RowID)
	}
	if err != nil {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID, Err: err.Error()})
		return
	}
	res.addDerived(counts)
	res.RowsDeleted++
	res.Deleted = append(res.Deleted, DeletedRecord{Table: a.Table, RowID: a.RowID})
}

func (r *ErasureResult) addDerived(c ArtifactErasureCounts) {
	r.DerivedChunksDeleted += c.ChunksDeleted
	r.DerivedGraphEntitiesDeleted += c.GraphEntitiesDeleted
	r.DerivedGraphEdgesDeleted += c.GraphEdgesDeleted
	r.QuarantinedCopiesDeleted += c.QuarantinedCopiesDeleted
}

// dropErasedSources takes off the list the source files that a later action of
// the same erasure removed.
func (r *ErasureResult) dropErasedSources() {
	r.SourceFilesKept = slices.DeleteFunc(r.SourceFilesKept, func(k SourceFileKept) bool {
		return slices.ContainsFunc(r.Deleted, func(d DeletedRecord) bool {
			return d.Table == TableArtifacts && d.RowID == k.ArtifactID
		})
	})
}

// UnlinkableResidual is one audit row that mentions the subject but cannot be
// linked to them (GitHub #990): its table, id and project, never its text.
type UnlinkableResidual struct {
	Table     string `json:"table"`
	RowID     string `json:"row_id"`
	ProjectID string `json:"project_id"`
}
