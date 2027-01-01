//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Production, 2026-12-26: a mission's spend and the 7-day quality refresh each
// read the whole usage ledger. Each reads now only what its rows need. The
// counters are the server's own, for this transaction.
func TestIntegrationUsageReadsAreBounded(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(persistence.DBTX) error{
		"mission": func(x persistence.DBTX) error {
			rows, err := NewMissionRepository(x).Usage(ctx, "bounded-mission")
			if err == nil && (len(rows) != 1 || rows[0].BilledUSD != 2) {
				t.Errorf("usage %+v, want 2 USD", rows)
			}
			return err
		},
		"roles": func(x persistence.DBTX) error {
			got, err := NewQualityRepository(x).RoleQualityAggregates(ctx, time.Now().Add(time.Hour))
			if err == nil && (len(got) != 1 || got[0].PromptTokens != 1) {
				t.Errorf("roles %+v, want one with 1 token", got)
			}
			return err
		},
		"tasks": func(x persistence.DBTX) error {
			_, err := NewQualityRepository(x).TaskQualityAggregates(ctx, time.Now().Add(time.Hour))
			return err
		},
		"percentiles": func(x persistence.DBTX) error {
			got, err := NewQualityRepository(x).RolePercentiles(ctx, time.Now().Add(time.Hour), []string{"p"}, []string{"s"})
			if err == nil && (len(got) != 1 || got[0].P95 != 1) {
				t.Errorf("percentiles %+v, want one of 1 token", got)
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			for _, q := range []string{
				// A small table is cheapest read whole; the ledger is not small.
				`SET LOCAL enable_seqscan = off`,
				`INSERT INTO task_llm_usage (id, project_id, session_id, execution_id, step_id, role, model, prompt_tokens, completion_tokens, cost_usd, source)
				 SELECT 'bounded-' || i, 'p', CASE WHEN i <= 2 THEN 'bounded-mission' END, 'bounded-x' || i, 's', 'r', 'm', 1, 1, 1, 'workflow_step'
				 FROM generate_series(1, 500) i`,
				// The one step in the window of the quality queries.
				`INSERT INTO execution_step_outcomes (id, project_id, task_id, execution_id, step_id, role, outcome, recorded_at)
				 VALUES ('bounded', 'p', 'bounded-t', 'bounded-x1', 's', 'r', 'ok', NOW() + INTERVAL '2 hours')`,
				// Without these the plan depended on when autovacuum last looked,
				// and one run in three read the whole ledger (2026-12-26).
				`ANALYZE task_llm_usage`,
				`ANALYZE execution_step_outcomes`,
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			count := func() (n int64) {
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(seq_tup_read, 0) + COALESCE(idx_tup_fetch, 0)
					FROM pg_stat_xact_user_tables WHERE relname = 'task_llm_usage'`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := count()
			if err := read(tx); err != nil {
				t.Fatal(err)
			}
			if n := count() - before; n > 20 {
				t.Errorf("read %d ledger rows, want the 2 that match at most a few times", n)
			}
		})
	}
}
