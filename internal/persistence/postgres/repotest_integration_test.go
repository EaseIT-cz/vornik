//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/scheduler"
	"vornik.io/vornik/internal/secrets"
)

// Postgres-side wiring of the backend-agnostic repository contract
// suite from internal/persistence/repotest. Each test connects to
// the integration test database, applies migrations, builds the
// real Postgres repo, and delegates to the same suite the SQLite
// tests run. A failure here that doesn't reproduce on SQLite (or
// vice versa) is a protocol divergence — fix the diverging backend,
// not the suite.
//
// Run with:
//   make test-int
// or:
//   go test -tags=integration ./internal/persistence/postgres/...

// TestMain purges the proj-*/other-* test fixtures the shared
// repotest suites seed via uniqueID("proj") and uniqueID("other").
// Without this hook the contract tests accumulated ~1500 rows per
// run in the shared vornik_test database (operator-noticed
// 2026-05-17: $1100 in fake task_llm_usage cost and growing).
// The DELETE pattern is intentionally LIKE-prefixed to those two
// namespaces — real project IDs (assistant, snake, family,
// ibkr-trader, ...) don't overlap.
func TestMain(m *testing.M) {
	// Bootstrap the dedicated integration database before any test
	// opens a connection. Without this every test would have to
	// special-case "database does not exist" on first run.
	if err := ensureIntegrationDB(); err != nil {
		fmt.Fprintf(os.Stderr, "integration db bootstrap failed: %v\n", err)
		// FAIL THE RUN. Falling through used to leave every test to Skip on
		// its own connect failure, which Go reports as PASS with exit 0 — the
		// gate for persistence changes announcing success having verified
		// nothing. The old comment here claimed falling through avoided
		// "masking a misconfigured CI image"; it did the opposite.
		if fatal, msg := integrationUnavailableIsFatal(os.Getenv(integrationOptOutEnv)); fatal {
			fmt.Fprintln(os.Stderr, msg)
			os.Exit(1)
		}
	}
	code := m.Run()
	if err := purgeRepotestLeftovers(); err != nil {
		// Cleanup failure shouldn't mask test failures, but should
		// surface so the operator knows the DB is accumulating
		// fixtures again.
		fmt.Fprintf(os.Stderr, "repotest cleanup failed: %v\n", err)
	}
	os.Exit(code)
}

// purgeRepotestLeftovers runs the FK-safe DELETE plan inside one
// transaction so a mid-flight failure leaves no partial state. The
// ordering matches /tmp/cleanup-test-leftovers.sql (kept in shell
// history; this is the canonical version going forward).
//
// 2026-05-28 follow-up: the original sweep only matched
// uniqueID-prefixed namespaces (`proj-%`, `other-%`), but repotest.go
// also hardcodes the short literals "p", "p1", "p2", "proj-1" in
// ~30 call sites. Those leak into the shared DB whenever a developer
// runs the suite against POSTGRES_DB=vornik_test instead of the
// dedicated vornik_integration_test. The sweep now also matches
// those literals and includes `extracted_documents` +
// `memory_ingest_audit` — both project-scoped, both missed by the
// original list.

// repotestLeftoverPredicate is the SQL WHERE-fragment that selects
// rows owned by integration-test fixtures. Two shapes:
//
//   - LIKE 'proj-%' / 'other-%' — the uniqueID-stamped namespaces
//     produced by repotest.uniqueID().
//   - IN ('p','p1','p2','proj-1','proj-2') — short literals
//     hardcoded by repotest.go call sites that predate uniqueID().
//
// Real project IDs (assistant, snake, family, ibkr-trader,
// companion-example, troubleshooter, headmatch, n8n-agents, vornik,
// vornik-autocoder) and the `_external` attribution bucket are
// multi-character and never overlap either shape.
//
// Exposed at package scope so TestPurgeRepotestLeftovers_Literals
// can pin the literal list — see repotest_integration_sweep_test.go.
const repotestLeftoverPredicate = "(project_id LIKE 'proj-%' OR project_id LIKE 'other-%' OR project_id IN ('p','p1','p2','proj-1','proj-2'))"

