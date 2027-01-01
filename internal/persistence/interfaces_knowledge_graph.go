// Package persistence — knowledge-graph interfaces.
//
// Entity / Edge / Mention persistence powering the LLM-extracted KG from memory chunks. See https://docs.vornik.io
// Split from interfaces.go on 2026-05-28 to keep each domain in
// its own file. Same package; no API change — pure file-org.
package persistence

import (
	"context"
	"sort"
)

// KnowledgeEntityRepository persists typed nouns derived from the
// chunk corpus. Phase 43+ of the knowledge-graph memory roadmap.
type KnowledgeEntityRepository interface {
	// Insert writes a new entity. The unique (project_id, type,
	// canonical_name) constraint means duplicates land as
	// ErrDuplicateKey — the resolver short-circuits before Insert
	// when a match exists.
	Insert(ctx context.Context, e *KnowledgeEntity) error

	// ListMissingEmbedding returns up to limit entities that are not
	// superseded and whose embedding is NULL, oldest first, across projects
	// (GitHub #459). A limit <= 0 lists every one.
	ListMissingEmbedding(ctx context.Context, limit int) ([]*KnowledgeEntity, error)

	// UpdateEmbedding writes vec on an entity whose embedding is still NULL;
	// on one that already has a vector it changes nothing (GitHub #459).
	UpdateEmbedding(ctx context.Context, id string, vec []float32) error

	// Get returns one entity by id, or (nil, ErrNotFound). See internal/persistence/misscontract.
	//
	// This method disagreed with itself across backends until 2026-08-19 —
	// ErrNotFound on sqlite, (nil, nil) on postgres, with no suite case
	// covering a miss. Every consumer was written for the postgres shape, so
	// on sqlite a missing entity aborted graph.Subgraph instead of dropping
	// the seed. Callers still collapse not-found and cross-project to a nil
	// entity: distinguishing them would let a caller probe another project's
	// id space.
	Get(ctx context.Context, id string) (*KnowledgeEntity, error)

	// GetByCanonical returns the entity with this (project, type,
	// canonical_name) tuple, or (nil, ErrNotFound). See internal/persistence/misscontract.
	// Powers the resolver's pre-LLM exact-match path.
	GetByCanonical(ctx context.Context, projectID, entityType, canonicalName string) (*KnowledgeEntity, error)

	// List returns entities matching the filter. Default
	// lifecycle = ['published'].
	List(ctx context.Context, filter KnowledgeEntityFilter) ([]*KnowledgeEntity, error)

	// SimilarByEmbedding returns top-K entities of the same type
	// ranked by vector cosine distance. Powers the resolver's
	// catalog input + the searcher's "find entity" UX. Returns
	// empty slice when pgvector isn't installed.
	SimilarByEmbedding(ctx context.Context, projectID, entityType string, embedding []float32, limit int) ([]*KnowledgeEntity, error)

	// UpdateLifecycle flips an entity's lifecycle_state, leaving
	// every other column intact. Cascade worker (Phase 50) calls
	// this when a chunk transition fans out to derived entities.
	UpdateLifecycle(ctx context.Context, id, newState string) error

	// AddAlias appends one alias atomically (JSONB || merge).
	// Resolver merge path uses this when a candidate name is a
	// known variant of an existing entity.
	AddAlias(ctx context.Context, id, alias string) error
}

// KnowledgeEdgeRepository persists typed relationships between
// entities.
type KnowledgeEdgeRepository interface {
	// UpsertEdge inserts a new edge OR merges into an existing
	// edge with the same (project, from, predicate, to) tuple.
	// On merge: source_chunks gets the new chunk appended (no
	// duplicates); properties merge JSONB-style; confidence +
	// faithfulness take the max of old vs new.
	UpsertEdge(ctx context.Context, e *KnowledgeEdge) error

	// Get returns one edge by id, or (nil, ErrNotFound). See internal/persistence/misscontract.
	Get(ctx context.Context, id string) (*KnowledgeEdge, error)

	// List returns edges matching the filter.
	List(ctx context.Context, filter KnowledgeEdgeFilter) ([]*KnowledgeEdge, error)

	// EdgesForEntity returns all edges touching entityID
	// (incoming + outgoing). Powers the entity detail page +
	// 1-hop subgraph view.
	EdgesForEntity(ctx context.Context, entityID string, limit int) ([]*KnowledgeEdge, error)

	// UpdateLifecycle flips an edge's lifecycle_state.
	UpdateLifecycle(ctx context.Context, id, newState string) error

	// DropChunkFromSources removes every occurrence of chunkID (exact,
	// case-sensitive) from every edge's source_chunks; an edge left with
	// none is set to quarantined in the same write. Returns the number of
	// edges whose source_chunks changed, quarantined or not — the same
	// count on both drivers (GitHub #450; KG design §5.1). One statement,
	// so atomic. No caller yet: the cascade worker it was written for is
	// not built.
	DropChunkFromSources(ctx context.Context, chunkID string) (int, error)
}

