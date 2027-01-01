package service

import (
	"maps"
	"slices"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/retention"
)

type sweptRows struct {
	name string
	n    int
}

// logSwept writes one line with every count when any row went. A test fails
// for a count of the sweeper that no line carries (GitHub #1450: a sweep that
// deleted only call tickets, sessions or keys said nothing).
func logSwept(ev *zerolog.Event, msg string, rows []sweptRows) {
	total := 0
	for _, r := range rows {
		total += r.n
		ev = ev.Int(r.name, r.n)
	}
	if total > 0 {
		ev.Msg(msg)
	}
}

// logRestricted says, in its own line, which rows were due and stay because of a
// restriction (GitHub #1474).
func logRestricted(ev *zerolog.Event, byTable map[string]int) {
	var rows []sweptRows
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		rows = append(rows, sweptRows{table, byTable[table]})
	}
	logSwept(ev, "retention kept rows past their window: a person's restriction (GDPR Art 18) covers them", rows)
}

func restrictedGlobal(g retention.GlobalCounts) map[string]int {
	return map[string]int{"web_chats": g.RestrictedWebChats}
}

// housekeepingRows are the tables with a fixed grace, swept with retention on or off.
func housekeepingRows(g retention.GlobalCounts) []sweptRows {
	return []sweptRows{
		{"ui_sessions", g.UISessions}, {"api_keys", g.APIKeys}, {"link_codes", g.LinkCodes},
		{"oauth_codes", g.OAuthCodes}, {"oauth_device_codes", g.OAuthDeviceCodes}, {"oauth_tokens", g.OAuthTokens},
		{"oauth_clients", g.OAuthClients}, {"oauth_revoked_families", g.OAuthRevokedFamilies}, {"call_tickets", g.CallTickets},
		{"a2a_push_configs", g.A2APushConfigs}, {"companion_events", g.CompanionEvents},
		{"key_claim_attempts", g.KeyClaimAttempts},
		{"chat_memory_confirmations", g.ChatMemoryConfirmations}, {"web_chats", g.WebChats},
	}
}

// globalRows are all tables of the global sweep but the derived copies, which
// logDerivedCopySweep reports with what it examined.
func globalRows(g retention.GlobalCounts) []sweptRows {
	return append(housekeepingRows(g),
		sweptRows{"response_cache", g.ResponseCache}, sweptRows{"embedding_cache", g.EmbeddingCache},
		sweptRows{"execution_ratings", g.ExecutionRatings}, sweptRows{"config_apply_journal", g.ConfigApplyJournal},
		sweptRows{"chat_memory_write_audit", g.ChatMemoryAudit})
}

func projectRows(c retention.Counts) []sweptRows {
	rows := []sweptRows{
		{"llm_usage", c.TaskLLMUsage}, {"tool_audit", c.ToolAudit}, {"agent_admin_refusals", c.AgentAdminRefusals},
		{"memory_retrieval_audit", c.MemoryRetrievalAudit}, {"autonomy_evaluations", c.AutonomyEvaluations},
		{"intent_verdicts", c.IntentVerdicts},
		{"tasks", c.Tasks}, {"executions", c.Executions},
		{"artifacts", c.Artifacts}, {"artifact_files", c.ArtifactFiles}, {"artifact_files_failed", c.ArtifactFilesFailed},
		{"step_outcomes_emptied", c.StepOutcomesEmptied}, {"step_prompts", c.StepPrompts},
		{"chat_audit_log", c.ChatAuditLog}, {"chat_system_prompts", c.ChatSystemPrompts},
		{"llm_exchanges", c.LLMExchanges}, {"llm_call_failures", c.LLMCallFailures},
		{"task_messages", c.TaskMessages}, {"memory_chunks", c.MemoryChunks}, {"memory_expired", c.MemoryExpired},
		{"memory_graph_edges_quarantined", c.MemoryGraphEdgesQuarantined},
		{"memory_graph_entities_quarantined", c.MemoryGraphEntitiesQuarantined}, {"memory_graph_purged", c.MemoryGraphPurged},
		{"memory_ingest_audit", c.MemoryIngestAudit},
		{"memory_policy_eval_allow", c.MemoryPolicyEvalAllow}, {"memory_policy_eval_block", c.MemoryPolicyEvalBlock},
		{"memory_eviction_audit", c.MemoryEvictionAudit}, {"memory_eviction_runs", c.MemoryEvictionRuns},
	}
	for _, table := range slices.Sorted(maps.Keys(c.RunRows)) {
		rows = append(rows, sweptRows{table, c.RunRows[table]})
	}
	return rows
}