func purgeRepotestLeftovers() error {
	cfg := Config{
		Host:            getEnvOrDefault("POSTGRES_HOST", "localhost"),
		Port:            integrationPort(),
		Database:        getEnvOrDefault("POSTGRES_DB", integrationDBName),
		User:            getEnvOrDefault("POSTGRES_USER", "vornik"),
		Password:        getEnvOrDefault("POSTGRES_PASSWORD", "vornik"),
		SSLMode:         "disable",
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: 1 * time.Minute,
		ConnectTimeout:  5 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := Connect(ctx, cfg)
	if err != nil {
		// No DB available — tests skipped, nothing to clean.
		return nil
	}
	defer func() { _ = db.Close() }()

	tx, err := db.DB.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// FK-safe order: leaves → children → parents. Each statement
	// targets both the uniqueID-prefixed namespaces (proj-*, other-*)
	// AND the short literal IDs ("p", "p1", "p2", "proj-1") that
	// ~30 repotest.go call sites pass straight through to Create().
	// `_external` is the real attribution-fallback bucket — DO NOT
	// match it. Real project IDs (assistant, snake, family, ibkr-trader,
	// companion-example, …) are multi-character and don't start with
	// `proj-` or `other-`, so the IN-list keeps a tight blast radius.
	const cond = repotestLeftoverPredicate
	statements := []string{
		// Coverage-gap sweep (2026-06-18): leaves seeded by the new
		// contract suites. uniqueID() stamps test rows with the
		// prefixes matched below ('task-', 'op-', 'bot-', 'kind-',
		// 'proj-'); real IDs use 'task_' (underscore), emails, or
		// multi-char project names, so the blast radius stays tight.
		// These reference tasks via FK, so they precede the tasks
		// delete further down.
		"DELETE FROM a2a_push_configs WHERE task_id LIKE 'task-%'",
		"DELETE FROM budget_reservations WHERE " + cond,
		"DELETE FROM cross_project_calls WHERE caller_project LIKE 'proj-%' OR callee_project LIKE 'proj-%' OR caller_task_id LIKE 'task-%'",
		"DELETE FROM dispatcher_reminders WHERE operator_id LIKE 'op-%'",
		"DELETE FROM project_wizard_sessions WHERE operator_id LIKE 'op-%'",
		"DELETE FROM channel_sessions WHERE kind LIKE 'kind-%'",
		"DELETE FROM telegram_poller_state WHERE bot_id LIKE 'bot-%'",
		"DELETE FROM profile_use_audit WHERE operator_id LIKE 'op-%'",
		// Round-3: KG + memory + ingest leaves
		"DELETE FROM project_ingest_queue WHERE " + cond,
		"DELETE FROM project_memory_quarantine WHERE " + cond,
		"DELETE FROM memory_retrieval_audit WHERE " + cond,
		"DELETE FROM memory_ingest_audit WHERE " + cond,
		"DELETE FROM knowledge_edges WHERE " + cond,
		"DELETE FROM knowledge_entities WHERE " + cond,
		"DELETE FROM corpus_rollbacks WHERE " + cond,
		"DELETE FROM corpus_epochs_active WHERE " + cond,
		"DELETE FROM corpus_epochs WHERE " + cond,
		"DELETE FROM project_memory_chunks WHERE " + cond,
		// Archived skill bodies are keyed by skill_id, not project_id, so the
		// project-prefix condition can't reach them — delete by their parent's
		// project instead. Without this, Upsert_archives_prior_body counts
		// archives left behind by the PREVIOUS run and fails on the second
		// invocation while passing on the first.
		"DELETE FROM project_skill_versions WHERE skill_id IN (SELECT id FROM project_skills WHERE " + cond + ")",
		"DELETE FROM project_skills WHERE " + cond,
		// repotest seeds execution_injected_skills with 'exec-' (hyphen)
		// fixtures; production execution IDs are 'exec_' (underscore), so
		// this prefix can't match real rows.
		"DELETE FROM execution_injected_skills WHERE execution_id LIKE 'exec-%'",
		// Round-2: trading children before orders
		"DELETE FROM trading_fills WHERE " + cond,
		"DELETE FROM trading_safety_events WHERE " + cond,
		"DELETE FROM trading_positions_snapshots WHERE " + cond,
		"DELETE FROM trading_orders WHERE " + cond,
		// Round-1: per-task verdict / scratchpad / message children
		"DELETE FROM task_judge_verdicts WHERE " + cond,
		"DELETE FROM task_post_mortems WHERE " + cond,
		"DELETE FROM intent_verdicts WHERE " + cond,
		"DELETE FROM autonomy_evaluations WHERE " + cond,
		"DELETE FROM telegram_task_threads WHERE task_id IN (SELECT id FROM tasks WHERE " + cond + ")",
		"DELETE FROM task_scratchpad WHERE task_id IN (SELECT id FROM tasks WHERE " + cond + ")",
		"DELETE FROM task_messages WHERE task_id IN (SELECT id FROM tasks WHERE " + cond + ")",
		// Execution children, executions, audit, artifacts, tasks
		"DELETE FROM execution_step_outcomes WHERE " + cond,
		"DELETE FROM executions WHERE " + cond,
		"DELETE FROM task_llm_usage WHERE " + cond,
		"DELETE FROM tool_audit_log WHERE " + cond,
		"DELETE FROM webhook_events WHERE " + cond,
		"DELETE FROM chat_audit_log WHERE " + cond,
		"DELETE FROM api_keys WHERE " + cond,
		"DELETE FROM extracted_documents WHERE " + cond,
		"DELETE FROM project_gists WHERE " + cond,
		"DELETE FROM artifacts WHERE " + cond,
		"DELETE FROM tasks WHERE " + cond,
		// Identity-core (migration 90). These tables have NO
		// project_id column, so the project-id predicate above can't
		// reach them — the RunIdentityRepositorySuite fixtures stamp
		// uniqueID prefixes on the id/name columns instead. FK-safe
		// order: ON DELETE CASCADE from users/groups would handle the
		// children, but we delete leaves-first explicitly so a
		// partial table set (bootstrap-from-001) still cleans cleanly.
		// link_codes is not seeded by the suite today but is listed
		// for completeness (Phase 4).
		"DELETE FROM link_codes WHERE user_id LIKE 'user-%'",
		"DELETE FROM user_identities WHERE id LIKE 'uident-%' OR user_id LIKE 'user-%'",
		"DELETE FROM group_members WHERE group_id LIKE 'grp-%' OR user_id LIKE 'user-%'",
		"DELETE FROM group_projects WHERE group_id LIKE 'grp-%'",
		"DELETE FROM groups WHERE id LIKE 'grp-%' OR name LIKE 'grpname-%'",
		"DELETE FROM users WHERE id LIKE 'user-%'",
	}
	for _, stmt := range statements {
		// Skip DELETEs against tables that don't exist in this DB —
		// the integration DB bootstraps from 001_initial.sql and not
		// every later-migration table is present when purge runs
		// after a partial test selection. to_regclass returns NULL
		// for absent tables; we extract the target name from the
		// DELETE prefix and probe before issuing the statement.
		const prefix = "DELETE FROM "
		if rest := strings.TrimPrefix(stmt, prefix); rest != stmt {
			table := rest
			if sp := strings.IndexByte(table, ' '); sp > 0 {
				table = table[:sp]
			}
			var present sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1)::text`, table).Scan(&present); err != nil {
				return fmt.Errorf("probe %s: %w", table, err)
			}
			if !present.Valid {
				continue
			}
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec %q: %w", stmt, err)
		}
	}
	return tx.Commit()
}

// resetSuiteTables clears tables whose shared repotest suite seeds FIXED
// literal ids, so the contract test is repeatable against a PERSISTENT
// database.
//
// Why this is needed at all: the repotest suites are shared with SQLite, where
// every test gets a fresh in-memory database and hardcoded fixture ids like
// "pr-1" / "lf-a" can never collide. Postgres runs against a durable DB, so
// the SECOND consecutive run of the lane failed with "duplicate key" — the
// purge in TestMain is scoped to project namespaces (proj-%, other-%) and
// never matched these non-project ids.
//
// Truncating before the suite rather than after is deliberate: an after-only
// sweep leaves residue whenever a run is killed or crashes mid-flight, which
// is exactly the state that then breaks the NEXT run.
//
// SAFETY: this refuses to run unless the connection really is on the
// dedicated integration database. POSTGRES_DB can be pointed at the daemon's
// live database, and truncating control_plane_proposals there would destroy
// real operator data — so the guard asks the server for current_database()
// rather than trusting the env var that got us here.
func resetSuiteTables(t *testing.T, db *DB, tables ...string) {
	t.Helper()
	var current string
	if err := db.DB.QueryRow(`SELECT current_database()`).Scan(&current); err != nil {
		t.Fatalf("resetSuiteTables: cannot determine current database: %v", err)
	}
	if current != integrationDBName {
		t.Fatalf("resetSuiteTables: refusing to truncate %v on database %q — "+
			"only the dedicated %q may be reset (unset POSTGRES_DB or point it at %q)",
			tables, current, integrationDBName, integrationDBName)
	}
	// One statement for every table: Postgres refuses to TRUNCATE a table
	// another table references by foreign key unless both are named in the
	// same TRUNCATE, and the identity-core tables reference users/groups.
	if _, err := db.DB.Exec("TRUNCATE TABLE " + strings.Join(tables, ", ")); err != nil {
		t.Fatalf("resetSuiteTables: truncate %v: %v", tables, err)
	}
}

// identityTables are the seven identity-core tables (migrations 90 + 91) in
// one TRUNCATE so the FK graph (everything → users, memberships → groups)
// clears together.
var identityTables = []string{"ui_sessions", "link_codes", "user_identities", "group_members", "group_projects", "groups", "users"}

// integrationConfig is the integration database's connection config.
func integrationConfig() Config {
	return Config{
		Host:            getEnvOrDefault("POSTGRES_HOST", "localhost"),
		Port:            integrationPort(),
		Database:        getEnvOrDefault("POSTGRES_DB", integrationDBName),
		User:            getEnvOrDefault("POSTGRES_USER", "vornik"),
		Password:        getEnvOrDefault("POSTGRES_PASSWORD", "vornik"),
		SSLMode:         "disable",
		MaxOpenConns:    5,
		MaxIdleConns:    2,
		ConnMaxLifetime: 5 * time.Minute,
		ConnMaxIdleTime: 2 * time.Minute,
		ConnectTimeout:  10 * time.Second,
	}
}

func newIntegrationDB(t *testing.T) *DB {
	t.Helper()
	cfg := integrationConfig()
	ctx := context.Background()
	db, err := Connect(ctx, cfg)
	if err != nil {
		// Fatal, not Skip: a skipped integration test is indistinguishable
		// from a passing one in the exit code, and this lane exists to be
		// believed. The opt-out is for hosts that deliberately run without a
		// database and are willing to say so.
		if fatal, msg := integrationUnavailableIsFatal(os.Getenv(integrationOptOutEnv)); fatal {
			t.Fatalf("postgres unavailable for integration tests: %v\n%s", err, msg)
		}
		t.Skipf("postgres unavailable for integration tests (%s set): %v", integrationOptOutEnv, err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// NewIntegrationDB is newIntegrationDB for this directory's external test
// package, whose tests import packages that import this one.
func NewIntegrationDB(t *testing.T) *DB { return newIntegrationDB(t) }

// TestTaskWatcherRepository_PostgresContract runs the shared
// task_watchers contract suite against the Postgres implementation.
// Rows are created with test-unique task IDs (via repotest's
// uniqueID), so cross-test row leakage is impossible without a
// shared TaskID — no cleanup needed.
func TestTaskWatcherRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskWatcherSuite(t, NewTaskWatcherRepository(db.DB))
}

// TestToolAuditRepository_PostgresContract — same shape on
// tool_audit_log.
func TestToolAuditRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunToolAuditSuite(t, NewToolAuditRepository(db.DB))
}

func TestRecoveryEventRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunRecoveryEventSuite(t, NewRecoveryEventRepository(db.DB))
}

// TestSkillRepository_PostgresContract — knowledge-skill store, the
// same suite that runs against SQLite. Must agree on scope isolation,
// the version-bump-on-edit upsert, and the maturity/role list filters.
func TestSkillRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunSkillSuite(t, NewSkillRepository(db.DB))
}

// TestProposalRepository_PostgresContract — the control-plane proposal
// ledger, the same suite that runs against SQLite.
func TestProposalRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	// Fixed fixture ids (pr-1, lf-a, ...) — see resetSuiteTables.
	resetSuiteTables(t, db, "control_plane_proposals")
	repotest.RunProposalSuite(t, NewProposalRepository(db.DB))
	repotest.RunProposalObservationSuite(t, NewProposalRepository(db.DB))
}

// TestApplyJournalRepository_PostgresContract — the durable multi-file config
// apply record (LLD 2026-09-13 config-apply-journal), the same suite that
// runs against SQLite. MarkAppliedWithLedger spans both tables, so both are
// reset.
func TestApplyJournalRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "config_apply_journal", "control_plane_proposals")
	repotest.RunApplyJournalSuite(t, NewApplyJournalRepository(db.DB), NewProposalRepository(db.DB))
}

// TestCostTuningCanaryRepository_PostgresContract — the cost/quality canary
// guard's row store (design 2026-07-24 §4.3), the same suite that runs against
// SQLite.
func TestCostTuningCanaryRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "cost_tuning_canaries")
	repotest.RunCostTuningCanarySuite(t, NewCostTuningCanaryRepository(db.DB))
}

// TestCostAutoApplyTrust_PostgresContract — the cost-auto-apply cross-repo trust
// primitives (auto-apply design D1/D8), same suite that runs against SQLite.
func TestCostAutoApplyTrust_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	// Spans both stores, so both have to start clean.
	resetSuiteTables(t, db, "cost_tuning_canaries", "control_plane_proposals")
	repotest.RunCostAutoApplyTrustSuite(t, NewCostTuningCanaryRepository(db.DB), NewProposalRepository(db.DB))
}

// TestCostTuningCanaries_PartialIndex_Postgres asserts the WHERE status='open'
// partial index exists (design I5 — parity with the SQLite side).
func TestCostTuningCanaries_PartialIndex_Postgres(t *testing.T) {
	db := newIntegrationDB(t)
	var indexdef string
	err := db.DB.QueryRowContext(context.Background(), `
		SELECT indexdef FROM pg_indexes
		WHERE tablename = 'cost_tuning_canaries' AND indexname = 'idx_cost_tuning_canaries_open'`).Scan(&indexdef)
	if err != nil {
		t.Fatalf("partial index lookup: %v", err)
	}
	if !strings.Contains(indexdef, "status") || !strings.Contains(indexdef, "'open'") {
		t.Fatalf("idx_cost_tuning_canaries_open is not the expected partial index: %q", indexdef)
	}
}

// pgRollupSeeder writes the three tables the rollup reads, satisfying the
// executions->tasks foreign key the schema declares.
type pgRollupSeeder struct{ db *sql.DB }

func (s pgRollupSeeder) SeedExecution(ctx context.Context, id, projectID, workflowID string, createdAt time.Time) error {
	// DO UPDATE, not DO NOTHING. The integration database PERSISTS between
	// runs and these fixtures use fixed ids, so DO NOTHING kept the FIRST
	// run's created_at forever — and every suite here windows on
	// `created_at >= since`. The effect was a suite that passed only within 24
	// hours of a database's first use and then failed with empty arms,
	// indistinguishable from a broken query. Refreshing the timestamp makes a
	// re-run mean what a first run means.
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO tasks (id, project_id, workflow_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'COMPLETED', $4, $4)
		ON CONFLICT (id) DO UPDATE SET created_at = EXCLUDED.created_at,
		                               updated_at = EXCLUDED.updated_at`,
		"task-"+id, projectID, workflowID, createdAt.UTC()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision,
		                        status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, '1', 'COMPLETED', $5, $5)
		ON CONFLICT (id) DO UPDATE SET created_at = EXCLUDED.created_at,
		                               updated_at = EXCLUDED.updated_at`,
		id, "task-"+id, projectID, workflowID, createdAt.UTC())
	return err
}

func (s pgRollupSeeder) SeedInjectedSkill(ctx context.Context, executionID, skillID, bodySHA256 string) error {
	var sha any
	if bodySHA256 != "" {
		sha = bodySHA256
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO execution_injected_skills (execution_id, skill_id, body_sha256)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, executionID, skillID, sha)
	return err
}

func (s pgRollupSeeder) SeedRating(ctx context.Context, executionID, raterID, verdict string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO execution_ratings (execution_id, rater_id, verdict)
		VALUES ($1, $2, $3)
		ON CONFLICT (execution_id, rater_id) DO UPDATE SET verdict = EXCLUDED.verdict`,
		executionID, raterID, verdict)
	return err
}

// TestRatingRollupRepository_PostgresContract — the same suite the SQLite side
// runs. The grain rule (a contested execution enters neither arm) is the part
// worth running on both: the query is shared text, but only a real database
// proves the SUM/CASE collapse behaves identically under each planner.
func TestRatingRollupRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunRatingRollupSuite(t,
		NewRatingRollupRepository(db.DB), pgRollupSeeder{db: db.DB})
}

