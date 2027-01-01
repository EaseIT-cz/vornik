package assetschema

import "vornik.io/vornik/internal/registry"

// Project schema — the curated editable surface for registry.Project.
//
// Phase 1 covers the operational tuning blocks (identity, scheduling,
// autonomy, budget, rate-limit, retention, chat, firewall, trading,
// inter-project). Credential / connector / opaque blocks (github, forge,
// email, slack, voice, mcp, webhooks, permissions, verifiers, assistant,
// hallucination-judge, allow-spawn, lifecycle) are EXPLICITLY deferred to
// ProjectDeferredPaths — still editable via the raw-YAML escape hatch, and
// tracked by the drift-guard so they can't be confused with "missing".
//
// The drift-guard test (project_test.go) asserts every registry.Project
// yaml leaf is either covered here or in ProjectDeferredPaths.

// ProjectSchema returns the curated form schema for a project asset.
func ProjectSchema() AssetSchema {
	return markZeroChoices(AssetSchema{
		Asset: "project",
		Sections: []Section{
			{
				Title: "Identity & routing",
				Fields: []Field{
					{Path: "projectId", Label: "Project ID", Kind: KindString, Required: true, ReadOnly: true, Help: "Unique identifier; matches the YAML filename. Not editable here — renaming would orphan the file."},
					{Path: "displayName", Label: "Display name", Kind: KindString},
					{Path: "description", Label: "Description", Kind: KindString, Help: "Operator-facing summary shown on the project homepage."},
					{Path: "swarmId", Label: "Swarm", Kind: KindString, Required: true, Help: "The swarm definition this project uses."},
					{Path: "defaultWorkflowId", Label: "Default workflow", Kind: KindString, Required: true},
					{Path: "adaptiveCandidateWorkflows", Label: "Adaptive candidate workflows", Kind: KindStringList, Help: "Menu the lead picks from in the adaptive router; each must resolve to a known workflow."},
					{Path: "config_assistant_enabled", Label: "Configuration assistant enabled", Kind: KindBool, Advanced: true, Help: "Per-project assistant kill switch. Only explicit false disables; unset keeps it enabled."},
					// Surfaced in the form rather than deferred to YAML on purpose:
					// invisibility is what caused the 2026-07-30 census to find five
					// projects with every memory chunk unscoped. An operator who
					// cannot see the setting cannot notice it is empty.
					{Path: "repo_scope", Label: "Default memory repo scope", Kind: KindString, Help: "Stamped on memory chunks this project produces when a task does not specify one, so one operator's repos don't cross-pollute each other's recall. Use a git remote (github.com/acme/repo). Leave EMPTY for a project that isn't repo-bound — unscoped chunks still surface in every recall. \"*\" means deliberately cross-cutting."},
				},
			},
			{
				Title: "Scheduling",
				Fields: []Field{
					{Path: "defaultPriority", Label: "Default priority", Kind: KindInt, Default: "0", Help: "0–100, lower = more urgent."},
					{Path: "maxConcurrentTasks", Label: "Max concurrent tasks", Kind: KindInt, Help: "Parallel execution cap within this project."},
				},
			},
			{
				Title: "Autonomy",
				Help:  "Autonomous task creation by the project lead.",
				Fields: []Field{
					{Path: "autonomy.enabled", Label: "Enabled", Kind: KindBool},
					{Path: "autonomy.mode", Label: "Mode", Kind: KindEnum, Enum: []string{"llm", "cron", "backlog"}, Default: "llm", Help: "llm = lead evaluates state; cron = fire Goal verbatim each tick; backlog = consume BACKLOG.md."},
					{Path: "autonomy.goal", Label: "Goal", Kind: KindString},
					{Path: "autonomy.maxTasksPerHour", Label: "Max tasks/hour", Kind: KindInt},
					{Path: "autonomy.allowedTaskTypes", Label: "Allowed task types", Kind: KindStringList},
					{Path: "autonomy.requireApproval", Label: "Require approval", Kind: KindBool},
					{Path: "autonomy.observe", Label: "Observe only", Kind: KindBool, Help: "Record what autonomy would start (WOULD_START) and start nothing (GitHub #602)."},
					{Path: "autonomy.pollInterval", Label: "Poll interval", Kind: KindDuration, Default: "5m"},
					{Path: "autonomy.evaluate_timeout", Label: "Evaluate timeout", Kind: KindDuration, Advanced: true},
					{Path: "autonomy.preCheck", Label: "Pre-check", Kind: KindString, Advanced: true, Help: "Optional pre-check workflow/gate before firing."},
					{Path: "autonomy.preCheckWorkflowMinDuration", Label: "Pre-check min duration", Kind: KindDuration, Advanced: true, Default: "12m"},
					{Path: "autonomy.preCheckAlertAfter", Label: "Alert after unreachable ticks", Kind: KindInt, Advanced: true, Default: "2", Help: "Consecutive ticks that must find a service the pre-check needs unreachable before the operator is alerted (GitHub #1166)."},
					{Path: "autonomy.duplicateWindow", Label: "Duplicate window", Kind: KindDuration, Advanced: true},
					{Path: "autonomy.contextFilePath", Label: "Context file path", Kind: KindString, Advanced: true},
					{Path: "autonomy.userContextFilePath", Label: "User context file path", Kind: KindString, Advanced: true},
					{Path: "autonomy.backlogFilePath", Label: "Backlog file path", Kind: KindString, Advanced: true, Default: "BACKLOG.md"},
					{Path: "autonomy.cronTaskType", Label: "Cron task type", Kind: KindString, Advanced: true},
					{Path: "autonomy.workflow_id", Label: "Backlog workflow", Kind: KindString, Advanced: true, Help: "Workflow ID for backlog-mode tasks; empty = project default workflow."},
					{Path: "backlogDeposits.maxPerTask", Label: "Max deposits/task", Kind: KindInt, Advanced: true, Help: "Cap on backlog_deposit tool calls per task (default 10)."},
				},
			},
			{
				Title:    "Missions",
				Advanced: true,
				Help:     "Limits for what this project's missions may start.",
				Fields: []Field{
					{Path: "missions.workflows", Label: "Allowed workflows", Kind: KindStringList, Help: "Workflow IDs a mission may start. Empty = every workflow of the project."},
					{Path: "missions.call_projects", Label: "Projects a mission may call", Kind: KindStringList, Help: "Project IDs a mission's task may call with a call_project step. Empty = none. The called project must accept calls from this one."},
					{Path: "missions.max_open_tasks", Label: "Max open tasks", Kind: KindInt, Help: "Tasks one mission may have open at a time, 1 to 5. Empty or 0 = 5."},
					{Path: "missions.max_draft_rounds", Label: "Rounds on one draft", Kind: KindInt, Help: "How often a mission may work on the comments and failed checks of one draft it opened before each further round waits for your approval, 1 to 10. Empty or 0 = 3."},
				},
			},
			{
				Title:    "Budget",
				Advanced: true,
				Help:     "Per-project LLM spend caps (USD). Zero disables a cap.",
				Fields: []Field{
					{Path: "budget.daily_soft_usd", Label: "Daily soft cap", Kind: KindFloat},
					{Path: "budget.daily_hard_usd", Label: "Daily hard cap", Kind: KindFloat},
					{Path: "budget.monthly_soft_usd", Label: "Monthly soft cap", Kind: KindFloat},
					{Path: "budget.monthly_hard_usd", Label: "Monthly hard cap", Kind: KindFloat},
					{Path: "budget.timezone", Label: "Budget timezone", Kind: KindString, Default: "UTC"},
					{Path: "budget.reservation_estimate_usd", Label: "Reservation estimate", Kind: KindFloat, Help: "Per-task amount reserved at admission (TOCTOU-safe)."},
					{Path: "budget.default_task_budget_usd", Label: "Default per-task budget", Kind: KindFloat, Help: "Per-task lifetime cost ceiling (0 = off). Parks a task AWAITING_INPUT once its cumulative spend hits this."},
					{Path: "budget.max_task_budget_usd", Label: "Max per-task budget", Kind: KindFloat, Help: "Optional clamp on per-task budget overrides (0 = no clamp)."},
					{Path: "budget.task_soft_fraction", Label: "Per-task soft fraction", Kind: KindFloat, Help: "Fraction of the per-task budget at which a warn-only soft breach fires (default 0.80)."},
				},
			},
			{
				Title:    "Rate limit",
				Advanced: true,
				Fields: []Field{
					{Path: "rate_limit.tasks_per_minute", Label: "Tasks/minute", Kind: KindInt},
					{Path: "rate_limit.tasks_per_hour", Label: "Tasks/hour", Kind: KindInt},
				},
			},
			{
				Title:    "Retention",
				Advanced: true,
				Help:     "Days to keep each data class; 0 = inherit daemon default. Memory uses class TTLs unless phone approval is enabled.",
				Fields: []Field{
					{Path: "retention.task_llm_usage_days", Label: "Task LLM usage", Kind: KindInt},
					{Path: "retention.tool_audit_days", Label: "Tool audit", Kind: KindInt},
					{Path: "retention.chat_audit_days", Label: "Chat audit", Kind: KindInt},
					{Path: "retention.tasks_days", Label: "Tasks", Kind: KindInt},
					{Path: "retention.executions_days", Label: "Executions", Kind: KindInt},
					{Path: "retention.artifacts_days", Label: "Artifacts", Kind: KindInt},
					{Path: "retention.task_messages_days", Label: "Task messages", Kind: KindInt},
					{Path: "retention.memory_chunks_days", Label: "Memory chunks", Kind: KindInt},
					{Path: "retention.memory_require_approval", Label: "Ask on phone before deleting memory", Kind: KindBool, Help: "Retain unused memory until a paired phone approves deletion. Disabling restores automatic TTL and age-based deletion."},
					{Path: "retention.memory_idle_days", Label: "Memory idle days", Kind: KindInt, Help: "In phone approval mode, 0 defaults to 365 days since the last returned recall hit. Longer stored TTLs win. Range: 0–36500."},
					{Path: "retention.memory_ingest_audit_days", Label: "Memory ingest audit", Kind: KindInt},
					{Path: "retention.memory_policy_eval_allow_days", Label: "Policy eval (allow)", Kind: KindInt},
					{Path: "retention.memory_policy_eval_block_days", Label: "Policy eval (block)", Kind: KindInt},
					{Path: "retention.memory_eviction_audit_days", Label: "Eviction audit", Kind: KindInt},
				},
			},
			{
				Title:    "Recording",
				Advanced: true,
				Help:     "Per-project opt-ins that cost storage. Rows live as long as their execution and follow its retention.",
				Fields: []Field{
					{Path: "recording.llm_exchanges", Label: "Record model exchanges", Kind: KindBool, Help: "Store every request/response pair of this project's agent steps (after secret redaction) for `vornikctl execution exchanges` and replay. Off by default: roughly 30x a step's final context per 30-iteration step."},
				},
			},
			{
				Title: "Chat",
				Fields: []Field{
					{Path: "chat.system_prefix", Label: "System prompt prefix", Kind: KindString, Help: "Prepended to every chat session on this project."},
				},
			},
			{
				Title:    "Memory firewall",
				Advanced: true,
				Fields: []Field{
					{Path: "firewall.mode", Label: "Mode", Kind: KindEnum, Enum: []string{"off", "advisory", "enforce"}, Help: "Empty = inherit daemon default."},
				},
			},
			{
				Title:    "Taint lineage",
				Advanced: true,
				Help:     "Governs whether autonomous writes derived from untrusted content are parked/refused for operator review.",
				Fields: []Field{
					{Path: "taint_lineage.mode", Label: "Mode", Kind: KindEnum, Enum: []string{"off", "advisory", "enforce", "judge"}, Help: "Empty = inherit daemon default. enforce holds a change request, and refuses an API write or a changing tool call, that follows outside text. judge lets a model decide those first."},
					{Path: "taint_lineage.judge_model", Label: "Judge model", Kind: KindString, Help: "Decides held writes in mode judge. Of another model family than the models that do the work. Empty = the daemon's; with neither, judge runs as enforce."},
					{Path: "taint_lineage.include_subtasks", Label: "Include subtasks", Kind: KindBool, Help: "Also hold a write when only a subtask, or a task called in another project, read the outside text. Off here does not switch off the daemon's."},
				},
			},
			{
				Title:    "Trading",
				Advanced: true,
				Help:     "Per-project broker policy. Caps are enforced by the broker safety envelope.",
				Fields: []Field{
					{Path: "trading.mode", Label: "Mode", Kind: KindEnum, Enum: []string{"paper", "live"}, Help: "Informational; live promotion is gated at the broker."},
					{Path: "trading.killSwitch", Label: "Kill switch", Kind: KindBool, Help: "When on, the broker refuses any order under this project."},
					{Path: "trading.caps.max_position_usd", Label: "Max position (USD)", Kind: KindFloat},
					{Path: "trading.caps.max_daily_turnover_usd", Label: "Max daily turnover (USD)", Kind: KindFloat},
					{Path: "trading.caps.max_orders_per_hour", Label: "Max orders/hour", Kind: KindInt},
					{Path: "trading.caps.max_orders_per_minute", Label: "Max orders/minute", Kind: KindInt},
					{Path: "trading.caps.drawdown_circuit_breaker_pct", Label: "Drawdown breaker (%)", Kind: KindFloat},
					{Path: "trading.caps.daily_loss_circuit_breaker_pct", Label: "Daily-loss breaker (%)", Kind: KindFloat},
					{Path: "trading.watchlist", Label: "Watchlist", Kind: KindStringList},
					{Path: "trading.entry_policy.enabled", Label: "Entry policy enabled", Kind: KindBool, Help: "Filter workflow proposals and approvals independently of scorecard settings; exits remain allowed."},
					{Path: "trading.entry_policy.allowed_symbols", Label: "New-entry symbols", Kind: KindStringList, Help: "When the policy is enabled, an empty list blocks every new entry. Held names outside this list can still be closed."},
					{Path: "trading.entry_policy.long_only", Label: "Long entries only", Kind: KindBool},
					{Path: "trading.entry_policy.no_position_additions", Label: "No position additions", Kind: KindBool, Help: "Broker entry gate: refuse existing exposure or same-side working/unresolved orders. Protective exits remain exempt. Set exactly one of this and pullback additions when the policy is enabled."},
					{Path: "trading.entry_policy.pullback_additions.enabled", Label: "Pullback additions", Kind: KindBool, Help: "Allow ONE addition per position, no larger than the original entry: a winning long (price and limit at or above average cost) on a pullback to its 20-day average with the trend intact and every share protected. Exclusive with no position additions."},
					{Path: "trading.entry_policy.pullback_additions.max_distance_atr", Label: "Pullback band (x ATR14)", Kind: KindFloat, Help: "Last close and the add's limit must lie within this many ATR14 of the 20-day SMA. Must be positive."},
					{Path: "trading.entry_policy.pullback_additions.rsi_min", Label: "Pullback RSI14 minimum", Kind: KindFloat},
					{Path: "trading.entry_policy.pullback_additions.rsi_max", Label: "Pullback RSI14 maximum", Kind: KindFloat, Help: "The band must be within 0-100 with minimum below maximum."},
					{Path: "trading.entry_policy.max_risk_usd", Label: "Max planned entry loss (USD)", Kind: KindFloat, Help: "Quantity times distance to stop; gaps, slippage and commissions can exceed this amount. Must be positive when enabled."},
					{Path: "trading.entry_policy.min_notional_usd", Label: "Min entry notional (USD)", Kind: KindFloat},
					{Path: "trading.entry_policy.max_entries_per_tick", Label: "Max new entries per tick", Kind: KindInt, Help: "Must be positive when enabled. Applies separately to proposals and approvals."},
					{Path: "trading.entry_policy.max_gross_exposure_usd", Label: "Max gross exposure (USD)", Kind: KindFloat, Help: "Broker entry gate: held market value plus working parent-order notional plus the new order. 0 = off."},
					{Path: "trading.entry_policy.max_positions", Label: "Max positions", Kind: KindInt, Help: "Broker entry gate: distinct held plus pending symbols including the new one. 0 = off."},
					{Path: "trading.entry_policy.daily_loss_pause_usd", Label: "Daily loss pause (USD)", Kind: KindFloat, Help: "Broker entry gate: no new entries once the session's realised P&L is at or below the negated value. 0 = off."},
					{Path: "trading.entry_policy.sleeve", Label: "Sleeve", Kind: KindBool, Help: "Paper only. The project trades and counts only its new-entry symbols, closes included, so two strategies can share one paper account. No symbol may be in two sleeves."},
					{Path: "trading.analysis_evidence.enabled", Label: "Analysis evidence gate", Kind: KindBool, Help: "Fail the strategist step unless its tool audit shows every held, benchmark and entry-universe symbol was examined and carried values match tool outputs."},
					{Path: "trading.analysis_evidence.min_daily_bars", Label: "Min daily bars for evidence", Kind: KindInt, Help: "Bars a get_historical_bars fallback must return to count as examining a symbol. Must be positive when enabled."},
					{Path: "trading.analysis_evidence.benchmark_symbols", Label: "Benchmark symbols", Kind: KindStringList, Help: "Examined every tick alongside held and entry-universe symbols."},
					{Path: "trading.notify_fills_chat_id", Label: "Notify fills chat ID", Kind: KindInt},
					// Scorecard/regime entry floor — dark by default; both enabled flags
					// gate the code-enforced scorecard_floor verifier.
					{Path: "trading.scorecard.enabled", Label: "Scorecard floor enabled", Kind: KindBool, Help: "Enable the code-enforced scorecard entry floor. Off = no-op."},
					{Path: "trading.scorecard.min_entry_total", Label: "Min entry scorecard total", Kind: KindInt, Help: "Opens below this scorecard total are rejected."},
					{Path: "trading.regime.enabled", Label: "Regime floor enabled", Kind: KindBool, Help: "Enable the regime component of the entry floor. Off = no-op."},
					{Path: "trading.regime.block_long_in_risk_off", Label: "Block longs in RISK_OFF", Kind: KindBool},
					{Path: "trading.regime.block_long_at_score", Label: "Block longs at regime score", Kind: KindInt, Default: "-1", Help: "-1: any RISK_OFF read blocks longs; -2: only a strong RISK_OFF (score -2) does."},
					{Path: "trading.regime.max_staleness_days", Label: "Max regime staleness (days)", Kind: KindInt},
					{Path: "trading.regime.stale_behavior", Label: "Stale regime behavior", Kind: KindEnum, Enum: []string{"block_opens", "neutral", "last_known"}, Help: "Fail-closed: empty/unknown blocks opens; only neutral/last_known opt out."},
					{Path: "trading.rules.authority", Label: "Who decides opens", Kind: KindEnum, Enum: []string{"shadow", "engine"}, Default: "shadow", Help: "shadow: the strategist decides and the rule engine only records; engine: the rule engine replaces the strategist's opens."},
					{Path: "trading.rules.recovery_trial", Label: "Recovery entry trial", Kind: KindBool, Help: "Paper only. Also opens while SPY is below its 200-day average but back above its 20-day one, at half the planned risk."},
					{Path: "trading.hold_refresh.enabled", Label: "Hold-and-refresh baseline", Kind: KindBool, Help: "Paper only; needs the sleeve. Holds the targets in equal slots; code places the orders, no model decides."},
					{Path: "trading.hold_refresh.targets", Label: "Baseline targets", Kind: KindStringList, Help: "The symbols of the last quarterly refresh. Each must be a new-entry symbol."},
					{Path: "trading.hold_refresh.slots", Label: "Baseline slots", Kind: KindInt, Help: "Each slot is the capital divided by this number. A slot with no target holds the filler."},
					{Path: "trading.hold_refresh.capital_usd", Label: "Baseline capital (USD)", Kind: KindFloat},
					{Path: "trading.hold_refresh.stop_pct", Label: "Baseline stop (fraction)", Kind: KindFloat, Help: "Fixed stop below each buy's limit. Above 0, at most 0.25."},
					{Path: "trading.hold_refresh.filler", Label: "Baseline filler", Kind: KindString, Help: "Held in the slots no target fills, for example SPY."},
					{Path: "trading.hold_refresh.refreshed", Label: "Baseline refresh date", Kind: KindString, Help: "YYYY-MM-DD of the refresh the targets belong to. Nothing is bought from a list older than 100 days."},
					{Path: "trading.protected_symbols", Label: "Protected symbols", Kind: KindStringList, Help: "The floor refuses to close (intent=close) any symbol listed here."},
				},
			},
			{
				Title:    "Inter-project",
				Advanced: true,
				Fields: []Field{
					{Path: "pedantic", Label: "Pedantic mode", Kind: KindBool},
					{Path: "maxCallDepth", Label: "Max call depth", Kind: KindInt},
					{Path: "acceptCallsFrom", Label: "Accept calls from", Kind: KindStringList, Help: "Project IDs allowed to call into this project."},
					{Path: "canCallProjects", Label: "Can call projects", Kind: KindStringList, Help: "Project IDs this project may call out to."},
				},
			},
			{
				// The weekly grooming limits (GitHub #965, #1050). Only the
				// per-run limits are here: they bound how much a run does
				// inside writes the YAML already grants. The switches that
				// grant a write stay YAML-only (ProjectDeferredPaths).
				Title:    "Issue grooming limits",
				Help:     "Per-run limits for the issue-grooming tools, 0 to 500. The switches that turn a grooming write on are set in the project file.",
				Advanced: true,
				Fields: []Field{
					{Path: "forge.issues.max_reads_per_run", Label: "Issue reads per run", Kind: KindInt, Help: "Forge read calls one task may make, 0 to 500. Blank or 0 keeps the default of 100. The task's 8 MiB read-data limit still applies."},
					{Path: "forge.issues.max_label_writes_per_run", Label: "Label writes per run", Kind: KindInt, Help: "Label adds and moves one run may make. Needs a limit above 0 once removable labels are set."},
					{Path: "forge.issues.max_comments_per_run", Label: "Comments per run", Kind: KindInt, Help: "Status comments one run may post. Needs a limit above 0 while comments are enabled."},
					{Path: "forge.issues.max_close_proposals_per_run", Label: "Close proposals per run", Kind: KindInt, Help: "Issues one run may propose to close; each closes only when approved. Needs a limit above 0 while close batches are enabled."},
					{Path: "forge.issues.max_customer_lines_per_run", Label: "Customer lines per run", Kind: KindInt, Help: "Issues one run may give a plain-words 'For the customer' line, where they have none. Needs a limit above 0 while customer lines are enabled."},
				},
			},
		},
	}, registry.Project{})
}

