//go:build integration

package postgres

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
)

func TestIntegrationInstinctReplayRepository_Contract_1069(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	clear := func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM instinct_replays WHERE project_id IN ('p-1069', 'p-other')`)
		_, _ = db.ExecContext(ctx, `DELETE FROM executions WHERE id = 'e-1069'`)
		_, _ = db.ExecContext(ctx, `DELETE FROM tasks WHERE id = 't-1069'`)
	}
	clear()
	t.Cleanup(clear)
	repotest.RunInstinctReplaySuite(t, NewInstinctReplayRepository(db), NewTaskRepository(db), NewExecutionRepository(db))
}