// TestSkillInjectionProvenance_PostgresContract — the body-provenance split
// (migration 180), the same suite the SQLite side runs. The NULL row is the
// reason it runs on both: the two backends write "no recorded body"
// differently, and a row counted as a match on one of them would put ratings
// of a replaced body behind an approval prompt.
// TestInstinctRatingRollupRepository_PostgresContract — the REPORTED half of
// instinct lift, the same suite the SQLite side runs. The per-execution grain
// collapse is the part worth running on both: the query is shared text, but
// only a real database proves the SUM/CASE behaves identically under each
// planner, and a divergence would put a miscounted human signal beside a
// retire proposal.
func TestInstinctRatingRollupRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunInstinctRatingRollupSuite(t,
		NewInstinctRatingRollupRepository(db.DB), pgInstinctRollupSeeder{db: db.DB, seen: map[string]bool{}})
}

type pgInstinctRollupSeeder struct {
	db   DBTX
	seen map[string]bool
}

func (s pgInstinctRollupSeeder) SeedStepOutcome(ctx context.Context,
	executionID, stepID, projectID, role, errorClass, outcome string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO execution_step_outcomes
		  (id, project_id, task_id, execution_id, step_id, role, outcome, error_class, recorded_at)
		VALUES ($1, $2, '', $3, $4, $5, $6, $7, $8)
		ON CONFLICT (id) DO UPDATE SET recorded_at = EXCLUDED.recorded_at`,
		executionID+"/"+stepID, projectID, executionID, stepID, role, outcome, errorClass, at.UTC())
	return err
}

func (s pgInstinctRollupSeeder) SeedInstinctApplication(ctx context.Context,
	instinctID, executionID, stepID, result string, at time.Time) error {
	if !s.seen[instinctID] {
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO instincts
			  (id, scope, project_id, domain, trigger_key, action, status,
			   created_at, updated_at, last_seen_at)
			VALUES ($1, 'project', 'proj-inst', 'recovery', $2, 'retry', 'active', now(), now(), now())
			ON CONFLICT DO NOTHING`, instinctID, "trigger-"+instinctID); err != nil {
			return err
		}
		s.seen[instinctID] = true
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO instinct_applications
		  (id, instinct_id, task_id, surface, result, applied_at, execution_id, step_id)
		VALUES ($1, $2, '', 'lead_recovery', $3, $4, $5, $6)
		ON CONFLICT (id) DO UPDATE SET applied_at = EXCLUDED.applied_at`,
		instinctID+"/"+executionID+"/"+stepID, instinctID, result, at.UTC(), executionID, stepID)
	return err
}

func (s pgInstinctRollupSeeder) SeedRating(ctx context.Context, executionID, raterID, verdict string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO execution_ratings (execution_id, rater_id, verdict)
		VALUES ($1, $2, $3)
		ON CONFLICT (execution_id, rater_id) DO UPDATE SET verdict = EXCLUDED.verdict`,
		executionID, raterID, verdict)
	return err
}

// TestForgeCIOutcomeRepository_PostgresContract — the CI outcome store, the
// same suite the SQLite side runs. The upsert and the jobs JSON round-trip are
// the parts worth running on both: the two backends spell the upsert
// differently (ON CONFLICT versus INSERT OR REPLACE) and a JSON column is
// exactly where a byte-exactness divergence has reached CI before.
func TestForgeCIOutcomeRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunForgeCIOutcomeSuite(t, NewForgeCIOutcomeRepository(db.DB))
}

func TestSkillInjectionProvenance_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunSkillInjectionProvenanceSuite(t,
		NewExecutionInjectedSkillRepository(db.DB), pgRollupSeeder{db: db.DB})
}

// TestExecutionRatingRepository_PostgresContract — the human verdict on an
// execution, the same suite the SQLite side runs.
//
// The upsert is where these two could most easily diverge: Postgres says
// ON CONFLICT ... DO UPDATE and SQLite's obvious spelling (INSERT OR REPLACE)
// would delete-and-reinsert, silently moving created_at to the edit time. The
// shared suite asserts created_at is preserved, so the divergence fails rather
// than shipping.
func TestExecutionRatingRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExecutionRatingSuite(t, NewExecutionRatingRepository(db.DB))
}

// TestExecutionInjectedSkillRepository_PostgresContract — the
// execution→skill association, same suite the SQLite side runs.
func TestExecutionInjectedSkillRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExecutionInjectedSkillSuite(t, NewExecutionInjectedSkillRepository(db.DB))
}

// TestArtifactRepository_PostgresContract — same shape on
// artifacts. The shared suite intentionally omits the UpdateTaskID
// happy path (needs a real tasks row to satisfy the FK on
// artifacts.task_id; deferred until TaskRepository lands in the
// shared layer + a seed-tasks helper exists). The validation
// branches for UpdateTaskID are covered directly in
// artifact_repository_test.go.
func TestArtifactRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunArtifactSuite(t, NewArtifactRepository(db.DB))
}

// TestTaskRepository_PostgresContract runs the shared TaskRepository
// suite against Postgres — exactly the same 12 sub-tests as the
// SQLite side. Postgres provides parallel lease pickup via
// FOR UPDATE SKIP LOCKED; the shared concurrency case asserts on
// correctness only (unique IDs across N goroutines), not timing.
func TestTaskRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskRepositorySuite(t, NewTaskRepository(db.DB))
}

// TestTaskRepository_PostgresCountMirrorsList — GitHub #411, the Postgres half
// of the Count-mirrors-List contract (see the SQLite twin).
func TestTaskRepository_PostgresCountMirrorsList(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskCountMirrorsListSuite(t, NewTaskRepository(db.DB))
	repotest.RunTaskTypeFilterSuite(t, NewTaskRepository(db.DB))
	repotest.RunTaskIdempotencySuite(t, NewTaskRepository(db.DB))
}

// TestAPIKeyRepository_PostgresContract — security-critical lookup
// contract. Same suite that runs against SQLite.
func TestAPIKeyRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAPIKeyRepositorySuite(t, NewAPIKeyRepository(db.DB))
}

// TestIdentityRepository_PostgresContract — identity-core resolver
// contract (migration 90). Security-critical: the suite pins the
// revoked_at filter, the admin/user mixed row shape, and literal '*'
// project passthrough that internal/authz depends on.
func TestIdentityRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunIdentityRepositorySuite(t, NewIdentityRepository(db.DB))
}

// TestOperatorIdentityLinkRepository_PostgresContract runs the shared
// cross-channel link suite. It exists because the two drivers were found to
// disagree TWICE on this repository in one night — on linked_at and on
// ListForOperator's ordering — after the SQLite half had been a no-op stub
// for months. Each divergence was internally consistent, so neither driver's
// own tests could see it; only a suite both run can.
// TestAPIKeyAttributable_PostgresContract — see the sqlite twin.
func TestAPIKeyAttributable_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAPIKeyAttributableSuite(t, NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyDeleteRetiredSuite(t, NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyRepoScopeSuite(t, NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyBudgetCapSuite(t, NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyAllowedWorkflowsSuite(t, NewAPIKeyRepository(db.DB), func(id, raw string) error {
		_, err := db.ExecContext(context.Background(), `UPDATE api_keys SET allowed_workflows = $1 WHERE id = $2`, raw, id)
		return err
	})
}

func TestOperatorIdentityLinkRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunOperatorIdentityLinkSuite(t, NewOperatorIdentityLinkRepository(db.DB))
}

// TestIdentityAdminSuite_PostgresContract — the admin half of the identity
// contract (ListUsers, SetUserAccess/RemoveUserAccess, last-admin guard,
// session revocation in-tx). Same suite the SQLite backend runs since the
// 2026-09-13 parity. The suite's last-admin case needs a store with no
// other enabled admin, hence the reset.
func TestIdentityAdminSuite_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, identityTables...)
	repotest.RunIdentityAdminSuite(t, NewIdentityRepository(db.DB), NewUISessionRepository(db.DB))
}

// TestUISessionRepository_PostgresContract — browser login sessions
// (migration 91). Same suite the SQLite backend runs.
func TestUISessionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunUISessionSuite(t, NewUISessionRepository(db.DB), NewIdentityRepository(db.DB))
}

// TestLinkCodeRepository_Contract — §5.2 link codes on the pgvector lane.
func TestLinkCodeRepository_Contract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunLinkCodeSuite(t, NewLinkCodeRepository(db.DB), NewIdentityRepository(db.DB))
}

// TestIdentityRepository_AccessRevokedMarker_Postgres pins the R3 marker on
// the Postgres lane (migration 183; mirror of the SQLite test of the same
// name): RemoveUserAccess stamps users.access_revoked_at, SetUserAccess
// clears it.
func TestIdentityRepository_AccessRevokedMarker_Postgres(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, identityTables...)
	repo := NewIdentityRepository(db.DB)
	ctx := context.Background()
	for _, id := range []string{"adm", "u1"} {
		if err := repo.CreateUser(ctx, &persistence.User{ID: id, DisplayName: id, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("CreateUser(%s): %v", id, err)
		}
	}
	revoked := func() bool {
		var v bool
		if err := db.DB.QueryRowContext(ctx, `SELECT access_revoked_at IS NOT NULL FROM users WHERE id = 'u1'`).Scan(&v); err != nil {
			t.Fatalf("read marker: %v", err)
		}
		return v
	}
	if err := repo.SetUserAccess(ctx, "adm", "admin", nil); err != nil {
		t.Fatalf("SetUserAccess(adm): %v", err)
	}
	if err := repo.RemoveUserAccess(ctx, "u1"); err != nil {
		t.Fatalf("RemoveUserAccess(no backing group): %v", err)
	}
	if !revoked() {
		t.Fatal("RemoveUserAccess without a backing group did not stamp the marker")
	}
	if err := repo.SetUserAccess(ctx, "u1", "user", []string{"*"}); err != nil {
		t.Fatalf("SetUserAccess: %v", err)
	}
	if revoked() {
		t.Fatal("SetUserAccess did not clear the marker")
	}
	if err := repo.RemoveUserAccess(ctx, "u1"); err != nil {
		t.Fatalf("RemoveUserAccess: %v", err)
	}
	if !revoked() {
		t.Fatal("RemoveUserAccess did not stamp the marker")
	}
}

// TestTaskLLMUsageRepository_PostgresContract — financial accounting.
func TestTaskLLMUsageRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskLLMUsageSuite(t, NewTaskLLMUsageRepository(db.DB))
}

