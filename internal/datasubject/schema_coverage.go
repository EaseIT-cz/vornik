package datasubject

import (
	"maps"
	"slices"
	"sort"
	"strings"
)

// What is decided about every table of the schema (GitHub #1430). A table is
// linked (linkableTables), deleted or masked by owner (personRowKinds), kept
// with a sentence in both reports (UncoveredTable, UncoveredGroups), or here in
// NoPersonalData. A test on both databases fails for a table in none of them.
//
// see LLD § https://docs.vornik.io §15.24

// UncoveredGroup is several tables that share one reason.
type UncoveredGroup struct {
	Reason string
	Tables []string
}

// UncoveredGroups is what an erasure does not remove, by kind of record. Both
// reports name each group beside UncoveredTable.
var UncoveredGroups = map[string]UncoveredGroup{
	"decisions of administrators": {
		Reason: "Kept under Art 17(3)(b), like the record of what administrators did: which change was proposed, by which " +
			"account, key or device, who decided, and what was changed. A name can stand in the text of a change.",
		Tables: []string{"control_plane_proposals", "config_apply_journal", "workflow_proposals", "workflow_healing_candidates",
			"workflow_healing_overrides", "corpus_epochs", "corpus_epochs_active", "corpus_embedding_versions_active", "corpus_rollbacks",
			"memory_verification_events", "data_subject_escalations"},
	},
	"approvals given on a phone": {
		Reason: "Kept under Art 17(3)(b): what was asked, what was approved or refused, on which device and when. An approval " +
			"for an outside service can hold the name or e-mail address of the account at that service. The approval of a " +
			"connection to the person's own account there is deleted when their account has no sign-in left.",
		Tables: []string{"agent_approval_requests", "agent_integration_approvals", "agent_model_provider_approvals",
			"agent_namespace_budgets", "agent_workflow_approvals", "agent_workflow_previews", "agent_connector_installs", "agent_admin_refusals",
			"approver_notice_acks", "broker_standing_grants", "broker_key_schedules"},
	},
	"connections and devices in use": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: stored sign-ins that an installation shares, credentials, paired " +
			"devices and trusted build systems, with the id of the account, key or device that set them up. The " +
			"label of a device is masked where it names the person. The administrator removes the connection or the device.",
		Tables: []string{"mcp_oauth_tokens", "agent_secrets", "approver_devices", "approver_pairings", "approver_push_subscriptions",
			"companion_key_oidc_trusts", "companion_subscriptions"},
	},
	"ids of API keys": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: counters and short-lived records that hold the id of an API key " +
			"and no name.",
		Tables: []string{"companion_call_tickets", "companion_hint_clients", "class_e_slot_reservations"},
	},
	"skills and learned rules": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: instructions and rules that the assistants share. The stated " +
			"author of a skill is masked where it names the person. The texts are not searched for the person.",
		Tables: []string{"project_skills", "project_skill_versions", "instincts", "instinct_action_history"},
	},
	"code repositories": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: names of repositories, which can hold an account name, and " +
			"extracts of build logs. They are not searched for the person.",
		Tables: []string{"forge_ci_outcomes", "forge_pr_review_state", "github_app_repositories"},
	},
	"brokerage records": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: orders, trades and positions, with the number of the brokerage " +
			"account and no name. They go when their project is deleted.",
		Tables: []string{"trading_fills", "trading_fills_shadow", "trading_orders", "trading_positions_snapshots", "trading_safety_events"},
	},
	"who helped with a task or a mission": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: the id of the account or key that gave a hint to a task, or that " +
			"accepted the sources of a mission, without a name. It goes with the task or the mission.",
		Tables: []string{"execution_hints", "mission_sources"},
	},
	"where a text came from": {
		Reason: "Not erased, and no Art 17(3) exemption is claimed: file paths, addresses and tool names that say which source a task " +
			"or a memory record was made from. A path or an address can hold a name.",
		Tables: []string{"task_inherited_sources", "task_observed_sources", "memory_chunk_provenance", "project_ingest_queue"},
	},
}

