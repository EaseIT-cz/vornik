package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"
	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/persistence"
)

// Capacity ceilings for result-slice pre-allocation. The `limit`
// arguments to the List* methods are caller-supplied and, on some
// paths, reach these functions before an upper bound is applied, so
// the pre-allocation capacity hint is clamped to bound the allocation
// (CodeQL go/uncontrolled-allocation-size). The SQL `LIMIT` still uses
// the true limit and append grows the slice past the hint, so results
// are never truncated by these caps.
const (
	maxRecentChunkPrealloc   = 50
	maxChunkContentsPrealloc = 10000
)

// Repository handles all database operations for the memory system.
// It uses database/sql with lib/pq and speaks directly to pgvector via
// text-literal vector syntax rather than importing a pgvector-go driver.
type Repository struct {
	approvalRetention func(string) bool
	db                *sql.DB
	pgvectorOnce      sync.Once
	pgvectorAvail     bool
	logger            zerolog.Logger
	// metrics + metricsProject carry the §5.7 recency signals. Optional:
	// a nil Metrics disables emission without disabling the re-rank, so a
	// deployment without observability still ranks correctly.
	// metrics carries the §5.7 recency signals. Optional: a nil Metrics
	// disables emission without disabling the re-rank, so a deployment
	// without observability still ranks correctly. The project label comes
	// from the CALL, not from construction — this Repository serves every
	// project, so a constructor-time label would attribute every search to
	// whichever project happened to be wired first.
	metrics *Metrics
	// traceSink (optional) persists the §5.7 `recency_rerank` stage row,
	// mirroring the Searcher's trust_verdict sink. Nil disables the row
	// without disabling the re-rank or its metrics — three independent
	// observability channels, none load-bearing for correctness.
	traceSink persistence.MemorySearchStageRepository
	// recency governs the freshness + series re-rank applied to every
	// hybrid search (2026-09-16-retrieval-recency-design.md §5.5). Held
	// here rather than threaded through each call because it is a
	// deployment-level policy, not a per-query one, and because the
	// over-fetch it implies has to reach the SQL.
	recency RecencyConfig
	// perArm is memory.search_candidates_per_arm; 0 means perArmCandidateCap.
	perArm int
}

// NewRepository creates a new Repository.
func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db, logger: zerolog.Nop(), recency: DefaultRecencyConfig()}
}

// SetMetrics wires the recency observability signals. Nil-safe.
func (r *Repository) SetMetrics(m *Metrics) {
	if r != nil {
		r.metrics = m
	}
}

// SetSearchStageSink wires the §5.7 recency_rerank trace. Nil-safe.
func (r *Repository) SetSearchStageSink(sink persistence.MemorySearchStageRepository) {
	if r != nil {
		r.traceSink = sink
	}
}

// SetRecencyConfig wires the operator's recency policy. Nil-safe. Setting a
// config with Enabled=false restores byte-identical pre-change ranking,
// including the over-fetch — the switch is a true revert, not a partial one
// (§5.6), and §7 test 5 pins that.
func (r *Repository) SetRecencyConfig(cfg RecencyConfig) {
	if r != nil {
		r.recency = cfg.applyDefaults()
	}
}

// SetCandidatesPerArm sets how many chunks each arm of a hybrid search may
// contribute (GitHub #1318). 0 keeps perArmCandidateCap; internal/config
// refuses anything outside 20 to 200. Nil-safe.
func (r *Repository) SetCandidatesPerArm(n int) {
	if r != nil {
		r.perArm = n
	}
}

func (r *Repository) candidatesPerArm() int {
	if r == nil || r.perArm <= 0 {
		return perArmCandidateCap
	}
	return r.perArm
}

// widenedArms reports whether the operator raised the candidates per arm.
func (r *Repository) widenedArms() bool { return r.candidatesPerArm() > perArmCandidateCap }

// fetchRows is how many rows a hybrid statement returns for limit.
func (r *Repository) fetchRows(limit int) int {
	return overFetchLimit(limit, r.recency, r.candidatesPerArm())
}

// queryHybrid runs a hybrid statement with settings that hold for it alone. The
// caller defers done, which closes the rows.
//
// jit is off: PostgreSQL compiled the statement anew for each search, which took
// 0.7 s of 2.2 to 3.3 s on a project of 401,216 chunks and saved less (#1633).
//
// An HNSW index scan yields at most hnsw.ef_search rows (40 unless set), fewer
// after the filters, so a raised candidates-per-arm raises it too.
func (r *Repository) queryHybrid(ctx context.Context, query string, args ...any) (rows *sql.Rows, done func(), err error) {
	settings := "SET LOCAL jit = off"
	if r.widenedArms() {
		settings += fmt.Sprintf("; SET LOCAL hnsw.ef_search = %d", 2*r.candidatesPerArm())
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	if _, err = tx.ExecContext(ctx, settings); err == nil {
		rows, err = tx.QueryContext(ctx, query, args...)
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, nil, err
	}
	return rows, func() { _ = rows.Close(); _ = tx.Rollback() }, nil
}

// SetLogger wires repository-level degraded-search logs. Nil-safe so tests and
// disabled memory setups can call it without scaffolding.
func (r *Repository) SetLogger(l zerolog.Logger) {
	if r != nil {
		r.logger = l
	}
}

// pgvectorAvailable detects whether the pgvector extension is installed.
// The result is cached after the first call.
func (r *Repository) pgvectorAvailable(ctx context.Context) bool {
	r.pgvectorOnce.Do(func() {
		var exists bool
		err := r.db.QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname='vector')").Scan(&exists)
		if err == nil {
			r.pgvectorAvail = exists
		}
	})
	return r.pgvectorAvail
}

// UpsertChunks inserts chunks into project_memory_chunks, skipping duplicates
// identified by (project_id, content_hash).
//
// Refuses the whole batch with ErrDamagedText when any chunk's content is
// damaged text (GitHub #389, memory-ingest-paths.md §8.2b "structural
// floor"): this is the only writer of project_memory_chunks (GitHub #1703
// removed the second one), so a future caller inherits the guard.
func (r *Repository) UpsertChunks(ctx context.Context, chunks []MemoryChunk) error {
	if len(chunks) == 0 {
		return nil
	}
	for i := range chunks {
		if err := ScanTextDamage(chunks[i].Content).Err(chunks[i].SourceName); err != nil {
			return err
		}
	}

	// embed_input_hash is written HERE, at insert, rather than recomputed at
	// eviction. The cache key is a hash of the CONTEXTUALISED input (the
	// source-name prefix + content), so recomputing it later couples erasure
	// to buildEmbedContext staying byte-identical forever: change the prefix
	// format and every previously-cached vector is orphaned under both keys —
	// retained, never hit again, and unreachable by any Art 17 path. Recording
	// the key the embed actually used removes that coupling.
	// See memory.EmbedInputHash and the erasure path in repository.go.
	const q = `
INSERT INTO project_memory_chunks
    (id, project_id, task_id, artifact_id, source_name, chunk_index, content, content_hash,
     embed_input_hash,
     needs_graph_extraction,
     derived_from_extracted_document_id, derived_from_section_id,
     event_time,
     series_key)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, TRUE, $10, $11, $12, $13)
ON CONFLICT (project_id, content_hash) DO NOTHING`

	for _, c := range chunks {
		// Optional FK columns must arrive as NULL when empty.
		// Legacy callers (the markdown-OUTPUT path via
		// IngestText/IngestFile) populate TaskID and ArtifactID
		// from task.ID and artifact.ID — always non-empty.
		// IngestExtractedSections triggered via the operator API
		// has no task context, so passing "" would violate
		// project_memory_chunks_task_id_fkey. Same for the
		// derived_from_* provenance pointers introduced alongside
		// the document-extraction pipeline.
		_, err := r.db.ExecContext(ctx, q,
			c.ID, c.ProjectID,
			nullableString(c.TaskID), nullableString(c.ArtifactID),
			c.SourceName, c.ChunkIndex, c.Content, c.ContentHash,
			EmbedInputHash(c.SourceName, c.Content),
			nullableString(c.DerivedFromExtractedDocumentID),
			nullableString(c.DerivedFromSectionID),
			// A zero EventTime must arrive as NULL, not '0001-01-01': a
			// non-NULL zero date would satisfy COALESCE and thereby exclude
			// the chunk from every temporal window (design §4.1).
			nullableTime(c.EventTime),
			// Likewise NULL, not "": §5.3's supersession EXISTS is served by
			// a PARTIAL index on `series_key IS NOT NULL`, so an empty string
			// would enrol every non-series chunk in that index and make each
			// one a one-member series. One statement serves both drivers —
			// the sqlite slim schema carries `series_key` for exactly this
			// reason (see internal/persistence/sqlite/schema.go), so a column
			// written here but missing there fails the sqlite lane at insert,
			// not at query.
			nullableString(c.SeriesKey),
		)
		if err != nil {
			return fmt.Errorf("upsert chunk %s: %w", c.ID, err)
		}
	}
	return nil
}