// TestAutonomyEvaluationRepository_PostgresContract — per-tick
// autonomy audit aggregator parity.
func TestAutonomyEvaluationRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAutonomyEvaluationSuite(t, NewAutonomyEvaluationRepository(db.DB))
}

// TestInstinctRepository_PostgresContract — continuous-learning
// instinct layer (migrations 85/86). Same suite that pins the
// SQLite-side equivalent, so a behaviour divergence (e.g. the
// COUNT FILTER vs SUM(CASE) count derivation, or the GREATEST vs
// max last_seen_at upsert) surfaces as a test failure.
func TestInstinctRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunInstinctSuite(t, NewInstinctRepository(db.DB))
}

// TestInstinctLiftRepository_PostgresContract — lift-measurement snapshot
// store (migration 128). Same suite that runs against SQLite.
func TestInstinctLiftRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunInstinctLiftSuite(t, NewInstinctLiftRepository(db.DB), NewInstinctRepository(db.DB),
		NewExecutionStepOutcomeRepository(db.DB), NewTaskRepository(db.DB), NewWorkflowProposalRepository(db.DB))
}

// TestReplayExclusion_PostgresContract_1077 — a counterfactual replay
// teaches nothing (GitHub #1077). Same suite that runs against SQLite.
func TestReplayExclusion_PostgresContract_1077(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunReplayExclusionSuite(t, repotest.ReplayExclusionRepos{
		Tasks: NewTaskRepository(db.DB), Outcomes: NewExecutionStepOutcomeRepository(db.DB),
		Retrieval: NewMemoryRetrievalAuditRepository(db.DB), Instincts: NewInstinctRepository(db.DB),
		Lift: NewInstinctLiftRepository(db.DB), Verdicts: NewTaskJudgeVerdictRepository(db.DB),
	})
}

// TestTradingOrderRepository_PostgresContract — broker audit
// channel + identity-mismatch safeguard. Same suite that pinned
// the SQLite-side equivalent.
func TestTradingOrderRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTradingOrderSuite(t, NewTradingOrderRepository(db.DB))
}

// Round-1 promotions.
func TestWebhookEventRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunWebhookEventSuite(t, NewWebhookEventRepository(db.DB))
}
func TestTaskScratchpadRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskScratchpadSuite(t,
		NewTaskScratchpadRepository(db.DB),
		NewTaskRepository(db.DB))
}
func TestTelegramThreadRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTelegramThreadSuite(t,
		NewTelegramThreadRepository(db.DB),
		NewTaskRepository(db.DB))
}
func TestIntentVerdictRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunIntentVerdictSuite(t, NewIntentVerdictRepository(db.DB))
}
func TestTaskJudgeVerdictRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskJudgeVerdictSuite(t,
		NewTaskJudgeVerdictRepository(db.DB),
		NewTaskRepository(db.DB))
}

// GitHub #1090: the schema refuses a second verdict row for one task.
// Failed here before migration 278; SQLite's schema always refused it.
func TestTaskJudgeVerdictSchema_PostgresContract_1090(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskJudgeVerdictSchemaSuite(t, NewTaskRepository(db.DB),
		func(ctx context.Context, id, taskID, projectID string) error {
			_, err := db.ExecContext(ctx, `INSERT INTO task_judge_verdicts (id, project_id, task_id, role, model, verdict)
				VALUES ($1, $2, $3, 'judge', 'm', 'pass')`, id, projectID, taskID)
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == "uq_task_judge_verdicts_task" {
				return persistence.ErrDuplicateKey
			}
			return err
		})
}