// ProjectDeferredPaths are registry.Project yaml leaves intentionally NOT
// yet given a structured form (Phase 1) — credentials, connector configs,
// opaque blocks, and lifecycle state managed by dedicated flows. They stay
// editable via the raw-YAML editor. The drift-guard treats these as
// consciously-deferred (not missing); shrink this set as forms are added.
var ProjectDeferredPaths = []string{
	// GitHub #965 (github-app-channel design, "Phase 2b"): the grooming
	// switches that grant a write stay YAML-only, like the issue grants
	// below, so turning one on is a deliberate config edit. Their per-run
	// limits are in the form ("Issue grooming limits"). dry_run is here
	// because switching it off turns every grooming write on.
	"forge.issues.removable_labels",
	"forge.issues.evidence_labels",
	"forge.issues.comments_enabled",
	"forge.issues.close_batches_enabled",
	"forge.issues.customer_lines_enabled", // GitHub #1180
	"forge.issues.open_change_requests",   // GitHub #1260
	"forge.issues.dry_run",
	// Part 24 §24.6 (#920): rendered by the agent admin verbs on an agent
	// project and approved on the phone; never set in the operator form.
	"memory.shared_with_namespace",
	// GitHub #800: written by Vornik for an installed repository's review
	// project; an operator never sets them in the form.
	"github.use_registration",
	"forge.github.use_registration",
	"github_app.use_registration",
	// Permissions — security-sensitive (tool/secret allowlists).
	"permissions.secrets",
	"permissions.allowedTools",
	"permissions.api_providers",
	// Web write-action allowlist — deny-by-default security gate for supervised
	// web writes; YAML-only like the other allowlists (no casual form field).
	"web.write_allowlist",
	// Chat memory-write channel opt-in — deny-by-default security gate for
	// durable memory writes (chat memory-write design §5.1); YAML-only like the
	// other allowlists so granting a channel is a deliberate config edit.
	"memory.write_channels",
	// Daemon-only provenance clone and its trusted branch (GitHub #499,
	// design 22 part 8g) — the trust root for companion-delegated design
	// chunks; YAML-only so moving the trust root is a deliberate config edit.
	"memory.provenance_clone",
	"memory.provenance_branch",
	// Repository mirror prefixes (#639, design 22 "Amendment 2026-11-04")
	// decide what the hourly sweep brings into memory; YAML-only like the
	// trust root above.
	"memory.mirror_paths",
	// Lifts the disclosure marks for the mirror (#1316): a deliberate config
	// edit like the paths above, never a checkbox.
	"memory.mirror_marked_files",
	// Companion hint controls (#634, companion hardening design §13 H6):
	// hints on/off and muted hint ids, a deliberate config edit.
	"companion.hints",
	"companion.mute",
	// Broker-project flag (privileged-work broker design 2026-09-29) — turns
	// every key on the project broker-only; a deliberate config edit, not a
	// checkbox.
	"broker",
	// Companion push reach (broker write-actions design §7a) — opens private
	// ranges to outbound webhooks; YAML-only like the other network
	// allowlists, so widening reach is a deliberate config edit.
	"companion_push.allowed_cidrs",
	// Per-project REST providers (agent-administered Vornik §8.3) — written by
	// the agent admin verbs and approved on a device; agent projects only.
	"apis",
	// MCP server wiring — complex nested blocks.
	"mcp.servers",
	"mcp.toolRateLimits",
	// Signed webhook sources.
	"webhooks.sources",
	// Trading per-project order rate-limit (pre-live ops knob; YAML-only like the other *_rps limits).
	"trading_rate_limit.orders_per_minute", "trading_rate_limit.orders_per_hour",
	// Regime per-region min component count — a map[string]int (e.g. {us:6, eu:5,
	// apac:4}); no scalar form Kind, so it stays a raw-YAML block.
	"trading.regime.min_component_count",
	// Declared feed cadences (2026-09-10) — a []AutonomyFeed{slug, cadence},
	// no scalar form Kind for a list of structs, so it stays a raw-YAML
	// block like the regime min-component-count map above. Editing it
	// wrong is caught at registry load (duplicate slug, bad cadence), not
	// silently accepted, so the raw-YAML escape hatch is not unsafe here.
	"autonomy.feeds",
	// Dependency manifest (2026-09-19) — a []projectdeps.Entry{ecosystem,
	// lockfile}, the same list-of-structs shape as autonomy.feeds above and
	// deferred for the same reason: no scalar form Kind. Editing it wrong is
	// caught at registry load — an unknown ecosystem, a lockfile escaping the
	// project tree, or an `install:` field are all refused by name — and the
	// project_dependencies doctor check reports a manifest that cannot be
	// materialised, so the raw-YAML hatch is not unsafe here.
	"dependencies",
	// GitHub App channel + outbound credentials.
	"github_app.app_id", "github_app.private_key_path", "github_app.installation_id",
	"github_app.api_base_url", "github_app.webhook_secret_env", "github_app.repo_allowlist",
	"github_app.task_labels", "github_app.pr_review_labels", "github_app.sender_allowlist",
	"github_app.reply_workflow_id", "github_app.pr_review_workflow_id",
	// PR re-review triggers (2026-09-01). YAML-only alongside the rest of the
	// github_app block; both are per-installation review-policy switches rather
	// than anything the project form edits.
	//
	// Since 2026-09-13 these are the LEGACY spelling of `forge.auto_review_on_push`
	// / `forge.review_draft_prs` below — still read, and now applied on every
	// ingress rather than only the App channel. Kept deferred rather than
	// surfaced in the form precisely because the form should not teach the
	// older of two spellings.
	"github_app.auto_review_on_push", "github_app.review_draft_prs",
	// CI outcome ingestion (2026-09-08). YAML-only for the same reason as its
	// neighbours: a per-installation policy switch, not a field the project
	// form edits.
	"github_app.ci_workflow_id",
	// Forge CI-outcome ingestion (2026-09-08). YAML-only: a per-project
	// ingestion policy with byte ceilings and a workflow-id reference, none of
	// which the project form edits.
	"forge.ci.enabled", "forge.ci.artifact_name",
	"forge.ci.max_artifact_bytes", "forge.ci.max_excerpt_bytes",
	"forge.ci.review_on_failure", "forge.ci.success_workflow_id",
	"forge.ci.workflow_paths", "forge.ci.comment_on_failure",
	"forge.ci.trigger_workflow_paths", "forge.ci.block_approval_on_failure",
	// The App review canary's floors (GitHub #873). YAML-only: set after
	// four measured runs, per the forge guide; the form does not edit them.
	"forge.canary.floor_detections", "forge.canary.ceiling_decoys",
	"github.app_id", "github.installation_id", "github.private_key_path", "github.api_base_url",
	"github.repo",
	// Forge automation. mention_handle joins the rest of the block as YAML-only:
	// it is a deployment identity (the operator's own GitHub App slug) set once
	// alongside the credentials it belongs with, not a per-project knob the
	// project form edits.
	"forge.provider", "forge.mention_handle",
	// Review-trigger policy (2026-09-13), ingress-neutral: it applies to the
	// GitHub App channel and the generic webhook relay alike. YAML-only with
	// the rest of the forge block — it is a review-policy switch set beside
	// the ingress configuration it governs, not a per-project knob the project
	// form edits, and it is the same decision the two github_app entries above
	// are deferred for.
	"forge.auto_review_on_push", "forge.review_draft_prs",
	"forge.github.app_id", "forge.github.installation_id",
	"forge.github.private_key_path", "forge.github.api_base_url",
	"forge.github.repo",
	// The GitLab connection (GitHub #1133), YAML-only like the GitHub block
	// beside it: an instance URL, a token's variable name, private ranges.
	"forge.gitlab.base_url", "forge.gitlab.token_env", "forge.gitlab.allowed_cidrs", "forge.gitlab.labels_on_open",
	// Issue triage grants are operator-reviewed YAML-only policy beside App credentials.
	"forge.issues.repos", "forge.issues.labels_enabled",
	"forge.issues.allowed_labels", "forge.issues.close_enabled",
	// The operator's acceptance of unapproved issue writes (audit 2026-10-12,
	// finding C) is YAML-only by design: no form, assistant or agent edits it.
	"forge.issues.writes_without_approval",
	// Email connector (IMAP/SMTP, secrets via env).
	"email.imap_host", "email.imap_port", "email.imap_username", "email.imap_password_env",
	"email.imap_mailbox", "email.smtp_host", "email.smtp_port", "email.smtp_username",
	"email.smtp_password_env", "email.from_address", "email.sender_allowlist",
	"email.poll_interval", "email.attachment_size_cap_bytes", "email.attachment_store_dir",
	"email.verify_inbound_auth", "email.auth_policy", "email.trusted_auth_servers",
	// Slack connector.
	"slack.team_id", "slack.signing_secret_env", "slack.bot_token_env",
	"slack.channel_allowlist", "slack.sender_allowlist", "slack.verify_inbound_signature",
	// allow_unlisted_senders re-opens an empty allowlist (see
	// registry.Project). Deferred with its siblings rather than surfaced:
	// the allowlist it overrides is itself YAML-only, so a form carrying the
	// override alone would be harder to reason about, not easier. Surfacing
	// the Slack authz block as a whole is the real fix and is backlogged.
	"slack.allow_unlisted_senders",
	"slack.post_message_rps", "slack.post_message_burst",
	"slack.slash_command", "slack.progress_signal", "slack.progress_signal_gap",
	// Voice STT/TTS providers.
	"voice.stt.provider", "voice.stt.model", "voice.stt.binary_path", "voice.stt.ffmpeg_path",
	"voice.stt.language_hint", "voice.tts.provider", "voice.tts.voice", "voice.tts.binary_path",
	"voice.tts.ffmpeg_path", "voice.tts.speed", "voice.tts.max_text_runes",
	// Opaque / specialized blocks.
	"verifiers",
	"assistant.model",
	"hallucinationJudge.enabled", "hallucinationJudge.model", "hallucinationJudge.prompt",
	"allowSpawn.templates", "allowSpawn.maxSpawnsPerDay",
	// Lifecycle — managed by archive/restore actions, not free editing.
	"lifecycle.status", "lifecycle.archivedAt", "lifecycle.scheduledDeleteAt",
	"lifecycle.reason", "lifecycle.archivedBy", "lifecycle.restrictedDeletionConfirmedBy",
	// Git-over-HTTPS workspace access (Task 3.2). Surfaced in the
	// project-detail Git-access panel; set via raw YAML.
	"git.enabled",
	// Pre-work refresh from origin (executor design §9.6, GitHub #400) — makes
	// the clone origin's and moves workspace-only commits off HEAD before each
	// scheduled task; YAML-only so opting in is a deliberate config edit.
	"workspace.refresh_before_work", "workspace.refresh_branch",
	// Narrated Execution per-project opt-in/opt-out (task 2.3,
	// https://docs.vornik.io §5.7/§9 Q3).
	// Mirrors hallucinationJudge.enabled above — a bare bool toggle with
	// no dedicated form section yet; a project settings UI panel is
	// future work, not part of task 2.3.
	"narrator.chat_push", "narrator.no_narration",
}