// nullableString turns "" into a typed nil so the SQL driver emits
// NULL for FK / nullable columns. A bare "" goes through as the
// empty-string literal, which fails FK checks against task / artifact
// rows that no longer (or never did) carry such an id.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// LoadChunkPolicies fetches the policy columns added by
// migration 79 for the supplied chunk IDs. Returns a map keyed
// on chunk_id. Missing chunks are absent from the map; the
// caller treats them as "default policy" via the firewall's
// DefaultPolicyForSource (lazy backfill — pre-migration-79
// chunks need no explicit operator action).
//
// Phase A of the Policy-Aware Memory Firewall (LLD:
// https://docs.vornik.io).
// Read-only; the policy columns are nullable for backwards
// compatibility so NULL is the expected value for legacy chunks.
func (r *Repository) LoadChunkPolicies(ctx context.Context, chunkIDs []string) (map[string]ChunkPolicyRow, error) {
	if len(chunkIDs) == 0 {
		return map[string]ChunkPolicyRow{}, nil
	}
	placeholders := make([]string, len(chunkIDs))
	args := make([]any, len(chunkIDs))
	for i, id := range chunkIDs {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	q := fmt.Sprintf(`
SELECT id,
       COALESCE(tenant_id, ''),
       COALESCE(sensitivity_tier, ''),
       COALESCE(provenance_source, ''),
       COALESCE(provenance_producer, ''),
       COALESCE(provenance_trust, 0),
       COALESCE(provenance_url, ''),
       firewall_expires_at,
       permitted_roles,
       allowed_purposes,
       COALESCE(policy_digest, ''),
       COALESCE(content_class, ''),
       COALESCE(validation_status, '')
FROM project_memory_chunks
WHERE id IN (%s)`, strings.Join(placeholders, ","))

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("load chunk policies: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]ChunkPolicyRow, len(chunkIDs))
	for rows.Next() {
		var row ChunkPolicyRow
		var expiresAt sql.NullTime
		var roles, purposes []sql.NullString
		// pq.Array would be ideal but the repository's existing
		// query helpers don't import pq directly. Scan into a
		// nullable text + parse via a small array decoder.
		var rolesArr, purposesArr sql.NullString
		if err := rows.Scan(
			&row.ChunkID,
			&row.TenantID,
			&row.SensitivityTier,
			&row.ProvenanceSource,
			&row.ProvenanceProducer,
			&row.ProvenanceTrust,
			&row.ProvenanceURL,
			&expiresAt,
			&rolesArr,
			&purposesArr,
			&row.PolicyDigest,
			&row.ContentClass,
			&row.ValidationStatus,
		); err != nil {
			return nil, fmt.Errorf("scan chunk policy: %w", err)
		}
		if expiresAt.Valid {
			t := expiresAt.Time
			row.FirewallExpiresAt = &t
		}
		row.PermittedRoles = parsePqArray(rolesArr.String)
		row.AllowedPurposes = parsePqArray(purposesArr.String)
		_ = roles
		_ = purposes
		out[row.ChunkID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iter chunk policies: %w", err)
	}
	return out, nil
}

// ChunkPolicyRow is the row shape LoadChunkPolicies returns.
// Flat structure mirrors the SQL projection 1:1 so adding new
// policy columns is a one-line append here + one new SELECT
// column.
type ChunkPolicyRow struct {
	ChunkID            string
	TenantID           string
	SensitivityTier    string
	ProvenanceSource   string
	ProvenanceProducer string
	ProvenanceTrust    int
	ProvenanceURL      string
	FirewallExpiresAt  *time.Time
	PermittedRoles     []string
	AllowedPurposes    []string
	PolicyDigest       string
	// ContentClass + ValidationStatus are loaded alongside the
	// firewall columns so the caller's ApplyClassifierSignal
	// can override sensitivity to Restricted on credentials
	// chunks without a second query.
	ContentClass     string
	ValidationStatus string
}

// parsePqArray decodes the Postgres array literal form
// `{a,b,c}` into a Go []string. Empty/NULL arrays return nil
// (the firewall's "no restriction" semantic).
//
// Lives here rather than in pgarray.go because the existing
// repository uses sql.NullString instead of pq.Array for the
// fields it cares about; adopting pq.Array everywhere is a
// separate refactor.
func parsePqArray(s string) []string {
	if s == "" || s == "{}" {
		return nil
	}
	// Drop the outer braces.
	if len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' {
		s = s[1 : len(s)-1]
	}
	// Naive split on ',' — works because the firewall's
	// permitted_roles + allowed_purposes elements are
	// identifier-shaped (no commas or quoting needed).
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Strip optional double-quotes Postgres uses when an
		// element contains special chars.
		p = strings.Trim(p, `"`)
		out = append(out, p)
	}
	return out
}

// EnqueueForEmbedding inserts chunk IDs into the embed queue.
// Existing entries are ignored (ON CONFLICT DO NOTHING).
func (r *Repository) EnqueueForEmbedding(ctx context.Context, chunkIDs []string) error {
	if len(chunkIDs) == 0 {
		return nil
	}

	placeholders := make([]string, len(chunkIDs))
	args := make([]interface{}, len(chunkIDs))
	for i, id := range chunkIDs {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	query := fmt.Sprintf(`
INSERT INTO memory_embed_queue (chunk_id, project_id)
SELECT id, project_id FROM project_memory_chunks WHERE id IN (%s)
ON CONFLICT (chunk_id) DO NOTHING`, strings.Join(placeholders, ","))

	_, err := r.db.ExecContext(ctx, query, args...)
	return err
}

// RequeueAllForEmbedding enqueues every chunk in projectID for
// re-embedding. Used by `vornikctl memory reembed` when an operator
// upgrades the embedding model or dimension and wants existing chunks
// rebuilt with the new model. Returns the number of rows added to
// memory_embed_queue. Existing queue entries are preserved
// (ON CONFLICT DO NOTHING) so a half-finished re-embed doesn't
// duplicate work.
//
// Bounded by an explicit projectID so a typo can't accidentally
// re-embed every chunk in the deployment.
func (r *Repository) RequeueAllForEmbedding(ctx context.Context, projectID string) (int, error) {
	if r == nil || r.db == nil || projectID == "" {
		return 0, nil
	}
	const q = `
INSERT INTO memory_embed_queue (chunk_id, project_id)
SELECT id, project_id FROM project_memory_chunks
WHERE project_id = $1
ON CONFLICT (chunk_id) DO NOTHING`
	res, err := r.db.ExecContext(ctx, q, projectID)
	if err != nil {
		return 0, fmt.Errorf("RequeueAllForEmbedding: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RequeueMissingForEmbedding enqueues only the chunks that have NO embedding.
//
// The recovery path for orphaned chunks. RequeueAllForEmbedding is the right tool after
// an intentional model or dimension change, where every vector genuinely must be
// recomputed; it is the wrong tool for repairing a handful of gaps, because it enqueues
// the entire project. On the 2026-08-11 production incident that meant 14,667 chunks
// across two projects to recover 52 — tens of minutes of local-embedder CPU on a live
// host, which is enough friction to make an operator defer the safe action.
//
// Idempotent: ON CONFLICT DO NOTHING, so re-running while the queue still holds rows
// adds nothing and cannot double-embed.
func (r *Repository) RequeueMissingForEmbedding(ctx context.Context, projectID string) (int, error) {
	if r == nil || r.db == nil || projectID == "" {
		return 0, nil
	}
	const q = `
INSERT INTO memory_embed_queue (chunk_id, project_id)
SELECT id, project_id FROM project_memory_chunks
WHERE project_id = $1 AND embedding IS NULL
ON CONFLICT (chunk_id) DO NOTHING`
	res, err := r.db.ExecContext(ctx, q, projectID)
	if err != nil {
		return 0, fmt.Errorf("RequeueMissingForEmbedding: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// DequeueEmbedBatch atomically selects and deletes up to limit rows from the
// embed queue using SKIP LOCKED to allow safe concurrent workers.
// DequeueEmbedBatch atomically pulls a batch of pending embed
// rows from memory_embed_queue and loads the corresponding chunks
// from project_memory_chunks. Both queries run inside a single
// transaction: if anything between the DELETE-RETURNING and the
// final chunk SELECT fails (process crash, ctx cancellation,
// network blip, scan error), the whole tx rolls back and the
// queue rows are preserved for the next worker tick.
//
// Pre-2026-05-29 (audit-agent finding): the DELETE-RETURNING and
// fetchChunksByIDs were separate auto-committed statements.
// Delivery is at-LEAST-once by design (migration 158). Claiming marks
// the row rather than removing it, so a crash before the embedding is
// stored leaves the chunk claimable again instead of orphaning it with
// no queue row and no DLQ trace — the failure this function's previous
// delete-on-claim shape produced for real. Re-embedding a chunk
// overwrites the same value, so a duplicate delivery is harmless.
func (r *Repository) DequeueEmbedBatch(ctx context.Context, limit int) ([]MemoryChunk, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("dequeue embed batch: begin tx: %w", err)
	}
	// Defensive rollback — harmless no-op if the explicit Commit
	// below already fired. Without this, a panic in the scan loop
	// would leak the transaction.
	defer func() { _ = tx.Rollback() }()

	// CLAIM, do not delete. The row survives until the work is acknowledged, so a
	// crash between this commit and the embedding write leaves the chunk in the
	// queue to be re-claimed instead of orphaning it. An abandoned claim ages past
	// embedClaimReclaimAfter and becomes visible again.
	claimQ := `
UPDATE memory_embed_queue
SET claimed_at = now()
WHERE chunk_id IN (
    SELECT chunk_id FROM memory_embed_queue
    WHERE (claimed_at IS NULL OR claimed_at < now() - $2::interval)
      AND ` + persistence.ChunkNotRestrictedSQL("memory_embed_queue.chunk_id") + `
    ORDER BY enqueued_at
    LIMIT $1
    FOR UPDATE SKIP LOCKED
)
RETURNING chunk_id`

	rows, err := tx.QueryContext(ctx, claimQ, limit, EmbedClaimReclaimAfter.String())
	if err != nil {
		return nil, fmt.Errorf("dequeue embed batch: %w", err)
	}

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rerr := rows.Err()
	_ = rows.Close()
	if rerr != nil {
		return nil, rerr
	}
	if len(ids) == 0 {
		// Nothing to do — committing the (empty) tx is fine; the
		// SELECT-with-FOR-UPDATE held a brief row lock that the
		// commit releases.
		return nil, tx.Commit()
	}

	chunks, err := fetchChunksByIDsTx(ctx, tx, ids)
	if err != nil {
		// Rolls back via the deferred Rollback above — queue rows
		// stay intact for the next tick to re-claim.
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("dequeue embed batch: commit: %w", err)
	}
	return chunks, nil
}

// fetchChunksByIDsTx is the tx-bound chunk loader used inside
// DequeueEmbedBatch's transaction. Originally there was also a
// standalone *sql.DB variant (fetchChunksByIDs) but the dequeue
// tx is the only caller — keep just the tx form. The query runs
// inside the same tx as the DELETE-RETURNING so an error aborts
// the whole dequeue.
func fetchChunksByIDsTx(ctx context.Context, tx *sql.Tx, ids []string) ([]MemoryChunk, error) {
	return fetchChunksByIDsExec(ctx, tx, ids)
}

// chunkQueryRunner abstracts *sql.DB and *sql.Tx so the same fetch
// logic serves both auto-committed and transactional callers.
// Stays unexported — caller-facing API is the wrapper above.
type chunkQueryRunner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func fetchChunksByIDsExec(ctx context.Context, q chunkQueryRunner, ids []string) ([]MemoryChunk, error) {
	placeholders := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	query := fmt.Sprintf(`
SELECT id, project_id, COALESCE(task_id,''), COALESCE(artifact_id,''), source_name,
       chunk_index, content, content_hash, created_at
FROM project_memory_chunks
WHERE id IN (%s)
  AND `+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id"), strings.Join(placeholders, ","))
	// ^ GDPR Art 18: a restricted chunk is not sent to the embedding model.
	// Belt to the claim predicate in DequeueEmbedBatch, which leaves it queued.

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("fetch chunks by ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var chunks []MemoryChunk
	for rows.Next() {
		var c MemoryChunk
		if err := rows.Scan(
			&c.ID, &c.ProjectID, &c.TaskID, &c.ArtifactID,
			&c.SourceName, &c.ChunkIndex, &c.Content, &c.ContentHash,
			&c.CreatedAt,
		); err != nil {
			return nil, err
		}
		chunks = append(chunks, c)
	}
	return chunks, rows.Err()
}

// UpdateEmbedding stores the embedding vector for a chunk using pgvector's
// text literal format '[0.1, 0.2, ...]'::vector.
// ErrEmptyEmbedding is returned by UpdateEmbedding when called with
// a zero-length slice. Used by the worker to distinguish "model
// returned empty vector for this chunk" (a real signal worth
// logging + DLQ-ing) from "embedding stored OK". 2026-05-29 audit
// fix: pre-fix UpdateEmbedding silently returned nil on empty
// input, making un-embedded chunks indistinguishable from
// successfully-embedded ones at the caller boundary.
var ErrEmptyEmbedding = fmt.Errorf("memory repo: refusing to store empty embedding")

// UpdateEmbedding stores a chunk's vector and the cache key it was computed under.
//
// embedInputHash is the embedding_cache key this vector was stored under — the hash of
// the CONTEXTUALISED input the embedder was given, which the caller has and this layer
// cannot reconstruct (the prefix depends on source_name and the content's first
// heading). Written in the SAME statement as the vector (migration 150) so the column
// can never disagree with what was cached; pass "" only when the vector was produced
// without going through the cache, which leaves erasure to recompute.
func (r *Repository) UpdateEmbedding(ctx context.Context, chunkID string, embedding []float32, embedInputHash string) error {
	if len(embedding) == 0 {
		return ErrEmptyEmbedding
	}
	lit := vectorLiteral(embedding)
	// P1: Parameterize the vector literal instead of fmt.Sprintf to eliminate
	// SQL injection risk.
	query := `UPDATE project_memory_chunks
	             SET embedding = $1::vector,
	                 embed_input_hash = COALESCE(NULLIF($3, ''), embed_input_hash)
	           WHERE id = $2`
	_, err := r.db.ExecContext(ctx, query, lit, chunkID, embedInputHash)
	return err
}

// StampDefaultPoliciesForNewChunks applies a default policy to
// chunks that don't yet carry an explicit one. Used by the
// Indexer's post-insert hook so newly-ingested chunks land
// with full policy metadata instead of relying on the read-
// time lazy-backfill via DefaultPolicyForSource.
//
// The WHERE policy_digest IS NULL clause is the operator-edit
// guard: once an admin has set policy via UpdateChunkPolicy
// (which stamps a digest), this method won't touch it. Lets
// operator edits stick across re-ingest of the same content.
//
// Phase 2026.5.9 follow-on of the Policy-Aware Memory Firewall.
// Returns rows-affected so callers can confirm the stamp landed
// (0 = every chunk in the batch already had a digest, which is
// the operator-edit-stuck case).
func (r *Repository) StampDefaultPoliciesForNewChunks(
	ctx context.Context,
	chunkIDs []string,
	tenantID, sensitivityTier, provenanceSource, provenanceProducer string,
	provenanceTrust int,
	provenanceURL string,
	firewallExpiresAt *time.Time,
	permittedRoles, allowedPurposes []string,
	policyDigest string,
) (int64, error) {
	if r == nil || r.db == nil || len(chunkIDs) == 0 || policyDigest == "" {
		return 0, nil
	}
	placeholders := make([]string, len(chunkIDs))
	args := make([]any, 0, len(chunkIDs)+10)
	args = append(args,
		nullableString(tenantID),
		nullableString(sensitivityTier),
		nullableString(provenanceSource),
		nullableString(provenanceProducer),
		provenanceTrust,
		nullableString(provenanceURL),
		nullableTime(timeOrNil(firewallExpiresAt)),
		pqStringArray(permittedRoles),
		pqStringArray(allowedPurposes),
		policyDigest,
	)
	for i, id := range chunkIDs {
		placeholders[i] = fmt.Sprintf("$%d", i+11)
		args = append(args, id)
	}
	q := fmt.Sprintf(`
UPDATE project_memory_chunks
   SET tenant_id            = $1,
       sensitivity_tier     = $2,
       provenance_source    = $3,
       provenance_producer  = $4,
       provenance_trust     = $5,
       provenance_url       = $6,
       firewall_expires_at  = $7,
       permitted_roles      = $8,
       allowed_purposes     = $9,
       policy_digest        = $10
 WHERE id IN (%s)
   AND policy_digest IS NULL`, strings.Join(placeholders, ","))
	res, err := r.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("stamp default policies: %w", err)
	}
	return res.RowsAffected()
}

// UpdateChunkPolicy mutates the firewall policy columns on one
// chunk. Recomputes policy_digest from the supplied row; the
// caller is responsible for the canonicalisation (calls
// memoryfirewall.PolicyDigest before invoking this method).
//
// Phase D follow-on of the Policy-Aware Memory Firewall (LLD §
// "API — POST /api/v1/memory/policy/chunks/{id}"). Wires
// the persistence side of per-chunk policy editing; the API
// handler + audit-row emission live in the api package.
//
// Empty digest is invalid — pass the result of
// memoryfirewall.PolicyDigest(row) to keep the proof chain
// stable. Nil time pointer = "no expiry" (column set NULL).
// Nil slices = "no restriction" on permitted_roles /
// allowed_purposes (also NULL).
//
// Returns the row count affected (0 = chunk not found; >0 = OK)
// so the API handler can return 404 distinctly from a DB error.
func (r *Repository) UpdateChunkPolicy(ctx context.Context, row ChunkPolicyRow) (int64, error) {
	if r == nil || r.db == nil {
		return 0, fmt.Errorf("memory repo: not configured")
	}
	if row.ChunkID == "" {
		return 0, fmt.Errorf("memory repo: UpdateChunkPolicy: chunk_id required")
	}
	if row.PolicyDigest == "" {
		return 0, fmt.Errorf("memory repo: UpdateChunkPolicy: policy_digest required (caller computes via memoryfirewall.PolicyDigest)")
	}
	const q = `
UPDATE project_memory_chunks
   SET tenant_id            = $2,
       sensitivity_tier     = $3,
       provenance_source    = $4,
       provenance_producer  = $5,
       provenance_trust     = $6,
       provenance_url       = $7,
       firewall_expires_at  = $8,
       permitted_roles      = $9,
       allowed_purposes     = $10,
       policy_digest        = $11
 WHERE id = $1`
	res, err := r.db.ExecContext(ctx, q,
		row.ChunkID,
		nullableString(row.TenantID),
		nullableString(row.SensitivityTier),
		nullableString(row.ProvenanceSource),
		nullableString(row.ProvenanceProducer),
		row.ProvenanceTrust,
		nullableString(row.ProvenanceURL),
		nullableTime(timeOrNil(row.FirewallExpiresAt)),
		pqStringArray(row.PermittedRoles),
		pqStringArray(row.AllowedPurposes),
		row.PolicyDigest,
	)
	if err != nil {
		return 0, fmt.Errorf("update chunk policy: %w", err)
	}
	return res.RowsAffected()
}

// timeOrNil returns t when non-nil + non-zero, else the zero
// time.Time (which nullableTime translates to SQL NULL).
func timeOrNil(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// UpdateContentTitle stores the LLM-generated topic label for a chunk.
// Empty title is a no-op so callers can blindly pass the Titler's
// output (which is "" on fall-through failure).
func (r *Repository) UpdateContentTitle(ctx context.Context, chunkID, title string) error {
	if r == nil || r.db == nil || chunkID == "" {
		return nil
	}
	t := strings.TrimSpace(title)
	if t == "" {
		return nil
	}
	const q = `UPDATE project_memory_chunks SET content_title = $1 WHERE id = $2`
	_, err := r.db.ExecContext(ctx, q, t, chunkID)
	return err
}

// TitleBackfillRow is a slim row shape used by the backfill CLI:
// just the columns the titler needs (id + content) plus a couple of
// fields useful for human progress output.
type TitleBackfillRow struct {
	ID         string
	ProjectID  string
	SourceName string
	Content    string
}

// CountChunksMissingTitle returns the number of chunks across all
// projects with NULL content_title. Used by the backfill CLI for a
// progress denominator.
func (r *Repository) CountChunksMissingTitle(ctx context.Context) (int, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	const q = `
		SELECT COUNT(*) FROM project_memory_chunks
		WHERE content_title IS NULL`
	var n int
	if err := r.db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		return 0, fmt.Errorf("CountChunksMissingTitle: %w", err)
	}
	return n, nil
}

// ListChunksMissingTitle returns up to limit chunks with NULL
// content_title, ordered by created_at ASC so the backfill processes
// the oldest first (predictable, resumable). Limit ≤ 0 is treated as
// 100; values > 1000 are capped to keep memory bounded.
func (r *Repository) ListChunksMissingTitle(ctx context.Context, limit int) ([]TitleBackfillRow, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := `
		SELECT id, project_id, source_name, content
		FROM project_memory_chunks
		WHERE content_title IS NULL
		  AND ` + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
		ORDER BY created_at ASC
		LIMIT $1`
	rows, err := r.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, fmt.Errorf("ListChunksMissingTitle: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []TitleBackfillRow
	for rows.Next() {
		var row TitleBackfillRow
		if err := rows.Scan(&row.ID, &row.ProjectID, &row.SourceName, &row.Content); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// VizChunk is the per-chunk row the operator-viz endpoints consume.
// Lighter than MemoryChunk: just enough to render a scatter point
// + tooltip, no embedding payload (the caller asks for that
// separately when needed).
type VizChunk struct {
	ID               string
	SourceName       string
	DisplayTitle     string // resolved label: content_title → H1/H2 heading → SourceName
	ContentClass     string
	ValidationStatus string
	ProducerRole     string
	Preview          string
	ContentSize      int       // length of the full content (not the preview cap)
	Embedding        []float32 // populated when withEmbedding=true
}

// extractContentTitle resolves the human-readable display label for a
// chunk. Precedence:
//  1. contentTitle — the LLM-generated topic label persisted at
//     ingest by the Titler. Wins when non-empty.
//  2. First markdown H1/H2 in preview — kept as a free fallback for
//     docs whose authors already provided a clear heading.
//  3. fallback (typically the artifact filename).
func extractContentTitle(contentTitle, preview, fallback string) string {
	if t := strings.TrimSpace(contentTitle); t != "" {
		return t
	}
	for _, line := range strings.SplitN(preview, "\n", 20) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "## ") {
			t := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			if t != "" {
				return t
			}
		}
		if strings.HasPrefix(line, "# ") {
			t := strings.TrimSpace(strings.TrimPrefix(line, "# "))
			if t != "" {
				return t
			}
		}
	}
	return fallback
}

// SampleChunksForViz returns up to limit chunks for the viz panels.
// When withEmbedding=true, the embedding column is read too — used
// by the PCA scatter. Random sample (ORDER BY random()) so a
// 100k-chunk corpus doesn't OOM the request, and so successive
// page loads see different cross-sections (the rest of the corpus
// isn't hidden, just not in this sample).
//
// Reads only from active epochs + non-superseded/refuted chunks
// (matching the search filter) so the viz reflects what's actually
// retrievable, not the full table.
func (r *Repository) SampleChunksForViz(ctx context.Context, projectID string, activeEpochs []string, withEmbedding bool, limit int) ([]VizChunk, error) {
	if r == nil || r.db == nil || projectID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 500
	}
	if limit > 2000 {
		limit = 2000
	}

	cols := "c.id, c.source_name, COALESCE(c.content_title, ''), c.content_class, COALESCE(c.validation_status, 'unverified'), COALESCE(c.producer_role, ''), substring(c.content, 1, 600), char_length(c.content)"
	embedFilter := ""
	if withEmbedding {
		cols += ", c.embedding::text"
		embedFilter = "AND embedding IS NOT NULL"
	}

	// The ids are picked first: sorting every chunk of a large project with its
	// text and vector wrote gigabytes to disk and outlasted the page (#1580).
	q := `
		WITH picked AS MATERIALIZED (
		SELECT id
		FROM project_memory_chunks
		WHERE project_id = $1
		  AND lifecycle_state = 'published'
		  AND validation_status NOT IN ('refuted','superseded')
		  AND ` + r.expiryClause(projectID, "") + " AND " + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
		  AND ` + epochVisibleSQL("epoch_id", "$2") + `
		  ` + embedFilter + `
		ORDER BY random()
		LIMIT $3)
		SELECT ` + cols + `
		FROM picked JOIN project_memory_chunks c ON c.id = picked.id`

	rows, err := r.db.QueryContext(ctx, q, projectID, pqStringArray(activeEpochs), limit)
	if err != nil {
		return nil, fmt.Errorf("SampleChunksForViz: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []VizChunk
	for rows.Next() {
		c := VizChunk{}
		var contentTitle string
		var embedding sql.NullString
		if withEmbedding {
			if err := rows.Scan(&c.ID, &c.SourceName, &contentTitle, &c.ContentClass, &c.ValidationStatus, &c.ProducerRole, &c.Preview, &c.ContentSize, &embedding); err != nil {
				return nil, err
			}
			if embedding.Valid {
				c.Embedding = parseVectorLiteral(embedding.String)
			}
		} else {
			if err := rows.Scan(&c.ID, &c.SourceName, &contentTitle, &c.ContentClass, &c.ValidationStatus, &c.ProducerRole, &c.Preview, &c.ContentSize); err != nil {
				return nil, err
			}
		}
		c.DisplayTitle = extractContentTitle(contentTitle, c.Preview, c.SourceName)
		out = append(out, c)
	}
	return out, rows.Err()
}

// parseVectorLiteral parses pgvector's text format "[1.0,2.0,3.0]"
// into []float32. Returns nil on any parse failure — callers treat
// nil as "no embedding for this row" rather than aborting the whole
// viz batch.
func parseVectorLiteral(s string) []float32 {
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return nil
	}
	inner := s[1 : len(s)-1]
	if inner == "" {
		return nil
	}
	parts := strings.Split(inner, ",")
	out := make([]float32, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil
		}
		out = append(out, float32(v))
	}
	return out
}

// MarkVerifiedByArtifact flips validation_status to 'verified' on
// every chunk for the given artifact. Used when the producer role
// is role_of_record (e.g. reviewer/architect for Decision class) —
// their writes land verified directly, bypassing the LLM validator.
// MDM "system of record" pattern. Does NOT downgrade chunks
// already at terminal states (superseded/refuted) — those win.
func (r *Repository) MarkVerifiedByArtifact(ctx context.Context, projectID, artifactID, validatorRole string) error {
	if r == nil || r.db == nil || projectID == "" || artifactID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET validation_status = 'verified',
		    validator_role    = COALESCE(NULLIF($3, ''), validator_role)
		WHERE project_id = $1 AND artifact_id = $2
		  AND validation_status NOT IN ('superseded','refuted')
	`, projectID, artifactID, validatorRole)
	return err
}

// SupersedeBySameSource marks older chunks superseded when a
// fresh chunk lands for the same (project_id, content_class,
// source_name). The new chunk's artifact ID is excluded so the
// fresh write isn't included in its own supersession set.
//
// Same-source supersession is a deterministic Phase 4 simplification
// of the design's cosine-similarity supersession (§4 #12). Cosine
// supersession ships when re-embedding cadence guarantees the new
// chunk has its embedding before the supersession query runs;
// today, embeddings land asynchronously so we use the source-name
// proxy for reliability.
//
// Disambig-aware matching (2026-05-16): the executor's artifact
// harvest now appends a -YYYYMMDD-XXXX suffix to every workspace
// filename so independent tasks producing the same logical name
// don't collide in retrieval. That makes the literal source_name
// vary across executions for the same logical artifact, breaking
// the legacy exact-match supersede. The match below recognises
// both forms: a chunk whose source_name has the same {stem}{ext}
// as the incoming sourceName (after stripping its disambig suffix)
// is treated as the older version. Legacy chunks indexed before
// disambiguation rolled out match the un-stripped path naturally.
//
// epochID is the epoch the superseding chunks landed in — recorded as
// supersession provenance (migration 89) so RollbackTo can restore the
// prior version when that epoch is rolled back. Empty epochID (an
// epochless ingest) records NULL provenance: that supersession is
// non-restorable, same as pre-migration history, and the rollback
// preview reports it. See
// https://docs.vornik.io
//
// Returns the count of chunks marked superseded.
func (r *Repository) SupersedeBySameSource(ctx context.Context, projectID, contentClass, sourceName, taskID, newArtifactID, epochID string) (int, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	if projectID == "" || sourceName == "" || newArtifactID == "" || contentClass == "" || taskID == "" {
		return 0, nil
	}
	stem, ext := splitSourceNameForSupersede(sourceName)
	// The same rule as splitSourceNameForSupersede: 8 digits and 4 lowercase
	// hex characters, and the name itself literally. A LIKE pattern took any
	// character in the slot and "_" or "%" of the name as wildcards, so
	// notes.md also retired notes-security-plan.md. The exact-equal branch
	// catches names without a suffix.
	suffixed := "^" + regexp.QuoteMeta(stem) + "-[0-9]{8}-[0-9a-f]{4}" + regexp.QuoteMeta(ext) + "$"
	legacyExact := stem + ext
	// Supersession is scoped to the same task_id so that independent
	// tasks writing the same filename (e.g. two different research.md
	// artifacts) do not wipe each other's chunks. Only a re-run of the
	// same task (same task_id producing a fresh artifact) suppresses its
	// own previous output.
	// Provenance capture (migration 89, 2026-06-04 bug-sweep critical
	// finding): pre_supersede_status reads the PRE-update value
	// (standard SQL — SET expressions see the old row), so restore
	// puts back exactly what was there; superseded_in_epoch keys the
	// rollback restore pass on the causing epoch.
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET validation_status    = 'superseded',
		    pre_supersede_status = validation_status,
		    superseded_in_epoch  = NULLIF($7, '')
		WHERE project_id    = $1
		  AND content_class = $2
		  AND task_id       = $3
		  AND artifact_id  != $4
		  AND (source_name = $5 OR source_name ~ $6)
		  AND validation_status NOT IN ('superseded','refuted','legacy')
		  AND `+unverifiedNeverRetiresVerified("$4")+`
	`, projectID, contentClass, taskID, newArtifactID, legacyExact, suffixed, epochID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SupersedeDocument marks every earlier upload of one document superseded,
// leaving the newest upload's chunks live (LLD
// memory-rollback-supersession-design.md, amendment 2026-09-26). A document
// is identified by (project, repo scope, document path), where the path is the
// file's path in its repository, declared by the uploader and used as the
// chunks' source_name. Neither task_id nor content_class is part of the key:
// every re-ingest is a new task with no task ID, and the class is re-assigned
// on every ingest.
//
// INVARIANT (upload-only): only chunks whose source artifact is an operator
// upload (artifact_class INPUT, origin 'upload') are ever superseded or
// chosen as the survivor. An agent's output artifact is never touched,
// whatever it is named.
//
// The survivor is the newest upload that still has a SERVABLE chunk
// (published, neither superseded nor refuted): a newer version whose chunks
// were all quarantined or refuted must not hide the last good one. Among
// those it is the upload with the latest created_at; ties break on id,
// an opaque stable order rather than a time order. The statement does not
// depend on which item calls it, so running it after every item converges on
// the same survivor in any processing order. epochID is the epoch of the drain
// that runs it, recorded as restore provenance exactly as SupersedeBySameSource
// does; empty (the synchronous fallback, which has no epoch) records NULL.
//
// Returns the count of chunks marked superseded.
func (r *Repository) SupersedeDocument(ctx context.Context, projectID, repoScope, documentPath, epochID string) (int, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	if projectID == "" || repoScope == "" || documentPath == "" {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET validation_status    = 'superseded',
		    pre_supersede_status = validation_status,
		    superseded_in_epoch  = NULLIF($4, '')
		WHERE `+documentSupersedeWhere+`
	`, projectID, repoScope, documentPath, epochID)
	if err != nil {
		return 0, fmt.Errorf("supersede document %q: %w", documentPath, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// RetireDocument marks every servable upload chunk of one document
// superseded, keeping no survivor (design 22, amendment 2026-11-07, GitHub
// #657). The repository mirror calls it when the document's current version is
// kept out (disclosure: never, unparsable front matter, disclosureExclude), so
// no earlier version of a file its own mark forbids stays in the corpus. The
// key and the upload-only invariant are SupersedeDocument's: an agent's output
// named like the path is never touched. No epoch is recorded, so a corpus
// rollback never restores a forbidden file; pre_supersede_status keeps the
// prior state for an operator.
//
// Returns the count of chunks marked superseded.
func (r *Repository) RetireDocument(ctx context.Context, projectID, repoScope, documentPath string) (int, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	if projectID == "" || repoScope == "" || documentPath == "" {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET validation_status    = 'superseded',
		    pre_supersede_status = validation_status,
		    superseded_in_epoch  = NULL
		WHERE `+uploadChunkPredicate+`
		  AND source_name = $3
	`, projectID, repoScope, documentPath)
	if err != nil {
		return 0, fmt.Errorf("retire document %q: %w", documentPath, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// documentSupersedeWhere selects the chunks SupersedeDocument retires for
// ($1 project, $2 scope, $3 document path): servable upload chunks of the
// document that do not belong to the survivor. The survivor subquery and the
// outer filter share uploadChunkPredicate, the upload-only invariant, so the
// two cannot disagree about which chunks count; DocumentOlderChunks counts
// with the same clause, so a dry run reports exactly what would be retired.
//
// An unverified survivor never retires a verified version (design 22,
// amendment #482): otherwise a companion could upload anything at a design's
// path and retire the provenance-verified record of it.
var documentSupersedeWhere = uploadChunkPredicate + `
		  AND source_name = $3
		  AND artifact_id <> ` + documentSurvivorSQL + `
		  AND ` + documentSurvivorKeepsVerified

// documentSurvivorSQL is the newest upload of the document: the version that
// stays live.
const documentSurvivorSQL = `(
		        SELECT a.id FROM artifacts a
		        WHERE a.id IN (SELECT DISTINCT artifact_id FROM project_memory_chunks
		                       WHERE ` + uploadChunkPredicate + ` AND source_name = $3)
		        ORDER BY a.created_at DESC, a.id DESC
		        LIMIT 1)`

var documentSurvivorKeepsVerified = `NOT (validation_status = 'verified' AND NOT EXISTS (
		        SELECT 1 FROM project_memory_chunks nv
		        WHERE nv.project_id = $1 AND nv.validation_status = 'verified'
		          AND ` + provenanceRetiredOnlyByProvenance("project_memory_chunks") + `
		          AND nv.artifact_id = ` + documentSurvivorSQL + `))`

// unverifiedNeverRetiresVerified is the supersession guard of design 22,
// amendment #482, for a supersession whose new artifact is the bind newArt:
// a verified chunk is retired only by a version that is itself verified. A
// companion-delegated upload is unverified unless its bytes are on main, so
// without this it could retire the verified version of the same source.
// Amended for #506 (C5): a provenance-verified chunk is retired only by a
// provenance-verified version (provenanceRetiredOnlyByProvenance).
func unverifiedNeverRetiresVerified(newArt string) string {
	return `NOT (validation_status = 'verified' AND NOT EXISTS (
		        SELECT 1 FROM project_memory_chunks nv
		        WHERE nv.project_id = $1 AND nv.artifact_id = ` + newArt + `
		          AND nv.validation_status = 'verified'
		          AND ` + provenanceRetiredOnlyByProvenance("project_memory_chunks") + `))`
}

// provenanceRetiredOnlyByProvenance is the #506 keystone (design 22,
// "Amendment 2026-10-22 (#506)", C5), a condition on the successor chunk nv
// of a candidate chunk (the outer project_memory_chunks row). A
// provenance-verified candidate is retired only by a provenance-verified
// successor; any other verified candidate (role-of-record, or a document
// whose provenance could not be examined) by any verified successor. Keyed
// on the validator role, not on "verified": an unavailable upload is stored
// verified (C4), so a status-keyed guard would let it retire a version
// proven to be on the trusted branch. outer names the candidate row's table
// or alias in the enclosing statement (code review 5420 F2), so an aliased
// caller cannot silently change what the guard correlates with.
func provenanceRetiredOnlyByProvenance(outer string) string {
	return `(NOT ` + provenanceRoleSQL(outer+`.validator_role`) + ` OR ` + provenanceRoleSQL(`nv.validator_role`) + `)`
}

// DocumentOlderChunks counts the chunks SupersedeDocument would retire for a
// document path, without changing anything.
func (r *Repository) DocumentOlderChunks(ctx context.Context, projectID, repoScope, documentPath string) (int, error) {
	if r == nil || r.db == nil || projectID == "" || repoScope == "" || documentPath == "" {
		return 0, nil
	}
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_memory_chunks WHERE `+documentSupersedeWhere,
		projectID, repoScope, documentPath).Scan(&n); err != nil {
		return 0, fmt.Errorf("count older chunks of %q: %w", documentPath, err)
	}
	return n, nil
}

// LegacyDocument is a document uploaded before document paths existed: its
// servable chunks carry only a bare file name.
type LegacyDocument struct {
	Name   string
	Chunks int
	// ByDate counts the chunks per ingest date (YYYY-MM-DD), so an operator
	// sees how many versions a cleanup would retire.
	ByDate map[string]int
}

// uploadChunkPredicate restricts a chunk query to servable chunks of operator
// uploads in one project and scope ($1, $2): the same upload-only invariant as
// SupersedeDocument.
const uploadChunkPredicate = `project_id = $1
		  AND repo_scope IS NOT DISTINCT FROM $2
		  AND lifecycle_state = 'published'
		  AND validation_status NOT IN ('superseded','refuted','legacy')
		  AND artifact_id IN (SELECT id FROM artifacts
		                      WHERE project_id = $1
		                        AND artifact_class = 'INPUT' AND origin = 'upload')`

// LegacyDocuments lists the bare-name upload documents in a scope (amendment
// A.5 of the memory rollback x supersession design). A name with a "/" is a
// document path and is never listed.
func (r *Repository) LegacyDocuments(ctx context.Context, projectID, repoScope string) ([]LegacyDocument, error) {
	return r.uploadDocuments(ctx, projectID, repoScope, false)
}

// PathDocuments lists the path-identity upload documents in a scope (A.2):
// sources whose name holds a "/" (amendment A.8, GitHub #701).
func (r *Repository) PathDocuments(ctx context.Context, projectID, repoScope string) ([]LegacyDocument, error) {
	return r.uploadDocuments(ctx, projectID, repoScope, true)
}

// uploadDocuments groups the servable upload chunks of a scope by source name
// and ingest date: path-identity names (holding a "/") when paths, else bare
// names.
func (r *Repository) uploadDocuments(ctx context.Context, projectID, repoScope string, paths bool) ([]LegacyDocument, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	nameCond := `position('/' in source_name) = 0`
	if paths {
		nameCond = `position('/' in source_name) > 0`
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT source_name, to_char(created_at, 'YYYY-MM-DD'), COUNT(*)
		FROM project_memory_chunks
		WHERE `+uploadChunkPredicate+`
		  AND `+nameCond+`
		GROUP BY 1, 2
		ORDER BY 1, 2`, projectID, repoScope)
	if err != nil {
		return nil, fmt.Errorf("upload documents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []LegacyDocument
	for rows.Next() {
		var name, date string
		var n int
		if err := rows.Scan(&name, &date, &n); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Name != name {
			out = append(out, LegacyDocument{Name: name, ByDate: map[string]int{}})
		}
		last := &out[len(out)-1]
		last.Chunks += n
		last.ByDate[date] += n
	}
	return out, rows.Err()
}

// DocumentSurvivor returns the upload artifact whose chunks SupersedeDocument
// keeps live for a document path, or "" when the path has no servable
// version.
func (r *Repository) DocumentSurvivor(ctx context.Context, projectID, repoScope, documentPath string) (string, error) {
	if r == nil || r.db == nil {
		return "", nil
	}
	var id string
	err := r.db.QueryRowContext(ctx, `
		SELECT a.id FROM artifacts a
		WHERE a.id IN (SELECT DISTINCT artifact_id FROM project_memory_chunks
		               WHERE `+uploadChunkPredicate+` AND source_name = $3)
		ORDER BY a.created_at DESC, a.id DESC
		LIMIT 1`, projectID, repoScope, documentPath).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("document survivor %q: %w", documentPath, err)
	}
	return id, nil
}

// DocumentVersionIsWhole reports whether the live version of a document path
// was stored whole: its survivor upload's servable chunks all carry the salted
// DocumentChunkHash, which only a whole-version (A.7) ingest writes. A version
// ingested before that was de-duplicated against older uploads and may be
// missing sections, so it is not whole. No survivor is not whole either.
func (r *Repository) DocumentVersionIsWhole(ctx context.Context, projectID, repoScope, documentPath string) (bool, error) {
	survivor, err := r.DocumentSurvivor(ctx, projectID, repoScope, documentPath)
	if err != nil || survivor == "" {
		return false, err
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT content, content_hash FROM project_memory_chunks
		WHERE `+uploadChunkPredicate+` AND source_name = $3 AND artifact_id = $4`,
		projectID, repoScope, documentPath, survivor)
	if err != nil {
		return false, fmt.Errorf("check document version %q: %w", documentPath, err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var content, hash string
		if err := rows.Scan(&content, &hash); err != nil {
			return false, err
		}
		if !IsDocumentChunkHash(hash, survivor, content) {
			return false, rows.Err()
		}
		n++
	}
	return n > 0, rows.Err()
}

// SupersedeLegacyDocument retires every servable bare-name upload chunk of one
// name in a scope. The caller has established that the name belongs to exactly
// one file and that the file's path-identity version is live; this method only
// refuses a name that is itself a path. There is no epoch, so provenance is
// NULL: a one-off cleanup, not restorable by rollback.
func (r *Repository) SupersedeLegacyDocument(ctx context.Context, projectID, repoScope, name string) (int, error) {
	if r == nil || r.db == nil || projectID == "" || name == "" || strings.Contains(name, "/") {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET validation_status    = 'superseded',
		    pre_supersede_status = validation_status
		WHERE `+uploadChunkPredicate+`
		  AND source_name = $3`, projectID, repoScope, name)
	if err != nil {
		return 0, fmt.Errorf("supersede legacy document %q: %w", name, err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// SupersedeMissingDocument retires every servable upload chunk of a
// path-identity document absent from the operator's checkout (A.8, GitHub
// #701); the caller established the absence. Refuses a bare name. No epoch,
// as SupersedeLegacyDocument: a rollback does not restore it.
func (r *Repository) SupersedeMissingDocument(ctx context.Context, projectID, repoScope, documentPath string) (int, error) {
	if r == nil || r.db == nil || projectID == "" || !strings.Contains(documentPath, "/") {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET validation_status    = 'superseded',
		    pre_supersede_status = validation_status
		WHERE `+uploadChunkPredicate+`
		  AND source_name = $3`, projectID, repoScope, documentPath)
	if err != nil {
		return 0, fmt.Errorf("supersede missing document %q: %w", documentPath, err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// splitSourceNameForSupersede separates an artifact source_name
// into (stem, ext) for the supersession match. If the
// name already carries the -YYYYMMDD-XXXX disambig suffix, the
// suffix is stripped so the match catches both legacy chunks
// (un-suffixed) and prior disambig'd chunks (suffixed but for a
// different execution).
//
// Recognises the disambig shape strictly to avoid false positives
// on operator-named files like `report-stats-1ab2.md` that happen
// to look suffix-shaped: requires exactly 8 digits + 4 lowercase
// hex chars in the slot.
func splitSourceNameForSupersede(name string) (stem, ext string) {
	// Detect ext (last dot, with leading-dot files treated as no-ext).
	dot := -1
	if idx := lastIndexByte(name, '.'); idx > 0 {
		dot = idx
	}
	base := name
	if dot > 0 {
		base = name[:dot]
		ext = name[dot:]
	}
	// Try to strip a trailing `-YYYYMMDD-XXXX` from base.
	const suffixLen = 1 + 8 + 1 + 4 // -DDDDDDDD-XXXX
	if len(base) > suffixLen {
		tail := base[len(base)-suffixLen:]
		if tail[0] == '-' && tail[9] == '-' && allDigits(tail[1:9]) && allLowerHex(tail[10:]) {
			return base[:len(base)-suffixLen], ext
		}
	}
	return base, ext
}

func lastIndexByte(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func allLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// StampEpochByArtifact sets epoch_id on every chunk for the given
// artifact. Used by the Pipeline after IngestText so chunks carry
// the epoch they were admitted in. Idempotent: re-stamping the
// same epoch is a no-op; stamping over a different epoch (rare)
// reflects the most recent admission.
func (r *Repository) StampEpochByArtifact(ctx context.Context, projectID, artifactID, epochID string) error {
	if r == nil || r.db == nil || projectID == "" || artifactID == "" || epochID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET epoch_id = $3
		WHERE project_id = $1 AND artifact_id = $2
		  AND (epoch_id IS NULL OR epoch_id <> $3)
	`, projectID, artifactID, epochID)
	return err
}

// ClassifyBackfillRow is the slim row shape used by the LLM
// classifier backfill: chunk id + content + the provenance fields
// that go into the classifier prompt (source_name, producer_role).
type ClassifyBackfillRow struct {
	ID           string
	ProjectID    string
	SourceName   string
	ProducerRole string
	Content      string
}

// ListUnclassifiedChunks returns up to limit chunks whose
// content_class is 'unclassified' or empty for projectID, ordered
// oldest-first so the backfill is resumable. limit ≤ 0 → 100,
// capped at 1000 to bound memory per batch.
func (r *Repository) ListUnclassifiedChunks(ctx context.Context, projectID string, limit int) ([]ClassifyBackfillRow, error) {
	return r.ListUnclassifiedChunksFrom(ctx, projectID, limit, 0)
}

// ListUnclassifiedChunksFrom is ListUnclassifiedChunks' paged form.  It is
// deliberately offset-based because a declined classification leaves the row
// unmodified; callers must be able to walk past such rows rather than asking
// the model about the first row forever.
func (r *Repository) ListUnclassifiedChunksFrom(ctx context.Context, projectID string, limit, offset int) ([]ClassifyBackfillRow, error) {
	if r == nil || r.db == nil || projectID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := `
SELECT id, project_id,
       COALESCE(source_name, ''),
       COALESCE(producer_role, ''),
       content
FROM project_memory_chunks
WHERE project_id = $1
  AND COALESCE(content_class, '') IN ('', 'unclassified')
  AND ` + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
ORDER BY created_at ASC
LIMIT $2 OFFSET $3`
	if offset < 0 {
		offset = 0
	}
	rows, err := r.db.QueryContext(ctx, q, projectID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("ListUnclassifiedChunks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ClassifyBackfillRow
	for rows.Next() {
		var row ClassifyBackfillRow
		if err := rows.Scan(&row.ID, &row.ProjectID, &row.SourceName, &row.ProducerRole, &row.Content); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// CountUnclassifiedChunks returns the count of chunks across all
// projects whose content_class is 'unclassified' or empty. Used by
// the auto-backfill loop to set the prometheus remaining-gauge and
// short-circuit ticks when there's nothing to do (mirrors
// CountChunksMissingTitle).
func (r *Repository) CountUnclassifiedChunks(ctx context.Context) (int, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	const q = `
		SELECT COUNT(*) FROM project_memory_chunks
		WHERE COALESCE(content_class, '') IN ('', 'unclassified')`
	var n int
	if err := r.db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		return 0, fmt.Errorf("CountUnclassifiedChunks: %w", err)
	}
	return n, nil
}

// ListUnclassifiedChunksAcrossProjects returns up to limit
// unclassified chunks across all projects, oldest-first. Mirrors
// ListChunksMissingTitle in shape so the auto-backfill loop is a
// drop-in parallel of the titler's. limit ≤ 0 → 100, capped at 1000.
func (r *Repository) ListUnclassifiedChunksAcrossProjects(ctx context.Context, limit int) ([]ClassifyBackfillRow, error) {
	return r.ListUnclassifiedChunksAcrossProjectsFrom(ctx, limit, 0)
}

// ListUnclassifiedChunksAcrossProjectsFrom is the paged form. The offset lets the
// auto-loop walk past rows nothing can classify instead of re-deciding the same
// oldest page forever — the 2026-07-30 livelock, where `remaining` sat at 1199
// across every tick because a declined row is never written.
func (r *Repository) ListUnclassifiedChunksAcrossProjectsFrom(ctx context.Context, limit, offset int) ([]ClassifyBackfillRow, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := `
SELECT id, project_id,
       COALESCE(source_name, ''),
       COALESCE(producer_role, ''),
       content
FROM project_memory_chunks
WHERE COALESCE(content_class, '') IN ('', 'unclassified')
  AND (classify_attempted_at IS NULL OR classify_attempted_at < NOW() - ($3::bigint || ' seconds')::interval)
  AND ` + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
ORDER BY created_at ASC
LIMIT $1 OFFSET $2`
	if offset < 0 {
		offset = 0
	}
	// #330: rows the model abstained on within ClassifyRetryAfter are skipped,
	// durably, so neither a restart nor a cursor reset re-asks them.
	rows, err := r.db.QueryContext(ctx, q, limit, offset, int64(ClassifyRetryAfter.Seconds()))
	if err != nil {
		return nil, fmt.Errorf("ListUnclassifiedChunksAcrossProjects: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ClassifyBackfillRow
	for rows.Next() {
		var row ClassifyBackfillRow
		if err := rows.Scan(&row.ID, &row.ProjectID, &row.SourceName, &row.ProducerRole, &row.Content); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UpdateChunkClass sets content_class on one chunk, recomputing
// expires_at from the new class's TTL (NULL when ttl==0). Used by
// the LLM classifier backfill — distinct from PatchPolicyByArtifact
// because the backfill works per-chunk (not per-artifact) and only
// touches class + expiry, not the other policy columns.
func (r *Repository) UpdateChunkClass(ctx context.Context, chunkID, newClass string, ttl time.Duration) error {
	if r == nil || r.db == nil || chunkID == "" || newClass == "" {
		return nil
	}
	const q = `
UPDATE project_memory_chunks
SET content_class = $2,
    expires_at    = CASE WHEN $3::bigint > 0
                         THEN NOW() + ($3::bigint || ' seconds')::interval
                         ELSE NULL
                    END
WHERE id = $1`
	_, err := r.db.ExecContext(ctx, q, chunkID, newClass, int64(ttl.Seconds()))
	if err != nil {
		return fmt.Errorf("UpdateChunkClass: %w", err)
	}
	return nil
}

// MarkClassifyAttempted stamps classify_attempted_at on a row the model
// abstained on (#330). Only abstentions are stamped: an LLM error is transient,
// a paused batch never asked, and a classified row leaves the queue anyway.
func (r *Repository) MarkClassifyAttempted(ctx context.Context, chunkID string) error {
	// An error, not a silent no-op: the caller counts a nil return as "stamped,
	// so it leaves the query", and nothing was written here (review F1).
	if r == nil || r.db == nil || chunkID == "" {
		return fmt.Errorf("MarkClassifyAttempted: not configured or empty chunk id")
	}
	if _, err := r.db.ExecContext(ctx,
		`UPDATE project_memory_chunks SET classify_attempted_at = NOW() WHERE id = $1`, chunkID); err != nil {
		return fmt.Errorf("MarkClassifyAttempted: %w", err)
	}
	return nil
}

// CountUnclassifiedByRole groups chunks whose content_class is
// 'unclassified' (or empty) by producer_role, returning the per-role
// count. Used by `vornikctl memory reclassify` to preview how many
// chunks each role would shift to its derived class before any UPDATE
// runs. NULL/empty producer_role lands under the empty-string key so
// the caller can surface "chunks without a role to reclassify by".
func (r *Repository) CountUnclassifiedByRole(ctx context.Context, projectID string) (map[string]int, error) {
	if r == nil || r.db == nil || projectID == "" {
		return nil, nil
	}
	const q = `
SELECT COALESCE(producer_role, '') AS role, COUNT(*) AS n
FROM project_memory_chunks
WHERE project_id = $1
  AND COALESCE(content_class, '') IN ('', 'unclassified')
GROUP BY COALESCE(producer_role, '')`
	rows, err := r.db.QueryContext(ctx, q, projectID)
	if err != nil {
		return nil, fmt.Errorf("CountUnclassifiedByRole: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]int)
	for rows.Next() {
		var role string
		var n int
		if err := rows.Scan(&role, &n); err != nil {
			return nil, err
		}
		out[role] = n
	}
	return out, rows.Err()
}

// ReclassifyUnclassifiedByRoles flips content_class (and, where the
// new class carries a TTL, expires_at) for every chunk whose producer
// role is in `roles` and whose current class is 'unclassified' (or
// empty). One round-trip per class — the caller groups roles by their
// target class before calling. ttl=0 sets expires_at=NULL (no expiry
// for this class). Returns the count of rows updated.
//
// Bounded by projectID + roles so a misconfigured caller can't sweep
// every chunk in the deployment.
func (r *Repository) ReclassifyUnclassifiedByRoles(
	ctx context.Context,
	projectID, newClass string,
	roles []string,
	ttl time.Duration,
) (int, error) {
	if r == nil || r.db == nil || projectID == "" || newClass == "" || len(roles) == 0 {
		return 0, nil
	}
	const q = `
UPDATE project_memory_chunks
SET content_class = $2,
    expires_at    = CASE WHEN $4::bigint > 0
                         THEN NOW() + ($4::bigint || ' seconds')::interval
                         ELSE NULL
                    END
WHERE project_id = $1
  AND COALESCE(content_class, '') IN ('', 'unclassified')
  AND producer_role = ANY($3::text[])`
	res, err := r.db.ExecContext(ctx, q, projectID, newClass, pq.Array(roles), int64(ttl.Seconds()))
	if err != nil {
		return 0, fmt.Errorf("ReclassifyUnclassifiedByRoles: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ChunkExistsByHash reports whether a chunk with the given content
// hash already exists for the project. Used by the Pipeline's
// dedup gate.
func (r *Repository) ChunkExistsByHash(ctx context.Context, projectID, contentHash string) (bool, error) {
	if r == nil || r.db == nil {
		return false, nil
	}
	if projectID == "" || contentHash == "" {
		return false, nil
	}
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM project_memory_chunks
			WHERE project_id = $1 AND content_hash = $2
		)
	`, projectID, contentHash).Scan(&exists)
	return exists, err
}

// ReinstateMirroredByHash brings back a Hermes-mirrored note the mirror
// itself forgot, when the companion of the same client kind stores the
// identical note again (GitHub #76; design 22, "Reinstating a refuted
// mirrored note", operator decision D2). Called by the pipeline only on a
// dedup_hash reject in companion-note ingest. Returns the reinstated chunk's
// id, or "" when no row qualifies: a live row, a superseded row, a row
// refuted by any other route (or before routes were recorded), a row
// without the mirror token, or one written by another client kind.
//
// The row's expires_at restarts from now with its current span
// (expires_at - created_at), which equals the original TTL only if nothing
// patched it since; the deposit's own ttl_days is not applied. Postgres-only
// SQL (NOW(), interval arithmetic): SQLite memory writes do not work today,
// so no SQLite row can reach this, and a SQLite variant is needed when they
// do.
func (r *Repository) ReinstateMirroredByHash(ctx context.Context, projectID, contentHash, producerRole string) (string, error) {
	if r == nil || r.db == nil {
		return "", nil
	}
	if projectID == "" || contentHash == "" || producerRole == "" {
		return "", nil
	}
	var id string
	err := r.db.QueryRowContext(ctx, `UPDATE project_memory_chunks
SET validation_status = 'unverified',
    refute_route = NULL,
    -- restart the row's current TTL span (expires_at - created_at) from now
    expires_at = CASE WHEN expires_at IS NULL THEN NULL
                      ELSE NOW() + (expires_at - created_at) END
WHERE project_id = $1
  AND content_hash = $2      -- primary discriminator (unique idx_memory_hash)
  AND validation_status = 'refuted'
  AND refute_route = 'mirror_forget'
  AND producer_role = $3
  AND content LIKE '%⟦vm:%'  -- secondary guard: the mirror's token marker
RETURNING id`, projectID, contentHash, producerRole).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reinstate mirrored chunk: %w", err)
	}
	return id, nil
}

// PatchPolicyByArtifact sets the per-policy columns on every chunk
// the indexer just wrote for one artifact. Used by the Pipeline
// to stamp content_class / confidence / producer_role /
// ingest_execution_id / expires_at on chunks that landed via the
// existing IngestText path with schema defaults. Patching by
// artifact_id reaches all the chunks in the artifact (one
// IngestText call typically produces N chunks).
//
// Sets validation_status='unverified' on the patched chunks so
// they emerge from the pipeline with the expected policy state
// — overrides the indexer's schema-default 'unverified' explicitly
// so future schema changes can't silently drift the meaning.
// scopeFilterSQL returns the WHERE-clause snippet that gates a
// search by repo_scope (migration 75). paramIdx is the 1-based
// SQL placeholder index the calling query has assigned to the
// repo_scope parameter (e.g. 7 → "$7").
//
// strict=false is the migration-window default: any of empty
// filter, exact match, '*' cross-cutting, OR uncategorized NULL
// chunks pass. This preserves legacy visibility for chunks
// ingested before migration 75; the bulk-retag CLI (B-6) is the
// path operators use to promote them out of NULL.
//
// strict=true drops the IS NULL fallthrough. Operator-facing
// surfaces (the /ui/memory scope picker) set this so a deliberate
// scope choice actually narrows the result set — "I picked
// repo-X and I want chunks tagged repo-X, not every legacy NULL
// chunk leaking through".
//
// Lifted into one place because five queries share the clause and
// drift between them would be invisible. The unit test
// TestScopeFilterSQL_StrictVsLenient pins both forms.
// Authority values for ScopeFilter.Authority (#550; design
// 2026-10-25-architect-expert-design.md §2.1 C1).
const (
	// AuthorityAny is today's behaviour: every live chunk is eligible.
	AuthorityAny = ""
	// AuthorityProvenance admits only chunks the daemon checked against the
	// trusted branch: verified, with a provenance validator.
	AuthorityProvenance = "provenance"
)

// ScopeFilter is what narrows a search beyond its project: the repo scope
// (migration 75), whether NULL-scoped chunks leak through, and which stamps
// count as authoritative.
type ScopeFilter struct {
	RepoScope string
	Strict    bool
	Authority string
	// SourcePrefixes, when set, admits only chunks whose source_name begins
	// with one of them, matched literally (#614 C3, architect design §4.2).
	// A prefix persistence.ValidSourcePrefix refuses admits nothing.
	SourcePrefixes []string
	// MaxSensitivity caps the tier a chunk may carry (#618, firewall design
	// "Amendment 2026-11-06 (#618)"): one of the SensitivityCap values, or
	// empty for no cap. An unknown value admits nothing.
	MaxSensitivity string
	// PublicPrefixes are the daemon's memory.public_source_prefixes: a
	// NULL-tier chunk under one of them that is repo-scoped and
	// provenance-verified is derived public. They come from the searcher's
	// config, never from a request, and serve only MaxSensitivity.
	PublicPrefixes []string
}

// Sensitivity caps for ScopeFilter.MaxSensitivity (#618). They are the wire
// values of a role's memorySearch.maxSensitivity.
const (
	SensitivityCapPublic       = "public"
	SensitivityCapInternal     = "internal"
	SensitivityCapConfidential = "confidential"
)

// IsZero reports whether the filter narrows nothing, so a search may take
// its unscoped statement.
func (sf ScopeFilter) IsZero() bool {
	return sf.RepoScope == "" && sf.Authority == "" && len(sf.SourcePrefixes) == 0 && sf.MaxSensitivity == ""
}

// sql renders the filter's WHERE fragment, its repo-scope parameter at
// paramIdx.
//
// The authority predicate names its columns unqualified: every search
// statement reads one project_memory_chunks row source in the WHERE it lands
// in (aliased c, or bare), so the names resolve to it. An authority this
// build does not know admits nothing, never everything.
func (sf ScopeFilter) sql(paramIdx int) string {
	clause := scopeFilterSQL(sf.Strict, paramIdx)
	switch sf.Authority {
	case AuthorityAny:
	case AuthorityProvenance:
		// A provenance stamp names the repository it was checked against, so
		// an authoritative chunk always carries a scope; requiring one here
		// keeps that true for a chunk whose scope was retagged away after it
		// verified, and makes lenient and strict scope agree (design §2.1 C1).
		clause += " AND repo_scope IS NOT NULL AND validation_status = 'verified' AND validator_role IN ('" +
			ValidatorRoleProvenance + "', '" + ValidatorRoleProvenanceForgeAPI + "')"
	default:
		clause += " AND FALSE"
	}
	return clause + sourcePrefixSQL(sf.SourcePrefixes) + sensitivityCapSQL(sf.MaxSensitivity, sf.PublicPrefixes)
}

// sensitivityCapSQL renders the sensitivity cap (#618). A NULL tier ranks as
// confidential unless the chunk is derived public; credentials are excluded
// under any cap (the classifier bridge makes them restricted); an unknown cap
// admits nothing.
func sensitivityCapSQL(maxTier string, publicPrefixes []string) string {
	const noCredentials = " AND content_class IS DISTINCT FROM 'credentials'"
	switch maxTier {
	case "":
		return ""
	case SensitivityCapPublic:
		return noCredentials + " AND (sensitivity_tier = 'public' OR " + derivedPublicSQL(publicPrefixes) + ")"
	case SensitivityCapInternal:
		return noCredentials + " AND (sensitivity_tier IN ('public', 'internal') OR " + derivedPublicSQL(publicPrefixes) + ")"
	case SensitivityCapConfidential:
		return noCredentials + " AND (sensitivity_tier IS NULL OR sensitivity_tier <> 'restricted')"
	default:
		return " AND FALSE"
	}
}

// derivedPublicSQL is the proof that a NULL-tier chunk is published: it is
// repo-scoped, provenance-verified (its bytes are the blob at its path on the
// trusted branch), and under a public prefix. A path alone is a claim, so the
// prefix never counts without the stamp. No prefixes, or one invalid prefix,
// derive nothing; prefixes are inlined under the sourcePrefixSQL rules.
func derivedPublicSQL(prefixes []string) string {
	if len(prefixes) == 0 {
		return "FALSE"
	}
	terms := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		if !persistence.ValidSourcePrefix(p) {
			return "FALSE"
		}
		terms = append(terms, "source_name LIKE '"+persistence.EscapeLike(p)+"%' ESCAPE '\\'")
	}
	return "(sensitivity_tier IS NULL AND repo_scope IS NOT NULL AND validation_status = 'verified' AND validator_role IN ('" +
		ValidatorRoleProvenance + "', '" + ValidatorRoleProvenanceForgeAPI + "') AND (" + strings.Join(terms, " OR ") + "))"
}

// sourcePrefixSQL renders the source-prefix predicate (#614 C3). The
// prefixes are inlined as literals, not bound, so the eight statements keep
// their parameter numbering; that is safe only because each prefix passes
// persistence.ValidSourcePrefix first (no quote, backslash or wildcard
// survives it), and EscapeLike still makes '_' and '.' literal. One invalid
// prefix makes the whole filter admit nothing.
func sourcePrefixSQL(prefixes []string) string {
	if len(prefixes) == 0 {
		return ""
	}
	terms := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		if !persistence.ValidSourcePrefix(p) {
			return " AND FALSE"
		}
		terms = append(terms, "source_name LIKE '"+persistence.EscapeLike(p)+"%' ESCAPE '\\'")
	}
	return " AND (" + strings.Join(terms, " OR ") + ")"
}

// HybridSearchWithEpochs is HybridSearchWithEpochsFiltered with a scope and
// no authority filter.
func (r *Repository) HybridSearchWithEpochs(ctx context.Context, projectID string, queryVec []float32, queryText string, limit int, activeEpochs []string, epochsEnabled bool, fromDate, toDate time.Time, repoScope string, strictScope bool) ([]SearchResult, error) {
	return r.HybridSearchWithEpochsFiltered(ctx, projectID, queryVec, queryText, limit, activeEpochs, epochsEnabled, fromDate, toDate, ScopeFilter{RepoScope: repoScope, Strict: strictScope})
}

func scopeFilterSQL(strict bool, paramIdx int) string {
	if strict {
		return fmt.Sprintf("AND ($%d::text IS NULL OR repo_scope = $%d OR repo_scope = '*')", paramIdx, paramIdx)
	}
	return fmt.Sprintf("AND ($%d::text IS NULL OR repo_scope = $%d OR repo_scope = '*' OR repo_scope IS NULL)", paramIdx, paramIdx)
}

// PatchScopeByArtifact stamps repo_scope (migration 75) on every
// chunk under one project_id + artifact_id. Used by the executor's
// post-IngestText hook for workflow-produced chunks where the scope
// arrives via the task payload rather than from the candidate (the
// pipeline.go path).
func (r *Repository) PatchScopeByArtifact(ctx context.Context, projectID, artifactID, repoScope string) error {
	if r == nil || r.db == nil {
		return nil
	}
	if projectID == "" || artifactID == "" || repoScope == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET repo_scope = $3
		WHERE project_id = $1 AND artifact_id = $2
	`, projectID, artifactID, repoScope)
	return err
}

// PatchAuthorByArtifact stamps the id of the key that deposited an artifact
// on its chunks (migration 282; memory design, amendment 2026-12-17). Only a
// key of the chunk's own project stamps: an unknown or foreign key id leaves
// the chunk unattributed. No name is copied; readers resolve it. Chunks that
// already carry an author are left alone.
func (r *Repository) PatchAuthorByArtifact(ctx context.Context, projectID, artifactID, keyID string) error {
	if r == nil || r.db == nil || projectID == "" || artifactID == "" || keyID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks c
		   SET author_key_id = k.id
		  FROM api_keys k
		 WHERE k.id = $3 AND k.project_id = c.project_id
		   AND c.project_id = $1 AND c.artifact_id = $2 AND c.author_key_id IS NULL
	`, projectID, artifactID, keyID)
	return err
}

// PatchAuthorFromTaskByArtifact stamps workflow-produced chunks with the key
// that created the task (tasks.created_by_api_key_id), when that key belongs
// to the chunk's project. Readers show it as requested_by: an agent wrote
// the chunk.
func (r *Repository) PatchAuthorFromTaskByArtifact(ctx context.Context, projectID, artifactID, taskID string) error {
	if r == nil || r.db == nil || projectID == "" || artifactID == "" || taskID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks c
		   SET author_key_id = k.id
		  FROM tasks t
		  JOIN api_keys k ON k.id = t.created_by_api_key_id
		 WHERE t.id = $3 AND k.project_id = c.project_id
		   AND c.project_id = $1 AND c.artifact_id = $2 AND c.author_key_id IS NULL
	`, projectID, artifactID, taskID)
	return err
}

// RepoScopeCount is one row of the scope inventory: the scope
// token (or empty for uncategorized) and how many chunks are
// tagged with it. Mirrors the shape `vornikctl memory scope list`
// emits so the UI dropdown and the CLI surface a consistent
// view of "what scopes does this project have content under".
type RepoScopeCount struct {
	Scope  string // empty string for uncategorized (repo_scope IS NULL)
	Chunks int
}

// ListRepoScopes returns the distinct repo_scope values in a
// project's memory, with chunk counts, sorted by count descending.
// NULL repo_scopes collapse into a single row with Scope="".
//
// Used by the /ui/memory scope picker (B-6) and could back a
// future CLI re-implementation that talks to the daemon rather
// than the DB directly. Bounded: a project tagging hundreds of
// scopes would be operator error, but the query has no LIMIT —
// scope cardinality is naturally small (one per active repo).
func (r *Repository) ListRepoScopes(ctx context.Context, projectID string) ([]RepoScopeCount, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	if projectID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(repo_scope, '') AS scope, COUNT(*) AS n
		FROM project_memory_chunks
		WHERE project_id = $1
		GROUP BY repo_scope
		ORDER BY n DESC, scope ASC
	`, projectID)
	if err != nil {
		return nil, fmt.Errorf("memory: list repo scopes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []RepoScopeCount
	for rows.Next() {
		var rsc RepoScopeCount
		if err := rows.Scan(&rsc.Scope, &rsc.Chunks); err != nil {
			return nil, fmt.Errorf("memory: scan scope row: %w", err)
		}
		out = append(out, rsc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: scope rows: %w", err)
	}
	return out, nil
}

func (r *Repository) PatchPolicyByArtifact(ctx context.Context, projectID, artifactID, contentClass string, confidence float32, producerRole, ingestExecutionID string, expiresAt *time.Time, repoScope string) error {
	if r == nil || r.db == nil {
		return nil
	}
	// The operator-correction role is reserved (GitHub #436): a claim refute
	// trusts it to mean "the operator's own correction", so no ingest may
	// stamp it, whatever role a workflow step is configured with.
	if producerRole == ProducerRoleOperatorCorrection {
		return ErrReservedProducerRole
	}
	if projectID == "" || artifactID == "" {
		return nil
	}
	// repo_scope uses the NULLIF-COALESCE idiom on a *non-NULL string*
	// parameter so the caller passes "" to mean "leave alone" rather
	// than threading a nullable type. The candidate's RepoScope is
	// the bound source here; empty = uncategorized, "*" = cross-cutting.
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_memory_chunks
		SET content_class       = COALESCE(NULLIF($3, ''), content_class),
		    confidence          = $4,
		    producer_role       = COALESCE(NULLIF($5, ''), producer_role),
		    ingest_execution_id = COALESCE(NULLIF($6, ''), ingest_execution_id),
		    expires_at          = $7,
		    repo_scope          = COALESCE(NULLIF($8, ''), repo_scope),
		    -- A chunk only flips legacy → unverified here; chunks already
		    -- 'verified' (Phase 4) are not downgraded.
		    validation_status   = CASE
		        WHEN validation_status = 'legacy' THEN 'unverified'
		        ELSE validation_status
		    END
		WHERE project_id = $1 AND artifact_id = $2
	`, projectID, artifactID, contentClass, confidence, producerRole, ingestExecutionID, expiresAt, repoScope)
	return err
}

// vectorLiteral converts []float32 into the pgvector text literal format.
func vectorLiteral(v []float32) string {
	parts := make([]string, len(v))
	for i, f := range v {
		parts[i] = strconv.FormatFloat(float64(f), 'f', -1, 32)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

var (
	relaxedFTSTokenRe = regexp.MustCompile(`[[:alnum:]_]+`)
	webOperatorRe     = regexp.MustCompile(`(?i)(^|\s)OR(\s|$)|(^|\s)-\S|["]`)
)

// relaxedFTSQueryText broadens only plain multi-term recall queries. Explicit
// web-search syntax is left untouched so quoted phrases, OR, and negation keep
// their PostgreSQL-defined meaning.
func relaxedFTSQueryText(queryText string) string {
	q := strings.TrimSpace(queryText)
	if q == "" || webOperatorRe.MatchString(q) {
		return queryText
	}
	tokens := relaxedFTSTokenRe.FindAllString(q, -1)
	if len(tokens) <= 1 {
		return queryText
	}
	seen := make(map[string]struct{}, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		key := strings.ToLower(tok)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, tok)
	}
	if len(out) <= 1 {
		return queryText
	}
	return strings.Join(out, " OR ")
}

func (r *Repository) logSearchDegrade(projectID, queryText string, err error, epochsEnabled bool, queryVec []float32, fallback string) {
	if r == nil || err == nil {
		return
	}
	r.logger.Warn().
		Err(err).
		Str("project_id", projectID).
		Str("mode", "hybrid").
		Str("fallback", fallback).
		Bool("epochs_enabled", epochsEnabled).
		Bool("has_query_vec", len(queryVec) > 0).
		Int("query_vec_dim", len(queryVec)).
		Int("query_len", len(queryText)).
		Msg("memory search degraded; falling back")
}

// HybridSearch executes the combined semantic + keyword search using
// Reciprocal Rank Fusion (RRF). RRF combines the rank positions from
// semantic and keyword retrievers rather than their raw scores, which
// prevents cosine-similarity values (0-1) from dominating ts_rank
// values (typically 0.01-0.1). k=60 is the standard RRF constant.
//
// Critically, a chunk that has no embedding yet (embedding IS NULL,
// e.g. freshly ingested content) can still win via its keyword rank
// alone — the previous linear-score formula let semantic results
// with a 0.7 weight beat strong keyword matches at 0.3 weight.
//
// Falls back to KeywordSearch when pgvector is unavailable or queryVec is nil.
// HybridSearch is the legacy unscoped hybrid (semantic + keyword)
// search. NO repo_scope filter — only reachable from
// hybridSearchTemporal's short-circuit path when ALL THREE inputs
// (fromDate, toDate, repoScope) are zero, i.e. when no scope was
// requested. Callers that want scope filtering MUST go through
// HybridSearchWithEpochs (which threads repoScope+strictScope all
// the way down). Verified 2026-05-29 audit: no live call path
// reaches this function with a non-empty scope request — the
// missing scope filter is by design, not a leak.
func (r *Repository) HybridSearch(ctx context.Context, projectID string, queryVec []float32, queryText string, limit int) ([]SearchResult, error) {
	if !r.pgvectorAvailable(ctx) || len(queryVec) == 0 {
		return r.KeywordSearch(ctx, projectID, queryText, limit)
	}

	vecLit := vectorLiteral(queryVec)
	relaxedQueryText := relaxedFTSQueryText(queryText)
	query := r.hybridSearchSQL(projectID)

	rows, done, err := r.queryHybrid(ctx, query, projectID, queryText, r.fetchRows(limit), vecLit, relaxedQueryText)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err // the caller has gone: a fallback would run for nobody (#1633)
		}
		// Degrade gracefully — pgvector ops may fail if the extension was
		// removed after startup detection.
		r.logSearchDegrade(projectID, queryText, err, false, queryVec, "keyword")
		return r.KeywordSearch(ctx, projectID, queryText, limit)
	}
	defer done()
	return r.finishFused(ctx, rows, projectID, limit)
}

// hybridSearchSQL is HybridSearch's statement. Like its two siblings it joins
// the arms first and then reads those chunks by id: starting from the chunks
// table reads every project's chunks for at most 40 candidates (#1633).
func (r *Repository) hybridSearchSQL(projectID string) string {
	perArm := strconv.Itoa(r.candidatesPerArm())
	// Nothing writes utility_score (GitHub #1318), so its factor is 1.
	return `
WITH q AS (
    SELECT websearch_to_tsquery('vornik_english', $2) AS strict_q,
           websearch_to_tsquery('vornik_english', $5) AS relaxed_q
),
semantic AS (
    SELECT id, row_number() OVER (ORDER BY embedding <=> $4::vector, id) AS rank
    FROM project_memory_chunks
    WHERE project_id = $1 AND embedding IS NOT NULL
      AND validation_status NOT IN ('refuted','superseded')
      AND ` + r.expiryClause(projectID, "") + " AND " + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
    ORDER BY embedding <=> $4::vector, id LIMIT ` + perArm + `
),
keyword AS (
    SELECT id, row_number() OVER (
        ORDER BY CASE WHEN tsv @@ q.strict_q THEN 0 ELSE 1 END,
                 ts_rank(tsv, q.strict_q) DESC,
                 ts_rank(tsv, q.relaxed_q) DESC,
                 id
    ) AS rank
    FROM project_memory_chunks, q
    WHERE project_id = $1 AND (tsv @@ q.strict_q OR tsv @@ q.relaxed_q)
      AND validation_status NOT IN ('refuted','superseded')
      AND ` + r.expiryClause(projectID, "") + " AND " + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
    LIMIT ` + perArm + `
)
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       (COALESCE(1.0/(60 + s.rank), 0) + COALESCE(1.0/(60 + k.rank), 0))
           * (1 + COALESCE(c.utility_score, 0)) AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       -- Every search statement projects repo_scope, so every hit carries
       -- its scope (GitHub #368; design_record counts by it).
       COALESCE(c.repo_scope, '') AS repo_scope
FROM semantic s
FULL JOIN keyword k ON k.id = s.id
JOIN project_memory_chunks c ON c.id = COALESCE(s.id, k.id)
ORDER BY score DESC, c.id LIMIT $3`
}

// hybridSearchTemporal is the no-epoch sibling of HybridSearchWithEpochs;
// it shares the repo_scope filter contract (migration 75) on $7.
func (r *Repository) hybridSearchTemporal(ctx context.Context, projectID string, queryVec []float32, queryText string, limit int, fromDate, toDate time.Time, sf ScopeFilter) ([]SearchResult, error) {
	if fromDate.IsZero() && toDate.IsZero() && sf.IsZero() {
		return r.HybridSearch(ctx, projectID, queryVec, queryText, limit)
	}
	if !r.pgvectorAvailable(ctx) || len(queryVec) == 0 {
		return r.keywordSearchTemporal(ctx, projectID, queryText, limit, fromDate, toDate, sf)
	}

	vecLit := vectorLiteral(queryVec)
	relaxedQueryText := relaxedFTSQueryText(queryText)
	scopeClause := sf.sql(7)
	query := r.hybridSearchTemporalSQL(projectID, scopeClause)

	rows, done, err := r.queryHybrid(ctx, query, projectID, queryText, r.fetchRows(limit), vecLit, nullableTime(fromDate), nullableTime(toDate), nullableString(sf.RepoScope), relaxedQueryText)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err // the caller has gone: a fallback would run for nobody (#1633)
		}
		r.logSearchDegrade(projectID, queryText, err, false, queryVec, "keyword")
		return r.keywordSearchTemporal(ctx, projectID, queryText, limit, fromDate, toDate, sf)
	}
	defer done()
	return r.finishFused(ctx, rows, projectID, limit)
}

// hybridSearchTemporalSQL is hybridSearchTemporal's statement; scopeClause is its scope and authority fragment, parameter $7 (extracted so the search function stays within funlen, #550).
func (r *Repository) hybridSearchTemporalSQL(projectID, scopeClause string) string {
	return fmt.Sprintf(`
WITH q AS (
    SELECT websearch_to_tsquery('vornik_english', $2) AS strict_q,
           websearch_to_tsquery('vornik_english', $8) AS relaxed_q
),
semantic AS (
    SELECT id, row_number() OVER (ORDER BY embedding <=> $4::vector, id) AS rank
    FROM project_memory_chunks
    WHERE project_id = $1 AND embedding IS NOT NULL
      AND validation_status NOT IN ('refuted','superseded')
      AND `+r.expiryClause(projectID, "")+" AND "+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id")+`
      AND ($5::timestamptz IS NULL OR COALESCE(event_time, created_at) >= $5::timestamptz)
      AND ($6::timestamptz IS NULL OR COALESCE(event_time, created_at) <= $6::timestamptz)
      %[1]s
    ORDER BY embedding <=> $4::vector, id LIMIT %[2]d
),
keyword AS (
    SELECT id, row_number() OVER (
        ORDER BY CASE WHEN tsv @@ q.strict_q THEN 0 ELSE 1 END,
                 ts_rank(tsv, q.strict_q) DESC,
                 ts_rank(tsv, q.relaxed_q) DESC,
                 id
    ) AS rank
    FROM project_memory_chunks, q
    WHERE project_id = $1 AND (tsv @@ q.strict_q OR tsv @@ q.relaxed_q)
      AND validation_status NOT IN ('refuted','superseded')
      AND `+r.expiryClause(projectID, "")+" AND "+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id")+`
      AND ($5::timestamptz IS NULL OR COALESCE(event_time, created_at) >= $5::timestamptz)
      AND ($6::timestamptz IS NULL OR COALESCE(event_time, created_at) <= $6::timestamptz)
      %[1]s
    LIMIT %[2]d
)
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       (COALESCE(1.0/(60 + s.rank), 0) + COALESCE(1.0/(60 + k.rank), 0))
           * (1 + COALESCE(c.utility_score, 0)) AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope,
       COALESCE(c.confidence, 0), COALESCE(c.validation_status, ''),
       c.created_at, c.expires_at, c.event_time,
       -- Is a NEWER member of this chunk's recurring series present? Derived
       -- per query, never stored: a stored flag raced under READ COMMITTED and
       -- could not self-heal (§5.3). The CASE guards the vast majority of
       -- candidates, which carry no series_key, so they never pay for the
       -- subquery. The tuple comparison breaks a same-second tie
       -- deterministically, and EXPLAIN on both drivers shows it served by
       -- idx_memory_chunks_series.
       CASE WHEN c.series_key IS NOT NULL THEN EXISTS (
           SELECT 1 FROM project_memory_chunks n
            WHERE n.project_id = c.project_id
              AND n.series_key = c.series_key
              -- A series MEMBER is an artifact, not a chunk. One ingest
              -- produces many chunks whose created_at differ by microseconds,
              -- so without this clause every chunk of the CURRENT digest is
              -- superseded by its own later siblings and only the last one
              -- survives at full weight. Found in production, 2026-09-16.
              AND COALESCE(n.artifact_id, n.source_name) <> COALESCE(c.artifact_id, c.source_name)
              AND (n.created_at, n.id) > (c.created_at, c.id)
       ) ELSE false END AS series_superseded
FROM semantic s
FULL JOIN keyword k ON k.id = s.id
JOIN project_memory_chunks c ON c.id = COALESCE(s.id, k.id)
ORDER BY score DESC, c.id LIMIT $3`, scopeClause, r.candidatesPerArm())
}

// epochVisibleSQL is the epoch half of every epoch-aware search filter
// (GitHub #1201; rag-ingest-pipeline-design §7.3, amendment 2026-12-20). A
// chunk is visible when it has no epoch, when its epoch is active, or when
// its epoch's record no longer exists (a restore that left the epochs
// behind, a deleted epoch): "loss-of-epoch demotes the chunk", it never
// hides it. Only a chunk of a rolled-back epoch, whose record exists but is
// not active, is excluded. col is the chunk's epoch_id column, param the
// placeholder holding the active epoch ids.
func epochVisibleSQL(col, param string) string {
	return "(" + col + " IS NULL OR " + col + " = ANY(" + param + "::text[])" +
		" OR NOT EXISTS (SELECT 1 FROM corpus_epochs ce WHERE ce.id = " + col + "))"
}

// HybridSearchWithEpochs is the Phase-3 epoch-aware search. When
// epochsEnabled is false, behaves exactly like HybridSearch
// (backwards-compatible). When true, the WHERE clause adds:
//
//	AND epochVisibleSQL(c.epoch_id, $epochs) (no epoch, an active one, or a lost one; #1201)
//	AND  c.lifecycle_state = 'published'
//	AND  c.validation_status NOT IN ('refuted','superseded')
//
// epoch_id IS NULL keeps legacy chunks (Phase 0 backfill) visible
// indefinitely until operators retire them. The lifecycle +
// validation filter excludes work-in-progress and rolled-back
// chunks.
func (r *Repository) HybridSearchWithEpochsFiltered(ctx context.Context, projectID string, queryVec []float32, queryText string, limit int, activeEpochs []string, epochsEnabled bool, fromDate, toDate time.Time, sf ScopeFilter) ([]SearchResult, error) {
	if !epochsEnabled {
		return r.hybridSearchTemporal(ctx, projectID, queryVec, queryText, limit, fromDate, toDate, sf)
	}
	if !r.pgvectorAvailable(ctx) || len(queryVec) == 0 {
		return r.keywordSearchWithEpochsTemporal(ctx, projectID, queryText, limit, activeEpochs, fromDate, toDate, sf)
	}

	vecLit := vectorLiteral(queryVec)
	// $5 is a TEXT[] of active epoch IDs. The epoch_id IS NULL
	// branch survives the cardinality=0 case (no active epochs)
	// so a never-published-pipeline project still returns its
	// legacy chunks. RRF (k=60) replaces the former linear score
	// combination for the same reasons as HybridSearch above.
	//
	// $6 / $7 are temporal lower/upper bounds (created_at);
	// passing a zero time.Time disables the corresponding side
	// because $6::timestamptz IS NULL becomes true when zero is
	// rendered as Postgres NULL by lib/pq's parameter binding.
	//
	// $8 is the repo_scope filter (migration 75). scopeFilterSQL
	// emits the canonical "$8 IS NULL OR exact match OR '*'" clause,
	// optionally extended with the legacy "OR IS NULL" leak-through.
	// See its doc for the strict-vs-lenient contract.
	scopeClause := sf.sql(8)
	relaxedQueryText := relaxedFTSQueryText(queryText)
	query := r.hybridSearchWithEpochsSQL(projectID, scopeClause)

	rows, done, err := r.queryHybrid(ctx, query, projectID, queryText, r.fetchRows(limit), vecLit, pqStringArray(activeEpochs), nullableTime(fromDate), nullableTime(toDate), nullableString(sf.RepoScope), relaxedQueryText)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err // the caller has gone: a fallback would run for nobody (#1633)
		}
		r.logSearchDegrade(projectID, queryText, err, epochsEnabled, queryVec, "keyword")
		return r.keywordSearchWithEpochsTemporal(ctx, projectID, queryText, limit, activeEpochs, fromDate, toDate, sf)
	}
	defer done()
	return r.finishFused(ctx, rows, projectID, limit)
}

// hybridSearchWithEpochsSQL is HybridSearchWithEpochsFiltered's statement; scopeClause is its scope and authority fragment, parameter $8 (extracted so the search function stays within funlen, #550).
func (r *Repository) hybridSearchWithEpochsSQL(projectID, scopeClause string) string {
	return fmt.Sprintf(`
WITH q AS (
    SELECT websearch_to_tsquery('vornik_english', $2) AS strict_q,
           websearch_to_tsquery('vornik_english', $9) AS relaxed_q
),
semantic AS (
    SELECT id, row_number() OVER (ORDER BY embedding <=> $4::vector, id) AS rank
    FROM project_memory_chunks
    WHERE project_id = $1 AND embedding IS NOT NULL
      AND lifecycle_state = 'published'
      AND validation_status NOT IN ('refuted','superseded')
      AND `+r.expiryClause(projectID, "")+" AND "+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id")+`
      AND `+epochVisibleSQL("epoch_id", "$5")+`
      AND ($6::timestamptz IS NULL OR COALESCE(event_time, created_at) >= $6::timestamptz)
      AND ($7::timestamptz IS NULL OR COALESCE(event_time, created_at) <= $7::timestamptz)
      %[1]s
    ORDER BY embedding <=> $4::vector, id LIMIT %[2]d
),
keyword AS (
    SELECT id, row_number() OVER (
        ORDER BY CASE WHEN tsv @@ q.strict_q THEN 0 ELSE 1 END,
                 ts_rank(tsv, q.strict_q) DESC,
                 ts_rank(tsv, q.relaxed_q) DESC,
                 id
    ) AS rank
    FROM project_memory_chunks, q
    WHERE project_id = $1 AND (tsv @@ q.strict_q OR tsv @@ q.relaxed_q)
      AND lifecycle_state = 'published'
      AND validation_status NOT IN ('refuted','superseded')
      AND `+r.expiryClause(projectID, "")+" AND "+persistence.ChunkNotRestrictedSQL("project_memory_chunks.id")+`
      AND `+epochVisibleSQL("epoch_id", "$5")+`
      AND ($6::timestamptz IS NULL OR COALESCE(event_time, created_at) >= $6::timestamptz)
      AND ($7::timestamptz IS NULL OR COALESCE(event_time, created_at) <= $7::timestamptz)
      %[1]s
    LIMIT %[2]d
)
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       (COALESCE(1.0/(60 + s.rank), 0) + COALESCE(1.0/(60 + k.rank), 0))
           * (1 + COALESCE(c.utility_score, 0)) AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope,
       COALESCE(c.confidence, 0), COALESCE(c.validation_status, ''),
       c.created_at, c.expires_at, c.event_time,
       -- Is a NEWER member of this chunk's recurring series present? Derived
       -- per query, never stored: a stored flag raced under READ COMMITTED and
       -- could not self-heal (§5.3). The CASE guards the vast majority of
       -- candidates, which carry no series_key, so they never pay for the
       -- subquery. The tuple comparison breaks a same-second tie
       -- deterministically, and EXPLAIN on both drivers shows it served by
       -- idx_memory_chunks_series.
       CASE WHEN c.series_key IS NOT NULL THEN EXISTS (
           SELECT 1 FROM project_memory_chunks n
            WHERE n.project_id = c.project_id
              AND n.series_key = c.series_key
              -- A series MEMBER is an artifact, not a chunk. One ingest
              -- produces many chunks whose created_at differ by microseconds,
              -- so without this clause every chunk of the CURRENT digest is
              -- superseded by its own later siblings and only the last one
              -- survives at full weight. Found in production, 2026-09-16.
              AND COALESCE(n.artifact_id, n.source_name) <> COALESCE(c.artifact_id, c.source_name)
              AND (n.created_at, n.id) > (c.created_at, c.id)
       ) ELSE false END AS series_superseded
FROM semantic s
FULL JOIN keyword k ON k.id = s.id
JOIN project_memory_chunks c ON c.id = COALESCE(s.id, k.id)
ORDER BY score DESC, c.id LIMIT $3`, scopeClause, r.candidatesPerArm())
}

// nullableTime returns nil for a zero time.Time so the
// driver binds it as SQL NULL — that's what the
// `$N::timestamptz IS NULL OR …` guard expects. Non-zero
// values pass through unchanged.
func nullableTime(t time.Time) interface{} {
	if t.IsZero() {
		return nil
	}
	return t
}

// keywordSearchWithEpochs is the FTS-only variant when pgvector
// is unavailable or the query produced no embedding. Preserved
// without temporal filters for the legacy callsite; the temporal
// variant lives in keywordSearchWithEpochsTemporal below.
func (r *Repository) keywordSearchWithEpochs(ctx context.Context, projectID, queryText string, limit int, activeEpochs []string) ([]SearchResult, error) {
	// Legacy shim — no scope filter and lenient strict mode (the
	// IS NULL leak-through is irrelevant here since repoScope is
	// empty anyway, so the first OR catches everything).
	return r.keywordSearchWithEpochsTemporal(ctx, projectID, queryText, limit, activeEpochs, time.Time{}, time.Time{}, ScopeFilter{})
}

func (r *Repository) keywordSearchTemporal(ctx context.Context, projectID, queryText string, limit int, fromDate, toDate time.Time, sf ScopeFilter) ([]SearchResult, error) {
	relaxedQueryText := relaxedFTSQueryText(queryText)
	q := fmt.Sprintf(`
WITH q AS (
    SELECT websearch_to_tsquery('vornik_english', $2) AS strict_q,
           websearch_to_tsquery('vornik_english', $7) AS relaxed_q
)
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       ((CASE WHEN c.tsv @@ q.strict_q THEN 1.0 ELSE 0.0 END)
        + ts_rank(c.tsv, q.strict_q)
        + (0.5 * ts_rank(c.tsv, q.relaxed_q))) * (1 + COALESCE(c.utility_score, 0)) AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope,
       COALESCE(c.confidence, 0), COALESCE(c.validation_status, ''),
       c.created_at, c.expires_at, c.event_time,
       -- Is a NEWER member of this chunk's recurring series present? Derived
       -- per query, never stored: a stored flag raced under READ COMMITTED and
       -- could not self-heal (§5.3). The CASE guards the vast majority of
       -- candidates, which carry no series_key, so they never pay for the
       -- subquery. The tuple comparison breaks a same-second tie
       -- deterministically, and EXPLAIN on both drivers shows it served by
       -- idx_memory_chunks_series.
       CASE WHEN c.series_key IS NOT NULL THEN EXISTS (
           SELECT 1 FROM project_memory_chunks n
            WHERE n.project_id = c.project_id
              AND n.series_key = c.series_key
              -- A series MEMBER is an artifact, not a chunk. One ingest
              -- produces many chunks whose created_at differ by microseconds,
              -- so without this clause every chunk of the CURRENT digest is
              -- superseded by its own later siblings and only the last one
              -- survives at full weight. Found in production, 2026-09-16.
              AND COALESCE(n.artifact_id, n.source_name) <> COALESCE(c.artifact_id, c.source_name)
              AND (n.created_at, n.id) > (c.created_at, c.id)
       ) ELSE false END AS series_superseded
FROM project_memory_chunks c, q
WHERE c.project_id = $1 AND (c.tsv @@ q.strict_q OR c.tsv @@ q.relaxed_q)
  AND c.validation_status NOT IN ('refuted','superseded')
  AND `+r.expiryClause(projectID, "c.")+" AND "+persistence.ChunkNotRestrictedSQL("c.id")+`
  AND ($4::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) >= $4::timestamptz)
  AND ($5::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) <= $5::timestamptz)
  %s
ORDER BY score DESC, c.id LIMIT $3`, strings.ReplaceAll(sf.sql(6), "repo_scope", "c.repo_scope"))
	rows, err := r.db.QueryContext(ctx, q, projectID, queryText, limit, nullableTime(fromDate), nullableTime(toDate), nullableString(sf.RepoScope), relaxedQueryText)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("full-text search: %w", err)
		}
		return r.substringSearchTemporal(ctx, projectID, queryText, limit, fromDate, toDate, sf)
	}
	defer func() { _ = rows.Close() }()
	return r.finishSearch(rows, projectID, limit)
}

// keywordSearchWithEpochsTemporal extends the FTS fallback with
// the same created_at lower/upper bounds the hybrid query uses.
// Zero time.Time on either side disables that bound — see
// nullableTime() for the NULL-binding contract.
func (r *Repository) keywordSearchWithEpochsTemporal(ctx context.Context, projectID, queryText string, limit int, activeEpochs []string, fromDate, toDate time.Time, sf ScopeFilter) ([]SearchResult, error) {
	relaxedQueryText := relaxedFTSQueryText(queryText)
	q := fmt.Sprintf(`
WITH q AS (
    SELECT websearch_to_tsquery('vornik_english', $2) AS strict_q,
           websearch_to_tsquery('vornik_english', $8) AS relaxed_q
)
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       ((CASE WHEN c.tsv @@ q.strict_q THEN 1.0 ELSE 0.0 END)
        + ts_rank(c.tsv, q.strict_q)
        + (0.5 * ts_rank(c.tsv, q.relaxed_q))) * (1 + COALESCE(c.utility_score, 0)) AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope,
       COALESCE(c.confidence, 0), COALESCE(c.validation_status, ''),
       c.created_at, c.expires_at, c.event_time,
       -- Is a NEWER member of this chunk's recurring series present? Derived
       -- per query, never stored: a stored flag raced under READ COMMITTED and
       -- could not self-heal (§5.3). The CASE guards the vast majority of
       -- candidates, which carry no series_key, so they never pay for the
       -- subquery. The tuple comparison breaks a same-second tie
       -- deterministically, and EXPLAIN on both drivers shows it served by
       -- idx_memory_chunks_series.
       CASE WHEN c.series_key IS NOT NULL THEN EXISTS (
           SELECT 1 FROM project_memory_chunks n
            WHERE n.project_id = c.project_id
              AND n.series_key = c.series_key
              -- A series MEMBER is an artifact, not a chunk. One ingest
              -- produces many chunks whose created_at differ by microseconds,
              -- so without this clause every chunk of the CURRENT digest is
              -- superseded by its own later siblings and only the last one
              -- survives at full weight. Found in production, 2026-09-16.
              AND COALESCE(n.artifact_id, n.source_name) <> COALESCE(c.artifact_id, c.source_name)
              AND (n.created_at, n.id) > (c.created_at, c.id)
       ) ELSE false END AS series_superseded
FROM project_memory_chunks c, q
WHERE c.project_id = $1 AND (c.tsv @@ q.strict_q OR c.tsv @@ q.relaxed_q)
  AND c.lifecycle_state = 'published'
  AND c.validation_status NOT IN ('refuted','superseded')
  AND `+r.expiryClause(projectID, "c.")+" AND "+persistence.ChunkNotRestrictedSQL("c.id")+`
  AND `+epochVisibleSQL("c.epoch_id", "$4")+`
  AND ($5::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) >= $5::timestamptz)
  AND ($6::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) <= $6::timestamptz)
  %s
ORDER BY score DESC, c.id LIMIT $3`, strings.ReplaceAll(sf.sql(7), "repo_scope", "c.repo_scope"))
	rows, err := r.db.QueryContext(ctx, q, projectID, queryText, limit, pqStringArray(activeEpochs), nullableTime(fromDate), nullableTime(toDate), nullableString(sf.RepoScope), relaxedQueryText)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("full-text search: %w", err)
		}
		return r.substringSearchWithEpochsTemporal(ctx, projectID, queryText, limit, activeEpochs, fromDate, toDate, sf)
	}
	defer func() { _ = rows.Close() }()
	return r.finishSearch(rows, projectID, limit)
}

// pqStringArray adapts []string for the pq driver. nil/empty
// becomes an empty Postgres array '{}' so the IS NULL OR =ANY()
// clause still works (ANY against empty array is FALSE — only the
// IS NULL leg survives, exactly what we want for "no active epochs").
func pqStringArray(s []string) interface{} {
	if s == nil {
		s = []string{}
	}
	return pq.Array(s)
}

// KeywordSearch performs a full-text search using PostgreSQL tsvector.
// Filters out chunks whose TTL has lapsed and, like every search
// statement, refuted and superseded chunks (GitHub #94: this legacy
// path used to return a refuted note). The lifecycle filter stays off
// this path (design 22, "No search path returns a refuted or
// superseded row": a known divergence).
//
// 2026.7.0 F7 — three-tier resilience: when the tsvector query
// errors (extension dropped, malformed query, generated-column
// drift), fall through to substringSearch so the caller never
// sees "memory unavailable" for a transient infra hiccup. The
// substring path is a coarser ranker but it's strictly readable
// — a SELECT … WHERE content ILIKE that needs no extension and
// no special index. Drives the SaaS reliability SLA.
func (r *Repository) KeywordSearch(ctx context.Context, projectID string, queryText string, limit int) ([]SearchResult, error) {
	relaxedQueryText := relaxedFTSQueryText(queryText)
	q := `
WITH q AS (
    SELECT websearch_to_tsquery('vornik_english', $2) AS strict_q,
           websearch_to_tsquery('vornik_english', $4) AS relaxed_q
)
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       ((CASE WHEN c.tsv @@ q.strict_q THEN 1.0 ELSE 0.0 END)
        + ts_rank(c.tsv, q.strict_q)
        + (0.5 * ts_rank(c.tsv, q.relaxed_q))) * (1 + COALESCE(c.utility_score, 0)) AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope
FROM project_memory_chunks c, q
WHERE project_id = $1 AND (tsv @@ q.strict_q OR tsv @@ q.relaxed_q)
  AND c.validation_status NOT IN ('refuted','superseded')
  AND ` + r.expiryClause(projectID, "c.") + " AND " + persistence.ChunkNotRestrictedSQL("c.id") + `
ORDER BY score DESC, c.id LIMIT $3`

	rows, err := r.db.QueryContext(ctx, q, projectID, queryText, limit, relaxedQueryText)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("full-text search: %w", err)
		}
		// Legacy KeywordSearch is unscoped (no repo_scope filter
		// in its own query) — preserve that by passing empty
		// repoScope + lenient strictScope. Callers needing scope
		// use the keywordSearchTemporal / *Epochs* variants.
		return r.substringSearch(ctx, projectID, queryText, limit, ScopeFilter{})
	}
	defer func() { _ = rows.Close() }()

	return r.finishSearch(rows, projectID, limit)
}

// RecentChunkRow is the projection ListRecentChunks returns. Carries
// enough metadata for the SessionStart digest (LLD 22 Phase 2) to
// render "here's what this project recently learned" without a
// second round-trip per row. Companion-origin rows are detectable
// via SourceName ("companion:<client_kind>:...") per LLD 22.
type RecentChunkRow struct {
	ChunkID      string
	TaskID       string
	SourceName   string
	ContentClass string
	Content      string
	CreatedAt    time.Time

	// RepoScope is the chunk's repo-scope token (migration 75).
	// Empty string surfaces a NULL-scoped chunk so clients see the
	// migration-grace leak surface. 2026-05-28.
	RepoScope string

	// Author is who wrote the chunk (migration 282): the key id, its current
	// name (empty when the key is gone or of another project), and whether
	// the key only requested a workflow that wrote it.
	Author ChunkAuthor

	// HasEmbedding flags whether the embedding column is populated.
	// The async embed Worker fills it ~5s after ingest; until then
	// recall's vector half can't score this chunk. Lets the
	// companion adapter derive the "ready / pending_embedding"
	// ingest_status field exposed to MCP clients.
	HasEmbedding bool

	// PolicyWarning is populated by Searcher.RecentWithContext under
	// EnforcementAdvisory when the firewall would have blocked this
	// chunk: "<decision>: <reason>". Empty when the chunk is Allowed,
	// when the firewall is off, or when ListRecentChunksWithOptions is
	// called directly (no firewall pass). Mirrors SearchResult.PolicyWarning
	// so the companion digest exposes the same advisory signal recall does.
	PolicyWarning string
}

// ListRecentChunks is the legacy non-strict variant — preserved so
// the existing SessionStart digest call site doesn't need
// touching. Defaults to non-strict scope (NULL chunks included).
// 2026-05-28: new ListRecentChunksWithOptions is the strict-aware
// surface; this wrapper preserves backward compatibility.
func (r *Repository) ListRecentChunks(ctx context.Context, projectID string, limit int, repoScope string) ([]RecentChunkRow, error) {
	return r.ListRecentChunksWithOptions(ctx, projectID, limit, repoScope, false, false, "")
}

// ListRecentChunksWithOptions returns up to limit chunks for a
// project, newest-first, with the metadata the companion
// `recent_memory` MCP tool surfaces. TTL-aware (matches the
// search-path expires_at guard). limit ≤ 0 → 5; values > 50 are
// capped to keep the SessionStart digest small.
//
// strictScope drops the migration-grace `OR repo_scope IS NULL`
// clause when true AND repoScope is non-empty. Without this,
// every NULL-scoped chunk surfaces under every scope filter —
// the leak the 2026-05-28 investigation caught.
//
// Each row carries RepoScope + HasEmbedding so the companion
// adapter can derive ingest_status + show the chunk's true
// scope to the MCP client.
//
// authorKeyID, when non-empty, keeps only chunks that key wrote or
// requested (migration 282); it never matches a name.
func (r *Repository) ListRecentChunksWithOptions(ctx context.Context, projectID string, limit int, repoScope string, strictScope, onlyUntagged bool, author string) ([]RecentChunkRow, error) {
	if r == nil || r.db == nil || projectID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 50 {
		limit = 50
	}
	// Scope filter. onlyUntagged isolates the NULL-scoped ("untagged")
	// bucket that ListRepoScopes reports under the empty-string key, so
	// the operator can actually enumerate what `vornikctl memory scope
	// retag` would touch (the leak-triage gap from the 2026-05-30
	// report — recent_memory has no query vector so it isn't blocked by
	// the embedding path). It takes precedence over repoScope/strict.
	// Otherwise: migration-75 OR-of-(match | '*' [| NULL]) shape, same
	// as the searcher's hot path; strict drops the OR-NULL fallthrough.
	scopeClause := "AND ($3::text IS NULL OR repo_scope = $3 OR repo_scope = '*' OR repo_scope IS NULL)"
	queryArgs := []any{projectID, limit, nullableString(repoScope)}
	switch {
	case onlyUntagged:
		scopeClause = "AND repo_scope IS NULL"
		queryArgs = []any{projectID, limit} // $3 unreferenced — don't bind it
	case strictScope:
		scopeClause = "AND ($3::text IS NULL OR repo_scope = $3 OR repo_scope = '*')"
	}
	authorClause := ""
	if author != "" {
		queryArgs = append(queryArgs, author)
		authorClause = fmt.Sprintf("AND author_key_id = $%d", len(queryArgs))
	}
	q := `
SELECT id,
       COALESCE(task_id, ''),
       COALESCE(source_name, ''),
       COALESCE(content_class, ''),
       content,
       created_at,
       COALESCE(repo_scope, ''),
       COALESCE(author_key_id, ''),
       ` + authorNameSQL + `,
       (embedding IS NOT NULL) AS has_embedding
FROM project_memory_chunks
WHERE project_id = $1
  AND ` + liveValidationPredicate + `
  AND ` + r.expiryClause(projectID, "") + " AND " + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
  ` + scopeClause + `
  ` + authorClause + `
ORDER BY created_at DESC
LIMIT $2`
	rows, err := r.db.QueryContext(ctx, q, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("ListRecentChunks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]RecentChunkRow, 0, min(limit, maxRecentChunkPrealloc))
	for rows.Next() {
		var row RecentChunkRow
		if err := rows.Scan(&row.ChunkID, &row.TaskID, &row.SourceName, &row.ContentClass, &row.Content, &row.CreatedAt, &row.RepoScope, &row.Author.KeyID, &row.Author.Name, &row.HasEmbedding); err != nil {
			return nil, fmt.Errorf("scan recent chunk: %w", err)
		}
		row.Author.Requested = row.Author.KeyID != "" && row.TaskID != ""
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent chunks: %w", err)
	}
	return out, nil
}

// ListChunkContents returns up to limit chunk contents for a
// project, newest first. Used by the 2026.7.0 F8 consolidator to
// build a project-wide term-frequency gist without paying per-
// chunk LLM cost. TTL-aware (same `expires_at` guard the search
// paths apply). Refuted/superseded rows cannot seed fresh consolidated
// memory (GitHub #298); limit≤0 falls back to 1000 to bound memory use.
func (r *Repository) ListChunkContents(ctx context.Context, projectID string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 1000
	}
	q := `
SELECT content
FROM project_memory_chunks
WHERE project_id = $1
  AND ` + liveValidationPredicate + `
  AND ` + r.expiryClause(projectID, "") + `
  AND ` + persistence.ChunkNotRestrictedSQL("project_memory_chunks.id") + `
ORDER BY created_at DESC
LIMIT $2`
	// ^ GDPR Art 18 (increment 6): consolidation sends this text to a model
	// with no firewall seam, so restricted chunks are excluded in SQL.
	rows, err := r.db.QueryContext(ctx, q, projectID, limit)
	if err != nil {
		return nil, fmt.Errorf("list chunk contents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]string, 0, min(limit, maxChunkContentsPrealloc))
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("scan chunk content: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate chunk contents: %w", err)
	}
	return out, nil
}

// substringSearch is the tier-3 fallback when both pgvector and
// tsvector are unavailable. Plain ILIKE over the content column
// — coarser ranking (no rank function, just lexical sort) but
// guaranteed to work as long as the table is readable. Caller
// gets a SearchResult slice with a fixed score of 1.0 so the
// downstream RRF / reranker code paths still work, but the
// score isn't semantically meaningful — the values mostly mean
// "we found something at all". Surfaces a "degraded" content_class
// so audit logs can spot fallback fires in retrospect.
// All three substringSearch* functions accept repoScope +
// strictScope (added 2026-05-29 after audit-agent finding):
// pre-fix the FTS tier applied the scope filter but the ILIKE
// fallback dropped it — under a transient tsvector / pgvector
// outage every scoped recall returned chunks from all scopes,
// a silent cross-scope leak. The scope filter is now threaded
// through the cascade and uses the same scopeFilterSQL helper
// as the upper tiers.

// escapeLikeWildcards makes a user-supplied string safe to embed in a
// LIKE/ILIKE pattern: backslash, % and _ become literals (paired with
// ESCAPE '\' on the query). Without this a search query containing % or
// _ is interpreted as a wildcard — e.g. "_" or "%" would match nearly
// every row (wildcard injection in the tier-3 substring fallback).
func escapeLikeWildcards(s string) string { return persistence.EscapeLike(s) }

func (r *Repository) substringSearch(ctx context.Context, projectID, queryText string, limit int, sf ScopeFilter) ([]SearchResult, error) {
	q := strings.TrimSpace(queryText)
	if q == "" {
		// An empty query under ILIKE matches every row — refuse so
		// the cascade can't accidentally dump the whole table.
		return nil, nil
	}
	sql := fmt.Sprintf(`
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       1.0 AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope
FROM project_memory_chunks c
WHERE c.project_id = $1 AND c.content ILIKE '%%' || $2 || '%%' ESCAPE '\'
  AND c.lifecycle_state = 'published'
  AND c.validation_status NOT IN ('refuted','superseded')
  AND `+r.expiryClause(projectID, "c.")+" AND "+persistence.ChunkNotRestrictedSQL("c.id")+`
  %s
ORDER BY c.created_at DESC LIMIT $3`, strings.ReplaceAll(sf.sql(4), "repo_scope", "c.repo_scope"))
	rows, err := r.db.QueryContext(ctx, sql, projectID, escapeLikeWildcards(q), limit, nullableString(sf.RepoScope))
	if err != nil {
		// True end of the line — the DB itself is unreachable.
		// Return the error rather than a third nested fallback;
		// the searcher's audit will log the bubble-up.
		return nil, fmt.Errorf("substring search (tier-3 fallback): %w", err)
	}
	defer func() { _ = rows.Close() }()
	return r.finishSearch(rows, projectID, limit)
}

func (r *Repository) substringSearchTemporal(ctx context.Context, projectID, queryText string, limit int, fromDate, toDate time.Time, sf ScopeFilter) ([]SearchResult, error) {
	q := strings.TrimSpace(queryText)
	if q == "" {
		return nil, nil
	}
	sql := fmt.Sprintf(`
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       1.0 AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope
FROM project_memory_chunks c
WHERE c.project_id = $1 AND c.content ILIKE '%%' || $2 || '%%' ESCAPE '\'
  AND c.lifecycle_state = 'published'
  AND c.validation_status NOT IN ('refuted','superseded')
  AND `+r.expiryClause(projectID, "c.")+" AND "+persistence.ChunkNotRestrictedSQL("c.id")+`
  AND ($4::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) >= $4::timestamptz)
  AND ($5::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) <= $5::timestamptz)
  %s
ORDER BY c.created_at DESC LIMIT $3`, strings.ReplaceAll(sf.sql(6), "repo_scope", "c.repo_scope"))
	rows, err := r.db.QueryContext(ctx, sql, projectID, escapeLikeWildcards(q), limit, nullableTime(fromDate), nullableTime(toDate), nullableString(sf.RepoScope))
	if err != nil {
		return nil, fmt.Errorf("substring search temporal (tier-3 fallback): %w", err)
	}
	defer func() { _ = rows.Close() }()
	return r.finishSearch(rows, projectID, limit)
}

func (r *Repository) substringSearchWithEpochsTemporal(ctx context.Context, projectID, queryText string, limit int, activeEpochs []string, fromDate, toDate time.Time, sf ScopeFilter) ([]SearchResult, error) {
	q := strings.TrimSpace(queryText)
	if q == "" {
		return nil, nil
	}
	sql := fmt.Sprintf(`
SELECT c.id, c.project_id, COALESCE(c.task_id,''), c.source_name, c.content,
       1.0 AS score,
       COALESCE(c.content_class, ''),
       c.is_alive, c.last_checked_at,
       COALESCE(c.repo_scope, '') AS repo_scope
FROM project_memory_chunks c
WHERE c.project_id = $1 AND c.content ILIKE '%%' || $2 || '%%' ESCAPE '\'
  AND c.lifecycle_state = 'published'
  AND c.validation_status NOT IN ('refuted','superseded')
  AND `+r.expiryClause(projectID, "c.")+" AND "+persistence.ChunkNotRestrictedSQL("c.id")+`
  AND `+epochVisibleSQL("c.epoch_id", "$4")+`
  AND ($5::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) >= $5::timestamptz)
  AND ($6::timestamptz IS NULL OR COALESCE(c.event_time, c.created_at) <= $6::timestamptz)
  %s
ORDER BY c.created_at DESC LIMIT $3`, strings.ReplaceAll(sf.sql(7), "repo_scope", "c.repo_scope"))
	rows, err := r.db.QueryContext(ctx, sql, projectID, escapeLikeWildcards(q), limit, pqStringArray(activeEpochs), nullableTime(fromDate), nullableTime(toDate), nullableString(sf.RepoScope))
	if err != nil {
		return nil, fmt.Errorf("substring search epochs temporal (tier-3 fallback): %w", err)
	}
	defer func() { _ = rows.Close() }()
	return r.finishSearch(rows, projectID, limit)
}

// MemoryState holds snapshot counts used for gauge metrics.
type MemoryState struct {
	ProjectID   string
	ChunksTotal int64
	QueueDepth  int64
}

// DLQEntry is one row from memory_embed_dlq. Powers
// `vornikctl memory dlq` read paths.
type DLQEntry struct {
	ChunkID       string
	ProjectID     string
	Reason        string
	LastError     string
	RetryCount    int
	RetryAfter    time.Time
	FirstFailedAt time.Time
	LastFailedAt  time.Time
}

// DLQMove shifts a single chunk from the embed queue into the DLQ.
// reason is the coarse class (embedding_failed / dimension_mismatch /
// store_failed); lastError is the underlying message. retryAfter is
// computed by the caller — typically worker.processBatch.
//
// Deletes from memory_embed_queue in the same transaction so a row
// never appears in both places (the worker would otherwise re-fetch
// it on the next tick). Upserts into the DLQ so repeated failures for
// the same chunk bump retry_count and extend last_failed_at without
// creating duplicate rows.
func (r *Repository) DLQMove(ctx context.Context, chunkID, projectID, reason, lastError string, retryAfter time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("dlq begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// A chunk DLQReplay re-queued carries its DLQ history on the queue row
	// (GitHub #674); NULL, or no queue row, means no history.
	var carried sql.NullInt64
	var carriedFirst sql.NullTime
	if err := tx.QueryRowContext(ctx,
		`DELETE FROM memory_embed_queue WHERE chunk_id = $1 RETURNING dlq_retry_count, dlq_first_failed_at`, chunkID,
	).Scan(&carried, &carriedFirst); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("dlq delete queue row: %w", err)
	}
	insertCount := sql.NullInt64{}
	if carried.Valid {
		insertCount = sql.NullInt64{Int64: carried.Int64 + 1, Valid: true}
	}
	// retry_after on the UPDATE branch is computed server-side
	// using the post-bump retry_count so the exponential backoff
	// honours the chunk's actual retry history. Pre-fix the
	// worker always passed dlqBackoff(0) = 10m on the UPDATE
	// path, flat-rating a persistently broken endpoint regardless
	// of how many prior attempts had failed. Formula matches
	// worker.go:dlqBackoff exactly: 10m * 2^retry_count, capped
	// at 24h. INSERT branch (first failure) uses the caller's
	// retry_after which is already dlqBackoff(0) = 10m, unless the chunk
	// carries a history from DLQReplay ($6, GitHub #674): then the insert
	// continues the count with the same formula. The exponent is capped
	// at 20 (10m * 2^20 is far past the 24h cap): 2^31 overflowed the int cast
	// at retry_count >= 30 and failed the move (GitHub #437).
	if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_embed_dlq (chunk_id, project_id, reason, last_error, retry_count, retry_after, first_failed_at, last_failed_at)
VALUES ($1, $2, $3, $4,
    COALESCE($6::int, 0),
    CASE WHEN $6::int > 0
         THEN now() + LEAST(INTERVAL '24 hours', INTERVAL '10 minutes' * power(2, LEAST($6::int, 20))::int)
         ELSE $5 END,
    COALESCE($7::timestamptz, now()), now())
ON CONFLICT (chunk_id) DO UPDATE SET
    reason         = EXCLUDED.reason,
    last_error     = EXCLUDED.last_error,
    retry_count    = memory_embed_dlq.retry_count + 1,
    retry_after    = now() + LEAST(
        INTERVAL '24 hours',
        INTERVAL '10 minutes' * power(2, LEAST(memory_embed_dlq.retry_count + 1, 20))::int
    ),
    last_failed_at = now()
`, chunkID, projectID, reason, lastError, retryAfter, insertCount, carriedFirst); err != nil {
		return fmt.Errorf("dlq upsert: %w", err)
	}
	return tx.Commit()
}

// DLQPark marks a DLQ row as never-auto-retry (retry_count = -1). For
// permanent failure classes (dimension mismatch, content too large)
// where auto-retry would just burn cycles.
// EmbedClaimReclaimAfter is how long a claimed-but-unacknowledged queue row waits
// before another worker may take it.
//
// Long enough that a slow embedding backend is not treated as a crash — a batch of
// 512 chunks against a contended local model can take minutes — and short enough
// that a genuine restart recovers without operator action. The cost of being wrong
// in the generous direction is one duplicated embed, which is idempotent; the cost
// of being wrong in the tight direction is two workers embedding the same chunk on
// every tick.
const EmbedClaimReclaimAfter = 15 * time.Minute

// AckEmbedQueue removes queue rows whose work is finished — either the embedding was
// stored, or the chunk was handed to the DLQ, which owns retry from that point.
//
// Called only AFTER the outcome is durable. Acking earlier would reproduce the
// at-most-once hazard migration 158 exists to remove.
func (r *Repository) AckEmbedQueue(ctx context.Context, chunkIDs []string) error {
	if len(chunkIDs) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM memory_embed_queue WHERE chunk_id = ANY($1)`, pq.Array(chunkIDs))
	if err != nil {
		return fmt.Errorf("ack embed queue: %w", err)
	}
	return nil
}

func (r *Repository) DLQPark(ctx context.Context, chunkID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE memory_embed_dlq SET retry_count = -1, last_failed_at = now() WHERE chunk_id = $1`,
		chunkID,
	)
	return err
}

// DLQReadyForRetry fetches chunks whose retry_after is past and whose
// retry_count is non-negative (i.e. auto-retryable). Caller replays
// them by re-inserting into memory_embed_queue. Limit caps the batch
// so one slow replay doesn't hold the lock too long.
func (r *Repository) DLQReadyForRetry(ctx context.Context, limit int) ([]DLQEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT chunk_id, project_id, reason, last_error, retry_count, retry_after, first_failed_at, last_failed_at
FROM memory_embed_dlq
WHERE retry_count >= 0 AND retry_after <= now()
ORDER BY retry_after ASC
LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("dlq list ready: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanDLQEntries(rows)
}

// DLQList returns DLQ rows matching the optional projectID, newest
// failure first. Used by `vornikctl memory dlq`.
func (r *Repository) DLQList(ctx context.Context, projectID string, limit int) ([]DLQEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `
SELECT chunk_id, project_id, reason, last_error, retry_count, retry_after, first_failed_at, last_failed_at
FROM memory_embed_dlq
`
	args := []any{}
	if projectID != "" {
		query += " WHERE project_id = $1"
		args = append(args, projectID)
	}
	query += " ORDER BY last_failed_at DESC LIMIT "
	if projectID != "" {
		query += "$2"
		args = append(args, limit)
	} else {
		query += "$1"
		args = append(args, limit)
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("dlq list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanDLQEntries(rows)
}

// DLQReplay moves a DLQ row back into memory_embed_queue and deletes
// it from the DLQ. Used by worker auto-retry (when retry_after lapses
// naturally) and by the operator CLI for manual replay.
func (r *Repository) DLQReplay(ctx context.Context, chunkIDs []string) (int, error) {
	if len(chunkIDs) == 0 {
		return 0, nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("dlq replay begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx,
		`SELECT chunk_id, project_id FROM memory_embed_dlq WHERE chunk_id = ANY($1)`,
		pq.Array(chunkIDs),
	)
	if err != nil {
		return 0, fmt.Errorf("dlq replay select: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type replayRow struct {
		chunkID   string
		projectID string
	}
	replayRows := make([]replayRow, 0, len(chunkIDs))
	found := make(map[string]struct{}, len(chunkIDs))
	for rows.Next() {
		var rr replayRow
		if err := rows.Scan(&rr.chunkID, &rr.projectID); err != nil {
			return 0, fmt.Errorf("dlq replay scan: %w", err)
		}
		replayRows = append(replayRows, rr)
		found[rr.chunkID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("dlq replay rows: %w", err)
	}
	if len(replayRows) == 0 {
		return 0, fmt.Errorf("dlq replay insert: no matching DLQ rows")
	}
	for _, id := range chunkIDs {
		if _, ok := found[id]; !ok {
			return 0, fmt.Errorf("dlq replay insert: chunk_id %s not found in DLQ", id)
		}
	}

	// Re-insert into the embed queue. ON CONFLICT is a no-op because a
	// chunk can only ever be in one place — if it's already queued, the
	// DLQ row is stale and we just drop it.
	placeholders := make([]string, len(replayRows))
	args := make([]any, 0, len(replayRows)*2)
	for i, row := range replayRows {
		placeholders[i] = fmt.Sprintf("($%d, $%d)", 2*i+1, 2*i+2)
		args = append(args, row.chunkID, row.projectID)
	}
	// The DLQ row's retry_count and first_failed_at ride on the queue row,
	// so the chunk's next failure continues its backoff (GitHub #674).
	insertQuery := `INSERT INTO memory_embed_queue (chunk_id, project_id, dlq_retry_count, dlq_first_failed_at)
		SELECT v.chunk_id, v.project_id, d.retry_count, d.first_failed_at
		FROM (VALUES ` + strings.Join(placeholders, ", ") + `) AS v (chunk_id, project_id)
		JOIN memory_embed_dlq d ON d.chunk_id = v.chunk_id
		ON CONFLICT (chunk_id) DO NOTHING`
	if _, err := tx.ExecContext(ctx, insertQuery, args...); err != nil {
		return 0, fmt.Errorf("dlq replay insert: %w", err)
	}

	// Delete from DLQ.
	replayedIDs := make([]string, len(replayRows))
	for i, row := range replayRows {
		replayedIDs[i] = row.chunkID
	}
	deleteQuery := `DELETE FROM memory_embed_dlq WHERE chunk_id = ANY($1)`
	res, err := tx.ExecContext(ctx, deleteQuery, pq.Array(replayedIDs))
	if err != nil {
		return 0, fmt.Errorf("dlq replay delete: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("dlq replay commit: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func scanDLQEntries(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) ([]DLQEntry, error) {
	var out []DLQEntry
	for rows.Next() {
		var e DLQEntry
		if err := rows.Scan(&e.ChunkID, &e.ProjectID, &e.Reason, &e.LastError,
			&e.RetryCount, &e.RetryAfter, &e.FirstFailedAt, &e.LastFailedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ProjectMemoryStats extends MemoryState with embedding coverage.
// Exposed via GET /api/v1/memory/stats for operator introspection and
// consumed by vornikctl memory stats. The extra filtered count lets
// operators see "N chunks still unembedded" at a glance — the value
// QueryState was too narrow to surface.
type ProjectMemoryStats struct {
	ProjectID      string `json:"projectId"`
	ChunksTotal    int64  `json:"chunksTotal"`
	ChunksEmbedded int64  `json:"chunksEmbedded"`
	QueueDepth     int64  `json:"queueDepth"`
}

// Stats returns per-project chunk totals, embedded counts, and queue
// depth in one round-trip. The FILTER aggregate requires Postgres 9.4+
// which vornik has required since inception.
func (r *Repository) Stats(ctx context.Context) ([]ProjectMemoryStats, error) {
	const q = `
SELECT c.project_id,
       COUNT(c.id)                                       AS chunks_total,
       COUNT(c.id) FILTER (WHERE c.embedding IS NOT NULL) AS chunks_embedded,
       COUNT(q.chunk_id)                                 AS queue_depth
FROM project_memory_chunks c
LEFT JOIN memory_embed_queue q ON q.chunk_id = c.id
GROUP BY c.project_id
ORDER BY c.project_id`

	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query memory stats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []ProjectMemoryStats
	for rows.Next() {
		var s ProjectMemoryStats
		if err := rows.Scan(&s.ProjectID, &s.ChunksTotal, &s.ChunksEmbedded, &s.QueueDepth); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// QueryState returns per-project chunk counts and queue depth.
func (r *Repository) QueryState(ctx context.Context) ([]MemoryState, error) {
	const q = `
SELECT c.project_id,
       COUNT(c.id) AS chunks_total,
       COUNT(q.chunk_id) AS queue_depth
FROM project_memory_chunks c
LEFT JOIN memory_embed_queue q ON q.chunk_id = c.id
GROUP BY c.project_id`

	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query memory state: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var states []MemoryState
	for rows.Next() {
		var s MemoryState
		if err := rows.Scan(&s.ProjectID, &s.ChunksTotal, &s.QueueDepth); err != nil {
			return nil, err
		}
		states = append(states, s)
	}
	return states, rows.Err()
}

// scanSearchResults scans rows from either hybrid or keyword search queries.
// Accepts three column shapes for forward/backward compatibility across
// mixed-version deployments:
//   - 6 cols: legacy (no content_class, no liveness)
//   - 7 cols: + content_class
//   - 9 cols: + content_class + is_alive + last_checked_at (2026-05-17)
//
// Older Repository binaries hitting newer SQL (or vice versa) keep
// working without crashing.
func scanSearchResults(rows *sql.Rows) ([]SearchResult, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	// Column tiers (each strictly more-permissive than the one
	// below it; the loop picks the highest that matches):
	//   16 cols → +series_superseded  (migration 190 — recency re-rank §5.3)
	//   15 cols → +event_time        (migration 157 — temporal proximity / bucketing)
	//   14 cols → +trust fields     (confidence/validation_status/created_at/expires_at — P3 routing)
	//   10 cols → +repo_scope        (post-B-6-followup; UI surface)
	//    9 cols → +liveness / class
	//    7 cols → +class only
	//    6 cols → bare legacy result
	withSeries := len(cols) >= 16
	withEventTime := len(cols) >= 15
	withTrust := len(cols) >= 14
	withRepoScope := len(cols) >= 10
	withLiveness := len(cols) >= 9
	withClass := len(cols) >= 7
	var results []SearchResult
	for rows.Next() {
		var sr SearchResult
		switch {
		case withTrust:
			var class sql.NullString
			var alive sql.NullBool
			var checked sql.NullTime
			var scope sql.NullString
			var confidence sql.NullFloat64
			var vstatus sql.NullString
			var createdAt sql.NullTime
			var expiresAt sql.NullTime
			var eventTime sql.NullTime
			var seriesSuperseded sql.NullBool
			// Each new column is appended LAST, so an older tier scans
			// strictly fewer destinations and is untouched by the addition.
			// The event_time column is appended last, so the 15-col tier
			// scans one extra destination and the 14-col tier is untouched.
			// Keeps a newer binary working against an older query shape,
			// which is the whole point of the tiering.
			dest := []any{
				&sr.ChunkID, &sr.ProjectID, &sr.TaskID,
				&sr.SourceName, &sr.Content, &sr.Score, &class,
				&alive, &checked, &scope,
				&confidence, &vstatus, &createdAt, &expiresAt,
			}
			if withEventTime {
				dest = append(dest, &eventTime)
			}
			if withSeries {
				dest = append(dest, &seriesSuperseded)
			}
			if err := rows.Scan(dest...); err != nil {
				return nil, err
			}
			if eventTime.Valid {
				sr.EventTime = eventTime.Time
			}
			if seriesSuperseded.Valid {
				sr.SeriesSuperseded = seriesSuperseded.Bool
			}
			if class.Valid {
				sr.ContentClass = class.String
			}
			if alive.Valid {
				v := alive.Bool
				sr.IsAlive = &v
			}
			if checked.Valid {
				t := checked.Time
				sr.LastCheckedAt = &t
			}
			if scope.Valid {
				sr.RepoScope = scope.String
			}
			if confidence.Valid {
				sr.Confidence = confidence.Float64
			}
			if vstatus.Valid {
				sr.ValidationStatus = vstatus.String
			}
			if createdAt.Valid {
				sr.CreatedAt = createdAt.Time
			}
			if expiresAt.Valid {
				t := expiresAt.Time
				sr.ExpiresAt = &t
			}
		case withRepoScope:
			var class sql.NullString
			var alive sql.NullBool
			var checked sql.NullTime
			var scope sql.NullString
			if err := rows.Scan(
				&sr.ChunkID, &sr.ProjectID, &sr.TaskID,
				&sr.SourceName, &sr.Content, &sr.Score, &class,
				&alive, &checked, &scope,
			); err != nil {
				return nil, err
			}
			if class.Valid {
				sr.ContentClass = class.String
			}
			if alive.Valid {
				v := alive.Bool
				sr.IsAlive = &v
			}
			if checked.Valid {
				t := checked.Time
				sr.LastCheckedAt = &t
			}
			if scope.Valid {
				sr.RepoScope = scope.String
			}
		case withLiveness:
			var class sql.NullString
			var alive sql.NullBool
			var checked sql.NullTime
			if err := rows.Scan(
				&sr.ChunkID, &sr.ProjectID, &sr.TaskID,
				&sr.SourceName, &sr.Content, &sr.Score, &class,
				&alive, &checked,
			); err != nil {
				return nil, err
			}
			if class.Valid {
				sr.ContentClass = class.String
			}
			if alive.Valid {
				v := alive.Bool
				sr.IsAlive = &v
			}
			if checked.Valid {
				t := checked.Time
				sr.LastCheckedAt = &t
			}
		case withClass:
			var class sql.NullString
			if err := rows.Scan(
				&sr.ChunkID, &sr.ProjectID, &sr.TaskID,
				&sr.SourceName, &sr.Content, &sr.Score, &class,
			); err != nil {
				return nil, err
			}
			if class.Valid {
				sr.ContentClass = class.String
			}
		default:
			if err := rows.Scan(
				&sr.ChunkID, &sr.ProjectID, &sr.TaskID,
				&sr.SourceName, &sr.Content, &sr.Score,
			); err != nil {
				return nil, err
			}
		}
		results = append(results, sr)
	}
	return results, rows.Err()
}

// --- GDPR Art 17 erasure support (internal/erasure ChunkStore) -------------
//
// Four narrow queries backing the erasure cascade. They exist here because
// this repository owns project_memory_chunks; the cascade itself lives in
// internal/erasure so the ordering and containment rules are in one place.
//
// Chunks reach an artifact by two independent routes, and BOTH have to be
// covered or erasure is partial:
//
//   - derived_from_extracted_document_id — text chunked out of an extraction
//     (a photo's OCR, a recording's transcript). No foreign key exists on this
//     column, which is why nothing cascades today.
//   - artifact_id — chunks linked straight to the source. The column is
//     ON DELETE SET NULL, so deleting the artifact would otherwise leave the
//     chunk in place and merely null the pointer, destroying the provenance
//     that would let anyone find it afterwards.
//
// see LLD § https://docs.vornik.io §4.4

// CountByExtractedDocument counts chunks derived from one extraction.
func (r *Repository) CountByExtractedDocument(ctx context.Context, extractedDocumentID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM project_memory_chunks WHERE derived_from_extracted_document_id = $1`,
		extractedDocumentID).Scan(&n)
	return n, err
}

// CountByArtifact counts chunks linked directly to one artifact.
func (r *Repository) CountByArtifact(ctx context.Context, artifactID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM project_memory_chunks WHERE artifact_id = $1`,
		artifactID).Scan(&n)
	return n, err
}

// DeleteByExtractedDocument removes chunks derived from one extraction and
// returns how many rows went.
//
// Also evicts each deleted chunk's embedding_cache entry, in the SAME transaction
// (slice 5c §4.4) — identical to DeleteByArtifact below, and for the same reason.
// This is the erasure cascade's FIRST call (internal/erasure: once per extracted
// document, before the artifact's directly-linked chunks), so it is the majority
// path for anything that arrived through document or video extraction. Until this
// evicted, erasing a document removed every derived chunk and left every derived
// vector, keyed by the hash of the text we were asked to erase — while reporting the
// erasure complete. Nothing else removes those rows: the retention sweeper prunes by
// last_hit_at age and only when retention.embedding_cache_days is set, which is
// cold-entry pruning rather than compliance with an erasure request.
//
// The cache is keyed (content_hash, model) with no project column, and
// project_memory_chunks is UNIQUE on (project_id, content_hash) — so a shared hash
// means an identical chunk in ANOTHER project, whose cache entry this evicts. That is
// deliberate and cheap: one re-embed on the next miss, against retaining a vector
// derived from erased content. The other project's chunk itself is untouched.
func (r *Repository) DeleteByExtractedDocument(ctx context.Context, extractedDocumentID string) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin extracted-document chunk delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Collect the cache keys BEFORE the delete — afterwards there is nothing left to
	// compute them from. source_name + content are needed, not just content_hash:
	// the cache is keyed by the hash of the CONTEXTUALISED embed input, so evicting
	// by content_hash alone deletes nothing (see EmbedInputHash).
	hashes, err := chunkCacheKeys(ctx, tx,
		`SELECT embed_input_hash, source_name, content, content_hash FROM project_memory_chunks
		  WHERE derived_from_extracted_document_id = $1`, extractedDocumentID)
	if err != nil {
		return 0, fmt.Errorf("read chunk cache keys for extracted document %s: %w", extractedDocumentID, err)
	}

	res, err := tx.ExecContext(ctx,
		`DELETE FROM project_memory_chunks WHERE derived_from_extracted_document_id = $1`,
		extractedDocumentID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}

	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM embedding_cache WHERE content_hash = $1`, h); err != nil {
			return 0, fmt.Errorf("evict embedding cache for extracted document %s: %w", extractedDocumentID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit extracted-document chunk delete: %w", err)
	}
	return int(n), nil
}

// ChunkIDsByArtifact returns the ids of every chunk stored for one
// artifact within a project, ordered by chunk_index so a multi-chunk
// deposit reads back in a stable order. Empty result is not an error —
// a deposit gated out (dedup, secret-dump) leaves no chunks. See the
// Indexer wrapper for why the ids are needed.
func (r *Repository) ChunkIDsByArtifact(ctx context.Context, projectID, artifactID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id FROM project_memory_chunks
		  WHERE project_id = $1 AND artifact_id = $2
		  ORDER BY chunk_index`, projectID, artifactID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// cacheKeyQuerier is the read half of a transaction. Widened from *sql.Tx on
// 2026-09-07 so the project wipe — which runs in persistence's transaction, not
// one this package opened — can use the same seam rather than a fifth copy of
// the key derivation.
type cacheKeyQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// chunkCacheKeys runs a query selecting (source_name, content, content_hash) over the
// chunks about to be deleted and returns every embedding_cache key that could hold a
// vector derived from them, de-duplicated.
//
// It returns BOTH the embed-input hash (what the cache is actually keyed on — see
// EmbedInputHash) and the raw content_hash. The raw hash is included deliberately
// rather than defensively: the two coincide whenever the contextualisation prefix is
// empty (no source name and no heading), and any row written before the prefix existed
// is keyed that way too. Evicting a hash that isn't present is free.
//
// Shared by every chunk-delete path so the key is derived in ONE place. The 2026-08-04
// review of the §4.4 retro-fit asked for the guarantee to be asserted at the seam
// rather than re-implemented per call site; this is that seam, and it exists because
// per-site duplication is exactly how the WRONG key ended up in all four of them.
func chunkCacheKeys(ctx context.Context, tx cacheKeyQuerier, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]bool{}
	var out []string
	add := func(h string) {
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		out = append(out, h)
	}
	for rows.Next() {
		var embedInputHash sql.NullString
		var sourceName, content, contentHash string
		if err := rows.Scan(&embedInputHash, &sourceName, &content, &contentHash); err != nil {
			return nil, err
		}
		// The RECORDED key first (migration 150): it is what the embed actually
		// cached under, so it stays correct across a change to buildEmbedContext.
		// NULL means the row was embedded before the column existed.
		add(embedInputHash.String)
		// The recomputed key, for those pre-migration rows — correct for them
		// precisely because they were cached under today's format.
		add(EmbedInputHash(sourceName, content))
		add(contentHash)
	}
	return out, rows.Err()
}

// DeleteByArtifact removes chunks linked directly to one artifact and returns
// how many rows went.
//
// Also evicts each deleted chunk's embedding_cache entry, in the SAME transaction
// (slice 5c §4.4). Without this the cascade removed the chunk and left the vector
// derived from its text, keyed by that text's hash — and nothing else removes it: the
// retention sweeper prunes by last_hit_at age and only when
// retention.embedding_cache_days is set, which is cold-entry pruning rather than
// compliance with an erasure request.
//
// The cache is keyed (content_hash, model) with no project column, so this can evict
// an entry an identical chunk elsewhere would have hit. Deliberate and cheap — one
// re-embed on the next miss, against retaining data derived from erased content.
func (r *Repository) DeleteByArtifact(ctx context.Context, artifactID string) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin artifact chunk delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Collect the cache keys BEFORE the delete. See DeleteByExtractedDocument: the
	// key is the CONTEXTUALISED embed input's hash, not content_hash.
	hashes, err := chunkCacheKeys(ctx, tx,
		`SELECT embed_input_hash, source_name, content, content_hash FROM project_memory_chunks WHERE artifact_id = $1`,
		artifactID)
	if err != nil {
		return 0, fmt.Errorf("read chunk cache keys for artifact %s: %w", artifactID, err)
	}

	res, err := tx.ExecContext(ctx,
		`DELETE FROM project_memory_chunks WHERE artifact_id = $1`, artifactID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}

	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM embedding_cache WHERE content_hash = $1`, h); err != nil {
			return 0, fmt.Errorf("evict embedding cache for artifact %s: %w", artifactID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit artifact chunk delete: %w", err)
	}
	return int(n), nil
}

// finishSearch scans a search result set and applies the recency re-rank
// (2026-09-16-retrieval-recency-design.md §5.5): rescore by freshness and
// series supersession, re-sort, then cut to the caller's limit.
//
// ONE path for every search return, including the keyword-only fallbacks. Those
// return a narrower column shape, so they carry no series flag and no
// timestamps — the re-rank is a no-op on them by construction rather than by a
// special case, which is what keeps a degraded search from silently ranking by
// a different rule than a healthy one.
//
// The cut happens HERE, after the re-sort, not in the SQL. That is the whole
// reason the query over-fetches: a LIMIT applied before the new factors exist
// would choose the result set without them, leaving the re-rank able only to
// shuffle what was already picked.
func (r *Repository) finishSearch(rows *sql.Rows, projectID string, limit int) ([]SearchResult, error) {
	out, err := scanSearchResults(rows)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return out, nil
	}
	before := out
	after := applyRecency(out, r.recency, time.Now().UTC(), limit)
	r.observeRecency(projectID, before, after, limit)
	return after, nil
}

// finishFused is finishSearch for a hybrid statement: it also records that the
// scores are reciprocal-rank-fusion ones, a scale the keyword statements do not
// share.
func (r *Repository) finishFused(ctx context.Context, rows *sql.Rows, projectID string, limit int) ([]SearchResult, error) {
	if obs := RetrievalObservationFromContext(ctx); obs != nil {
		obs.Fused = true
	}
	return r.finishSearch(rows, projectID, limit)
}

// observeRecency emits the §5.7 signals. Best-effort and silent on failure: the
// search already succeeded, and an analytics channel must never be able to fail
// a query it only describes.
//
// Nothing is emitted when the feature is disabled — an absent row and a row of
// zeros mean different things, and collapsing them would lose exactly the
// distinction §5.7 was added to make ("enabled but inert" vs "off").
func (r *Repository) observeRecency(projectID string, before, after []SearchResult, limit int) {
	if r == nil || r.metrics == nil || !r.recency.applyDefaults().Enabled {
		return
	}
	reordered, topShift := countReordered(before, after)
	if reordered > 0 {
		r.metrics.RecencyReorderedTotal.WithLabelValues(projectID).Inc()
	}
	if r.fetchRows(limit) < limit*r.recency.applyDefaults().OverFetchFactor {
		r.metrics.RecencyPoolClippedTotal.WithLabelValues(projectID).Inc()
	}
	for i := range before {
		if before[i].SeriesSuperseded {
			r.metrics.RecencyDemotedTotal.WithLabelValues(projectID, "series").Inc()
		}
	}
	r.writeRecencyTrace(projectID, reordered, topShift, limit)
}

// writeRecencyTrace persists the §5.7 stage row. Best-effort and never fatal:
// the search already returned, and an analytics channel must not be able to
// fail the query it only describes — the same contract the trust_verdict trace
// keeps.
func (r *Repository) writeRecencyTrace(projectID string, reordered, topShift, limit int) {
	if r.traceSink == nil {
		return
	}
	clipped := r.fetchRows(limit) < limit*r.recency.applyDefaults().OverFetchFactor
	blob, err := json.Marshal(recencyTraceParams(r.recency, r.fetchRows(limit), reordered, topShift, clipped))
	if err != nil {
		return
	}
	// Detached: the caller's context may already be cancelled by the time a
	// result set is drained, and losing a trace must not be worth a log line
	// on every cancelled search.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if werr := r.traceSink.RecordStage(ctx, &persistence.MemorySearchStage{
		ProjectID:  projectID,
		Stage:      "recency_rerank",
		Parameters: blob,
	}); werr != nil {
		r.logger.Debug().Err(werr).Msg("memory: recency_rerank trace write failed (search itself succeeded)")
	}
}
