package api

import "context"

// Report is the full read-only report, as `vornikctl doctor` shows it, for a
// caller inside the daemon. A check that panics becomes an ERROR in it.
func (h *DoctorHandlers) Report(ctx context.Context) DoctorReport {
	return safeDoctorReport(ctx, func(ctx context.Context) DoctorReport { return h.fullReport(ctx, false) })
}

// The parts of an installation that a person can name.
const (
	areaModels      = "AI models"
	areaConnections = "Connections to other services"
	areaDatabase    = "Database"
	areaWork        = "Tasks and schedules"
	areaProjects    = "Projects and workflows"
	areaSettings    = "Settings of the installation"
	areaAccess      = "Keys, access and data protection"
	areaMemory      = "Memory"
	areaMoney       = "Budgets and prices"
	areaApprovals   = "Approvals and connected assistants"
)

// DoctorArea says in plain words which part of the installation a check is
// about, for a reader who gets no check names (Telegram's /health, GitHub
// #240). TestDoctorArea240_EveryCheckHasOne fails for a new check without one.
func DoctorArea(check string) string {
	for area, checks := range doctorAreas {
		for _, c := range checks {
			if c == check {
				return area
			}
		}
	}
	return "Other"
}

var doctorAreas = map[string][]string{
	areaModels: {"agent_llm_api_key", "agent_llm_topology", "agent_model_catalogue", "agent_model_circuits", "chat_model_fallback",
		"fallback_rungs", "healing_judge_family", "independent_checkers", "model_calls_live", "model_circuits", "model_health",
		"model_route_coverage", "model_template_refusals", "model_tiers", "role_output_cap", "role_thinking_cap", "write_judge"},
	areaConnections: {"agent_connections_cgnat", "agent_private_hosts_unused", "connector_auth", "forge_features", "gateway_healthy",
		"email_strict_auth_trusted_servers", "mcp_call_failures", "mcp_project_connections", "mcp_role_unreachable", "project_channels", "push_credential_not_sent", "scraper_profile_freshness", "scraper_registered", "scraper_token",
		"slack_slash_command", "synthetic_voice_replies", "tool_credential_names"},
	areaDatabase: {"database_schema", "db_pool_headroom", "orphan_fk_rows", "postgres_collation"},
	areaWork: {"daemon_leader_locks_health", "orphaned_watchers", "orphan_worktrees", "preserved_work", "reminders_undelivered",
		"stale_leases", "start_held", "stuck_executions", "task_state_audit", "unclassified_step_failures", "verification_sources"},
	areaProjects: {"config_class_compat", "dispatcher_role", "eval_suite_lint", "project_config_skew", "project_dependencies", "project_folders_shared",
		"project_tool_list", "role_library", "role_prompt_sanity", "schema_gate_drift", "workflow_md_shape", "workflow_onfail_masking",
		"workflow_swarm_compat"},
	areaSettings: {"agent_daemon_reach", "agent_image_release", "build_provenance", "config_crlf", "config_template_drift",
		"config_undeclared_keys", "config_validation", "control_plane_restore_reload", "env_file_freshness", "git_config_composition",
		"host_checks", "legacy_image_names", "workspace_canonical_layout"},
	areaAccess: {"ai_output_marking", "api_key_strength", "api_security_posture", "breach_deadlines", "chat_senders_without_access", "config_secret_hygiene",
		"credential_reuse", "credentials_in_env_files", "db_credential_strength", "db_listen_exposure", "mcp_oauth_tokens_sealed",
		"redaction_seams", "retention_enabled", "secret_store_key", "secrets_permissions", "subject_request_deadlines",
		"tool_audit_redaction", "web_writes_mode"},
	areaMemory: {"a2a_corpus_walk", "memory_provenance_clone", "memory_sensitivity_cap", "memory_text_damage"},
	areaMoney: {"agent_namespace_budget", "autonomy_budget_guard", "budget_utilisation", "cost_attribution_source_mix",
		"pricing_coverage", "pricing_drift"},
	areaApprovals: {"agent_change_stays_applied", "agent_read_tools_rejudged", "agent_refusal_burst", "approver_devices",
		"broker_audit_channel", "companion_push_abandoned", "companion_subscriptions", "stuck_broker_actions"},
}