// EntityMentionRepository persists chunk ↔ entity links.
type EntityMentionRepository interface {
	// Insert writes one mention; idempotent on the (chunk_id,
	// entity_id, char_start) primary key — duplicate inserts are
	// silently no-ops.
	Insert(ctx context.Context, m *EntityMention) error

	// ListByEntity returns chunks mentioning entityID, newest
	// chunk first.
	ListByEntity(ctx context.Context, entityID string, limit int) ([]*EntityMention, error)

	// ListByChunk returns the entities a chunk mentions.
	ListByChunk(ctx context.Context, chunkID string) ([]*EntityMention, error)

	// DeleteForChunk removes every mention for one chunk. Used
	// when re-processing a chunk (the pipeline re-runs and
	// produces a fresh entity set).
	DeleteForChunk(ctx context.Context, chunkID string) error
}

// ChunkGraphExtractionRepository is the narrow query surface the
// KG worker uses to drive Stage 0 (chunk selection) of the
// extraction pipeline. Two methods only — pull a batch of flagged
// chunks, then mark each one extracted on success. Failures leave
// needs_graph_extraction = TRUE so the next tick retries; entity
// inserts and edge upserts performed mid-failure are idempotent
// (resolver short-circuits the next time, edges merge source_chunks).
type ChunkGraphExtractionRepository interface {
	// FetchUnextracted returns up to `limit` chunks where
	// needs_graph_extraction = TRUE, oldest first. Replaced and refuted text
	// is left out: no search returns it (GitHub #1460). It keeps its flag, so
	// text that a rollback restores is read then. Reading directly
	// (no row-level lock) is safe because MarkExtracted is the
	// only writer of the flag and the worker is currently single-
	// instance; multi-instance deploys would add SKIP LOCKED.
	FetchUnextracted(ctx context.Context, limit int) ([]ChunkForExtraction, error)

	// MarkExtracted flips needs_graph_extraction = FALSE on
	// successful pipeline run, and clears the failure counter.
	// Caller never invokes this on failure — the flag stays set
	// so the chunk re-enters the next batch.
	MarkExtracted(ctx context.Context, chunkID string) error

	// RecordExtractionFailure increments the chunk's consecutive-failure
	// counter, stores the reason, and reports the new count. When that count
	// reaches maxAttempts the chunk is QUARANTINED — needs_graph_extraction is
	// cleared so it stops re-entering the batch — and quarantined=true is
	// returned.
	//
	// This is the bound that makes truncation-as-an-error safe. Before it, a
	// truncated completion was laundered into "no entities found" and the
	// chunk marked done; making it an honest failure without a counter would
	// instead re-attempt the same ~83% of chunks every tick at a full token
	// budget. A quarantined chunk is re-flagged deliberately (vornikctl memory
	// regraph --quarantined, ReflagQuarantinedChunks) once the cause is fixed.
	//
	// When the failure quarantines the chunk it also zeroes the chunk's
	// transient-failure count (LLD §3.3d).
	RecordExtractionFailure(ctx context.Context, chunkID, reason string, maxAttempts int) (attempts int, quarantined bool, err error)

	// AbsorbTransientFailure spends one of the chunk's uncounted retries for
	// a transient provider failure (LLD §3.3c/§3.3d, GitHub #493): it
	// increments graph_transient_failures when it is below maxTransient and
	// reports whether it did, in one statement, so the budget survives a
	// restart and two workers cannot both spend the last retry. A chunk that
	// does not exist is not absorbed (false, nil). MarkExtracted and a
	// quarantining RecordExtractionFailure zero the count.
	AbsorbTransientFailure(ctx context.Context, chunkID string, maxTransient int) (absorbed bool, err error)

	// ResetTransientFailures zeroes the chunk's transient-failure count: the
	// worker calls it on a non-transient failure (the provider was up).
	ResetTransientFailures(ctx context.Context, chunkID string) error

	// PendingCount reports how many chunks FetchUnextracted has still to
	// return (restricted ones included; replaced and refuted text is not).
	// Powers the worker's "still draining" gauge so dashboards can
	// show backlog burn-down.
	PendingCount(ctx context.Context) (int, error)

	// Stats returns a global snapshot of pipeline progress —
	// pending/done chunk counts plus the resulting entity, edge,
	// and mention totals (and entity counts by type). One round-
	// trip; powers the /ui/memory KG progress widget.
	Stats(ctx context.Context) (*KGStats, error)

	// ReflagChunksMissingEdges flips needs_graph_extraction back
	// to TRUE on every chunk in projectID that produced ZERO
	// published edges — i.e. chunk.id is absent from every
	// knowledge_edges.source_chunks for that project. The KG
	// worker then picks them up on its next tick and re-runs the
	// extraction pipeline with whatever logic is current.
	//
	// Use case: after a pipeline-logic fix (e.g. the 2026-05-25
	// evidence-substring normalisation) the operator wants the
	// existing isolated entities to actually benefit, not just
	// future ingest. Without this surface, the daemon waits for
	// new chunks to arrive before the fix has measurable impact.
	//
	// Project-scoped (not global) so a fix doesn't gratuitously
	// reprocess every project's history. Idempotent: re-running
	// against the same project re-flags the same chunk set,
	// minus any that the latest pass DID manage to extract edges
	// from. Returns the number of rows flipped.
	//
	// `countOnly` when true skips the UPDATE and just returns
	// the count of chunks that WOULD be re-flagged — used by
	// --dry-run and the daemon's CLI probe.
	ReflagChunksMissingEdges(ctx context.Context, projectID string, countOnly bool) (int, error)

	// ReflagQuarantinedChunks gives QUARANTINED chunks (needs_graph_extraction
	// cleared AND graph_extraction_attempts > 0 — the worker's failure bound
	// was reached) back to the KG worker with a fresh attempt budget: one
	// UPDATE sets needs_graph_extraction = TRUE and graph_extraction_attempts
	// = 0, re-checking the quarantine predicate itself, so a chunk that is not
	// quarantined is never touched. graph_extraction_error is kept.
	//
	// projectID "" selects every project. errorContains, when non-empty,
	// narrows to chunks whose graph_extraction_error contains it as a
	// literal, case-sensitive substring (never LIKE: the two drivers
	// disagree on its case rule and its wildcards).
	//
	// Returns one row per project holding at least one quarantined chunk —
	// the denominator (Quarantined) beside the selection (Matched) — and, when
	// countOnly is false, ReFlagged: the rows the UPDATE wrote. The census and
	// the UPDATE run in one transaction. Knowledge-graph LLD §3.3b
	// (2026-10-16, after #284).
	ReflagQuarantinedChunks(ctx context.Context, projectID, errorContains string, countOnly bool) ([]QuarantineReflagCount, error)
}