// GitHub #1090: migration 278, run whole, keeps per task the newest
// recorded_at and, on a tie, the highest id, then builds the unique index
// and drops the plain one. It runs against a transaction-local TEMP copy of
// the table, carrying the pre-278 plain index, which shadows the real table
// in search_path (pg_temp is searched first, so the migration's unqualified
// names resolve to the copy); the transaction is rolled back, so the shared
// integration database is never left with duplicates or without its index.
func TestMigration278_DedupeKeepsNewestVerdict_1090(t *testing.T) {
	db := newIntegrationDB(t)
	ctx := context.Background()
	var up string
	for _, m := range persistence.DefaultMigrations {
		if m.Name == "task_judge_verdicts_unique_task" {
			up = m.Up
		}
	}
	if up == "" {
		t.Fatal("migration task_judge_verdicts_unique_task not found")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`CREATE TEMP TABLE task_judge_verdicts
			(LIKE public.task_judge_verdicts INCLUDING DEFAULTS) ON COMMIT DROP`,
		`CREATE INDEX idx_task_judge_verdicts_task ON task_judge_verdicts(task_id)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("temp table: %v", err)
		}
	}
	older := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	seed := func(id, task string, at time.Time) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO task_judge_verdicts
			(id, project_id, task_id, role, model, verdict, recorded_at)
			VALUES ($1, 'p', $2, 'judge', 'm', 'pass', $3)`, id, task, at)
		return err
	}
	for _, r := range []struct {
		id, task string
		at       time.Time
	}{
		{"jv-a-old", "task-a", older}, {"jv-a-new", "task-a", newer},
		{"jv-b-1", "task-b", older}, {"jv-b-2", "task-b", older}, // tie: highest id stays
		{"jv-c", "task-c", older},
	} {
		if err := seed(r.id, r.task, r.at); err != nil {
			t.Fatalf("seed %s: %v", r.id, err)
		}
	}
	if _, err := tx.ExecContext(ctx, up); err != nil {
		t.Fatalf("migration 278 Up over duplicates: %v", err)
	}
	repo := NewTaskJudgeVerdictRepository(tx)
	for task, want := range map[string]string{"task-a": "jv-a-new", "task-b": "jv-b-2", "task-c": "jv-c"} {
		got, err := repo.GetByTask(ctx, task)
		if err != nil {
			t.Fatalf("GetByTask(%s): %v", task, err)
		}
		if got.ID != want {
			t.Errorf("GetByTask(%s) = %s, want %s", task, got.ID, want)
		}
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM task_judge_verdicts`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 3 {
		t.Errorf("rows after migration = %d, want 3 (one per task)", n)
	}
	var indexes []string
	rows, err := tx.QueryContext(ctx, `SELECT indexname FROM pg_indexes
		WHERE schemaname = (SELECT nspname FROM pg_namespace WHERE oid = pg_my_temp_schema())
		  AND tablename = 'task_judge_verdicts' ORDER BY indexname`)
	if err != nil {
		t.Fatalf("pg_indexes: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan: %v", err)
		}
		indexes = append(indexes, name)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if strings.Join(indexes, ",") != "uq_task_judge_verdicts_task" {
		t.Errorf("indexes on the copy after migration = %v, want only uq_task_judge_verdicts_task", indexes)
	}
	// The index now refuses a second verdict (the last statement: the
	// error aborts the transaction, which is rolled back anyway).
	err = seed("jv-a-again", "task-a", newer)
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Errorf("second verdict after migration: err = %v, want unique violation 23505", err)
	}
}

func TestTaskPostMortemRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskPostMortemSuite(t,
		NewTaskPostMortemRepository(db.DB),
		NewTaskRepository(db.DB))
}
func TestMemoryRetrievalAuditRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunMemoryRetrievalAuditSuite(t, NewMemoryRetrievalAuditRepository(db.DB))
}

// #617 slice 2: the corpus-walk count per A2A caller key.
func TestA2AKeyRetrieval_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunA2AKeyRetrievalSuite(t, NewMemoryRetrievalAuditRepository(db.DB),
		NewTaskRepository(db.DB), NewAPIKeyRepository(db.DB))
}

// #858: the chunks each recall of a task returned, with their class now.
func TestStepRecallChunks_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	seed := func(t *testing.T, id, projectID, class string) {
		t.Helper()
		if _, err := db.DB.Exec(`INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash, content_class)
			VALUES ($1, $2, 'src', 'text', $1, $3)`, id, projectID, class); err != nil {
			t.Fatal(err)
		}
	}
	repotest.RunStepRecallChunksSuite(t, NewMemoryRetrievalAuditRepository(db.DB), seed, true)
}

// Round-2 trading-event contracts.
func TestTradingFillRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTradingFillSuite(t,
		NewTradingFillRepository(db.DB),
		NewTradingOrderRepository(db.DB))
}
func TestTradingSafetyEventRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTradingSafetyEventSuite(t, NewTradingSafetyEventRepository(db.DB))
}
func TestTradingSnapshotRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTradingSnapshotSuite(t, NewTradingSnapshotRepository(db.DB))
}

// Round-3 memory + KG contracts.
func TestExecutionStepOutcomeRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExecutionStepOutcomeSuite(t, NewExecutionStepOutcomeRepository(db.DB))
}
func TestKnowledgeEntityRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunKnowledgeEntitySuite(t, NewKnowledgeEntityRepository(db.DB))
}
func TestKnowledgeEdgeRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunKnowledgeEdgeSuite(t,
		NewKnowledgeEdgeRepository(db.DB),
		NewKnowledgeEntityRepository(db.DB))
}
func TestMemoryQuarantineRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunMemoryQuarantineSuite(t,
		NewMemoryQuarantineRepository(db.DB),
		NewArtifactRepository(db.DB))
}
func TestCorpusEpochRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCorpusEpochSuite(t, NewCorpusEpochRepository(db.DB))
}
func TestIngestQueueRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunIngestQueueSuite(t,
		NewIngestQueueRepository(db.DB),
		NewArtifactRepository(db.DB))
}

// Round-4: pre-refactor coverage gap closure (2026-05-28).
func TestExecutionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExecutionRepositorySuite(t,
		NewExecutionRepository(db.DB),
		NewTaskRepository(db.DB))
}
func TestExtractedDocumentRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExtractedDocumentSuite(t, NewExtractedDocumentRepository(db.DB))
}
func TestMemoryIngestAuditRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunMemoryIngestAuditSuite(t, NewMemoryIngestAuditRepository(db.DB))
}
func TestHealingCandidateRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunHealingCandidateSuite(t,
		NewWorkflowHealingCandidateRepository(db.DB),
		NewWorkflowHealingTriggerRepository(db.DB))
}
func TestHealingTrialRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunHealingTrialSuite(t,
		NewWorkflowHealingTrialRepository(db.DB),
		NewWorkflowHealingCandidateRepository(db.DB),
		NewWorkflowHealingTriggerRepository(db.DB))
}

// Coverage-gap sweep (2026-06-18): eight repositories that previously
// had no shared contract suite. The first three (A2A push config,
// budget reservation, project-wizard session) also run on SQLite; the
// remaining five are Postgres-only — their SQLite stubs are asserted
// separately in internal/persistence/sqlite/stub_contract_test.go.
func TestA2APushConfigRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunA2APushConfigSuite(t, NewA2APushConfigRepository(db.DB))
}
func TestBudgetReservationRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunBudgetReservationSuite(t, NewBudgetReservationRepository(db.DB))
}
func TestProjectWizardSessionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunProjectWizardSessionSuite(t, NewProjectWizardSessionRepository(db.DB))
}
func TestInstallationOnboardingSessionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunInstallationOnboardingSessionSuite(t, NewInstallationOnboardingSessionRepository(db.DB))
}
func TestFixItSessionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunFixItSessionSuite(t, NewFixItSessionRepository(db.DB))
}
func TestCrossProjectCallRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCrossProjectCallSuite(t, NewCrossProjectCallRepository(db.DB))
}
func TestReminderRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunReminderSuite(t, NewReminderRepository(db.DB))
}
func TestChannelSessionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunChannelSessionSuite(t, NewChannelSessionRepository(db.DB))
}
func TestTelegramPollerStateRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTelegramPollerStateSuite(t, NewTelegramPollerStateRepository(db.DB))
}
func TestProfileUseAuditRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunProfileUseAuditSuite(t, NewProfileUseAuditRepository(db.DB))
}
func TestExecutionNarrationRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExecutionNarrationSuite(t, NewExecutionNarrationRepository(db.DB),
		NewExecutionRepository(db.DB), NewTaskRepository(db.DB))
}

// TestPendingOutcomeBackstop_PostgresContract — same contract as the SQLite
// case. The dialects diverge on the sweep (NOW() + a bound cutoff vs RFC3339
// TEXT comparison), which is exactly why both run it.
func TestPendingOutcomeBackstop_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunPendingOutcomeBackstopSuite(t,
		NewExecutionStepOutcomeRepository(db.DB),
		NewExecutionRepository(db.DB),
		NewTaskRepository(db.DB))
}

// TestStuckStepOutcome_PostgresContract — same contract as the SQLite case
// (outcome-quality-design §S8.8, GitHub #369).
func TestStuckStepOutcome_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunStuckStepOutcomeSuite(t,
		NewExecutionStepOutcomeRepository(db.DB),
		NewExecutionRepository(db.DB),
		NewTaskRepository(db.DB))
}

func TestStepLatency_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunStepLatencySuite(t,
		NewExecutionStepOutcomeRepository(db.DB),
		NewExecutionRepository(db.DB),
		NewTaskRepository(db.DB))
}

// TestChannelDisclosureRepository_PostgresContract — the EU AI Act Art 50
// disclosure record (migration 139), the same suite that runs against SQLite.
// The dialects diverge here (TIMESTAMPTZ vs RFC3339 TEXT, NOW() vs a bound
// parameter), which is exactly why this must run on the integration lane:
// `go test ./...` is sqlite-only and would not catch a Postgres-side break.
func TestChannelDisclosureRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	// Fixed fixture ids, same class as the proposal/canary suites — see
	// resetSuiteTables. Safe despite this being the Art 50 evidence trail in
	// production: the helper refuses to truncate anything unless the
	// connection is genuinely on the dedicated integration database.
	resetSuiteTables(t, db, "channel_disclosure_log")
	repotest.RunChannelDisclosureSuite(t, NewChannelDisclosureRepository(db.DB))
}

// TestForgePRReviewStateRepository_PostgresContract — per-PR re-review state
// (migration 171), the store behind the Forge coalescing rules. The same shared
// suite runs on SQLite; both backends must agree, because the coalescing
// correctness argument in the design has no per-backend clause.
func TestForgePRReviewStateRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	// Fixed fixture PR numbers, same class as the suites above.
	resetSuiteTables(t, db, "forge_pr_review_state")
	repotest.RunForgePRReviewStateSuite(t, NewForgePRReviewStateRepository(db.DB))
}

// TestOpenCheckpointRepair_PostgresContract — the same observable contract the
// sqlite lane asserts, reached by a different mechanism.
//
// Here tasks_open_checkpoint_id_fkey ... ON DELETE SET NULL clears the pointer
// when the message is deleted, so this backend satisfies the contract before
// GetOpenCheckpoint's own repair branch is even reached. That is exactly why
// the suite asserts the ROW STATE rather than the code path: written against
// either mechanism it would pass on one backend and prove nothing on the other.
//
// No resetSuiteTables — every case seeds its own uniquely-identified task.
func TestOpenCheckpointRepair_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunOpenCheckpointRepairSuite(t,
		NewTaskMessageRepository(db.DB),
		NewTaskRepository(db.DB),
		func(id string) error {
			_, err := db.DB.Exec(`DELETE FROM task_messages WHERE id = $1`, id)
			return err
		},
	)
}

// TestChatMemoryWriteConfirmationRepository_PostgresContract — the shared-scope memory-write
// confirmation two-step (chat memory-write design §5.3, migration 146), the same suite that
// runs against SQLite. The dialects diverge (TIMESTAMPTZ vs RFC3339 TEXT, NULL acknowledged_at,
// ON CONFLICT DO UPDATE), which is exactly why this must run on the integration lane.
func TestChatMemoryWriteConfirmationRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	// Fixed fixture ids (rt-1, ack-1, ...) — see resetSuiteTables.
	resetSuiteTables(t, db, "chat_memory_write_confirmations", "chat_memory_write_audit")
	repotest.RunChatMemoryWriteConfirmationSuite(t,
		NewChatMemoryWriteConfirmationRepository(db.DB),
		NewChatMemoryWriteAuditRepository(db.DB))
}

// TestMCPOAuthTokenRepository_PostgresContract — the Postgres half of the MCP OAuth token store
// contract. This backend carries the parts SQLite cannot exercise: the conditional UPDATE's row
// count semantics under a real dialect, and the transaction-scoped pg_advisory_xact_lock that
// makes a cross-daemon refresh non-wasteful rather than merely safe.
func TestMCPOAuthTokenRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "mcp_oauth_tokens")
	repotest.RunMCPOAuthTokenSuite(t, NewMCPOAuthTokenRepository(db.DB))
	repotest.RunMCPOAuthOwnerSuite(t, NewMCPOAuthTokenRepository(db.DB)) // #571 U3b
	// Plan P4.4: the agent sealing wrapper over this driver.
	repotest.RunSealedMCPOAuthTokenSuite(t, sealedTokens(t, NewMCPOAuthTokenRepository(db.DB)), NewMCPOAuthTokenRepository(db.DB))
}

// TestExecutionToolGrantRepository_PostgresContract — per-execution tool grants
// (registry design §10.1-§10.4), the same suite that runs against SQLite.
//
// Worth running on the pgvector lane specifically: the requested_tools /
// refused_tools columns are JSONB here and TEXT in SQLite, and a byte-exact JSONB
// round-trip is exactly what diverged once before between the two backends.
func TestExecutionToolGrantRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "execution_tool_grants")
	repotest.RunExecutionToolGrantSuite(t, NewExecutionToolGrantRepository(db.DB))
}

// TestProjectFirstSeen_PostgresContract — the same contract on the lane a
// production deployment runs. The two must agree: a backend that always reports
// first turns the counter into a restart counter, one that never does restores
// the original silence.
func TestProjectFirstSeen_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunProjectFirstSeenSuite(t, NewProjectFirstSeenRepository(db.DB))
}

// TestBrokerAction_PostgresContract — the broker write-action store on the
// production lane (broker write-actions design §5).
func TestBrokerAction_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunBrokerActionSuite(t, NewBrokerActionRepository(db.DB), func(t *testing.T, taskID, projectID, status string) {
		t.Helper()
		if _, err := db.DB.Exec(`INSERT INTO tasks (id, project_id, status, created_at, updated_at) VALUES ($1, $2, $3, NOW(), NOW())`,
			taskID, projectID, status); err != nil {
			t.Fatalf("seed task: %v", err)
		}
	})
}

// TestBrokerGrant_PostgresContract — standing grants on the production lane
// (broker write-actions design, tier 2, rounds 3 and 4, review 61a5): the
// advisory-locked live bound and the row-locked decrement, raced on real
// connections.
func TestBrokerGrant_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunBrokerGrantSuite(t, NewBrokerGrantRepository(db.DB), NewBrokerActionRepository(db.DB), NewAccountTransitionRepository(db.DB))
}

// TestAgentSecret_PostgresContract — the agent secret table on the production
// lane (agent-administered Vornik design §8.1).
func TestAgentSecret_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAgentSecretSuite(t, NewAgentSecretRepository(db.DB))
}

// TestAgentGrant_PostgresContract — the agent approval tables on the
// production lane (design §7).
func TestAgentGrant_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAgentGrantSuite(t, NewAgentGrantRepository(db.DB))
	repotest.RunAgentGrantOwnerSuite(t, NewAgentGrantRepository(db.DB)) // #571 U3b
}

// TestMigration219_IsAdditive — GitHub #119 item 8 (2026-10-08): migration
// 219 adds the account columns to agent_integration_approvals with defaults,
// so a row written with only the pre-219 columns reads as the default account
// with no identity and keeps every other value (operator decision F1/F4).
// Up is idempotent (ADD COLUMN IF NOT EXISTS) and is re-run here.
func TestMigration219_IsAdditive(t *testing.T) {
	db := newIntegrationDB(t)
	var up string
	for _, m := range persistence.DefaultMigrations {
		if m.Version == 219 {
			up = m.Up
		}
	}
	if up == "" {
		t.Fatal("migration 219 not found")
	}
	pid := "mig219-" + time.Now().Format("150405.000000") + "--comms"
	if _, err := db.DB.Exec(`INSERT INTO agent_integration_approvals (namespace, project_id, integration, kind, url, read_tools, write_tools, read_pending, approved_by_device, approved_at)
		VALUES ('mig219', $1, 'mail', 'mcp', 'https://mail.example/mcp', '["read_inbox"]', '["send"]', TRUE, 'dev_a', NOW())`, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(up); err != nil {
		t.Fatalf("re-running migration 219: %v", err)
	}
	got, err := NewAgentGrantRepository(db.DB).GetIntegration(context.Background(), pid, "mail")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountLabel != "default" || got.AccountIdentity != "" || got.IdentitySource != "" {
		t.Fatalf("a pre-219 row reads account %q/%q/%q, want default with no identity", got.AccountLabel, got.AccountIdentity, got.IdentitySource)
	}
	if got.URL != "https://mail.example/mcp" || len(got.ReadTools) != 1 || len(got.WriteTools) != 1 || !got.ReadPending || got.ApprovedByDevice != "dev_a" {
		t.Fatalf("migration 219 changed an existing value: %+v", got)
	}
	if _, err := db.DB.Exec(`UPDATE agent_integration_approvals SET identity_source = 'user' WHERE project_id = $1`, pid); err == nil {
		t.Fatal("identity_source accepted a value outside '', agent, provider")
	}
}

// TestAgentModelDestination_PostgresContract — agent_model_provider_approvals
// on the production lane (design §18.6 item 2 in detail).
func TestAgentModelDestination_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAgentModelDestinationSuite(t, NewAgentGrantRepository(db.DB))
}

// TestAgentConnectorInstall_PostgresContract — agent_connector_installs
// (GitHub #314; design §19.14.8 item 6) on the production lane.
func TestAgentConnectorInstall_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAgentConnectorInstallSuite(t, NewAgentGrantRepository(db.DB))
}

// TestAgentAdminRefusal_PostgresContract — agent_admin_refusals on the
// production lane (design §23.2, GitHub #172).
func TestAgentAdminRefusal_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAgentAdminRefusalSuite(t, NewAgentAdminRefusalRepository(db.DB))
}

// TestApproverDevice_PostgresContract — approver devices on the production
// lane. First-device semantics need an empty device set, which the shared
// database cannot offer, so each subtest gets its own schema holding only
// migration 206's tables, reached through a pool whose every connection
// sets search_path at connect time (before any statement is prepared).
func TestApproverDevice_PostgresContract(t *testing.T) {
	shared := newIntegrationDB(t)
	// The approver tables: created by 206, extended by 207, 209, 211 and 212
	// (the Hermes approval transport's host_action kind and decided_choice),
	// 215 (rotation sharing and dead-value recognition, P1 2026-10-05), 217
	// (the memory_retention kind), 227 (the config_journal_drift kind, GitHub
	// #302), 228 (the withdrawn status and its who/why columns, #264) and 249
	// (approver_push_subscriptions, #163).
	// Named, not "everything from 206 on": a later migration altering another
	// table (208 alters api_keys) has nothing to alter in a fresh schema.
	// partial: a migration that also alters a non-approver table contributes
	// only its statements naming an approver table.
	//
	// Wave 6 (2026-10-13): this list missed 228 and then 217 + 227, and each
	// miss surfaced only as constraint/column errors deep in the suite. The
	// guard below fails up front, naming the migration, instead.
	approverMigrations := map[int]bool{206: true, 207: true, 209: true, 211: true, 212: true, 215: true, 227: true, 228: true, 249: true, 255: true}
	partial := map[int]bool{217: true, 296: true}
	approverTables := []string{"agent_approval_requests", "approver_devices", "approver_pairings", "approver_push_subscriptions", "approver_notice_acks"}
	namesApproverTable := func(sql string) bool {
		for _, tbl := range approverTables {
			if strings.Contains(sql, tbl) {
				return true
			}
		}
		return false
	}
	var ups []string
	for _, m := range persistence.DefaultMigrations {
		switch {
		case approverMigrations[m.Version]:
			ups = append(ups, m.Up)
		case partial[m.Version]:
			for _, stmt := range strings.Split(m.Up, ";") {
				if namesApproverTable(stmt) {
					ups = append(ups, stmt)
				}
			}
		case m.Version >= 206 && namesApproverTable(m.Up):
			t.Fatalf("migration %d (%s) changes an approver table but is not applied by this suite; add it to approverMigrations (or partial)", m.Version, m.Name)
		}
	}
	found := 0
	for _, m := range persistence.DefaultMigrations {
		if approverMigrations[m.Version] {
			found++
		}
	}
	if found != len(approverMigrations) {
		t.Fatalf("approver migrations found %d of %d", found, len(approverMigrations))
	}
	fresh := func(t *testing.T) persistence.ApproverDeviceRepository {
		schema := fmt.Sprintf("ad_%d", time.Now().UnixNano())
		ctx := context.Background()
		if _, err := shared.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = shared.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`) })
		pool, err := sql.Open("postgres", integrationConfig().DSN()+" search_path="+schema)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.Close() })
		pool.SetMaxOpenConns(10)
		// Review 20261002-cb1c F1: isolation rests on the driver honouring
		// search_path at connect. Prove it, or a silent fallback to public
		// would run every subtest against the shared, populated tables.
		var sp string
		if err := pool.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&sp); err != nil || sp != schema {
			t.Fatalf("fresh-schema pool resolves to schema %q (%v), want %q", sp, err, schema)
		}
		for _, up := range ups {
			if _, err := pool.ExecContext(ctx, up); err != nil {
				t.Fatalf("approver migrations in %s: %v", schema, err)
			}
		}
		// A request's decision, expiry or withdrawal writes its #1115
		// approval event in the same transaction, so the fresh schema holds
		// the current event table too (the #1115 stack gate, 2026-12-16).
		if _, err := pool.ExecContext(ctx, `CREATE TABLE companion_events (LIKE public.companion_events INCLUDING ALL)`); err != nil {
			t.Fatal(err)
		}
		return NewApproverDeviceRepository(pool)
	}
	repotest.RunApproverDeviceSuite(t, NewApproverDeviceRepository(shared.DB), fresh)
	// GitHub #163: Web Push subscriptions on the same fresh schemas.
	t.Run("Push", func(t *testing.T) { repotest.RunApproverPushSuite(t, NewApproverDeviceRepository(shared.DB), fresh) })
}

