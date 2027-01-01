package persistence

import "context"

// ObservedSources holds the outside text a task has read, stored while its
// step still runs (GitHub #1289; taint-lineage design 17.3). Of the
// gates, only the one on a write inside a step reads it: the change-request
// gate must not. SubtaskSources reads it for tasks below the parent (#1311).
type ObservedSources struct{ db DBTX }

// NewObservedSources works on both drivers.
func NewObservedSources(db DBTX) *ObservedSources { return &ObservedSources{db: db} }

// Add stores one source set. A set the task already has is not an error.
func (r *ObservedSources) Add(ctx context.Context, taskID, hash string, sources []byte) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO task_observed_sources (task_id, source_hash, sources)
		VALUES ($1, $2, $3) ON CONFLICT (task_id, source_hash) DO NOTHING`, taskID, hash, string(sources))
	return err
}

// ForTask returns each stored source set of the task.
func (r *ObservedSources) ForTask(ctx context.Context, taskID string) ([][]byte, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT sources FROM task_observed_sources WHERE task_id = $1 ORDER BY source_hash`, taskID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out [][]byte
	for rows.Next() {
		var s []byte
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
