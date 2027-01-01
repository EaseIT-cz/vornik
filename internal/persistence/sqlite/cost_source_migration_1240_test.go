package sqlite_test

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1240: an existing SQLite install gains the cost columns, and its old
// rows are not given a source they never recorded.
func TestCostSource1240_UpgradesExistingTable(t *testing.T) {
	db := sqlitetest.Connect(t, ":memory:")
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := sqlite.NewTaskLLMUsageRepository(db.DB)
	if err := repo.Record(ctx, &persistence.TaskLLMUsage{ID: "old", ProjectID: "p", Role: "r", Model: "m", CostUSD: 1}); err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"computed_cost_usd", "provider_cost_usd", "cost_source"} {
		if _, err := db.ExecContext(ctx, `ALTER TABLE task_llm_usage DROP COLUMN `+col); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	p := "p"
	rows, err := repo.List(ctx, persistence.TaskLLMUsageFilter{ProjectID: &p})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	if r := rows[0]; r.CostUSD != 1 || r.CostSource != "" || r.ComputedCostUSD != nil || r.ProviderCostUSD != nil {
		t.Errorf("old row = %+v", r)
	}
}
