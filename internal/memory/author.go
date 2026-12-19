package memory

import (
	"context"
	"fmt"

	"github.com/lib/pq"
)

// ChunkAuthor is who wrote a chunk (migration 282; memory design, amendment
// 2026-12-17, #1081). The chunk stores only the key id; Name is the key's
// current name, resolved on read from api_keys on id and the chunk's project,
// so it is empty when the key is gone or belongs to another project.
// Requested is true when an agent wrote the chunk for a task the key
// created: the key requested it, it did not write it.
type ChunkAuthor struct {
	KeyID     string
	Name      string
	Requested bool
}

// authorNameSQL resolves the current name of a project_memory_chunks row's
// author key, matching the key's project to the chunk's. It reads the outer
// row's author_key_id and project_id, so it works in any query on that table.
const authorNameSQL = `COALESCE((SELECT k.name FROM api_keys k
     WHERE k.id = project_memory_chunks.author_key_id
       AND k.project_id = project_memory_chunks.project_id), '')`

// ChunkAuthors returns the author of each chunk that has one, keyed by chunk
// id. Chunks with no author are absent from the map. A lookup error is
// returned; callers that decorate search hits treat it as "no authors".
func (r *Repository) ChunkAuthors(ctx context.Context, projectID string, chunkIDs []string) (map[string]ChunkAuthor, error) {
	out := map[string]ChunkAuthor{}
	if r == nil || r.db == nil || len(chunkIDs) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, author_key_id, `+authorNameSQL+`, task_id IS NOT NULL
		  FROM project_memory_chunks
		 WHERE project_id = $1 AND id = ANY($2::text[]) AND author_key_id IS NOT NULL`,
		projectID, pq.Array(chunkIDs))
	if err != nil {
		return nil, fmt.Errorf("chunk authors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var a ChunkAuthor
		if err := rows.Scan(&id, &a.KeyID, &a.Name, &a.Requested); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}

// AuthorCount is one row of the author inventory.
type AuthorCount struct {
	AuthorID string // empty for unattributed chunks
	Author   string // the key's current name; empty when unknown
	Chunks   int
}

// ListAuthors returns the live chunk count per author key for a project,
// most chunks first. Unattributed chunks collapse into one row with an empty
// AuthorID.
func (r *Repository) ListAuthors(ctx context.Context, projectID string) ([]AuthorCount, error) {
	if r == nil || r.db == nil || projectID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(author_key_id, '') AS author_id, `+authorNameSQL+` AS author, COUNT(*) AS n
		  FROM project_memory_chunks
		 WHERE project_id = $1 AND `+liveValidationPredicate+`
		 GROUP BY 1, 2
		 ORDER BY n DESC, author_id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("memory: list authors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuthorCount
	for rows.Next() {
		var a AuthorCount
		if err := rows.Scan(&a.AuthorID, &a.Author, &a.Chunks); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
