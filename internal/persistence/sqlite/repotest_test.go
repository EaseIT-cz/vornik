package sqlite_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/scheduler"
	"vornik.io/vornik/internal/secrets"
)

// newTestDB spins up a fresh in-memory SQLite database, applies the
// consolidated schema, and returns the *sqlite.DB. Each test case
// gets its own isolated database so cross-test row leakage is
// impossible — at the cost of paying the schema-apply once per
// suite, which is microseconds on :memory:.
func newTestDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db := sqlitetest.Memory(t)
	return db
}

// TestTaskWatcherRepository_Contract runs the backend-agnostic suite
// against the SQLite implementation. A failure here means SQLite has
// diverged from the protocol contract — fix the SQLite side, not the
// suite.
func TestTaskWatcherRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskWatcherSuite(t, sqlite.NewTaskWatcherRepository(db.DB))
}

// TestSkillRepository_Contract — knowledge-skill store. Both backends
// must agree on scope isolation, the version-bump-on-edit upsert, and
// the maturity/role list filters.
func TestSkillRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunSkillSuite(t, sqlite.NewSkillRepository(db.DB))
}

// TestProposalRepository_Contract — the control-plane proposal ledger
// contract (LLD 2026-07-07-control-plane-design, Phase 1): create/get/list,
// the 64 KiB field cap, guarded DRAFT→APPROVED/REJECTED transitions, and the
// no-self-approval constraint.
func TestProposalRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunProposalSuite(t, sqlite.NewProposalRepository(db.DB))
	repotest.RunProposalObservationSuite(t, sqlite.NewProposalRepository(db.DB))
}

// TestApplyJournalRepository_Contract — the durable multi-file config apply
// record (LLD 2026-09-13 config-apply-journal §2/§3). Takes the proposal
// ledger too: MarkAppliedWithLedger's atomicity across both tables is the
// property the suite pins.
func TestApplyJournalRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunApplyJournalSuite(t, sqlite.NewApplyJournalRepository(db.DB), sqlite.NewProposalRepository(db.DB))
}