// TestCompanionEvents_PostgresContract runs the GitHub #1115 event table and
// subscription suite on the production lane. The concurrent-writer case is
// TestCompanionEvents_LockOrdersCommits.
func TestCompanionEvents_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCompanionEventsSuite(t, db.DB, NewCompanionEventRepository(db.DB),
		NewCompanionSubscriptionRepository(db.DB), NewAPIKeyRepository(db.DB))
}

// TestApprovalEventSites_PostgresContract runs the GitHub #1115 stage-2a
// write sites (approval, credential, connection) on the production lane.
func TestApprovalEventSites_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunApprovalEventSitesSuite(t, repotest.ApprovalEventSitesHarness{
		DB: db.DB, Events: NewCompanionEventRepository(db.DB),
		Approvals: NewApproverDeviceRepository(db.DB), Secrets: NewAgentSecretRepository(db.DB),
		Transitions: NewAccountTransitionRepository(db.DB), Tokens: NewMCPOAuthTokenRepository(db.DB),
	})
}

// TestCompanionPush_PostgresContract — the §7a outbox on the production lane.
func TestCompanionPush_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCompanionPushSuite(t, repotest.CompanionPushHarness{
		Outbox:  NewCompanionPushOutbox(db.DB),
		Configs: NewA2APushConfigRepository(db.DB),
		Actions: NewBrokerActionRepository(db.DB),
		SeedTask: func(t *testing.T, id, projectID, source, status string) {
			t.Helper()
			if _, err := db.DB.Exec(`INSERT INTO tasks (id, project_id, status, creation_source, created_at, updated_at) VALUES ($1, $2, $3, $4, NOW(), NOW())`,
				id, projectID, status, source); err != nil {
				t.Fatalf("seed task: %v", err)
			}
		},
		SetCheckpoint: func(t *testing.T, id, checkpointID string) string {
			t.Helper()
			var v any
			stored := ""
			if checkpointID != "" {
				// Postgres enforces open_checkpoint_id -> task_messages(id):
				// the checkpoint is a real message row, unique per task.
				msgID := id + "-" + checkpointID
				if _, err := db.DB.Exec(`INSERT INTO task_messages (id, task_id, author_kind, message_kind, content, created_at)
					VALUES ($1, $2, 'agent', 'checkpoint', 'q', NOW()) ON CONFLICT (id) DO NOTHING`, msgID, id); err != nil {
					t.Fatal(err)
				}
				v, stored = msgID, msgID
			}
			if _, err := db.DB.Exec(`UPDATE tasks SET open_checkpoint_id = $1 WHERE id = $2`, v, id); err != nil {
				t.Fatal(err)
			}
			return stored
		},
		SetStatus: func(t *testing.T, id, status string) {
			t.Helper()
			if _, err := db.DB.Exec(`UPDATE tasks SET status = $1 WHERE id = $2`, status, id); err != nil {
				t.Fatal(err)
			}
		},
		SetWorkflowID: func(t *testing.T, id, wf string) {
			t.Helper()
			if _, err := db.DB.Exec(`UPDATE tasks SET workflow_id = $1 WHERE id = $2`, wf, id); err != nil {
				t.Fatal(err)
			}
		},
	})
}

// TestStepPrompt_PostgresContract — the same contract on the production lane.
func TestStepPrompt_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunStepPromptSuite(t, NewStepPromptRepository(db.DB), NewExecutionStepOutcomeRepository(db.DB))
}

// TestStepOutcomeSeam425_Postgres — the same seam on the production lane,
// where hallucination_signals is jsonb (GitHub #425, design §11.2.1).
func TestStepOutcomeSeam425_Postgres(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunStepOutcomeSeamSuite(t, NewExecutionStepOutcomeRepository(db.DB), decorateStepOutcomes425)
}

// seedChunkForSuite is the Postgres half of repotest.SeedChunk (backend-contract
// coverage design §8): chunks carry backend-specific required columns, so the
// raw insert lives here rather than in the shared suite.
func seedChunkForSuite(db *DB) repotest.SeedChunk {
	return func(ctx context.Context, id, projectID, content string, needsExtraction bool, createdAt time.Time) error {
		_, err := db.DB.ExecContext(ctx, `INSERT INTO project_memory_chunks
			(id, project_id, source_name, content, content_hash, needs_graph_extraction, created_at)
			VALUES ($1, $2, 'contract-suite', $3, md5($3), $4, $5)`, id, projectID, content, needsExtraction, createdAt.UTC())
		return err
	}
}

// The thirteen dual-backend repositories the coverage gate listed on 2026-09-04
// with no shared suite, on the lane a production deployment runs. Same suites
// as the SQLite file; a disagreement between the two is the finding.
func TestAdminAudit_PostgresContract(t *testing.T) {
	repotest.RunAdminAuditSuite(t, NewAdminAuditRepository(newIntegrationDB(t).DB))
}

func TestCapabilityUsage_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCapabilityUsageSuite(t, NewCapabilityUsageRepository(db.DB), NewTaskRepository(db.DB))
}

func TestChatAudit_PostgresContract(t *testing.T) {
	repotest.RunChatAuditSuite(t, NewChatAuditRepository(newIntegrationDB(t).DB))
}

func TestChunkGraphExtraction_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunChunkGraphExtractionSuite(t, NewChunkGraphExtractionRepository(db.DB), seedChunkForSuite(db), db.DB)
}