// describe is the reason with the tables it speaks of.
func (g UncoveredGroup) describe() string {
	return g.Reason + " Tables: " + strings.Join(g.Tables, ", ") + "."
}

// NoPersonalData lists the tables that hold nothing about a person, by reason.
var NoPersonalData = map[string][]string{
	"the schema's own bookkeeping": {"migrations", "vornik_data_migrations", "sqlite_sequence", "schema_registry"},
	"the state of the service and its parts": {"cluster_nodes", "daemon_leader_locks", "telegram_poller_state", "instance_exports", "instance_milestones",
		"project_first_seen", "blackbox_trace_cache_generation", "ratelimit_counters", "agent_account_transitions", "package_contributions"},
	"counts, amounts and times of work": {"budget_reservations", "recovery_events", "tasks_lease_audit", "task_end_notices", "llm_call_failures", "secret_redaction_audit",
		"memory_search_stages", "execution_injected_skills", "execution_tool_grants", "webhook_events", "companion_events", "companion_events_floor",
		"companion_hint_windows"},
	"measurements of learned rules and of changes": {"instinct_applications", "instinct_evidence", "instinct_lift", "instinct_replays",
		"instinct_tool_error_steps", "cost_tuning_canaries", "workflow_healing_trials", "workflow_healing_triggers", "memory_verification_backup"},
	"prices and signals of a market": {"trading_benchmark_closes", "trading_funnel_candidates", "trading_shadow_decisions"},
	"an application, not a person":   {"companion_oauth_clients", "companion_oauth_revoked_families", "github_app_deliveries", "github_app_installations", "github_app_manifest_states", "a2a_push_configs"},
	"which project a group may open": {"group_projects"},
}

// TableTreatments returns, for one table, each list it is in.
func TableTreatments(table string) (out []string) {
	if _, ok := linkableTables[LinkableTable(table)]; ok {
		out = append(out, "linked")
	}
	if personRowKinds[table] != "" || table == string(TableBlackboxTraceCache) {
		out = append(out, "deleted or masked")
	}
	if UncoveredTable[table] != "" {
		out = append(out, "kept")
	}
	for name, g := range UncoveredGroups {
		if slices.Contains(g.Tables, table) {
			out = append(out, "kept: "+name)
		}
	}
	for reason, tables := range NoPersonalData {
		if slices.Contains(tables, table) {
			out = append(out, NoPersonalDataMark+reason)
		}
	}
	return out
}

// NoPersonalDataMark begins a TableTreatments entry from NoPersonalData.
const NoPersonalDataMark = "no personal data: "

// DecidedTables is every table that some list names.
func DecidedTables() []string {
	seen := map[string]bool{string(TableBlackboxTraceCache): true}
	for t := range linkableTables {
		seen[string(t)] = true
	}
	for t := range personRowKinds {
		seen[t] = true
	}
	for t := range UncoveredTable {
		seen[t] = true
	}
	for _, g := range UncoveredGroups {
		for _, t := range g.Tables {
			seen[t] = true
		}
	}
	for _, tables := range NoPersonalData {
		for _, t := range tables {
			seen[t] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// PersonRowsInAccessReport are the kinds of personRowKinds whose rows the access
// report lists (subjectstore.PersonRecordItems).
var PersonRowsInAccessReport = []string{"tasks", "missions", "mission_events", "dispatcher_reminders"}

// notInAccessReport tells the person which records of theirs the access report
// leaves out, from the same list the erasure works with.
func notInAccessReport() string {
	var kinds []string
	for table, kind := range personRowKinds {
		if !slices.Contains(PersonRowsInAccessReport, table) && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	sort.Strings(kinds)
	return "This report does not list these records, which an erasure would delete or in which it would mask you: " +
		strings.Join(kinds, "; ") + ". Ask the operator if you want a copy of them."
}