// TestConfigApplyJournal_PartialIndexes_SQLite pins the two partial indexes
// the journal's correctness rests on: "one open journal per proposal"
// (UNIQUE WHERE terminal_at IS NULL) and the open-row scan the reconciler
// uses. A plain index here would let a retry prepare a second open row.
func TestConfigApplyJournal_PartialIndexes_SQLite(t *testing.T) {
	db := newTestDB(t)
	for name, wantUnique := range map[string]bool{
		"uq_config_apply_journal_open_proposal": true,
		"idx_config_apply_journal_open":         false,
		"uq_cp_proposals_idempotency_key":       true,
	} {
		var sqlText string
		err := db.DB.QueryRowContext(context.Background(), `
			SELECT sql FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&sqlText)
		if err != nil {
			t.Fatalf("index %s lookup: %v", name, err)
		}
		if !strings.Contains(sqlText, "IS NULL") && !strings.Contains(sqlText, "IS NOT NULL") {
			t.Fatalf("%s is not a partial index: %q", name, sqlText)
		}
		if strings.Contains(sqlText, "UNIQUE") != wantUnique {
			t.Fatalf("%s uniqueness = %v, want %v: %q", name, !wantUnique, wantUnique, sqlText)
		}
	}
}

// TestCostTuningCanaryRepository_Contract — the cost/quality canary guard's row
// store (design 2026-07-24 §4.3). Both backends must agree on the open/finalize
// lifecycle, the cooldown query keyed (swarm,role,knob), and the baseline JSON
// round-trip.
func TestCostTuningCanaryRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCostTuningCanarySuite(t, sqlite.NewCostTuningCanaryRepository(db.DB))
}

// TestCostAutoApplyTrust_Contract — the cost-auto-apply trust primitives that
// span the canary + proposal repos (auto-apply design D1/D8): LastApplyActorForKnob
// (join) and StagePreApplySnapshot.
func TestCostAutoApplyTrust_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCostAutoApplyTrustSuite(t, sqlite.NewCostTuningCanaryRepository(db.DB), sqlite.NewProposalRepository(db.DB))
}

// TestCostTuningCanaries_PartialIndex_SQLite asserts the WHERE status='open'
// partial index exists on the SQLite side too (design I5 parity — SQLite
// supports partial indexes).
func TestCostTuningCanaries_PartialIndex_SQLite(t *testing.T) {
	db := newTestDB(t)
	var sqlText string
	err := db.DB.QueryRowContext(context.Background(), `
		SELECT sql FROM sqlite_master
		WHERE type='index' AND name='idx_cost_tuning_canaries_open'`).Scan(&sqlText)
	if err != nil {
		t.Fatalf("partial index lookup: %v", err)
	}
	if !strings.Contains(sqlText, "status") || !strings.Contains(sqlText, "'open'") {
		t.Fatalf("idx_cost_tuning_canaries_open is not the expected partial index: %q", sqlText)
	}
}

// TestExecutionInjectedSkillRepository_Contract — the execution→skill
// association backing the maturity engine's "worked" credit.
func TestExecutionInjectedSkillRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExecutionInjectedSkillSuite(t, sqlite.NewExecutionInjectedSkillRepository(db.DB))
}

// TestToolAuditRepository_Contract — same shape, on tool_audit_log.
func TestToolAuditRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunToolAuditSuite(t, sqlite.NewToolAuditRepository(db.DB))
}

func TestRecoveryEventRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunRecoveryEventSuite(t, sqlite.NewRecoveryEventRepository(db.DB))
}

// TestArtifactRepository_Contract — same shape, on artifacts.
func TestArtifactRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunArtifactSuite(t, sqlite.NewArtifactRepository(db.DB))
}

// TestTaskRepository_Contract — same shape, on the tasks table
// including the lease lifecycle. Lease semantics under SQLite
// serialize via BEGIN IMMEDIATE rather than running in parallel
// (no SKIP LOCKED in SQLite), but the correctness contract holds:
// concurrent callers each get a distinct task or ErrNoTasksAvailable.
func TestTaskRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskRepositorySuite(t, sqlite.NewTaskRepository(db.DB))
}

// TestTaskRepository_CountMirrorsList — GitHub #411: Count is the denominator
// the /ui/tasks "Showing X–Y of M" line prints, so it must select what List
// selects for every TaskFilter field. The Postgres half runs the same suite.
func TestTaskRepository_CountMirrorsList(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskCountMirrorsListSuite(t, sqlite.NewTaskRepository(db.DB))
	repotest.RunTaskTypeFilterSuite(t, sqlite.NewTaskRepository(db.DB))
	repotest.RunTaskIdempotencySuite(t, sqlite.NewTaskRepository(db.DB))
}

// TestAPIKeyRepository_Contract — security-critical lookup contract.
// Both backends must agree on revoked / expired filtering.
func TestAPIKeyRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunAPIKeyRepositorySuite(t, sqlite.NewAPIKeyRepository(db.DB))
}

// TestIdentityRepository_Contract — identity-core contract (Postgres
// migration 90; SQLite parity 2026-09-13, config-assistant plan §2 /
// review R1). The resolver suite and the admin suite run on SEPARATE
// databases: the admin suite's last-admin case needs a store with no
// other enabled admin, and the resolver suite leaves admin members behind.
func TestIdentityRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunIdentityRepositorySuite(t, sqlite.NewIdentityRepository(db.DB))
}

// TestOperatorIdentityLinkRepository_Contract runs the shared suite. It exists
// because the two drivers disagreed twice on this repository in one night —
// on linked_at and on ListForOperator's ordering — after its SQLite half had
// been a no-op stub for months.
// TestAPIKeyAttributable_Contract — the per-task filter that makes the §5.4
// attribution picker usable, pinned on both drivers.
func TestAPIKeyAttributable_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunAPIKeyAttributableSuite(t, sqlite.NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyDeleteRetiredSuite(t, sqlite.NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyRepoScopeSuite(t, sqlite.NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyBudgetCapSuite(t, sqlite.NewAPIKeyRepository(db.DB))
	repotest.RunAPIKeyAllowedWorkflowsSuite(t, sqlite.NewAPIKeyRepository(db.DB), func(id, raw string) error {
		_, err := db.ExecContext(context.Background(), `UPDATE api_keys SET allowed_workflows = $1 WHERE id = $2`, raw, id)
		return err
	})
}

func TestOperatorIdentityLinkRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunOperatorIdentityLinkSuite(t, sqlite.NewOperatorIdentityLinkRepository(db.DB))
	adminDB := newTestDB(t)
	repotest.RunIdentityAdminSuite(t, sqlite.NewIdentityRepository(adminDB.DB), sqlite.NewUISessionRepository(adminDB.DB))
}

// TestLinkCodeRepository_Contract — the self-service channel-link codes of
// oidc-identity-permissions-design §5.2. The table shipped with the identity
// core and had no producer or consumer until Phase 4. Same suite the Postgres
// lane runs, because single-use consumption is a security property and a
// repository that got it right on one backend only would be worse than
// useless.
func TestLinkCodeRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunLinkCodeSuite(t, sqlite.NewLinkCodeRepository(db.DB), sqlite.NewIdentityRepository(db.DB))
}

// TestUISessionRepository_Contract — browser login sessions (migration 91;
// SQLite parity 2026-09-13). Same suite the Postgres lane runs.
func TestUISessionRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunUISessionSuite(t, sqlite.NewUISessionRepository(db.DB), sqlite.NewIdentityRepository(db.DB))
}

// TestIdentityRepository_AccessRevokedMarker pins the R3 marker
// (2026-09-13 config-assistant review: "bootstrap must not re-grant
// deliberately revoked access"): RemoveUserAccess stamps
// users.access_revoked_at, SetUserAccess clears it. The interface has no
// reader yet (the EE provisioning path adds one), so this reads the
// column directly.
func TestIdentityRepository_AccessRevokedMarker(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewIdentityRepository(db.DB)
	ctx := context.Background()
	mk := func(id string) {
		if err := repo.CreateUser(ctx, &persistence.User{ID: id, DisplayName: id, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("CreateUser(%s): %v", id, err)
		}
	}
	revoked := func(id string) bool {
		var v bool
		if err := db.DB.QueryRowContext(ctx, `SELECT access_revoked_at IS NOT NULL FROM users WHERE id = ?`, id).Scan(&v); err != nil {
			t.Fatalf("read marker: %v", err)
		}
		return v
	}
	mk("adm") // keeps the last-admin guard quiet
	if err := repo.SetUserAccess(ctx, "adm", "admin", nil); err != nil {
		t.Fatalf("SetUserAccess(adm): %v", err)
	}
	mk("u1")
	if revoked("u1") {
		t.Fatal("fresh user carries the marker")
	}
	if err := repo.RemoveUserAccess(ctx, "u1"); err != nil { // no backing group yet
		t.Fatalf("RemoveUserAccess(no backing group): %v", err)
	}
	if !revoked("u1") {
		t.Fatal("RemoveUserAccess without a backing group did not stamp the marker")
	}
	if err := repo.SetUserAccess(ctx, "u1", "user", []string{"*"}); err != nil {
		t.Fatalf("SetUserAccess: %v", err)
	}
	if revoked("u1") {
		t.Fatal("SetUserAccess did not clear the marker")
	}
	if err := repo.RemoveUserAccess(ctx, "u1"); err != nil {
		t.Fatalf("RemoveUserAccess: %v", err)
	}
	if !revoked("u1") {
		t.Fatal("RemoveUserAccess did not stamp the marker")
	}
}

// TestTaskLLMUsageRepository_Contract — financial cost accounting.
// Both backends must agree on aggregator totals.
func TestTaskLLMUsageRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskLLMUsageSuite(t, sqlite.NewTaskLLMUsageRepository(db.DB))
}

// TestAutonomyEvaluationRepository_Contract — per-tick autonomy
// audit; both backends must agree on group-by-outcome totals.
func TestAutonomyEvaluationRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunAutonomyEvaluationSuite(t, sqlite.NewAutonomyEvaluationRepository(db.DB))
}

// TestInstinctRepository_Contract — continuous-learning instinct layer
// (migrations 85/86). Both backends must agree on the upsert dedup,
// evidence idempotency, count-derivation, and retire semantics.
func TestInstinctRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunInstinctSuite(t, sqlite.NewInstinctRepository(db.DB))
}

// TestInstinctLiftRepository_Contract — lift-measurement snapshot store
// (migration 128). Both backends must agree on the upsert/get round-trip
// and the empty-input no-SQL short circuit.
func TestInstinctLiftRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunInstinctLiftSuite(t, sqlite.NewInstinctLiftRepository(db.DB), sqlite.NewInstinctRepository(db.DB),
		sqlite.NewExecutionStepOutcomeRepository(db.DB), sqlite.NewTaskRepository(db.DB), sqlite.NewWorkflowProposalRepository(db.DB))
}

// TestReplayExclusion_Contract_1077 — a counterfactual replay teaches
// nothing (GitHub #1077). Same suite that runs against Postgres.
func TestReplayExclusion_Contract_1077(t *testing.T) {
	db := newTestDB(t)
	repotest.RunReplayExclusionSuite(t, repotest.ReplayExclusionRepos{
		Tasks: sqlite.NewTaskRepository(db.DB), Outcomes: sqlite.NewExecutionStepOutcomeRepository(db.DB),
		Retrieval: sqlite.NewMemoryRetrievalAuditRepository(db.DB), Instincts: sqlite.NewInstinctRepository(db.DB),
		Lift: sqlite.NewInstinctLiftRepository(db.DB), Verdicts: sqlite.NewTaskJudgeVerdictRepository(db.DB),
	})
}

// TestTradingOrderRepository_Contract — broker audit channel +
// load-bearing identity-mismatch safeguard against the NVDA
// corruption class.
func TestTradingOrderRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTradingOrderSuite(t, sqlite.NewTradingOrderRepository(db.DB))
}

// TestWebhookEventRepository_Contract — webhook audit table.
func TestWebhookEventRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunWebhookEventSuite(t, sqlite.NewWebhookEventRepository(db.DB))
}

// TestTaskScratchpadRepository_Contract — single-row-per-task upsert.
func TestTaskScratchpadRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskScratchpadSuite(t,
		sqlite.NewTaskScratchpadRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

// TestTelegramThreadRepository_Contract — forum-topic mapping +
// uniqueness on (chat_id, thread_id).
func TestTelegramThreadRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTelegramThreadSuite(t,
		sqlite.NewTelegramThreadRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

// TestIntentVerdictRepository_Contract — two-tier verdict persistence.
func TestIntentVerdictRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunIntentVerdictSuite(t, sqlite.NewIntentVerdictRepository(db.DB))
}

// TestTaskJudgeVerdictRepository_Contract — one verdict per task +
// idempotency.
func TestTaskJudgeVerdictRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskJudgeVerdictSuite(t,
		sqlite.NewTaskJudgeVerdictRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

// TestTaskJudgeVerdictSchema_Contract_1090 — the schema refuses a second
// verdict row for one task (GitHub #1090).
func TestTaskJudgeVerdictSchema_Contract_1090(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskJudgeVerdictSchemaSuite(t, sqlite.NewTaskRepository(db.DB),
		func(ctx context.Context, id, taskID, projectID string) error {
			_, err := db.ExecContext(ctx, `INSERT INTO task_judge_verdicts (id, project_id, task_id, role, model, verdict, recorded_at)
				VALUES (?, ?, ?, 'judge', 'm', 'pass', ?)`, id, projectID, taskID, persistence.SQLiteTime(time.Now().UTC()))
			if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: task_judge_verdicts.task_id") {
				return persistence.ErrDuplicateKey
			}
			return err
		})
}

// TestTaskPostMortemRepository_Contract — last-write-wins upsert.
func TestTaskPostMortemRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskPostMortemSuite(t,
		sqlite.NewTaskPostMortemRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

// TestMemoryRetrievalAuditRepository_Contract — Record-only contract.
// FeedbackStats + UnretrievedChunkIDs stay per-backend (need
// project_memory_chunks seed).
func TestMemoryRetrievalAuditRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunMemoryRetrievalAuditSuite(t, sqlite.NewMemoryRetrievalAuditRepository(db.DB))
}

// #617 slice 2: the corpus-walk count per A2A caller key.
func TestA2AKeyRetrieval_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunA2AKeyRetrievalSuite(t, sqlite.NewMemoryRetrievalAuditRepository(db.DB),
		sqlite.NewTaskRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB))
}

// #858: the chunks each recall of a task returned. SQLite keeps no class.
func TestStepRecallChunks_Contract(t *testing.T) {
	db := newTestDB(t)
	seed := func(t *testing.T, id, projectID, _ string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO project_memory_chunks (id, project_id, created_at) VALUES (?, ?, ?)`,
			id, projectID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	repotest.RunStepRecallChunksSuite(t, sqlite.NewMemoryRetrievalAuditRepository(db.DB), seed, false)
}

// Round-2 trading-event contracts.
func TestTradingFillRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTradingFillSuite(t,
		sqlite.NewTradingFillRepository(db.DB),
		sqlite.NewTradingOrderRepository(db.DB))
}
func TestTradingSafetyEventRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTradingSafetyEventSuite(t, sqlite.NewTradingSafetyEventRepository(db.DB))
}
func TestTradingSnapshotRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTradingSnapshotSuite(t, sqlite.NewTradingSnapshotRepository(db.DB))
}