// Knowledge-graph LLD §3.3b (after #284): targeted re-flag of quarantined
// chunks. Found at: production (Postgres); the integration lane is the
// driver the 1,760 chunks live on.
func TestChunkGraphQuarantineReflag_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunChunkGraphQuarantineReflagSuite(t, NewChunkGraphExtractionRepository(db.DB), seedChunkForSuite(db),
		func(ctx context.Context, id string) (bool, int, error) {
			var needs bool
			var attempts int
			err := db.DB.QueryRowContext(ctx, `SELECT needs_graph_extraction, graph_extraction_attempts
				FROM project_memory_chunks WHERE id = $1`, id).Scan(&needs, &attempts)
			return needs, attempts, err
		})
}

func TestClusterNode_PostgresContract(t *testing.T) {
	repotest.RunClusterNodeSuite(t, NewClusterNodeRepository(newIntegrationDB(t).DB))
}

func TestLeaderLock_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	// The lock keeps time by the database's clock (GitHub #1539).
	age := func(t *testing.T, workerID string, d time.Duration) {
		t.Helper()
		if _, err := db.ExecContext(context.Background(), `UPDATE daemon_leader_locks
			SET acquired_at = acquired_at - make_interval(secs => $2), renewed_at = renewed_at - make_interval(secs => $2),
			    expires_at = expires_at - make_interval(secs => $2) WHERE worker_id = $1`, workerID, d.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	repotest.RunLeaderLockSuite(t, NewLeaderLockRepository(db.DB), age)
	repotest.RunLeaderLockBoundarySuite(t, NewLeaderLockRepository(db.DB), time.Microsecond, age)
}

func TestEntityMention_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunEntityMentionSuite(t, NewEntityMentionRepository(db.DB), NewKnowledgeEntityRepository(db.DB), seedChunkForSuite(db))
}

func TestExecutionHint_PostgresContract(t *testing.T) {
	repotest.RunExecutionHintSuite(t, NewExecutionHintRepository(newIntegrationDB(t).DB))
}

func TestExecutionQualityScore_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunExecutionQualityScoreSuite(t, NewExecutionQualityScoreRepository(db.DB), NewExecutionRepository(db.DB), NewTaskRepository(db.DB))
}

func TestMemorySearchStage_PostgresContract(t *testing.T) {
	repotest.RunMemorySearchStageSuite(t, NewMemorySearchStageRepository(newIntegrationDB(t).DB))
}

func TestOperatorProfile_PostgresContract(t *testing.T) {
	repotest.RunOperatorProfileSuite(t, NewOperatorProfileRepository(newIntegrationDB(t).DB))
}

func TestSecretRedactionAudit_PostgresContract(t *testing.T) {
	repotest.RunSecretRedactionAuditSuite(t, NewSecretRedactionAuditRepository(newIntegrationDB(t).DB))
}

func TestTaskCredential_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskCredentialSuite(t, NewTaskCredentialRepository(db.DB), NewTaskRepository(db.DB))
}

// TestLLMCallFailure_PostgresContract — the same contract on the production
// lane (GitHub #996).
func TestLLMCallFailure_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunLLMCallFailureSuite(t, NewLLMCallFailureRepository(db.DB), NewExecutionRepository(db.DB), NewTaskRepository(db.DB))
}

// TestLLMExchange_PostgresContract — the same contract on the production lane.
func TestLLMExchange_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunLLMExchangeSuite(t, NewLLMExchangeRepository(db.DB), NewExecutionRepository(db.DB), NewTaskRepository(db.DB))
}

func TestClassESlotSuite(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunClassESlotSuite(t, NewClassESlotRepository(db.DB))
}

func TestKeyClaimAttemptSuite(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunKeyClaimAttemptSuite(t, NewKeyClaimAttemptRepository(db.DB))
}

func TestPackageContributionSuite(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunPackageContributionSuite(t, NewPackageContributionRepository(db.DB))
}

func TestCredentialSessionSuite(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCredentialSessionSuite(t, NewUISessionRepository(db.DB), NewIdentityRepository(db.DB))
}

// TestMigration203_MarksExistingRowsAsPushed runs migration 203's Up text on
// rows written with pushed_state NULL (as they were before it) and checks
// the mapping — review-20260930-5e5d F1/F5 and -c6b5 F1: pending, and staged
// of a COMPLETED task, become pending_approval; staged of an unfinished task
// stays NULL; a task config takes its task's status. Up is idempotent
// (ADD COLUMN IF NOT EXISTS; updates only NULL rows), so it can be re-run.
func TestMigration203_MarksExistingRowsAsPushed(t *testing.T) {
	db := newIntegrationDB(t)
	var up string
	for _, m := range persistence.DefaultMigrations {
		if m.Version == 203 {
			up = m.Up
		}
	}
	if up == "" {
		t.Fatal("migration 203 not found")
	}
	task := "mig203-" + time.Now().Format("150405.000000")
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.DB.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO tasks (id, project_id, status, creation_source, created_at, updated_at) VALUES ($1, 'mig-p', 'COMPLETED', 'COMPANION', NOW(), NOW())`, task)
	mustExec(`INSERT INTO a2a_push_configs (task_id, url) VALUES ($1, 'https://h.example/x')`, task)
	for i, st := range []string{"pending", "staged", "executed"} {
		mustExec(`INSERT INTO broker_actions (action_id, project_id, task_id, api_key_id, workflow_id, action_kind, tool, args_json, args_sha256, status, created_at, expires_at)
			VALUES ($1, 'mig-p', $2, '', 'w', $3, 'mcp__w__t', '{}', 'h', $4, NOW(), NOW() + interval '1 hour')`,
			task+"-"+st, task, fmt.Sprintf("k%d", i), st)
	}
	running := task + "-run"
	mustExec(`INSERT INTO tasks (id, project_id, status, creation_source, created_at, updated_at) VALUES ($1, 'mig-p', 'RUNNING', 'COMPANION', NOW(), NOW())`, running)
	mustExec(`INSERT INTO broker_actions (action_id, project_id, task_id, api_key_id, workflow_id, action_kind, tool, args_json, args_sha256, status, created_at, expires_at)
		VALUES ($1, 'mig-p', $2, '', 'w', 'k', 'mcp__w__t', '{}', 'h', 'staged', NOW(), NOW() + interval '1 hour')`, task+"-staged-running", running)
	mustExec(`UPDATE broker_actions SET pushed_state = NULL WHERE task_id = $1`, running)
	mustExec(`UPDATE a2a_push_configs SET pushed_state = NULL WHERE task_id = $1`, task)
	mustExec(`UPDATE broker_actions SET pushed_state = NULL WHERE task_id = $1`, task)
	mustExec(up)

	var cfg sql.NullString
	if err := db.DB.QueryRow(`SELECT pushed_state FROM a2a_push_configs WHERE task_id = $1`, task).Scan(&cfg); err != nil || cfg.String != "COMPLETED" {
		t.Fatalf("config pushed_state = %v (%v), want COMPLETED", cfg, err)
	}
	for st, want := range map[string]sql.NullString{
		"pending":        {String: "pending_approval", Valid: true},
		"staged":         {String: "pending_approval", Valid: true}, // of a COMPLETED task (review-20260930-c6b5 F1)
		"staged-running": {},
		"executed":       {String: "executed", Valid: true},
	} {
		var got sql.NullString
		if err := db.DB.QueryRow(`SELECT pushed_state FROM broker_actions WHERE action_id = $1`, task+"-"+st).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: pushed_state = %v, want %v", st, got, want)
		}
	}
}

// GitHub #119 item 8: migration 220 is additive and idempotent, and never
// guesses the account of a standing grant written with the pre-220 columns.
func TestMigration220_IsAdditive(t *testing.T) {
	db := newIntegrationDB(t)
	tx, err := db.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	// A session-local shadow table protects the shared integration database.
	// Dropping the account columns makes the populated fixture genuinely
	// pre-220; ALTER TABLE resolves pg_temp first on this pinned connection.
	for _, q := range []string{
		`CREATE TEMP TABLE broker_standing_grants (LIKE public.broker_standing_grants INCLUDING ALL) ON COMMIT DROP`,
		`ALTER TABLE pg_temp.broker_standing_grants DROP COLUMN account_label`,
		`ALTER TABLE pg_temp.broker_standing_grants DROP COLUMN account_identity`,
		`SET LOCAL search_path = pg_temp`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var beforeColumns int
	if err := tx.QueryRow(`SELECT count(*) FROM pg_attribute WHERE attrelid = 'pg_temp.broker_standing_grants'::regclass AND attname IN ('account_label','account_identity') AND NOT attisdropped`).Scan(&beforeColumns); err != nil || beforeColumns != 0 {
		t.Fatalf("fixture has %d account columns before migration: %v", beforeColumns, err)
	}
	var up string
	for _, m := range persistence.DefaultMigrations {
		if m.Version == 220 {
			up = m.Up
		}
	}
	if up == "" {
		t.Fatal("migration 220 not found")
	}
	id := fmt.Sprintf("mig220-%d", time.Now().UnixNano())
	if _, err := tx.Exec(`INSERT INTO broker_standing_grants (id,project_id,namespace,workflow_id,action,key_paths,key_values,key_hash,max_uses,uses_left,expires_at,created_at,created_by,seed_action_id,reach_hash_at_creation,digest_through) VALUES ($1,'hermes--comms','hermes','reply','send','["to"]','sealed','hash',5,3,NOW()+INTERVAL '1 day',NOW(),'dev_a',$1,'reach',NOW())`, id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := tx.Exec(up); err != nil {
			t.Fatalf("migration 220 run %d: %v", i+1, err)
		}
	}
	got, err := NewBrokerGrantRepository(tx).Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountLabel != "" || got.AccountIdentity != "" || got.ProjectID != "hermes--comms" || got.Namespace != "hermes" || got.WorkflowID != "reply" || got.Action != "send" || got.KeyHash != "hash" || got.KeyValuesSealed != "sealed" || got.MaxUses != 5 || got.UsesLeft != 3 || got.CreatedBy != "dev_a" || got.SeedActionID != id || got.ReachHashAtCreation != "reach" || !got.Active || got.Paused || got.SuspendedAt != nil {
		t.Fatalf("migration changed legacy grant: %+v", got)
	}
}

func TestQueuedAction_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunQueuedActionSuite(t, NewBrokerActionRepository(db.DB), NewBrokerGrantRepository(db.DB), NewAccountTransitionRepository(db.DB))
}

// decorateStepOutcomes425 wraps a production outcome repository in the #425
// seam; both backends satisfy auditredact.StepOutcomeStore.
func decorateStepOutcomes425(inner persistence.ExecutionStepOutcomeRepository, det secrets.Detector) persistence.ExecutionStepOutcomeRepository {
	return auditredact.NewStepOutcomes(inner.(auditredact.StepOutcomeStore), det, nil, nil)
}

// GitHub #581 D5: the owner export registry.
func TestInstanceExportSuite(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunInstanceExportSuite(t, NewInstanceExportRepository(db.DB))
}

// GitHub #587: the instance's once-only milestones.
func TestInstanceMilestoneSuite(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunInstanceMilestoneSuite(t, NewInstanceMilestoneRepository(db.DB))
}

// TestAIOutputMarkRepository_PostgresContract — the EU AI Act Art 50(2)
// marking evidence (migration 243; GitHub #117), the suite that also runs on
// SQLite.
func TestAIOutputMarkRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "ai_output_marks", "ai_mark_keys")
	repotest.RunAIOutputMarkSuite(t, NewAIOutputMarkRepository(db.DB))
}

// TestFunnelRepository_PostgresContract — the trading entry funnel and its forward outcomes (GitHub
// #596), the suite that runs on both drivers.
func TestFunnelRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "trading_funnel_candidates")
	repotest.RunFunnelSuite(t, NewFunnelRepository(db.DB))
}

// TestBenchmarkCloseRepository_PostgresContract — benchmark session closes (GitHub #597), the suite that runs on
// both drivers.
func TestBenchmarkCloseRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "trading_benchmark_closes")
	repotest.RunBenchmarkCloseSuite(t, NewBenchmarkCloseRepository(db.DB))
}

// TestWithRefreshLock_SealPassLockName_Postgres — production 2026-10-31: the
// startup seal pass (#571, #578) locked on a reserved server name holding a
// NUL byte, which Postgres refuses in a text parameter ("invalid byte sequence
// for encoding UTF8: 0x00"). The pass never ran, OAuth tokens stayed unsealed
// and the read path refused them. The reserved name must lock on Postgres.
func TestWithRefreshLock_SealPassLockName_Postgres(t *testing.T) {
	db := newIntegrationDB(t)
	repo := NewMCPOAuthTokenRepository(db.DB)
	ran := false
	err := repo.WithRefreshLock(context.Background(), "", persistence.SealPassLockServer, "", func(context.Context) error {
		ran = true
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("the seal pass's lock must work on Postgres: ran=%v err=%v", ran, err)
	}
}

// TestShadowDecisionRepository_PostgresContract — the rule engine's shadow record (GitHub #598), the suite that
// runs on both drivers.
func TestShadowDecisionRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "trading_shadow_decisions")
	repotest.RunShadowDecisionSuite(t, NewShadowDecisionRepository(db.DB))
}

// TestCompanionHintRepository_PostgresContract — the companion hints' follow
// windows and last contact (GitHub #634 slice 2), the suite that runs on both
// drivers.
func TestCompanionHintRepository_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	resetSuiteTables(t, db, "companion_hint_windows", "companion_hint_clients")
	repotest.RunCompanionHintSuite(t, NewCompanionHintRepository(db.DB))
}

// TestTaskMessageNewest_464_PostgresContract — TaskMessageFilter.Newest
// (GitHub #464) on Postgres.
func TestTaskMessageNewest_464_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	id := fmt.Sprintf("t464-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.DB.Exec(`DELETE FROM task_messages WHERE task_id = $1`, id)
		_, _ = db.DB.Exec(`DELETE FROM tasks WHERE id = $1`, id)
	})
	repotest.RunTaskMessageNewestSuite(t, NewTaskRepository(db.DB), NewTaskMessageRepository(db.DB), id)
}

// GitHub #493 (knowledge-graph LLD §3.3d): the KG transient-failure count
// survives a restart, on the driver production runs.
func TestChunkGraphTransientFailure_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunChunkGraphTransientFailureSuite(t,
		func() persistence.ChunkGraphExtractionRepository { return NewChunkGraphExtractionRepository(db.DB) },
		seedChunkForSuite(db),
		func(ctx context.Context, id string) (int, error) {
			var n int
			err := db.QueryRowContext(ctx, `SELECT graph_transient_failures FROM project_memory_chunks WHERE id = $1`, id).Scan(&n)
			return n, err
		})
}

// TestTaskMessageIDs_670_PostgresContract — TaskMessageFilter.IDs (GitHub
// #670) on Postgres.
func TestTaskMessageIDs_670_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	id := fmt.Sprintf("t670-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM task_messages WHERE task_id IN ($1, $2)`, id, id+"-other")
		_, _ = db.Exec(`DELETE FROM tasks WHERE id IN ($1, $2)`, id, id+"-other")
	})
	repotest.RunTaskMessageIDsSuite(t, NewTaskRepository(db.DB), NewTaskMessageRepository(db.DB), id)
}

