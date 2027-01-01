//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

func TestIntegrationRunTables_1450(t *testing.T) {
	repotest.RunRunTables1450Suite(t, newIntegrationDB(t).DB, func(at time.Time) any { return at }, true)
}

func TestIntegrationRunKeyedTablesDecided_1450(t *testing.T) {
	repotest.CheckRunKeyedTables(t, newIntegrationDB(t).DB, true)
}

// What an erasure reports of runs that are gone, until a sweep has run.
func TestIntegrationErasureCountsRowsOfGoneRuns_1450(t *testing.T) {
	db := newIntegrationDB(t).DB
	ctx := context.Background()
	store := subjectstore.New(db, SubjectStoreDialect())
	count := func() map[string]int {
		n, err := store.RunRowsLeft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	if _, err := db.ExecContext(ctx, `INSERT INTO execution_live_events (execution_id, seq, kind, payload)
		VALUES ('gone-1450', 1, 'tool_call', '{"args":"words"}')`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM execution_live_events WHERE execution_id = 'gone-1450'`)
	}()
	after := count()
	if len(after) != 3 || after["execution_live_events"] != before["execution_live_events"]+1 {
		t.Errorf("before %v, after %v; want one more event row and three tables counted", before, after)
	}
}