// Round-3 memory + KG contracts.
func TestExecutionStepOutcomeRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExecutionStepOutcomeSuite(t, sqlite.NewExecutionStepOutcomeRepository(db.DB))
}
func TestKnowledgeEntityRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunKnowledgeEntitySuite(t, sqlite.NewKnowledgeEntityRepository(db.DB))
}
func TestKnowledgeEdgeRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunKnowledgeEdgeSuite(t,
		sqlite.NewKnowledgeEdgeRepository(db.DB),
		sqlite.NewKnowledgeEntityRepository(db.DB))
}
func TestMemoryQuarantineRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunMemoryQuarantineSuite(t,
		sqlite.NewMemoryQuarantineRepository(db.DB),
		sqlite.NewArtifactRepository(db.DB))
}
func TestCorpusEpochRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCorpusEpochSuite(t, sqlite.NewCorpusEpochRepository(db.DB))
}
func TestIngestQueueRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunIngestQueueSuite(t,
		sqlite.NewIngestQueueRepository(db.DB),
		sqlite.NewArtifactRepository(db.DB))
}

// Round-4: Execution + ExtractedDocument + MemoryIngestAudit
// coverage closes the highest-leverage repotest gaps identified
// in the pre-refactor coverage audit (2026-05-28).
func TestExecutionRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExecutionRepositorySuite(t,
		sqlite.NewExecutionRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}
func TestExtractedDocumentRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExtractedDocumentSuite(t, sqlite.NewExtractedDocumentRepository(db.DB))
}
func TestMemoryIngestAuditRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunMemoryIngestAuditSuite(t, sqlite.NewMemoryIngestAuditRepository(db.DB))
}

// Coverage-gap sweep (2026-06-18): three repos whose SQLite side is a
// real durable implementation and so prove the same backend-agnostic
// contract the Postgres side does. (The other five gap repos are
// Postgres-only — their SQLite stubs are asserted in
// stub_contract_test.go instead.)
func TestA2APushConfigRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunA2APushConfigSuite(t, sqlite.NewA2APushConfigRepository(db.DB))
}
func TestBudgetReservationRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunBudgetReservationSuite(t, sqlite.NewBudgetReservationRepository(db.DB))
}
func TestProjectWizardSessionRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunProjectWizardSessionSuite(t, sqlite.NewProjectWizardSessionRepository(db.DB))
}
func TestInstallationOnboardingSessionRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunInstallationOnboardingSessionSuite(t, sqlite.NewInstallationOnboardingSessionRepository(db.DB))
}
func TestFixItSessionRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunFixItSessionSuite(t, sqlite.NewFixItSessionRepository(db.DB))
}

// TestExecutionNarrationRepository_Contract — the narrator worker's
// persisted story (Narrated Execution Phase 2.1). Both backends must
// agree on per-execution seq assignment + list ordering.
func TestExecutionNarrationRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExecutionNarrationSuite(t, sqlite.NewExecutionNarrationRepository(db.DB),
		sqlite.NewExecutionRepository(db.DB), sqlite.NewTaskRepository(db.DB))
}

// TestPendingOutcomeBackstop_Contract — the pending_validation backstop
// (2026-08-18): a row under an already-terminal execution must never stay
// pending_validation, while a live or just-terminal execution's rows are left
// for their own consumer/terminal path to finalize.
// TestStuckStepOutcome_Contract — the watchdog's step row and its duplicate
// guard (outcome-quality-design §S8.8, GitHub #369).
func TestStuckStepOutcome_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunStuckStepOutcomeSuite(t,
		sqlite.NewExecutionStepOutcomeRepository(db.DB),
		sqlite.NewExecutionRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

func TestPendingOutcomeBackstop_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunPendingOutcomeBackstopSuite(t,
		sqlite.NewExecutionStepOutcomeRepository(db.DB),
		sqlite.NewExecutionRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

func TestStepLatency_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunStepLatencySuite(t,
		sqlite.NewExecutionStepOutcomeRepository(db.DB),
		sqlite.NewExecutionRepository(db.DB),
		sqlite.NewTaskRepository(db.DB))
}

// TestChannelDisclosureRepository_Contract — the EU AI Act Art 50 disclosure
// record (migration 139). Unlike ChannelSessionRepository, the SQLite side is
// a real implementation, not a no-op stub: this table is the Art 99 evidence
// trail and a stub would leave single-node deployments unable to prove they
// disclosed. The shared suite runs against Postgres too.
func TestChannelDisclosureRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunChannelDisclosureSuite(t, sqlite.NewChannelDisclosureRepository(db.DB))
}

// TestForgePRReviewStateRepository_Contract — per-PR re-review state
// (migration 171). Durable on SQLite, not a stub: the ABSORBING claim is what
// stops a push burst enqueueing one review per push, so a no-op here would
// silently restore the cost multiplier on every single-node deployment. The
// shared suite runs against Postgres too.
func TestForgePRReviewStateRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunForgePRReviewStateSuite(t, sqlite.NewForgePRReviewStateRepository(db.DB))
}

// TestOpenCheckpointRepair_Contract — a dangling tasks.open_checkpoint_id must
// not survive the read that reports it missing.
//
// This backend is where it can actually happen: sqlite runs with
// foreign_keys(OFF) (sqlite.go), so deleting a checkpoint message leaves the
// pointer behind, where postgres's ON DELETE SET NULL clears it. The shared
// suite runs against Postgres too, asserting the same OBSERVABLE contract each
// backend reaches by its own route.
func TestOpenCheckpointRepair_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunOpenCheckpointRepairSuite(t,
		sqlite.NewTaskMessageRepository(db.DB),
		sqlite.NewTaskRepository(db.DB),
		func(id string) error {
			_, err := db.Exec(`DELETE FROM task_messages WHERE id = ?`, id)
			return err
		},
	)
}

// TestChatMemoryWriteConfirmationRepository_Contract — the shared-scope memory-write
// confirmation two-step (chat memory-write design §5.3). Real durable implementations on
// SQLite, not stubs: a shared write cannot authorize without a persisted acknowledgement. The
// shared suite runs against Postgres too, so a dialect divergence surfaces as a test failure.
func TestChatMemoryWriteConfirmationRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunChatMemoryWriteConfirmationSuite(t,
		sqlite.NewChatMemoryWriteConfirmationRepository(db.DB),
		sqlite.NewChatMemoryWriteAuditRepository(db.DB))
}

// TestMCPOAuthTokenRepository_Contract — the MCP OAuth token store (MCP server authentication
// design §6). The rotation guard and the daemon-scope key are the properties worth pinning on
// both backends; this is the SQLite half.
func TestMCPOAuthTokenRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunMCPOAuthTokenSuite(t, sqlite.NewMCPOAuthTokenRepository(db.DB))
	repotest.RunMCPOAuthOwnerSuite(t, sqlite.NewMCPOAuthTokenRepository(db.DB)) // #571 U3b
	// Plan P4.4: the agent sealing wrapper over this driver.
	repotest.RunSealedMCPOAuthTokenSuite(t, sealedTokens(t, sqlite.NewMCPOAuthTokenRepository(db.DB)), sqlite.NewMCPOAuthTokenRepository(db.DB))
}

// TestExecutionToolGrantRepository_Contract — per-execution tool grants (registry
// design §10.1-§10.4). The store carries a privilege decision, so both backends must
// agree that a REFUSED grant never becomes current, that a superseding grant appends
// rather than replaces, and that escalations count refused attempts.
func TestExecutionToolGrantRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExecutionToolGrantSuite(t, sqlite.NewExecutionToolGrantRepository(db.DB))
}

