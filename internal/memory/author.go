package memory

import (
	"context"
	"fmt"

	"github.com/lib/pq"
)

// ChunkAuthorLabels returns the author label of each chunk that has one
// (migration 271), keyed by chunk id. Chunks with no author are absent from
// the map. A lookup error is returned; callers that decorate search hits
// treat it as "no labels" rather than failing the search.
func (r *Repository) ChunkAuthorLabels(ctx context.Context, projectID string, chunkIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if r == nil || r.db == nil || len(chunkIDs) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, author_label
		  FROM project_memory_chunks
		 WHERE project_id = $1 AND id = ANY($2::text[]) AND author_label IS NOT NULL AND author_label <> ''`,
		projectID, pq.Array(chunkIDs))
	if err != nil {
		return nil, fmt.Errorf("chunk author labels: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, err
		}
		out[id] = label
	}
	return out, rows.Err()
}

// AuthorCount is one row of the author inventory.
type AuthorCount struct {
	Author string // empty string for unattributed chunks (author_label NULL)
	Chunks int
}

// ListAuthors returns the live chunk count per author label for a project,
// most chunks first. Unattributed chunks collapse into one row with Author="".
func (r *Repository) ListAuthors(ctx context.Context, projectID string) ([]AuthorCount, error) {
	if r == nil || r.db == nil || projectID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(author_label, '') AS author, COUNT(*) AS n
		  FROM project_memory_chunks
		 WHERE project_id = $1 AND `+liveValidationPredicate+`
		 GROUP BY 1
		 ORDER BY n DESC, author`, projectID)
	if err != nil {
		return nil, fmt.Errorf("memory: list authors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuthorCount
	for rows.Next() {
		var a AuthorCount
		if err := rows.Scan(&a.Author, &a.Chunks); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