// QuarantineReflagCount is one project's row of a ReflagQuarantinedChunks
// report. Quarantined counts every quarantined chunk examined; Matched the
// ones whose error matched; ReFlagged the ones written (0 on a count-only
// call). Under READ COMMITTED ReFlagged can exceed Matched by a chunk the
// worker quarantined between the census and the UPDATE.
type QuarantineReflagCount struct {
	ProjectID   string
	Quarantined int
	Matched     int
	ReFlagged   int
}

// MergeQuarantineReflag folds the UPDATE's per-project row counts into the
// census, both drivers' one assembly. A project the UPDATE wrote but the census
// did not see (quarantined between the two statements) is still reported, so
// the ReFlagged total is always the number of rows written. Sorted by project.
func MergeQuarantineReflag(census []QuarantineReflagCount, reflagged map[string]int) []QuarantineReflagCount {
	out := make([]QuarantineReflagCount, 0, len(census)+len(reflagged))
	seen := make(map[string]bool, len(census))
	for _, c := range census {
		c.ReFlagged = reflagged[c.ProjectID]
		seen[c.ProjectID] = true
		out = append(out, c)
	}
	for p, n := range reflagged {
		if !seen[p] {
			out = append(out, QuarantineReflagCount{ProjectID: p, ReFlagged: n})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectID < out[j].ProjectID })
	return out
}

// KGStats is the snapshot used by the UI / dashboards to render
// "is the KG pipeline draining?". One value per metric of
// interest; per-project breakdown isn't carried because the
// pipeline drains globally with one worker.
type KGStats struct {
	ChunksPending int // still flagged, replaced text included
	ChunksDone    int
	// ReplacedPending and ReplacedDone are the parts of the two that a newer
	// version replaced or a person refuted: a search does not find them (#1460).
	ReplacedPending int
	ReplacedDone    int

	Entities       int
	Edges          int
	Mentions       int
	EntitiesByType map[string]int
}

// CurrentText returns the extraction's progress over the text a search can
// find: the chunks still to read, all of them, and the percentage read.
func (s KGStats) CurrentText() (pending, total int, percent float64) {
	pending = s.ChunksPending - s.ReplacedPending
	done := s.ChunksDone - s.ReplacedDone
	total = pending + done
	if total > 0 {
		percent = 100 * float64(done) / float64(total)
	}
	return pending, total, percent
}

// ReplacedChunkSQL is true for a chunk that a newer version replaced or that
// was refuted; no search returns one.
const ReplacedChunkSQL = `(validation_status IN ('superseded','refuted'))`

// ChunkForExtraction is the minimal slice of project_memory_chunks
// the worker needs. Distinct from MemoryChunk in internal/memory
// to avoid an import cycle when the worker (in
// internal/memory/graph) wires this repo.
type ChunkForExtraction struct {
	ID        string
	ProjectID string
	Content   string
}

// ChunkExtractionErrorMaxBytes bounds the stored failure reason. An LLM or
// gateway error can carry a whole response body; the column is for diagnosis,
// not archival.
const ChunkExtractionErrorMaxBytes = 2048