// TestProjectFirstSeen_Contract — the ledger behind project_created telemetry.
// CE defaults to SQLite, and the adoption gap this closes is largest exactly
// where CE deployments live, so this lane is the one that matters most.
func TestProjectFirstSeen_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunProjectFirstSeenSuite(t, sqlite.NewProjectFirstSeenRepository(db.DB))
}

// TestStepPrompt_Contract — the content-addressed step-prompt store and the
// hashes on the outcome row (step-prompt persistence design §4).
func TestStepPrompt_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunStepPromptSuite(t, sqlite.NewStepPromptRepository(db.DB), sqlite.NewExecutionStepOutcomeRepository(db.DB))
}

// TestStepOutcomeSeam425_SQLite — the write-time secret seam on
// execution_step_outcomes.hallucination_signals (GitHub #425, chat-audit
// retention and redaction design §11.2.1).
func TestStepOutcomeSeam425_SQLite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunStepOutcomeSeamSuite(t, sqlite.NewExecutionStepOutcomeRepository(db.DB), decorateStepOutcomes425)
}

// seedChunkForSuite is the SQLite half of repotest.SeedChunk: chunks are
// cross-table state with backend-specific required columns, so each contract
// file supplies its own raw insert (backend-contract coverage design §8).
func seedChunkForSuite(db *sqlite.DB) repotest.SeedChunk {
	return func(ctx context.Context, id, projectID, content string, needsExtraction bool, createdAt time.Time) error {
		flag := 0
		if needsExtraction {
			flag = 1
		}
		_, err := db.ExecContext(ctx, `INSERT INTO project_memory_chunks
			(id, project_id, content, content_hash, needs_graph_extraction, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, id, projectID, content, "h-"+id, flag, createdAt.UTC().Format(time.RFC3339Nano))
		return err
	}
}

// The thirteen dual-backend repositories the coverage gate listed on
// 2026-09-04 with no shared suite (backend-contract coverage design §8). Each
// test below deletes one line from cmd/lint-lld-contracts/repo_backend_allowlist.txt.
func TestAdminAudit_Contract(t *testing.T) {
	repotest.RunAdminAuditSuite(t, sqlite.NewAdminAuditRepository(newTestDB(t).DB))
}

func TestCapabilityUsage_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCapabilityUsageSuite(t, sqlite.NewCapabilityUsageRepository(db.DB), sqlite.NewTaskRepository(db.DB))
}

func TestChatAudit_Contract(t *testing.T) {
	repotest.RunChatAuditSuite(t, sqlite.NewChatAuditRepository(newTestDB(t).DB))
}

func TestChunkGraphExtraction_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunChunkGraphExtractionSuite(t, sqlite.NewChunkGraphExtractionRepository(db.DB), seedChunkForSuite(db), db.DB)
}

// Knowledge-graph LLD §3.3b (after #284): targeted re-flag of quarantined chunks.
func TestChunkGraphQuarantineReflag_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunChunkGraphQuarantineReflagSuite(t, sqlite.NewChunkGraphExtractionRepository(db.DB), seedChunkForSuite(db),
		func(ctx context.Context, id string) (bool, int, error) {
			var needs, attempts int
			err := db.QueryRowContext(ctx, `SELECT needs_graph_extraction, graph_extraction_attempts
				FROM project_memory_chunks WHERE id = ?`, id).Scan(&needs, &attempts)
			return needs == 1, attempts, err
		})
}

func TestClusterNode_Contract(t *testing.T) {
	repotest.RunClusterNodeSuite(t, sqlite.NewClusterNodeRepository(newTestDB(t).DB))
}

func TestLeaderLock_Contract(t *testing.T) {
	repotest.RunLeaderLockSuite(t, sqlite.NewLeaderLockRepository(newTestDB(t).DB), nil)
	repotest.RunLeaderLockBoundarySuite(t, sqlite.NewLeaderLockRepository(newTestDB(t).DB), time.Microsecond, nil)
}

func TestEntityMention_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunEntityMentionSuite(t, sqlite.NewEntityMentionRepository(db.DB), sqlite.NewKnowledgeEntityRepository(db.DB), seedChunkForSuite(db))
}

func TestExecutionHint_Contract(t *testing.T) {
	repotest.RunExecutionHintSuite(t, sqlite.NewExecutionHintRepository(newTestDB(t).DB))
}

func TestExecutionQualityScore_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunExecutionQualityScoreSuite(t, sqlite.NewExecutionQualityScoreRepository(db.DB), sqlite.NewExecutionRepository(db.DB), sqlite.NewTaskRepository(db.DB))
}

func TestMemorySearchStage_Contract(t *testing.T) {
	repotest.RunMemorySearchStageSuite(t, sqlite.NewMemorySearchStageRepository(newTestDB(t).DB))
}

func TestOperatorProfile_Contract(t *testing.T) {
	repotest.RunOperatorProfileSuite(t, sqlite.NewOperatorProfileRepository(newTestDB(t).DB))
}

func TestSecretRedactionAudit_Contract(t *testing.T) {
	repotest.RunSecretRedactionAuditSuite(t, sqlite.NewSecretRedactionAuditRepository(newTestDB(t).DB))
}

func TestTaskCredential_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskCredentialSuite(t, sqlite.NewTaskCredentialRepository(db.DB), sqlite.NewTaskRepository(db.DB))
}

// TestLLMCallFailure_Contract — the failed model calls of an execution
// (GitHub #996).
func TestLLMCallFailure_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunLLMCallFailureSuite(t, sqlite.NewLLMCallFailureRepository(db.DB), sqlite.NewExecutionRepository(db.DB), sqlite.NewTaskRepository(db.DB))
}

// TestLLMExchange_Contract — the recorded model exchanges of an agent step
// (llm-exchange record/replay design §3).
func TestLLMExchange_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunLLMExchangeSuite(t, sqlite.NewLLMExchangeRepository(db.DB), sqlite.NewExecutionRepository(db.DB), sqlite.NewTaskRepository(db.DB))
}

func TestClassESlotSuite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunClassESlotSuite(t, sqlite.NewClassESlotRepository(db.DB))
}

func TestKeyClaimAttemptSuite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunKeyClaimAttemptSuite(t, sqlite.NewKeyClaimAttemptRepository(db.DB))
}

func TestPackageContributionSuite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunPackageContributionSuite(t, sqlite.NewPackageContributionRepository(db.DB))
}

func TestCredentialSessionSuite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCredentialSessionSuite(t, sqlite.NewUISessionRepository(db.DB), sqlite.NewIdentityRepository(db.DB))
}

// TestAgentSecret_Contract — the agent secret table (agent-administered
// Vornik design §8.1).
func TestAgentSecret_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunAgentSecretSuite(t, sqlite.NewAgentSecretRepository(db.DB))
}

// TestAgentGrant_Contract — the agent approval tables (design §7).
func TestAgentGrant_Contract(t *testing.T) {
	repotest.RunAgentGrantSuite(t, sqlite.NewAgentGrantRepository(newTestDB(t).DB))
	repotest.RunAgentGrantOwnerSuite(t, sqlite.NewAgentGrantRepository(newTestDB(t).DB)) // #571 U3b
}

// TestAgentModelDestination_Contract — agent_model_provider_approvals
// (agent-administered design §18.6 item 2 in detail). A FILE database opened
// with the daemon's DSN (sqlite.Connect, the production pool), never
// :memory:.
func TestAgentModelDestination_Contract(t *testing.T) {
	db := sqlitetest.File(t, "models.db")
	repotest.RunAgentModelDestinationSuite(t, sqlite.NewAgentGrantRepository(db.DB))
}

// TestAgentConnectorInstall_Contract — agent_connector_installs (GitHub
// #314; agent-administered design §19.14.8 item 6), on a file database.
func TestAgentConnectorInstall_Contract(t *testing.T) {
	db := sqlitetest.File(t, "connectors.db")
	repotest.RunAgentConnectorInstallSuite(t, sqlite.NewAgentGrantRepository(db.DB))
}

// TestAgentAdminRefusal_Contract — agent_admin_refusals (agent-administered
// design §23.2, GitHub #172 (2026-10-13): refused agent-admin calls left no
// row). A FILE database with the daemon's DSN, never :memory:.
func TestAgentAdminRefusal_Contract(t *testing.T) {
	db := sqlitetest.File(t, "refusals.db")
	repotest.RunAgentAdminRefusalSuite(t, sqlite.NewAgentAdminRefusalRepository(db.DB))
}

// TestApproverDevice_Contract — approver devices, pairings and approval
// requests (agent-administered Vornik design §9). A fresh database per
// subtest: first-device semantics need an empty device set. It is a FILE
// database with the production pool size, not :memory: (one connection),
// which would serialise every transaction and hide the first-device race.
func TestApproverDevice_Contract(t *testing.T) {
	fresh := func(t *testing.T) persistence.ApproverDeviceRepository {
		// The production pool shape: a file database, whose default pool is
		// 5 connections.
		db := sqlitetest.File(t, "approver.db")
		return sqlite.NewApproverDeviceRepository(db.DB)
	}
	repotest.RunApproverDeviceSuite(t, sqlite.NewApproverDeviceRepository(newTestDB(t).DB), fresh)
	// GitHub #163: Web Push subscriptions.
	t.Run("Push", func(t *testing.T) {
		repotest.RunApproverPushSuite(t, sqlite.NewApproverDeviceRepository(newTestDB(t).DB), fresh)
	})
}

// TestBrokerAction_Contract — the broker write-action store (broker
// write-actions design §5). CE runs broker projects on SQLite too.
func TestBrokerAction_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunBrokerActionSuite(t, sqlite.NewBrokerActionRepository(db.DB), func(t *testing.T, taskID, projectID, status string) {
		t.Helper()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := db.Exec(`INSERT INTO tasks (id, project_id, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			taskID, projectID, status, now, now); err != nil {
			t.Fatalf("seed task: %v", err)
		}
	})
}

