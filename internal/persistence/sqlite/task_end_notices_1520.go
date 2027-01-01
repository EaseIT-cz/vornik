package sqlite

import (
	"context"
	"fmt"

	"vornik.io/vornik/internal/persistence"
)

// applyTaskEndNotices is Postgres migration 303 on an existing database: the
// table and its one-time content in one transaction, before schemaSQL would
// create it empty (GitHub #1520).
func (d *DB) applyTaskEndNotices(ctx context.Context) error {
	tasks, err := d.tableExists(ctx, "tasks")
	if err != nil || !tasks {
		return err
	}
	have, err := d.tableExists(ctx, "task_end_notices")
	if err != nil || have {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: task end notices: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS task_end_notices (
    task_id  TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    told_end TEXT NOT NULL
)`,
		persistence.TaskEndNoticesBackfill + ` ON CONFLICT (task_id) DO NOTHING`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sqlite: task end notices: %w", err)
		}
	}
	return tx.Commit()
}
