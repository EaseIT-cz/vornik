package postgres

import (
	"context"
	"fmt"

	"vornik.io/vornik/internal/persistence"
)

// ChunkGraphExtractionRepository is the Postgres backing for the
// KG worker's chunk-selection queries. The migration v26 backfill
// flipped every existing chunk's needs_graph_extraction flag to
// TRUE; the partial index
// (idx_project_memory_chunks_needs_graph_extraction) keeps these
// queries cheap regardless of total chunk count.
type ChunkGraphExtractionRepository struct {
	db DBTX
}

func NewChunkGraphExtractionRepository(db DBTX) *ChunkGraphExtractionRepository {
	return &ChunkGraphExtractionRepository{db: db}
}

func (r *ChunkGraphExtractionRepository) FetchUnextracted(ctx context.Context, limit int) ([]persistence.ChunkForExtraction, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, project_id, content
		FROM project_memory_chunks
		WHERE needs_graph_extraction = TRUE
		  AND NOT `+persistence.ReplacedChunkSQL+`
		  AND `+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id")+`
		ORDER BY created_at ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, mapDBError(err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]persistence.ChunkForExtraction, 0, limit)
	for rows.Next() {
		var c persistence.ChunkForExtraction
		if err := rows.Scan(&c.ID, &c.ProjectID, &c.Content); err != nil {
			return nil, mapDBError(err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *ChunkGraphExtractionRepository) MarkExtracted(ctx context.Context, chunkID string) error {
	if chunkID == "" {
		return fmt.Errorf("MarkExtracted: chunk_id required")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET    needs_graph_extraction = FALSE,
		       graph_extraction_attempts = 0,
		       graph_extraction_error = '',
		       graph_transient_failures = 0
		WHERE  id = $1`, chunkID)
	return mapDBError(err)
}

// RecordExtractionFailure increments the failure counter and quarantines the
// chunk once it reaches maxAttempts. Single statement so a concurrent worker
// cannot read-modify-write a stale count.
func (r *ChunkGraphExtractionRepository) RecordExtractionFailure(ctx context.Context, chunkID, reason string, maxAttempts int) (int, bool, error) {
	if chunkID == "" {
		return 0, false, fmt.Errorf("RecordExtractionFailure: chunk_id required")
	}
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if len(reason) > persistence.ChunkExtractionErrorMaxBytes {
		reason = reason[:persistence.ChunkExtractionErrorMaxBytes]
	}
	var attempts int
	var stillFlagged bool
	err := r.db.QueryRowContext(ctx, `
		UPDATE project_memory_chunks
		SET    graph_extraction_attempts = graph_extraction_attempts + 1,
		       graph_extraction_error    = $2,
		       needs_graph_extraction    = (graph_extraction_attempts + 1 < $3),
		       graph_transient_failures  = CASE WHEN graph_extraction_attempts + 1 < $3
		                                        THEN graph_transient_failures ELSE 0 END
		WHERE  id = $1
		RETURNING graph_extraction_attempts, needs_graph_extraction`,
		chunkID, reason, maxAttempts).Scan(&attempts, &stillFlagged)
	if err != nil {
		return 0, false, mapDBError(err)
	}
	return attempts, !stillFlagged, nil
}

// AbsorbTransientFailure spends one uncounted retry when the chunk has one
// left (LLD §3.3d, GitHub #493). The guard and the increment are one UPDATE.
func (r *ChunkGraphExtractionRepository) AbsorbTransientFailure(ctx context.Context, chunkID string, maxTransient int) (bool, error) {
	if chunkID == "" {
		return false, fmt.Errorf("AbsorbTransientFailure: chunk_id required")
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET    graph_transient_failures = graph_transient_failures + 1
		WHERE  id = $1 AND graph_transient_failures < $2`, chunkID, maxTransient)
	if err != nil {
		return false, mapDBError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, mapDBError(err)
	}
	return n == 1, nil
}

// ResetTransientFailures zeroes the chunk's uncounted-retry count.
func (r *ChunkGraphExtractionRepository) ResetTransientFailures(ctx context.Context, chunkID string) error {
	if chunkID == "" {
		return fmt.Errorf("ResetTransientFailures: chunk_id required")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks SET graph_transient_failures = 0 WHERE id = $1`, chunkID)
	return mapDBError(err)
}

func (r *ChunkGraphExtractionRepository) PendingCount(ctx context.Context) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
		SELECT count(*) FROM project_memory_chunks
		WHERE needs_graph_extraction = TRUE AND NOT `+persistence.ReplacedChunkSQL+
		` AND `+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id")).Scan(&n)
	if err != nil {
		return 0, mapDBError(err)
	}
	return n, nil
}

// Stats reads pending/done chunk counts plus the resulting
// entity/edge/mention totals in one round-trip (well — five
// queries, but no per-row work). Each query hits an indexed
// path: chunks via the partial index, entities/edges/mentions
// via simple count(*) on small tables. Adequate for the
// /ui/memory landing page render.
func (r *ChunkGraphExtractionRepository) Stats(ctx context.Context) (*persistence.KGStats, error) {
	out := &persistence.KGStats{EntitiesByType: map[string]int{}}

	if err := r.db.QueryRowContext(ctx, `
		SELECT count(*) FILTER (WHERE needs_graph_extraction = TRUE),
		       count(*) FILTER (WHERE needs_graph_extraction = FALSE),
		       count(*) FILTER (WHERE needs_graph_extraction = TRUE AND `+persistence.ReplacedChunkSQL+`),
		       count(*) FILTER (WHERE needs_graph_extraction = FALSE AND `+persistence.ReplacedChunkSQL+`)
		FROM project_memory_chunks`).Scan(&out.ChunksPending, &out.ChunksDone, &out.ReplacedPending, &out.ReplacedDone); err != nil {
		return nil, mapDBError(err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM knowledge_entities`).Scan(&out.Entities); err != nil {
		return nil, mapDBError(err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM knowledge_edges`).Scan(&out.Edges); err != nil {
		return nil, mapDBError(err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM entity_mentions`).Scan(&out.Mentions); err != nil {
		return nil, mapDBError(err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT type, count(*) FROM knowledge_entities GROUP BY type ORDER BY count(*) DESC`)
	if err != nil {
		return nil, mapDBError(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, mapDBError(err)
		}
		out.EntitiesByType[t] = n
	}
	return out, rows.Err()
}

// ReflagChunksMissingEdges flips needs_graph_extraction = TRUE on
// every project chunk that produced ZERO published edges. The
// candidate set is computed via NOT EXISTS against
// knowledge_edges.source_chunks (a TEXT[] containing chunk IDs) —
// a single round-trip whose plan uses the GIN-friendly source_chunks
// index that knowledge_edges already carries.
//
// countOnly=true returns the candidate count without writing,
// powering the CLI's --dry-run preview.
//
// Both branches scope by project_id so a fix only re-flags the
// project the operator opted in. Lifecycle filter: only
// 'published' edges count — quarantined / superseded edges are
// ignored, matching the recall path's "active" view.
func (r *ChunkGraphExtractionRepository) ReflagChunksMissingEdges(ctx context.Context, projectID string, countOnly bool) (int, error) {
	if projectID == "" {
		return 0, fmt.Errorf("ReflagChunksMissingEdges: project_id required")
	}
	const candidateSQL = `
		SELECT c.id
		FROM project_memory_chunks c
		WHERE c.project_id = $1
		  AND c.needs_graph_extraction = FALSE
		  AND NOT ` + persistence.ReplacedChunkSQL + `
		  AND NOT EXISTS (
		    SELECT 1
		    FROM knowledge_edges e
		    WHERE e.project_id = $1
		      AND e.lifecycle_state = 'published'
		      AND c.id = ANY(e.source_chunks)
		  )`
	if countOnly {
		var n int
		err := r.db.QueryRowContext(ctx,
			`SELECT count(*) FROM ( `+candidateSQL+` ) candidates`, projectID).Scan(&n)
		if err != nil {
			return 0, mapDBError(err)
		}
		return n, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET    needs_graph_extraction = TRUE
		WHERE  id IN ( `+candidateSQL+` )`, projectID)
	if err != nil {
		return 0, mapDBError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, mapDBError(err)
	}
	return int(n), nil
}

// quarantineSelectPG is the quarantine predicate plus the optional project
// filter ($1, "" = every project). It matches idx_chunks_graph_quarantined.
const quarantineSelectPG = `needs_graph_extraction = FALSE
		  AND graph_extraction_attempts > 0
		  AND ($1::text = '' OR project_id = $1::text)`

// errorMatchPG is the literal, case-sensitive substring match on the stored
// error ($2, "" = every error). strpos, not LIKE: no wildcards, and the same
// case rule as SQLite's instr (knowledge-graph LLD §3.3b).
const errorMatchPG = `($2::text = '' OR strpos(graph_extraction_error, $2::text) > 0)`

// ReflagQuarantinedChunks — see persistence.ChunkGraphExtractionRepository.
// The census and the UPDATE share one transaction; the UPDATE re-checks the
// quarantine predicate, so a chunk that is not quarantined when it runs is
// never written.
func (r *ChunkGraphExtractionRepository) ReflagQuarantinedChunks(ctx context.Context, projectID, errorContains string, countOnly bool) ([]persistence.QuarantineReflagCount, error) {
	tx, owns, err := persistence.BeginTx(ctx, r.db, nil)
	if err != nil {
		return nil, mapDBError(err)
	}
	x := r.db
	if owns {
		defer func() { _ = tx.Rollback() }()
		x = tx
	}
	rows, err := x.QueryContext(ctx, `
		SELECT project_id, count(*), count(*) FILTER (WHERE `+errorMatchPG+`)
		FROM   project_memory_chunks
		WHERE  `+quarantineSelectPG+`
		GROUP  BY project_id
		ORDER  BY project_id`, projectID, errorContains)
	if err != nil {
		return nil, mapDBError(err)
	}
	var census []persistence.QuarantineReflagCount
	for rows.Next() {
		var c persistence.QuarantineReflagCount
		if err := rows.Scan(&c.ProjectID, &c.Quarantined, &c.Matched); err != nil {
			_ = rows.Close()
			return nil, mapDBError(err)
		}
		census = append(census, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, mapDBError(err)
	}
	_ = rows.Close()
	if countOnly {
		return persistence.MergeQuarantineReflag(census, nil), nil
	}
	upd, err := x.QueryContext(ctx, `
		UPDATE project_memory_chunks
		SET    needs_graph_extraction    = TRUE,
		       graph_extraction_attempts = 0
		WHERE  `+quarantineSelectPG+`
		  AND  `+errorMatchPG+`
		RETURNING project_id`, projectID, errorContains)
	if err != nil {
		return nil, mapDBError(err)
	}
	written := map[string]int{}
	for upd.Next() {
		var p string
		if err := upd.Scan(&p); err != nil {
			_ = upd.Close()
			return nil, mapDBError(err)
		}
		written[p]++
	}
	if err := upd.Err(); err != nil {
		_ = upd.Close()
		return nil, mapDBError(err)
	}
	_ = upd.Close()
	if owns {
		if err := tx.Commit(); err != nil {
			return nil, mapDBError(err)
		}
	}
	return persistence.MergeQuarantineReflag(census, written), nil
}