// TestCompanionPush_Contract runs the §7a outbox suite (broker write-actions
// design) on SQLite.
func TestCompanionPush_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCompanionPushSuite(t, repotest.CompanionPushHarness{
		Outbox:  sqlite.NewCompanionPushOutbox(db.DB),
		Configs: sqlite.NewA2APushConfigRepository(db.DB),
		Actions: sqlite.NewBrokerActionRepository(db.DB),
		SeedTask: func(t *testing.T, id, projectID, source, status string) {
			t.Helper()
			now := time.Now().UTC().Format(time.RFC3339Nano)
			if _, err := db.Exec(`INSERT INTO tasks (id, project_id, status, creation_source, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
				id, projectID, status, source, now, now); err != nil {
				t.Fatalf("seed task: %v", err)
			}
		},
		SetCheckpoint: func(t *testing.T, id, checkpointID string) string {
			t.Helper()
			var v any
			if checkpointID != "" {
				v = checkpointID
			}
			if _, err := db.Exec(`UPDATE tasks SET open_checkpoint_id = ? WHERE id = ?`, v, id); err != nil {
				t.Fatal(err)
			}
			return checkpointID
		},
		SetStatus: func(t *testing.T, id, status string) {
			t.Helper()
			if _, err := db.Exec(`UPDATE tasks SET status = ? WHERE id = ?`, status, id); err != nil {
				t.Fatal(err)
			}
		},
		SetWorkflowID: func(t *testing.T, id, wf string) {
			t.Helper()
			if _, err := db.Exec(`UPDATE tasks SET workflow_id = ? WHERE id = ?`, wf, id); err != nil {
				t.Fatal(err)
			}
		},
	})
}

// TestBrokerGrant_Contract — standing grants (broker write-actions design,
// tier 2, rounds 3 and 4, review 61a5). A FILE database opened with the
// daemon's DSN (sqlite.Connect, the production pool and _txlock=immediate),
// never :memory:, so the concurrency cases race real connections.
func TestBrokerGrant_Contract(t *testing.T) {
	db := sqlitetest.File(t, "grants.db")
	repotest.RunBrokerGrantSuite(t, sqlite.NewBrokerGrantRepository(db.DB), sqlite.NewBrokerActionRepository(db.DB), sqlite.NewAccountTransitionRepository(db.DB))
}

func TestQueuedAction_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunQueuedActionSuite(t, sqlite.NewBrokerActionRepository(db.DB), sqlite.NewBrokerGrantRepository(db.DB), sqlite.NewAccountTransitionRepository(db.DB))
}

func TestChunkGraphExtraction_RestrictionContract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunChunkGraphExtractionRestrictionSuite(t, sqlite.NewChunkGraphExtractionRepository(db.DB),
		seedChunkForSuite(db), restrictChunkForSuite(db))
}

// restrictChunkForSuite seeds the Art 18 rows directly: the SQLite driver has no
// subject-axis writer (design §4.16.3), only the tables the shared predicate reads.
func restrictChunkForSuite(db *sqlite.DB) repotest.RestrictChunk {
	return func(ctx context.Context, chunkID, projectID string, viaEntity bool) (func() error, error) {
		subject := "ds_" + chunkID
		now := time.Now().UTC().Format(time.RFC3339Nano)
		table, row := "project_memory_chunks", chunkID
		if viaEntity {
			ent := "ent_" + chunkID
			if _, err := db.ExecContext(ctx, `INSERT INTO knowledge_entities
				(id, project_id, type, canonical_name, created_at, updated_at) VALUES (?, ?, 'PERSON', ?, ?, ?)`,
				ent, projectID, "Person "+chunkID, now, now); err != nil {
				return nil, err
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO entity_mentions (chunk_id, entity_id, char_start)
				VALUES (?, ?, 0)`, chunkID, ent); err != nil {
				return nil, err
			}
			table, row = "knowledge_entities", ent
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO data_subject_links
			(subject_id, table_name, row_id, project_id, source, confidence, exclusivity, created_at)
			VALUES (?, ?, ?, ?, 'operator_asserted', 'probable', 'exclusive', ?)`,
			subject, table, row, projectID, now); err != nil {
			return nil, err
		}
		rid := "dsx_" + chunkID
		if _, err := db.ExecContext(ctx, `INSERT INTO data_subject_restrictions
			(id, subject_id, request_id, ground, restricted_by, restricted_at)
			VALUES (?, ?, ?, 'art18_1_a', 'suite', ?)`, rid, subject, "dsr_"+chunkID, now); err != nil {
			return nil, err
		}
		return func() error {
			_, err := db.ExecContext(context.Background(), `UPDATE data_subject_restrictions
				SET lifted_at = ?, lifted_by = 'suite', lift_reason = 'test', subject_informed_at = ?
				WHERE id = ?`, now, now, rid)
			return err
		}, nil
	}
}

// decorateStepOutcomes425 wraps a production outcome repository in the #425
// seam; both backends satisfy auditredact.StepOutcomeStore.
func decorateStepOutcomes425(inner persistence.ExecutionStepOutcomeRepository, det secrets.Detector) persistence.ExecutionStepOutcomeRepository {
	return auditredact.NewStepOutcomes(inner.(auditredact.StepOutcomeStore), det, nil, nil)
}

// GitHub #581 D5: the owner export registry.
func TestInstanceExportSuite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunInstanceExportSuite(t, sqlite.NewInstanceExportRepository(db.DB))
}

// GitHub #587: the instance's once-only milestones.
func TestInstanceMilestoneSuite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunInstanceMilestoneSuite(t, sqlite.NewInstanceMilestoneRepository(db.DB))
}

// TestAIOutputMarkRepository_Contract — the EU AI Act Art 50(2) marking
// evidence (GitHub #117). Real tables on sqlite; the same suite runs on
// Postgres.
func TestAIOutputMarkRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunAIOutputMarkSuite(t, sqlite.NewAIOutputMarkRepository(db.DB))
}

// TestFunnelRepository_Contract — the trading entry funnel and its forward outcomes (GitHub
// #596), the suite that runs on both drivers.
func TestFunnelRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunFunnelSuite(t, sqlite.NewFunnelRepository(db.DB))
}

// TestBenchmarkCloseRepository_Contract — benchmark session closes (GitHub #597), the suite that runs on
// both drivers.
func TestBenchmarkCloseRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunBenchmarkCloseSuite(t, sqlite.NewBenchmarkCloseRepository(db.DB))
}

// TestShadowDecisionRepository_Contract — the rule engine's shadow record (GitHub #598), the suite that
// runs on both drivers.
func TestShadowDecisionRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunShadowDecisionSuite(t, sqlite.NewShadowDecisionRepository(db.DB))
}

// TestCompanionHintRepository_Contract — the companion hints' follow windows
// and last contact (GitHub #634 slice 2), the suite that runs on both drivers.
func TestCompanionHintRepository_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCompanionHintSuite(t, sqlite.NewCompanionHintRepository(db.DB))
}

// TestTaskMessageNewest_464_Contract — TaskMessageFilter.Newest (GitHub #464).
// The same suite runs on Postgres.
func TestTaskMessageNewest_464_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskMessageNewestSuite(t, sqlite.NewTaskRepository(db.DB), sqlite.NewTaskMessageRepository(db.DB), "t464")
}

// GitHub #493 (knowledge-graph LLD §3.3d): the KG transient-failure count
// survives a restart.
func TestChunkGraphTransientFailure_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunChunkGraphTransientFailureSuite(t,
		func() persistence.ChunkGraphExtractionRepository {
			return sqlite.NewChunkGraphExtractionRepository(db.DB)
		},
		seedChunkForSuite(db),
		func(ctx context.Context, id string) (int, error) {
			var n int
			err := db.QueryRowContext(ctx, `SELECT graph_transient_failures FROM project_memory_chunks WHERE id = ?`, id).Scan(&n)
			return n, err
		})
}

// TestTaskMessageIDs_670_Contract — TaskMessageFilter.IDs (GitHub #670). The
// same suite runs on Postgres.
func TestTaskMessageIDs_670_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskMessageIDsSuite(t, sqlite.NewTaskRepository(db.DB), sqlite.NewTaskMessageRepository(db.DB), "t670")
}

// TestTaskMessageAfter_679_Contract — TaskMessageFilter.After follows the
// sort (GitHub #679). The same suite runs on Postgres.
func TestTaskMessageAfter_679_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskMessageAfterSuite(t, sqlite.NewTaskRepository(db.DB), sqlite.NewTaskMessageRepository(db.DB), "t679")
}

// TestCompanionEvents_Contract runs the GitHub #1115 event table and
// subscription suite on SQLite.
func TestCompanionEvents_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCompanionEventsSuite(t, db.DB, sqlite.NewCompanionEventRepository(db.DB),
		sqlite.NewCompanionSubscriptionRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB))
}

// TestCompanionEventSites_Contract runs the GitHub #1115 stage 2b write
// sites (broker action, run and inbox events) on SQLite.
func TestCompanionEventSites_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCompanionEventSitesSuite(t, repotest.CompanionEventSitesHarness{
		Events:  sqlite.NewCompanionEventRepository(db.DB),
		Actions: sqlite.NewBrokerActionRepository(db.DB),
		Grants:  sqlite.NewBrokerGrantRepository(db.DB),
		Epochs:  sqlite.NewAccountTransitionRepository(db.DB),
		Tasks:   sqlite.NewTaskRepository(db.DB),
	})
}

// TestApprovalEventSites_Contract runs the GitHub #1115 stage-2a write
// sites (approval, credential, connection) on SQLite.
func TestApprovalEventSites_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunApprovalEventSitesSuite(t, repotest.ApprovalEventSitesHarness{
		DB: db.DB, Events: sqlite.NewCompanionEventRepository(db.DB),
		Approvals: sqlite.NewApproverDeviceRepository(db.DB), Secrets: sqlite.NewAgentSecretRepository(db.DB),
		Transitions: sqlite.NewAccountTransitionRepository(db.DB), Tokens: sqlite.NewMCPOAuthTokenRepository(db.DB),
	})
}

// TestExternalWaitScan_1248_Contract — GitHub #1248: the external-wait monitor
// and the closure-grace sweep find their task behind a full page of others.
// The Postgres half runs the same suite.
func TestExternalWaitScan_1248_Contract(t *testing.T) {
	db := newTestDB(t)
	msgs := sqlite.NewTaskMessageRepository(db.DB)
	repotest.RunExternalWaitScanSuite(t, sqlite.NewTaskRepository(db.DB),
		func(tasks persistence.TaskRepository) func() {
			m := scheduler.NewExternalWaitMonitor(tasks, tasks, msgs, nil, 50*time.Millisecond, zerolog.Nop())
			m.Start(context.Background())
			return m.Stop
		},
		func(q string) error { _, err := db.Exec(q); return err })
}

// TestMissions_Contract runs the missions suite (GitHub #1230) on SQLite. A
// file database: the stop race needs a second connection.
func TestMissions_Contract(t *testing.T) {
	db := sqlitetest.File(t, "missions.db")
	repotest.RunMissionSuite(t, sqlite.NewMissionRepository(db.DB), repotest.MissionHarness{DB: db.DB, On: sqlite.NewMissionRepository,
		Usage: sqlite.NewTaskLLMUsageRepository(db.DB), Steps: sqlite.NewExecutionStepOutcomeRepository(db.DB),
		Tasks: func(x persistence.DBTX) persistence.TaskRepository { return sqlite.NewTaskRepository(x) }})
}

// TestTaskChatMessages_1382_Contract: the messages about tasks (GitHub #1382),
// on SQLite.
func TestTaskChatMessages_1382_Contract(t *testing.T) {
	db := newTestDB(t)
	tasks := sqlite.NewTaskRepository(db.DB)
	ids := [2]string{"task_1382_a", "task_1382_b"}
	for _, id := range ids {
		if err := tasks.Create(context.Background(), &persistence.Task{ID: id, ProjectID: "p-1382", Status: persistence.TaskStatusQueued}); err != nil {
			t.Fatal(err)
		}
	}
	repotest.RunTaskChatMessageSuite(t, persistence.NewTaskChatMessages(db.DB), ids[0], ids[1], func() {
		if err := tasks.Delete(context.Background(), ids[0]); err != nil {
			t.Fatal(err)
		}
	})
}

// TestTaskEndNotices_1520_Contract: which ends were told (GitHub #1520), on
// SQLite.
func TestTaskEndNotices_1520_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskEndNoticeSuite(t, persistence.NewTaskEndNotices(db.DB), sqlite.NewTaskRepository(db.DB), sqlite.NewA2APushConfigRepository(db.DB))
}

// An update tells no end a second time: what ended before the table existed
// counts as told. A second start changes nothing.
func TestTaskEndNotices_1520_AnUpdateRepeatsNone(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	turn := "turn-1"
	tasks, notices := sqlite.NewTaskRepository(db.DB), persistence.NewTaskEndNotices(db.DB)
	for id, status := range map[string]persistence.TaskStatus{"old": persistence.TaskStatusCompleted, "running": persistence.TaskStatusRunning} {
		if err := tasks.Create(ctx, &persistence.Task{ID: id, ProjectID: "p", Status: status, ChatTurnID: &turn}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE task_end_notices`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := tasks.UpdateStatus(ctx, "running", persistence.TaskStatusFailed); err != nil {
			t.Fatal(err)
		}
		ids, err := notices.Untold(ctx)
		if err != nil || len(ids) != 1 || ids[0] != "running" {
			t.Fatalf("untold = %v, %v; want only the task that ended after the update", ids, err)
		}
	}
}

// TestBrokerKeySchedule_Contract: the schedules broker keys propose (GitHub
// #1155), on SQLite.
func TestBrokerKeySchedule_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunBrokerKeyScheduleSuite(t, sqlite.NewBrokerKeyScheduleRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB))
}

// TestQuality1349_SQLite: the quality aggregates of GitHub #1349.
func TestQuality1349_SQLite(t *testing.T) {
	db := newTestDB(t)
	repotest.RunQualitySuite(t, repotest.QualityHarness{Quality: sqlite.NewQualityRepository(db.DB), Tasks: sqlite.NewTaskRepository(db.DB),
		Outcomes: sqlite.NewExecutionStepOutcomeRepository(db.DB), Usage: sqlite.NewTaskLLMUsageRepository(db.DB)})
}

// TestWorkflowPreview_Contract: the previews' record (GitHub #992).
func TestWorkflowPreview_Contract(t *testing.T) {
	repotest.RunWorkflowPreviewSuite(t, sqlite.NewWorkflowPreviewRepository(newTestDB(t).DB))
}

// TestUntestedReads_Contract (GitHub #1665): the same figures on both drivers.
func TestUntestedReads_Contract(t *testing.T) {
	db := newTestDB(t)
	tasks := sqlite.NewTaskRepository(db.DB)
	repotest.RunProjectHealthSuite(t, sqlite.NewExecutionRepository(db.DB), tasks)
	repotest.RunTaskBudgetSuite(t, sqlite.NewTaskLLMUsageRepository(db.DB), tasks)
}