// TestTaskMessageAfter_679_PostgresContract — TaskMessageFilter.After
// follows the sort (GitHub #679) on Postgres.
func TestTaskMessageAfter_679_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	id := fmt.Sprintf("t679-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM task_messages WHERE task_id = $1`, id)
		_, _ = db.Exec(`DELETE FROM tasks WHERE id = $1`, id)
	})
	repotest.RunTaskMessageAfterSuite(t, NewTaskRepository(db.DB), NewTaskMessageRepository(db.DB), id)
}

// TestCompanionEventSites_PostgresContract runs the GitHub #1115 stage 2b
// write sites (broker action, run and inbox events) on the production lane.
func TestCompanionEventSites_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCompanionEventSitesSuite(t, repotest.CompanionEventSitesHarness{
		Events:  NewCompanionEventRepository(db.DB),
		Actions: NewBrokerActionRepository(db.DB),
		Grants:  NewBrokerGrantRepository(db.DB),
		Epochs:  NewAccountTransitionRepository(db.DB),
		Tasks:   NewTaskRepository(db.DB),
	})
}

// TestExternalWaitScan_1248_PostgresContract — GitHub #1248, the Postgres half
// of the external-wait and closure-grace scans (see the SQLite twin).
func TestExternalWaitScan_1248_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	msgs := NewTaskMessageRepository(db.DB)
	repotest.RunExternalWaitScanSuite(t, NewTaskRepository(db.DB),
		func(tasks persistence.TaskRepository) func() {
			m := scheduler.NewExternalWaitMonitor(tasks, tasks, msgs, nil, 50*time.Millisecond, zerolog.Nop())
			m.Start(context.Background())
			return m.Stop
		},
		func(q string) error { _, err := db.DB.Exec(q); return err })
}

// TestMissions_PostgresContract runs the missions suite (GitHub #1230) on the
// production lane.
func TestMissions_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunMissionSuite(t, NewMissionRepository(db.DB), repotest.MissionHarness{DB: db.DB, On: NewMissionRepository,
		Usage: NewTaskLLMUsageRepository(db.DB), Steps: NewExecutionStepOutcomeRepository(db.DB),
		Tasks: func(x persistence.DBTX) persistence.TaskRepository { return NewTaskRepository(x) }})
}

// TestTaskChatMessages_1382_PostgresContract: the messages about tasks (GitHub
// #1382), on PostgreSQL.
func TestTaskChatMessages_1382_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	tasks := NewTaskRepository(db.DB)
	ids := [2]string{"task_1382_a", "task_1382_b"}
	clean := func() {
		for _, id := range ids {
			_ = tasks.Delete(context.Background(), id)
		}
	}
	clean()
	t.Cleanup(clean)
	for _, id := range ids {
		if err := tasks.Create(context.Background(), &persistence.Task{ID: id, ProjectID: "p-1382", Status: persistence.TaskStatusQueued, Payload: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	repotest.RunTaskChatMessageSuite(t, persistence.NewTaskChatMessages(db.DB), ids[0], ids[1], func() {
		if err := tasks.Delete(context.Background(), ids[0]); err != nil {
			t.Fatal(err)
		}
	})
}

// TestTaskEndNotices_1520_PostgresContract: which ends were told (GitHub #1520),
// on PostgreSQL.
func TestTaskEndNotices_1520_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskEndNoticeSuite(t, persistence.NewTaskEndNotices(db.DB), NewTaskRepository(db.DB), NewA2APushConfigRepository(db.DB))
}

// TestBrokerKeySchedule_PostgresContract: the schedules broker keys propose
// (GitHub #1155), on PostgreSQL.
func TestBrokerKeySchedule_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunBrokerKeyScheduleSuite(t, NewBrokerKeyScheduleRepository(db.DB), NewAPIKeyRepository(db.DB))
}

// TestQuality1349_Postgres: the same aggregates on the Postgres lane.
func TestQuality1349_Postgres(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunQualitySuite(t, repotest.QualityHarness{Quality: NewQualityRepository(db.DB), Tasks: NewTaskRepository(db.DB),
		Outcomes: NewExecutionStepOutcomeRepository(db.DB), Usage: NewTaskLLMUsageRepository(db.DB)})
}

// TestWorkflowPreview_PostgresContract: the previews' record (GitHub #992).
func TestWorkflowPreview_PostgresContract(t *testing.T) {
	repotest.RunWorkflowPreviewSuite(t, NewWorkflowPreviewRepository(newIntegrationDB(t).DB))
}

// TestUntestedReads_PostgresContract (GitHub #1665): the same figures on both
// drivers.
func TestUntestedReads_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	tasks := NewTaskRepository(db.DB)
	repotest.RunProjectHealthSuite(t, NewExecutionRepository(db.DB), tasks)
	repotest.RunTaskBudgetSuite(t, NewTaskLLMUsageRepository(db.DB), tasks)
}

// TestPostgresOnlyReads_Contract (GitHub #1665): self-healing and proposal
// edits exist on Postgres only; the SQLite stubs are in stub_contract_test.go.
func TestPostgresOnlyReads_Contract(t *testing.T) {
	db := newIntegrationDB(t)
	triggers := NewWorkflowHealingTriggerRepository(db.DB)
	t.Run("healing_triggers", func(t *testing.T) { repotest.RunHealingTriggerSuite(t, triggers) })
	t.Run("healing_overrides", func(t *testing.T) { repotest.RunHealingOverrideSuite(t, NewWorkflowHealingOverrideRepository(db.DB)) })
	t.Run("healing_begin_trial", func(t *testing.T) {
		repotest.RunHealingBeginTrialSuite(t, NewWorkflowHealingCandidateRepository(db.DB), triggers)
	})
	t.Run("proposal_edit", func(t *testing.T) { repotest.RunWorkflowProposalEditSuite(t, NewWorkflowProposalRepository(db.DB)) })
}
