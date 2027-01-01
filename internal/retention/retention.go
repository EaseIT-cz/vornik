// Package retention prunes historical operational state older than
// configured thresholds. It runs inside the daemon as a background
// goroutine and is also exposed via `vornikctl retention [preview]`.
//
// What gets pruned for each project (the main ones; run() is the full list):
//   - task_llm_usage   — cost history
//   - tool_audit_log   — tool calls, kept at least the floor of
//     ResolveToolAuditFloor
//   - chat_audit_log; with it, in any project, the chat and step
//     prompts nothing refers to
//   - terminal tasks + their cascaded executions
//   - terminal executions (stand-alone)
//   - artifacts — both the DB record and the file on disk
//   - orphan worktree directories for long-terminal tasks
//   - task_messages — when TaskMessagesDays > 0 (independent of the
//     parent task's retention; tasks still cascade-delete their
//     messages regardless)
//   - project_memory_chunks — when MemoryChunksDays > 0 (operator
//     opt-in escape hatch on top of per-class TTL), and those whose
//     class TTL has passed
//   - the audit rows of memory ingest, retrieval, policy and eviction
//
// Tables without a project (sessions, sign-in codes and tokens, web chats,
// companion events, caches) are pruned by runGlobal.
//
// What is NEVER pruned:
//   - project_memory_chunks unless MemoryChunksDays > 0 (it's the
//     product; per-class TTL handles ordinary retention)
//   - non-terminal tasks or executions (active work)
//   - migrations / schema_version
package retention

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/persistence"

	"github.com/lib/pq"
	"github.com/rs/zerolog"
	msqlite "modernc.org/sqlite"

	"vornik.io/vornik/internal/graphsweep"
)

// Defaults for the retention windows, in days. Each per-project field
// inherits from here when zero. Intentionally conservative — expanding
// the retention is a config change; shortening it is a policy decision.
const (
	DefaultTaskLLMUsageDays = 90
	// DefaultToolAuditDays is the compiled tool_audit_log window. 180 since
	// 2026-10-12 (was 30): a default below ToolAuditFloorDays would only ever
	// be clamped up to it. See ToolAuditFloorDays.
	DefaultToolAuditDays = 180
	// DefaultChatAuditDays bounds chat_audit_log. 90, deliberately longer
	// than DefaultTasksDays (60), so a task's origin row outlives by a month
	// any task that could still need it for delivery — the reference guard in
	// pruneChatAuditLog is then belt-and-braces rather than load-bearing.
	//
	// It is also an upgrade horizon, not just a cleanup one: this table has
	// never been swept, so the first sweep after this ships is the only one
	// that will ever remove years at once. See
	// https://docs.vornik.io §4.1.
	DefaultChatAuditDays  = 90
	DefaultTasksDays      = 60
	DefaultExecutionsDays = 60
	DefaultArtifactsDays  = 60
	// DefaultTaskMessagesDays is 0 — independent prune disabled by
	// default. Parent-task retention cascades to messages via FK; an
	// explicit setting only matters when operators want messages
	// trimmed faster than terminal tasks.
	DefaultTaskMessagesDays = 0
	// DefaultMemoryChunksDays is 0 — class TTL handles ordinary
	// retention. Operator opt-in escape hatch.
	DefaultMemoryChunksDays = 0
	// DefaultGraphQuarantineDays is 30 — long enough that a misconfigured TTL
	// noticed within a month is recoverable with UpdateLifecycle, short enough
	// that derived personal data does not outlive the policy that expired its
	// source indefinitely.
	DefaultGraphQuarantineDays = 30
	// DefaultMemoryIngestAuditDays bounds the memory_ingest_audit
	// table (Path A + Path B deposit trail). Always-on at 90 days:
	// without it the table grows forever (mitigation plan §7.3 / §10).
	// 90d matches the cost-history window and is long enough for
	// compliance review while preventing unbounded growth.
	DefaultMemoryIngestAuditDays = 90
	// DefaultMemoryPolicyEvalAllowDays bounds the dense `allow` rows
	// in memory_policy_evaluations. Always-on at 30 days: one row per
	// chunk per recall, so allow rows dominate and accumulate fast.
	// The firewall LLD § Retention specifies 30d for the allow trail.
	// Migration 80's idx_policy_eval_evaluated_at_allow (partial on
	// decision='allow') keeps the sweep query fast.
	DefaultMemoryPolicyEvalAllowDays = 30
	// DefaultMemoryPolicyEvalBlockDays bounds the `block_*` rows — the
	// compliance trail. Always-on at 365 days per the firewall LLD §
	// Retention ("block rows live a year minimum"). Migration 80's
	// idx_policy_eval_decision_recent (partial on decision <> 'allow')
	// supports the sweep.
	DefaultMemoryPolicyEvalBlockDays = 365
	// DefaultMemoryEvictionAuditDays bounds memory_eviction_audit and
	// memory_eviction_runs — the hard-eviction tombstones and their headers.
	//
	// 365, matching MemoryPolicyEvalBlockDays and for the same reason: this is
	// the compliance trail, not a dense operational one. Both tables are
	// registered erasure-exempt under Art 17(3)(b) (erasing them would destroy
	// the evidence that an erasure happened) and NEITHER was swept by anything —
	// they appeared in no allowlist and grew without bound.
	//
	// EXEMPT FROM ERASURE IS NOT EXEMPT FROM RETENTION. That rule is already
	// written down: 2026-07-30-chat-memory-write-design.md §5.3.4 requires an
	// audit table to settle three things — registration as erasure-exempt BY
	// NAME, disclosure in the retained-categories report, and sweeping on its own
	// horizon. The first two were done for both tables; the third was done for
	// neither. Indefinite retention of a table holding an operator identifier and
	// a free-text reason sits badly with Art 5(1)(e) whatever ground justifies
	// keeping it for a while.
	//
	// Priced honestly: production holds 1,240 tombstones across almost three
	// months, and eviction is an operator action rather than a hot path. This is
	// a correctness-of-posture fix, not a capacity one — which is why the horizon
	// is generous rather than tight.
	DefaultMemoryEvictionAuditDays = 365

	// DefaultExecutionRatingsDays bounds execution_ratings when the operator
	// configures nothing. Longer than any other retention class on purpose: a
	// rating is a few bytes, it is the scarcest signal in the system, and
	// phase 2's rollup compares windows on either side of a change — a horizon
	// shorter than the comparison would silently narrow it.
	//
	// A number rather than "forever" because an unbounded table is a decision
	// nobody made (ratings design §6).
	DefaultExecutionRatingsDays = 400
	// DefaultConfigApplyJournalDays keeps a config_apply_journal row for 30
	// days after its TERMINAL transition (LLD 2026-09-13 config-apply-journal
	// §1.5). The journal outlives the apply on purpose: its pre-images are the
	// only record that can restore a bundle a later checkpoint turns out to
	// have mis-applied. A row that is not terminal — in flight, or DRIFT
	// waiting for an operator — is never pruned, whatever its age.
	DefaultConfigApplyJournalDays = 30
	// DefaultBlackboxTraceCacheDays bounds blackbox_trace_cache: one day, the
	// cache's own TTL (engine.DefaultCacheTTL). A row past it is never served.
	// GitHub #394; design 2026-10-12-tool-audit-retention-floor §8.2.1.
	DefaultBlackboxTraceCacheDays = 1
	// DefaultProjectGistsDays bounds project_gists: a week without a refresh
	// (the term loop runs every 10 minutes, the narrative loop hourly) means
	// the loop no longer covers the project or the narrative. GitHub #394;
	// design §8.2.2.
	DefaultProjectGistsDays = 7
	// MinimumFloorDays is the absolute minimum any window can be pinned
	// to regardless of operator config. Protects against typos that
	// would nuke fresh operational data.
	MinimumFloorDays = 1

	// ToolAuditFloorDays is the six-month minimum for tool_audit_log (EU AI
	// Act Art 26(6): deployers keep automatically generated logs "of at least
	// six months, unless provided otherwise in applicable Union or national
	// law"). It overrides any lower daemon or project tool_audit_days. A
	// deployer bound by such other law lowers it explicitly with
	// retention.tool_audit_floor_override — see ResolveToolAuditFloor and
	// https://docs.vornik.io
	ToolAuditFloorDays = 180
)

// ResolveToolAuditFloor turns the daemon's retention.tool_audit_floor_days,
// retention.tool_audit_floor_override and retention.tool_audit_floor_override_basis
// into the effective floor, plus a warning for the operator log when the
// configuration asked for less than six months.
//
//   - days >= six months                 → days (raising the floor needs no override)
//   - days < six months, no override     → ToolAuditFloorDays; a lower value is ignored
//   - override, but basis empty          → ToolAuditFloorDays; the override is refused
//   - override with a basis              → days (MinimumFloorDays when days <= 0)
//
// The basis is required because there are only two legitimate reasons to keep
// these logs for less than six months — other Union or national law requires a
// shorter period (the Art 26(6) exception), or Art 26 does not bind this
// deployment (not an Annex III high-risk use) — and the config must say which,
// so the record of WHY outlives the log line (design §2.2).
func ResolveToolAuditFloor(days int, override bool, basis string) (int, string) {
	if days >= ToolAuditFloorDays {
		return days, ""
	}
	if !override {
		if days == 0 {
			return ToolAuditFloorDays, ""
		}
		return ToolAuditFloorDays, fmt.Sprintf(
			"retention.tool_audit_floor_days=%d ignored: below the %d-day (six-month, AI Act Art 26(6)) floor; "+
				"set retention.tool_audit_floor_override: true and retention.tool_audit_floor_override_basis to lower it",
			days, ToolAuditFloorDays)
	}
	if strings.TrimSpace(basis) == "" {
		return ToolAuditFloorDays, fmt.Sprintf(
			"retention.tool_audit_floor_override ignored: retention.tool_audit_floor_override_basis is empty — state why "+
				"six months does not apply (a law requiring a shorter period, or not a high-risk deployment); keeping the %d-day floor",
			ToolAuditFloorDays)
	}
	if days < MinimumFloorDays {
		days = MinimumFloorDays
	}
	return days, fmt.Sprintf(
		"tool_audit_log retention floor lowered to %d day(s), below the six-month AI Act Art 26(6) minimum, "+
			"by retention.tool_audit_floor_override (basis: %q)", days, strings.TrimSpace(basis))
}

// EffectiveToolAuditFloor maps a resolved floor (ResolveToolAuditFloor's
// result, or zero from a caller that never set one) to the floor in force.
// Zero means ToolAuditFloorDays, so forgetting the floor keeps the log rather
// than releasing it. Every path that deletes tool_audit_log rows by age — the
// sweeper and the doctor orphan probe — goes through this one function.
func EffectiveToolAuditFloor(floorDays int) int {
	if floorDays > 0 {
		return floorDays
	}
	return ToolAuditFloorDays
}

// toolAuditFloor is the effective floor carried on a Policy.
func (p Policy) toolAuditFloor() int {
	return EffectiveToolAuditFloor(p.ToolAuditFloorDays)
}

// toolAuditWindow is ToolAuditDays clamped up to the floor. Resolve and the
// sweeper both call it, so a Policy built without Resolve still cannot prune
// under the floor.
func (p Policy) toolAuditWindow() int {
	days := p.ToolAuditDays
	if days < MinimumFloorDays {
		days = MinimumFloorDays
	}
	if f := p.toolAuditFloor(); days < f {
		days = f
	}
	return days
}

// Policy is the effective (resolved) retention window for one project.
type Policy struct {
	MemoryRequireApproval bool
	ProjectID             string
	TaskLLMUsageDays      int
	ToolAuditDays         int
	// ToolAuditFloorDays is the minimum ToolAuditDays may resolve to. Read
	// from the DEFAULTS policy only (a project cannot lower the deployer's
	// floor); zero means ToolAuditFloorDays. Build it with
	// ResolveToolAuditFloor.
	ToolAuditFloorDays int
	TasksDays          int
	ExecutionsDays     int
	ArtifactsDays      int
	// TaskMessagesDays prunes task_messages by created_at when > 0.
	// Zero means "no independent prune" — messages still cascade
	// from their parent task.
	TaskMessagesDays int
	// MemoryChunksDays prunes project_memory_chunks by created_at
	// when > 0. Zero means "no operator-level cap" — class TTL is
	// the only mechanism.
	MemoryChunksDays int
	// GraphQuarantineDays bounds how long knowledge-graph rows parked by
	// this sweeper survive before being hard-deleted. Always-on; zero → the
	// compiled default. Parking bounds visibility, not retention — see
	// graphsweep.PurgeQuarantined.
	GraphQuarantineDays int
	// MemoryIngestAuditDays prunes memory_ingest_audit by ingested_at.
	// Always-on (default 90); the deposit trail otherwise grows
	// unbounded. See mitigation plan §7.3.
	MemoryIngestAuditDays int
	// MemoryPolicyEvalAllowDays prunes the dense `allow` rows in
	// memory_policy_evaluations by evaluated_at. Always-on (default
	// 30). Without it the firewall audit trail grows forever — the
	// gap the 2026-05-29 audit flagged (§8.3). See firewall LLD §
	// Retention.
	MemoryPolicyEvalAllowDays int
	// MemoryPolicyEvalBlockDays prunes the `block_*` (compliance)
	// rows in memory_policy_evaluations. Always-on (default 365).
	MemoryPolicyEvalBlockDays int
	// MemoryEvictionAuditDays prunes memory_eviction_audit and
	// memory_eviction_runs by evicted_at. Always-on (default 365).
	// See DefaultMemoryEvictionAuditDays.
	MemoryEvictionAuditDays int
	// ChatAuditDays prunes chat_audit_log by ts. Always-on (default 90).
	// Rows still referenced by a tasks.chat_turn_id are never pruned however
	// old — they are the only record of where a finished task's result gets
	// delivered.
	ChatAuditDays int
}

// Resolve combines a per-project policy with daemon-wide defaults, filling
// in zeros from the defaults and applying the minimum floor.
func Resolve(projectID string, perProject, defaults Policy) Policy {
	pick := func(a, b, def int) int {
		if a > 0 {
			return a
		}
		if b > 0 {
			return b
		}
		return def
	}
	out := Policy{
		ProjectID:             projectID,
		MemoryRequireApproval: perProject.MemoryRequireApproval,
		TaskLLMUsageDays:      pick(perProject.TaskLLMUsageDays, defaults.TaskLLMUsageDays, DefaultTaskLLMUsageDays),
		ToolAuditDays:         pick(perProject.ToolAuditDays, defaults.ToolAuditDays, DefaultToolAuditDays),
		ToolAuditFloorDays:    defaults.ToolAuditFloorDays,
		TasksDays:             pick(perProject.TasksDays, defaults.TasksDays, DefaultTasksDays),
		ExecutionsDays:        pick(perProject.ExecutionsDays, defaults.ExecutionsDays, DefaultExecutionsDays),
		ArtifactsDays:         pick(perProject.ArtifactsDays, defaults.ArtifactsDays, DefaultArtifactsDays),
		// TaskMessagesDays / MemoryChunksDays default to 0 — opt-in
		// only — so pick() with DefaultX=0 returns the per-project
		// or default value verbatim. A 0-floor field would mistakenly
		// promote a deliberately-zero value to MinimumFloorDays.
		TaskMessagesDays: pickOptIn(perProject.TaskMessagesDays, defaults.TaskMessagesDays),
		MemoryChunksDays: pickOptIn(perProject.MemoryChunksDays, defaults.MemoryChunksDays),
		// Carried verbatim, never floored: negative is the legal-hold switch
		// that disables the quarantined-graph purge, zero is the default at
		// the purge (purgeQuarantinedGraph). #334 audit 2026-10-14: this
		// field was not carried at all, so every sweep used the default and
		// the documented -1 did nothing. A project has no override today.
		GraphQuarantineDays: pickSigned(perProject.GraphQuarantineDays, defaults.GraphQuarantineDays),
		// Always-on, like the cost-history window.
		MemoryIngestAuditDays: pick(perProject.MemoryIngestAuditDays, defaults.MemoryIngestAuditDays, DefaultMemoryIngestAuditDays),
		// Firewall audit trail — always-on, split allow/block windows.
		MemoryPolicyEvalAllowDays: pick(perProject.MemoryPolicyEvalAllowDays, defaults.MemoryPolicyEvalAllowDays, DefaultMemoryPolicyEvalAllowDays),
		MemoryPolicyEvalBlockDays: pick(perProject.MemoryPolicyEvalBlockDays, defaults.MemoryPolicyEvalBlockDays, DefaultMemoryPolicyEvalBlockDays),
		MemoryEvictionAuditDays:   pick(perProject.MemoryEvictionAuditDays, defaults.MemoryEvictionAuditDays, DefaultMemoryEvictionAuditDays),
		ChatAuditDays:             pick(perProject.ChatAuditDays, defaults.ChatAuditDays, DefaultChatAuditDays),
	}
	// Apply the floor — only to the always-on fields. Opt-in fields
	// (TaskMessages, MemoryChunks) stay at 0 = disabled, otherwise
	// at whatever > 0 the operator chose, clamped to floor below.
	if out.TaskLLMUsageDays < MinimumFloorDays {
		out.TaskLLMUsageDays = MinimumFloorDays
	}
	// tool_audit_log: the six-month floor (or the operator's override of it).
	out.ToolAuditFloorDays = out.toolAuditFloor()
	out.ToolAuditDays = out.toolAuditWindow()
	if out.ChatAuditDays < MinimumFloorDays {
		out.ChatAuditDays = MinimumFloorDays
	}
	if out.TasksDays < MinimumFloorDays {
		out.TasksDays = MinimumFloorDays
	}
	if out.ExecutionsDays < MinimumFloorDays {
		out.ExecutionsDays = MinimumFloorDays
	}
	if out.MemoryIngestAuditDays < MinimumFloorDays {
		out.MemoryIngestAuditDays = MinimumFloorDays
	}
	if out.MemoryPolicyEvalAllowDays < MinimumFloorDays {
		out.MemoryPolicyEvalAllowDays = MinimumFloorDays
	}
	if out.MemoryPolicyEvalBlockDays < MinimumFloorDays {
		out.MemoryPolicyEvalBlockDays = MinimumFloorDays
	}
	if out.ArtifactsDays < MinimumFloorDays {
		out.ArtifactsDays = MinimumFloorDays
	}
	// Opt-in fields: only clamp when > 0 (a non-zero typo of "0"
	// stays at 0 = disabled, but "0.5" — not representable as int
	// — never happens; what DOES happen is operator typos like
	// "1" hour intending "1 day"; floor still applies).
	if out.TaskMessagesDays > 0 && out.TaskMessagesDays < MinimumFloorDays {
		out.TaskMessagesDays = MinimumFloorDays
	}
	if out.MemoryChunksDays > 0 && out.MemoryChunksDays < MinimumFloorDays {
		out.MemoryChunksDays = MinimumFloorDays
	}
	return out
}

// pickSigned returns perProject when it is set (non-zero, negative
// included), else defaults: for a window whose negative value means
// "disabled" (GraphQuarantineDays), which pickOptIn would drop.
func pickSigned(perProject, defaults int) int {
	if perProject != 0 {
		return perProject
	}
	return defaults
}

// pickOptIn resolves opt-in (default-disabled) fields. Per-project
// non-zero wins; otherwise defaults non-zero wins; otherwise 0
// (disabled). Distinct from `pick` which falls back to the
// compiled-in default day count.
func pickOptIn(perProject, defaults int) int {
	if perProject > 0 {
		return perProject
	}
	if defaults > 0 {
		return defaults
	}
	return 0
}

// addQuarantined accumulates one chunk-prune's graph outcome. Both chunk paths
// feed it, so a project swept by the TTL sweep and the operator ceiling in the
// same cycle reports the sum rather than the last one.
func (c *Counts) addQuarantined(q graphsweep.QuarantineCounts) {
	c.MemoryGraphEdgesQuarantined += q.Edges
	c.MemoryGraphEntitiesQuarantined += q.Entities
}

// Counts reports how many rows were (or would be) pruned in each table.
// Used by both Sweep (actual) and Preview (dry-run).
type Counts struct {
	// MemoryEvictionAudit / MemoryEvictionRuns are the hard-eviction tombstones
	// and their headers, swept together on one horizon. Reported separately
	// because a header surviving its tombstones is the expected steady state
	// within a run's own window, and a reader needs to see which half moved.
	MemoryEvictionAudit int
	MemoryEvictionRuns  int

	TaskLLMUsage int
	ToolAudit    int
	// AgentAdminRefusals is the count of agent_admin_refusals rows pruned, on
	// the tool_audit_log window (retention design §5, GitHub #172).
	AgentAdminRefusals int
	// MemoryRetrievalAudit is the count of memory_retrieval_audit rows (recall
	// queries) pruned, on the tool_audit_log window (retention design §5a,
	// GitHub #549).
	MemoryRetrievalAudit int
	// AutonomyEvaluations is the count of autonomy_evaluations rows (one per
	// autonomy tick, with observe mode's proposed prompt) pruned, on the
	// tool_audit_log window (retention design §5b, GitHub #870).
	AutonomyEvaluations int
	// IntentVerdicts is the count of intent_verdicts rows (safety checks of tool
	// calls, with the arguments) pruned, on the tool_audit_log window (retention
	// design, amendment 2026-12-30, GitHub #1454).
	IntentVerdicts int
	Tasks          int
	Executions     int
	// RunRows counts, by table, the rows deleted because their run or task no
	// longer exists (step 5a, GitHub #1450). Database-wide, like StepPrompts.
	RunRows map[string]int
	// StepOutcomesEmptied is the count of outcome rows of gone runs that lost
	// their words and links and stay as figures (step 5a, GitHub #1450).
	StepOutcomesEmptied int
	// StepPrompts is the count of step_prompts rows no outcome row referenced
	// any more (pruned after step 5a emptied the outcome rows of gone runs).
	StepPrompts int
	// ChatAuditLog is the count of chat_audit_log rows pruned: past the
	// horizon AND not referenced by any task's chat_turn_id.
	ChatAuditLog int
	// ChatSystemPrompts is the count of chat_system_prompts bodies no
	// chat_audit_log row referenced any more. Like StepPrompts, it has no
	// horizon of its own — a body lives as long as a row points at it.
	ChatSystemPrompts int
	// LLMExchanges is the count of llm_exchanges rows whose execution no
	// longer exists. Like StepPrompts, reference-bound, no horizon of its own.
	LLMExchanges int
	// LLMCallFailures is the count of llm_call_failures rows whose execution
	// no longer exists (step 5f, GitHub #996).
	LLMCallFailures int
	Artifacts       int
	// ArtifactFiles is the number of files that went with Artifacts.
	ArtifactFiles int
	// ArtifactFilesFailed is the number of artifacts whose file could not be
	// removed. Their rows stay, and the next run tries again (GitHub #1423).
	ArtifactFilesFailed int
	// ArtifactFilesUncounted is set by a preview that could not count the
	// files (an S3 server that does not answer): ArtifactFiles is then no
	// number.
	ArtifactFilesUncounted bool
	// TaskMessages is the count of rows pruned from task_messages
	// by the independent prune. Zero when TaskMessagesDays is 0 or
	// nothing matched.
	TaskMessages int
	// MemoryChunks is the count of rows pruned from
	// project_memory_chunks by the operator-level cap. Zero when
	// MemoryChunksDays is 0 or nothing matched.
	MemoryChunks int
	// MemoryExpired is the count of rows hard-deleted from
	// project_memory_chunks by the always-on expires_at sweep — the
	// TTL-verified-to-DELETE step (chat memory-write design §5, parent
	// §6.4). Distinct from MemoryChunks (the created_at operator cap):
	// this honours per-class TTL so a chat_memory chunk past its 90-day
	// horizon is actually deleted, not merely hidden by the retrieval
	// filter. Class-agnostic — any class with a TTL benefits.
	MemoryExpired int
	// MemoryGraphEdgesQuarantined / MemoryGraphEntitiesQuarantined count the
	// knowledge-graph rows a chunk prune left without evidence and PARKED —
	// moved to lifecycle_state 'quarantined', which removes them from every
	// retrieval path while keeping the row auditable and the move reversible.
	//
	// Reported because retention used to delete the chunks and leave these
	// rows published, which is how production accumulated 3,795 entities whose
	// source chunks were already gone. A sweep that silently fixes it would be
	// the same invisibility with the sign flipped.
	MemoryGraphEdgesQuarantined    int
	MemoryGraphEntitiesQuarantined int
	// MemoryGraphPurged counts parked graph rows hard-deleted once their
	// quarantine horizon elapsed — the bound that keeps parking from becoming
	// indefinite retention of derived personal data.
	MemoryGraphPurged int
	// MemoryIngestAudit is the count of rows pruned from
	// memory_ingest_audit by the always-on window.
	MemoryIngestAudit int
	// MemoryPolicyEvalAllow / MemoryPolicyEvalBlock count rows pruned
	// from memory_policy_evaluations under the split allow/block
	// windows. The firewall audit trail otherwise grows forever
	// (drift-mitigation §8.3).
	MemoryPolicyEvalAllow int
	MemoryPolicyEvalBlock int
	// Restricted counts, by table, the rows that were due and stay because of an
	// active Art 18 restriction (GitHub #1474). Nil when there are none.
	Restricted map[string]int
}

// GlobalCounts reports rows pruned from non-project-scoped tables
// (caches keyed on content_hash, model, etc.). Reported separately
// from per-project Counts because the sweep loop runs them
// independently — one global prune per cycle, not once per project.
type GlobalCounts struct {
	// ResponseCache is the count of rows evicted from
	// llm_response_cache whose last_hit_at fell outside the
	// retention window. Zero when ResponseCacheDays is 0 (disabled)
	// or nothing matched.
	ResponseCache int
	// EmbeddingCache is the count of rows evicted from embedding_cache
	// whose last_hit_at fell outside the retention window. Zero when
	// EmbeddingCacheDays is 0 (disabled) or nothing matched. Embeddings
	// are deterministic per (content, model), so eviction never changes
	// an answer — a dropped cold entry simply re-embeds on next use.
	EmbeddingCache int
	// UISessions is the count of expired/revoked browser login
	// sessions hard-deleted from ui_sessions (github-login phase 3).
	// No config knob — a fixed 7-day grace keeps recent rows for
	// audit before they vanish.
	UISessions int
	// APIKeys is the count of expired/revoked api_keys rows
	// hard-deleted from api_keys. No config knob — same fixed 7-day
	// grace as UISessions so per-task agent keys (minted and revoked
	// within seconds) are gone from the table before the next daily
	// sweep. Rows that are still active are never touched.
	APIKeys int
	// LinkCodes is the count of expired/used self-service channel-link
	// codes hard-deleted from link_codes. No config knob — same fixed
	// 7-day grace as UISessions/APIKeys. The table has no writers yet
	// (Phase 4 consumes it); wiring the sweep now means a row can never
	// outlive its grace once Phase 4 starts minting codes.
	LinkCodes int
	// KeyClaimAttempts is the count of key_claim_attempts rows older than
	// the claim window hard-deleted by the sweep (GitHub #1641). No config
	// knob — the one-hour claim window is the only horizon the table has.
	KeyClaimAttempts int
	// ExecutionRatings is how many human verdicts aged past their horizon.
	ExecutionRatings int
	// ConfigApplyJournal is how many TERMINAL config-apply journal rows aged
	// past their post-terminal horizon. Open rows are never counted.
	ConfigApplyJournal int
	// BlackboxTraceCache is how many assembled black-box traces aged past
	// BlackboxTraceCacheDays; BlackboxTraceCacheExamined is how many rows the
	// table held before the step (the denominator). GitHub #394.
	BlackboxTraceCache         int
	BlackboxTraceCacheExamined int
	// ProjectGists is how many gists went unrefreshed past ProjectGistsDays
	// and were deleted; ProjectGistNarratives is how many narratives went
	// unrewritten past it and were cleared (their term rows kept);
	// ProjectGistsExamined is how many rows the table held before the step.
	// GitHub #394.
	ProjectGists          int
	ProjectGistNarratives int
	ProjectGistsExamined  int

	// OAuthCodes, OAuthTokens and OAuthClients count the companion OAuth rows
	// removed (retention design, amendment 2026-12-05; LLD 25 F2.10, GitHub
	// #673 slice 4a): codes expired over oauthCodeGraceDays, tokens expired
	// or revoked over oauthTokenGraceDays, clients idle oauthClientIdleDays
	// that hold no token row.
	OAuthCodes   int
	OAuthTokens  int
	OAuthClients int
	// OAuthDeviceCodes counts device authorizations expired over
	// oauthCodeGraceDays (GitHub #1024, LLD 25 F4.1 A).
	OAuthDeviceCodes int
	// OAuthRevokedFamilies counts family revocation marks over
	// oauthTokenGraceDays old (GitHub #1026, LLD 25): a mark guards only a
	// mint already in flight when it was written.
	OAuthRevokedFamilies int
	// CallTickets counts companion call tickets expired over
	// oauthCodeGraceDays (GitHub #1227, LLD 25 Amendment 2026-12-21).
	CallTickets int
	// ChatMemoryConfirmations counts chat_memory_write_confirmations rows
	// expired over chatConfirmationGraceDays; ChatMemoryAudit counts
	// chat_memory_write_audit rows older than ChatMemoryAuditDays (GitHub
	// #1430, chat memory write design §5.3.4).
	ChatMemoryConfirmations int
	ChatMemoryAudit         int
	// A2APushConfigs counts push targets (URL and bearer token) removed:
	// their task purged, or the task and every broker action of it settled,
	// over pushConfigGraceDays ago (GitHub #1127).
	A2APushConfigs int
	// CompanionEvents counts companion_events rows removed after
	// companionEventGraceDays (GitHub #1115). companion_subscriptions is
	// never age-swept: a live subscription must not vanish.
	CompanionEvents int
	// WebChats counts stored web chats removed WebChatDays after their last
	// write (GitHub #1445).
	WebChats int
	// RestrictedWebChats is how many were due and stay because of an active Art 18
	// restriction (GitHub #1474).
	RestrictedWebChats int
}

// uiSessionGraceDays is the fixed window kept after a session
// expires or is revoked before the sweeper hard-deletes it. Recent
// dead sessions stay queryable for a short audit window; there is no
// operator knob (the table is small and the grace is conservative).
const uiSessionGraceDays = 7

// apiKeyGraceDays is the fixed window kept after an api_key row
// expires or is revoked before the sweeper hard-deletes it. Matches
// the ui_sessions grace — 7 days provides a short audit window while
// preventing unbounded growth from per-task agent keys (each minted
// and immediately revoked at teardown). Active (non-expired,
// non-revoked) rows are never touched.
const apiKeyGraceDays = 7

// linkCodeGraceDays is the fixed window kept after a channel-link code
// expires or is used before the sweeper hard-deletes it. Matches the
// ui_sessions / api_keys grace — link codes are short-lived (a sha256 of a
// one-time code), so a 7-day audit window then a hard delete keeps the table
// from accumulating once Phase 4 starts minting them.
const linkCodeGraceDays = 7

// oauthCodeGraceDays keeps an expired companion OAuth code for a day. A code
// lives 60 seconds, so the day is only an audit margin (GitHub #673 slice 4a).
const oauthCodeGraceDays = 1

// chatConfirmationGraceDays keeps an expired question whether to save a chat
// memory for everyone for a day. It could be answered for 15 minutes.
const chatConfirmationGraceDays = 1

// ChatMemoryAuditDays keeps the record of who allowed a shared chat memory: the
// 90 days the memory lives plus 7 (chat memory write design §5.3.4).
// TestChatMemoryAuditOutlivesTheMemory ties it to the class policy.
const ChatMemoryAuditDays = 97

// oauthTokenGraceDays keeps an expired or revoked companion OAuth token for 7
// days, as sessions and keys are kept.
const oauthTokenGraceDays = 7

// pushConfigGraceDays keeps an a2a_push_configs row 7 days after its task is
// purged, or after the task and every broker action of it settled, as
// sessions, keys and OAuth tokens are kept (GitHub #1127).
const pushConfigGraceDays = 7

// companionEventGraceDays keeps a companion event 7 days, the push configs'
// grace (GitHub #1115, event-subscriptions design section B). A subscriber
// offline longer loses older events and is told so by a gap body.
const companionEventGraceDays = 7

// WebChatDays is how long a stored web chat is kept after its last write, and how
// long the browser's chat cookie lives. A cookie is at least as old as its chat's
// last write, so a chat past this period can no longer be opened
// (web-chat-design.md §11.4).
const WebChatDays = 30

// oauthClientIdleDays deletes a companion OAuth client idle this long that
// holds no token row at all (LLD 25 F2.10's 30 days).
const oauthClientIdleDays = 30

// Sweeper runs retention prunes against the database and filesystem.
type Sweeper struct {
	db     *sql.DB
	logger zerolog.Logger
	// now is the sweep's clock. time.Now unless a test fixes it (WithClock):
	// placing a row on the threshold's own UTC date — the case the SQLite
	// time-form defect needed — is only deterministic with a fixed clock.
	now func() time.Time
	// sqlite is true when db is a modernc SQLite handle (detected once, in
	// New). It selects the statement shapes that differ between the drivers:
	// the table-existence probe, the bound form of a threshold, the artifact
	// batch delete, and the memory-store steps SQLite does not run.
	// Everything else is one statement on both.
	//
	// see LLD § https://docs.vornik.io §4
	sqlite bool
	// files removes and counts artifact files. Nil: this sweeper deletes no
	// file, and a row whose file exists stays.
	files Files
}

// Files is the artifact store as the sweeper needs it. *artifacts.Store
// implements it (15-artifact-store.md §15).
type Files interface {
	// RemoveFile deletes the file a row names. An error means that it may
	// still exist.
	RemoveFile(ctx context.Context, projectID, storagePath string) (removed bool, err error)
	CountFiles(ctx context.Context, projectID string, storagePaths []string) (int, error)
}

// WithFiles gives the sweeper the store that holds the artifact files.
func WithFiles(f Files) Option {
	return func(s *Sweeper) { s.files = f }
}

// ErrPostgresOnly is returned by the memory-store steps on SQLite: they need
// row locks and the Postgres-array graph settlement, and the memory store
// itself is Postgres-only (design §4.2 D5).
var ErrPostgresOnly = errors.New("retention: this step needs database.driver=postgres")

// isSQLite reports whether db was opened with modernc.org/sqlite — the one
// SQLite driver the product ships. Anything else (lib/pq, a sqlmock handle) is
// treated as Postgres, which is what the sweeper assumed before it knew about
// SQLite at all.
func isSQLite(db *sql.DB) bool {
	if db == nil {
		return false
	}
	_, ok := db.Driver().(*msqlite.Driver)
	return ok
}

// bindTime renders a threshold as a query argument. Postgres binds the
// time.Time. SQLite stores timestamps as TEXT in one fixed-width form and
// compares them as strings, so the threshold must be bound in that form: a
// bound time.Time renders "2026-04-16 01:02:03.5 +0000 UTC", whose space sorts
// below the stored "T", and every row on the threshold's own date read as not
// yet due (GitHub #360).
func (s *Sweeper) bindTime(t time.Time) any {
	if s.sqlite {
		return persistence.SQLiteTime(t)
	}
	return t
}

// tableExists asks the driver's catalog whether table exists. The Postgres
// statement is the to_regclass probe the sweeper has always run; SQLite has no
// to_regclass and asks sqlite_master. table is always a package constant.
func (s *Sweeper) tableExists(ctx context.Context, table string) (bool, error) {
	var present bool
	var err error
	if s.sqlite {
		err = s.db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = $1)`, table).Scan(&present)
	} else {
		err = s.db.QueryRowContext(ctx,
			`SELECT to_regclass('public.`+table+`') IS NOT NULL`).Scan(&present)
	}
	if err != nil {
		return false, fmt.Errorf("probe %s: %w", table, err)
	}
	return present, nil
}

// Option configures a Sweeper.
type Option func(*Sweeper)

// WithClock fixes the clock the sweep computes its thresholds from. For
// tests; the daemon and the CLI use time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Sweeper) {
		if now != nil {
			s.now = now
		}
	}
}

// New constructs a Sweeper. A nil db returns a no-op; callers may still
// invoke Sweep/Preview on it without a panic.
func New(db *sql.DB, logger zerolog.Logger, opts ...Option) *Sweeper {
	s := &Sweeper{db: db, logger: logger, now: time.Now, sqlite: isSQLite(db)}
	for _, o := range opts {
		o(s)
	}
	return s
}

// clock is the sweep's current time, in UTC.
func (s *Sweeper) clock() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}
	return s.now().UTC()
}

// Sweep deletes rows older than the resolved windows for projectID.
// Returns the counts removed; errors surface per-table but don't abort
// the whole sweep — a failure to prune artifacts shouldn't stop the
// tasks/executions cleanup, for example.
func (s *Sweeper) Sweep(ctx context.Context, p Policy) (Counts, error) {
	return s.run(ctx, p, false)
}

// Preview counts what Sweep would prune without actually deleting.
func (s *Sweeper) Preview(ctx context.Context, p Policy) (Counts, error) {
	return s.run(ctx, p, true)
}

// GlobalPolicy is the horizon set for the non-project-scoped sweeps.
//
// A struct rather than positional ints: with three of them in a row an
// argument swap at a call site is invisible, and these are DELETE horizons.
// The two cache fields and the ratings field also disagree about what zero
// means, which a positional list gives the reader no way to see.
type GlobalPolicy struct {
	// ResponseCacheDays evicts cold llm_response_cache rows.
	// Zero → SKIPPED (keep forever). A cache is a performance artifact; not
	// pruning one costs disk, and the operator chose that.
	ResponseCacheDays int
	// EmbeddingCacheDays evicts cold embedding_cache rows. Zero → SKIPPED,
	// same reasoning.
	EmbeddingCacheDays int
	// ExecutionRatingsDays bounds execution_ratings.
	//
	// Zero → DefaultExecutionRatingsDays, NOT skipped. The opposite of the two
	// fields above, deliberately: the ratings design states a number rather
	// than "forever" because an unbounded table is a decision nobody made, so
	// an operator who configures nothing still gets a horizon.
	ExecutionRatingsDays int
	// ConfigApplyJournalDays bounds config_apply_journal rows, measured from
	// terminal_at. Zero → DefaultConfigApplyJournalDays, NOT skipped, for the
	// same reason as ExecutionRatingsDays: the journal design states a horizon.
	ConfigApplyJournalDays int
	// BlackboxTraceCacheDays bounds blackbox_trace_cache on assembled_at.
	// Zero → DefaultBlackboxTraceCacheDays, NOT skipped: a trace past the
	// cache's own TTL is never served, so keeping it serves nothing.
	BlackboxTraceCacheDays int
	// ProjectGistsDays bounds project_gists: a row not refreshed for the
	// window is deleted, a narrative not rewritten for it is cleared. Zero →
	// DefaultProjectGistsDays, NOT skipped.
	ProjectGistsDays int
}

// The windows whose zero means a compiled default at the point of sweeping
// rather than in Resolve. One function per window, read by the sweeper and by
// the Art 15 report (GDPR design §4.22, #470), so the two cannot drift.

// EffectiveExecutionRatingsDays is the execution_ratings window in force.
func (p GlobalPolicy) EffectiveExecutionRatingsDays() int {
	return positiveOr(p.ExecutionRatingsDays, DefaultExecutionRatingsDays)
}

// EffectiveConfigApplyJournalDays is the config_apply_journal window in force.
func (p GlobalPolicy) EffectiveConfigApplyJournalDays() int {
	return positiveOr(p.ConfigApplyJournalDays, DefaultConfigApplyJournalDays)
}

// EffectiveBlackboxTraceCacheDays is the blackbox_trace_cache window in force.
func (p GlobalPolicy) EffectiveBlackboxTraceCacheDays() int {
	return positiveOr(p.BlackboxTraceCacheDays, DefaultBlackboxTraceCacheDays)
}

// EffectiveProjectGistsDays is the project_gists window in force.
func (p GlobalPolicy) EffectiveProjectGistsDays() int {
	return positiveOr(p.ProjectGistsDays, DefaultProjectGistsDays)
}

// EffectiveGraphQuarantineDays is the quarantined-graph horizon in force:
// zero is the default, and a negative value (the legal hold that disables the
// purge) is returned as it is.
func (p Policy) EffectiveGraphQuarantineDays() int {
	if p.GraphQuarantineDays == 0 {
		return DefaultGraphQuarantineDays
	}
	return p.GraphQuarantineDays
}

func positiveOr(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// SweepGlobal prunes non-project-scoped tables (caches, ratings, and the
// always-on session/key/code cleanups). Runs once per cycle, regardless of the
// project count. Returns counts + best-effort error — a failure in one table
// doesn't abort the others.
func (s *Sweeper) SweepGlobal(ctx context.Context, p GlobalPolicy) (GlobalCounts, error) {
	return s.runGlobal(ctx, p, false, false)
}

// SweepHousekeeping runs only the fixed-grace sweeps (sessions, keys, link
// codes, the companion OAuth tables, push targets and companion events).
// The daemon runs it when retention.enabled is off (GitHub #1148): these are
// security bounds and housekeeping, not data-retention policy.
func (s *Sweeper) SweepHousekeeping(ctx context.Context) (GlobalCounts, error) {
	return s.runGlobal(ctx, GlobalPolicy{}, false, true)
}

// PreviewGlobal counts what SweepGlobal would prune without
// deleting. Used by the operator-facing preview surface.
func (s *Sweeper) PreviewGlobal(ctx context.Context, p GlobalPolicy) (GlobalCounts, error) {
	return s.runGlobal(ctx, p, true, false)
}

// housekeepingOnly skips the policy-driven sweeps and keeps the order of the
// rest (GitHub #1148).
func (s *Sweeper) runGlobal(ctx context.Context, p GlobalPolicy, previewOnly, housekeepingOnly bool) (GlobalCounts, error) {
	if s == nil || s.db == nil {
		return GlobalCounts{}, nil
	}
	var counts GlobalCounts
	var firstErr error
	now := s.clock()

	// One line per table. The six blocks this replaced were the same
	// warn-remember-continue shape copied out, which is where the complexity
	// lived rather than in any decision being made.
	days := func(configured, fallback int) time.Time {
		if configured <= 0 {
			configured = fallback
		}
		return now.AddDate(0, 0, -configured)
	}

	// The two caches SKIP at zero: not pruning a performance artifact costs
	// disk, and the operator chose that.
	policy := !housekeepingOnly
	if policy && p.ResponseCacheDays > 0 {
		s.runGlobalPrune(ctx, "llm_response_cache", days(p.ResponseCacheDays, 0), previewOnly,
			s.pruneResponseCache, &counts.ResponseCache, &firstErr)
	}
	if policy && p.EmbeddingCacheDays > 0 {
		s.runGlobalPrune(ctx, "embedding_cache", days(p.EmbeddingCacheDays, 0), previewOnly,
			s.pruneEmbeddingCache, &counts.EmbeddingCache, &firstErr)
	}

	// ui_sessions / api_keys / link_codes carry fixed grace periods with no
	// config knob and run even with retention.enabled off (GitHub #1148);
	// execution_ratings takes a configured horizon but treats zero as the
	// DEFAULT rather than as "skip", because the ratings design chose a
	// number over "forever".
	s.runGlobalPrune(ctx, "ui_sessions", days(uiSessionGraceDays, uiSessionGraceDays), previewOnly,
		s.pruneUISessions, &counts.UISessions, &firstErr)
	s.runGlobalPrune(ctx, "api_keys", days(apiKeyGraceDays, apiKeyGraceDays), previewOnly,
		s.pruneAPIKeys, &counts.APIKeys, &firstErr)
	s.runGlobalPrune(ctx, "link_codes", days(linkCodeGraceDays, linkCodeGraceDays), previewOnly,
		s.pruneLinkCodes, &counts.LinkCodes, &firstErr)
	if policy {
		s.runGlobalPrune(ctx, "execution_ratings", days(p.EffectiveExecutionRatingsDays(), 0), previewOnly,
			s.pruneExecutionRatings, &counts.ExecutionRatings, &firstErr)
		s.runGlobalPrune(ctx, "config_apply_journal", days(p.EffectiveConfigApplyJournalDays(), 0), previewOnly,
			s.pruneConfigApplyJournal, &counts.ConfigApplyJournal, &firstErr)

		// Derived copies of transcript text (GitHub #394, design §8.2.1/§8.2.2):
		// always on, zero is the default. Each reports its denominator.
		s.runGlobalPrune(ctx, "blackbox_trace_cache", days(p.EffectiveBlackboxTraceCacheDays(), 0), previewOnly,
			func(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
				n, examined, err := s.pruneBlackboxTraceCache(ctx, threshold, previewOnly)
				counts.BlackboxTraceCacheExamined = examined
				return n, err
			}, &counts.BlackboxTraceCache, &firstErr)
		s.runGlobalPrune(ctx, "project_gists", days(p.EffectiveProjectGistsDays(), 0), previewOnly,
			func(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
				n, narratives, examined, err := s.pruneProjectGists(ctx, threshold, previewOnly)
				counts.ProjectGistNarratives = narratives
				counts.ProjectGistsExamined = examined
				return n, err
			}, &counts.ProjectGists, &firstErr)
		s.runGlobalPrune(ctx, "chat_memory_write_audit", days(ChatMemoryAuditDays, ChatMemoryAuditDays), previewOnly,
			s.pruneChatMemoryAudit, &counts.ChatMemoryAudit, &firstErr)
	}

	// The companion OAuth tables (GitHub #673 slice 4a): codes, then tokens,
	// then clients, so a client whose last token falls due goes in the same
	// sweep. Fixed grace periods, no config knob.
	s.runGlobalPrune(ctx, "companion_oauth_codes", days(oauthCodeGraceDays, oauthCodeGraceDays), previewOnly,
		s.pruneOAuthCodes, &counts.OAuthCodes, &firstErr)
	s.runGlobalPrune(ctx, "companion_oauth_device_codes", days(oauthCodeGraceDays, oauthCodeGraceDays), previewOnly,
		s.pruneOAuthDeviceCodes, &counts.OAuthDeviceCodes, &firstErr)
	s.runGlobalPrune(ctx, "companion_oauth_tokens", days(oauthTokenGraceDays, oauthTokenGraceDays), previewOnly,
		s.pruneOAuthTokens, &counts.OAuthTokens, &firstErr)
	s.runGlobalPrune(ctx, "companion_oauth_clients", days(oauthClientIdleDays, oauthClientIdleDays), previewOnly,
		s.pruneOAuthClients, &counts.OAuthClients, &firstErr)
	s.runGlobalPrune(ctx, "companion_oauth_revoked_families", days(oauthTokenGraceDays, oauthTokenGraceDays), previewOnly,
		s.pruneOAuthRevokedFamilies, &counts.OAuthRevokedFamilies, &firstErr)
	s.runGlobalPrune(ctx, "companion_call_tickets", days(oauthCodeGraceDays, oauthCodeGraceDays), previewOnly,
		s.pruneCallTickets, &counts.CallTickets, &firstErr)
	s.runGlobalPrune(ctx, "chat_memory_write_confirmations", days(chatConfirmationGraceDays, chatConfirmationGraceDays), previewOnly,
		s.pruneChatMemoryConfirmations, &counts.ChatMemoryConfirmations, &firstErr)

	// Push targets and their bearer tokens (GitHub #1127): fixed grace, no
	// config knob.
	s.runGlobalPrune(ctx, "a2a_push_configs", days(pushConfigGraceDays, pushConfigGraceDays), previewOnly,
		s.prunePushConfigs, &counts.A2APushConfigs, &firstErr)

	// Companion events (GitHub #1115): fixed grace, no config knob. The
	// subscriptions table is not swept here; a key's row goes with the key.
	s.runGlobalPrune(ctx, "companion_events", days(companionEventGraceDays, companionEventGraceDays), previewOnly,
		s.pruneCompanionEvents, &counts.CompanionEvents, &firstErr)

	// Claim attempts older than the claim window (GitHub #1641): rows only
	// count for the window, but until this step every attempt, including
	// guesses against a nonexistent key id, added a row forever. Fixed
	// one-hour window, no config knob — mirrors authz.ClaimAttemptWindow
	// without importing authz for one constant.
	s.runGlobalPrune(ctx, "key_claim_attempts", now.Add(-claimAttemptWindow), previewOnly,
		s.pruneKeyClaimAttempts, &counts.KeyClaimAttempts, &firstErr)

	// Web chats nobody can open any more (GitHub #1445).
	s.runGlobalPrune(ctx, persistence.LinkedTableChannelSessions, days(WebChatDays, WebChatDays), previewOnly,
		func(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
			n, restricted, err := s.pruneWebChats(ctx, threshold, previewOnly)
			counts.RestrictedWebChats = restricted
			return n, err
		}, &counts.WebChats, &firstErr)

	return counts, firstErr
}

// countRows returns how many rows table holds; table is a package constant.
func (s *Sweeper) countRows(ctx context.Context, table string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		return 0, fmt.Errorf("count %s: %w", table, err)
	}
	return n, nil
}

// pruneBlackboxTraceCache deletes assembled black-box traces older than the
// threshold (GitHub #394, design §8.2.1). Each row is a copy of a task's
// messages and audit rows; past the cache's 24-hour TTL it is never served
// (engine.Cache.Get treats it as a miss), and before this step nothing
// deleted it. Postgres only: on SQLite the table does not exist and the step
// reports zero examined.
func (s *Sweeper) pruneBlackboxTraceCache(ctx context.Context, threshold time.Time, previewOnly bool) (pruned, examined int, err error) {
	present, err := s.tableExists(ctx, "blackbox_trace_cache")
	if err != nil || !present {
		return 0, 0, err
	}
	if examined, err = s.countRows(ctx, "blackbox_trace_cache"); err != nil {
		return 0, 0, err
	}
	if previewOnly {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM blackbox_trace_cache WHERE assembled_at < $1`,
			s.bindTime(threshold)).Scan(&pruned); err != nil {
			return 0, examined, fmt.Errorf("count blackbox_trace_cache: %w", err)
		}
		return pruned, examined, nil
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM blackbox_trace_cache WHERE assembled_at < $1`, s.bindTime(threshold))
	if err != nil {
		return 0, examined, fmt.Errorf("delete blackbox_trace_cache: %w", err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, examined, fmt.Errorf("rows affected for blackbox_trace_cache: %w", err)
	}
	return int(aff), examined, nil
}

// pruneProjectGists bounds project_gists on the two clocks a row carries
// (GitHub #394, design §8.2.2):
//
//   - a gist whose term loop has not refreshed it since the threshold
//     (generated_at) is deleted — the loop no longer covers that project;
//   - a narrative not rewritten since the threshold (narrative_generated_at)
//     is cleared, its term row kept. The narrative loop never clears one
//     itself: an empty sample keeps the previous text, so after an erasure
//     that emptied the corpus this is what removes it.
//
// Narratives are cleared first, so a row that is about to be deleted is not
// also counted as a cleared narrative. Postgres only.
func (s *Sweeper) pruneProjectGists(ctx context.Context, threshold time.Time, previewOnly bool) (deleted, narratives, examined int, err error) {
	present, err := s.tableExists(ctx, "project_gists")
	if err != nil || !present {
		return 0, 0, 0, err
	}
	if examined, err = s.countRows(ctx, "project_gists"); err != nil {
		return 0, 0, 0, err
	}
	t := s.bindTime(threshold)
	const staleNarrative = `narrative_generated_at < $1 AND generated_at >= $1`
	if previewOnly {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM project_gists WHERE `+staleNarrative, t).Scan(&narratives); err != nil {
			return 0, 0, examined, fmt.Errorf("count project_gists narratives: %w", err)
		}
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM project_gists WHERE generated_at < $1`, t).Scan(&deleted); err != nil {
			return 0, narratives, examined, fmt.Errorf("count project_gists: %w", err)
		}
		return deleted, narratives, examined, nil
	}
	res, err := s.db.ExecContext(ctx, `UPDATE project_gists
		SET narrative = NULL, narrative_model = NULL, narrative_generated_at = NULL
		WHERE `+staleNarrative, t)
	if err != nil {
		return 0, 0, examined, fmt.Errorf("clear project_gists narratives: %w", err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, 0, examined, fmt.Errorf("rows affected for project_gists narratives: %w", err)
	}
	narratives = int(aff)
	res, err = s.db.ExecContext(ctx, `DELETE FROM project_gists WHERE generated_at < $1`, t)
	if err != nil {
		return 0, narratives, examined, fmt.Errorf("delete project_gists: %w", err)
	}
	if aff, err = res.RowsAffected(); err != nil {
		return 0, narratives, examined, fmt.Errorf("rows affected for project_gists: %w", err)
	}
	return int(aff), narratives, examined, nil
}

// pruneConfigApplyJournal bounds config_apply_journal on the row's OWN
// terminal transition (LLD 2026-09-13 config-apply-journal §1.5: retained
// "30 days after the terminal transition").
//
// NEVER a non-terminal row. The WHERE carries `terminal_at IS NOT NULL` so a
// row still in flight cannot age out under a running apply, and a DRIFT row
// — open, parked, waiting for an operator to choose --keep or --restore —
// keeps the pre-images that choice needs for as long as it waits. The state
// guard is belt-and-braces on top of that: even a DRIFT row that somehow
// acquired a terminal_at is refused.
//
// The existence probe guards a deployment whose migration 184 has not landed,
// the same way the ratings sweep guards its table.
func (s *Sweeper) pruneConfigApplyJournal(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	present, err := s.tableExists(ctx, "config_apply_journal")
	if err != nil {
		return 0, err
	}
	if !present {
		return 0, nil
	}
	return s.pruneOlderThan(ctx,
		"config_apply_journal", "terminal_at",
		"terminal_at IS NOT NULL AND state <> $2", persistence.JournalStateDrift,
		threshold, previewOnly,
	)
}

// runGlobalPrune runs one global sweep and keeps the best-effort contract: a
// failure in one table is warned about and remembered, but never aborts the
// others — a cache that cannot be probed must not stop the session cleanup.
func (s *Sweeper) runGlobalPrune(
	ctx context.Context,
	table string,
	threshold time.Time,
	previewOnly bool,
	prune func(context.Context, time.Time, bool) (int, error),
	dst *int,
	firstErr *error,
) {
	n, err := prune(ctx, threshold, previewOnly)
	if err != nil {
		s.warn(table, err)
		if *firstErr == nil {
			*firstErr = err
		}
		return
	}
	*dst = n
}

// pruneExecutionRatings bounds execution_ratings on the rating's OWN age.
//
// Keyed on created_at — when the run was FIRST judged — rather than on the
// execution's retention, because the two are independent by design: a rating
// outlives the run it judges (no foreign key), and phase 2's rollup compares
// windows, so a rating that expired with its execution would take the
// comparison with it.
//
// The existence probe guards a deployment whose migration 179 has not landed,
// the same way the cache sweeps guard theirs: an optional table's absence must
// not take the whole retention cycle down.
func (s *Sweeper) pruneExecutionRatings(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	present, err := s.tableExists(ctx, "execution_ratings")
	if err != nil {
		return 0, err
	}
	if !present {
		return 0, nil
	}
	if previewOnly {
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM execution_ratings WHERE created_at < $1`,
			s.bindTime(threshold)).Scan(&n); err != nil {
			return 0, fmt.Errorf("count execution_ratings: %w", err)
		}
		return n, nil
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM execution_ratings WHERE created_at < $1`, s.bindTime(threshold))
	if err != nil {
		return 0, fmt.Errorf("delete execution_ratings: %w", err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected for execution_ratings: %w", err)
	}
	return int(aff), nil
}

// evidenceTables are NEVER prunable, whatever any allowlist says.
//
// EU AI Act Art 50 obliges the provider to disclose that a human is
// interacting with an AI system; Art 99 makes non-compliance enforceable at up
// to €15M or 3% of worldwide turnover from 2 Aug 2026. `channel_disclosure_log`
// is the record that the disclosure WAS served — an obligation met but
// unprovable is worth very little under enforcement, so deleting this trail
// converts a compliant deployment into an indefensible one.
//
// Why a DENYLIST when the two allowlists already omit this table: omission
// protects by accident. Anyone adding a line to `allowedTables` or
// `globalCleanupTables` — reasonably, while wiring some new cleanup — would
// silently start pruning the evidence trail, and nothing would fail. A deny
// checked BEFORE the allowlist protects by assertion instead, and
// TestEvidenceTablesAreNeverPrunable fails the build if this table ever
// appears in an allowlist.
//
// see LLD § https://docs.vornik.io
var evidenceTables = map[string]bool{
	"channel_disclosure_log": true,
	// EU AI Act Art 50(2) marking evidence (GitHub #117; Art 50 design §14.7).
	"ai_output_marks": true,
	"ai_mark_keys":    true,
}

// globalCleanupTables is the allowlist of global (non-project-scoped) tables
// the threshold cleanups may touch. Closed set — pruneGlobalByThreshold
// rejects anything else so the table name (interpolated into SQL) can never
// be attacker-influenced, mirroring pruneOlderThan's P0 allowlist.
var globalCleanupTables = map[string]bool{
	"ui_sessions": true,
	// The companion OAuth tables (GitHub #673 slice 4a).
	"companion_oauth_codes":            true,
	"companion_oauth_device_codes":     true,
	"companion_oauth_tokens":           true,
	"companion_oauth_clients":          true,
	"companion_oauth_revoked_families": true,
	"companion_call_tickets":           true, // GitHub #1227
	"chat_memory_write_confirmations":  true, // GitHub #1430
	"chat_memory_write_audit":          true,
	// Push targets and their bearer tokens (GitHub #1127).
	"a2a_push_configs":   true,
	"api_keys":           true,
	"link_codes":         true,
	"embedding_cache":    true,
	"key_claim_attempts": true, // GitHub #1641: claim window, one hour
}

// pruneGlobalByThreshold hard-deletes rows from a global table whose rows match
// `where` (with $1 = threshold), guarded by the existence probe (tableExists) so a deployment
// missing the table is a no-op rather than a 500. Shared by the ui_sessions /
// api_keys / link_codes cleanups, which differ only in the table and the
// staleness predicate. previewOnly switches DELETE → COUNT.
func (s *Sweeper) pruneGlobalByThreshold(ctx context.Context, table, where string, threshold time.Time, previewOnly bool) (int, error) {
	if evidenceTables[table] {
		return 0, fmt.Errorf("refusing to prune %s: conformity evidence trail (AI Act Art 50 / Art 99) — see evidenceTables", table)
	}
	if !globalCleanupTables[table] {
		return 0, fmt.Errorf("forbidden global cleanup table: %s", table)
	}
	present, err := s.tableExists(ctx, table)
	if err != nil {
		return 0, err
	}
	if !present {
		return 0, nil
	}
	if previewOnly {
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+table+` WHERE `+where, s.bindTime(threshold)).Scan(&n); err != nil {
			return 0, fmt.Errorf("count %s: %w", table, err)
		}
		return n, nil
	}
	// SQLite runs with foreign_keys(OFF): a parent in the cascade graph takes
	// its children explicitly, as Postgres's ON DELETE CASCADE does. api_keys
	// is one: an expired key's OAuth rows and event subscription (a target URL
	// and a bearer, GitHub #1115) go with it.
	if s.sqlite && persistence.SQLiteCascadeParent(table) {
		n, err := persistence.SQLiteDeleteCascadingTx(ctx, s.db, table, where, s.bindTime(threshold))
		if err != nil {
			return 0, fmt.Errorf("delete %s: %w", table, err)
		}
		return int(n), nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+where, s.bindTime(threshold))
	if err != nil {
		return 0, fmt.Errorf("delete %s: %w", table, err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected for %s: %w", table, err)
	}
	return int(aff), nil
}

// pruneUISessions hard-deletes browser login sessions expired or revoked
// before the grace cutoff. A deployment without the table is a no-op.
func (s *Sweeper) pruneUISessions(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "ui_sessions",
		`expires_at < $1 OR (revoked_at IS NOT NULL AND revoked_at < $1)`, threshold, previewOnly)
}

// pruneAPIKeys hard-deletes api_keys rows expired or revoked before the grace
// cutoff. Active (non-expired, non-revoked) rows are never touched.
func (s *Sweeper) pruneAPIKeys(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "api_keys",
		`(expires_at IS NOT NULL AND expires_at < $1) OR (revoked_at IS NOT NULL AND revoked_at < $1)`, threshold, previewOnly)
}

// claimAttemptWindow mirrors authz.ClaimAttemptWindow (one hour): attempts
// older than this no longer count toward the claim bound, so the sweep may
// delete them. Kept local so retention does not import authz for one
// duration.
const claimAttemptWindow = time.Hour

// pruneKeyClaimAttempts hard-deletes key_claim_attempts rows at or past the
// threshold (GitHub #1641). The repository's PruneClaimAttempts uses the
// same `attempted_at <= before` boundary; pruneGlobalByThreshold's
// dialect-aware probe and preview counting are shared with the other
// fixed-grace tables.
func (s *Sweeper) pruneKeyClaimAttempts(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "key_claim_attempts", `attempted_at <= $1`, threshold, previewOnly)
}

// pruneLinkCodes hard-deletes self-service channel-link codes expired or used
// before the grace cutoff. No writers yet (Phase 4), so this is a no-op today
// — wired now so codes can't accumulate once minting starts.
func (s *Sweeper) pruneLinkCodes(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "link_codes",
		`expires_at < $1 OR (used_at IS NOT NULL AND used_at < $1)`, threshold, previewOnly)
}

// pruneOAuthCodes hard-deletes companion OAuth codes expired before the
// cutoff, consumed or not.
func (s *Sweeper) pruneOAuthCodes(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "companion_oauth_codes", `expires_at < $1`, threshold, previewOnly)
}

// pruneOAuthDeviceCodes hard-deletes companion OAuth device authorizations
// expired before the cutoff, whatever their status (GitHub #1024).
func (s *Sweeper) pruneOAuthDeviceCodes(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "companion_oauth_device_codes", `expires_at < $1`, threshold, previewOnly)
}

// pruneOAuthTokens hard-deletes companion OAuth tokens expired or revoked
// before the cutoff. A live token is never touched.
func (s *Sweeper) pruneOAuthTokens(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "companion_oauth_tokens",
		`expires_at < $1 OR (revoked_at IS NOT NULL AND revoked_at < $1)`, threshold, previewOnly)
}

// pruneCallTickets hard-deletes companion call tickets expired before the
// cutoff, used or not (GitHub #1227). A live ticket is never touched.
func (s *Sweeper) pruneCallTickets(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "companion_call_tickets", `expires_at < $1`, threshold, previewOnly)
}

// pruneChatMemoryConfirmations deletes the questions whether to save a chat
// memory for everyone that expired before the cutoff (GitHub #1430).
func (s *Sweeper) pruneChatMemoryConfirmations(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "chat_memory_write_confirmations", `expires_at < $1`, threshold, previewOnly)
}

// pruneChatMemoryAudit deletes the records of who allowed a shared chat memory
// before the cutoff. Exempt from erasure, not from retention (GitHub #1430).
func (s *Sweeper) pruneChatMemoryAudit(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "chat_memory_write_audit", `granted_at < $1`, threshold, previewOnly)
}

// pruneOAuthRevokedFamilies hard-deletes family revocation marks written
// before the cutoff (GitHub #1026).
func (s *Sweeper) pruneOAuthRevokedFamilies(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "companion_oauth_revoked_families", `revoked_at < $1`, threshold, previewOnly)
}

// pushConfigNonFinalActionStatuses are the broker_actions statuses from
// which an action can still push, so a config with such an action stays.
// pushConfigFinalActionStatuses are the rest of the schema's status CHECK:
// after them an action pushes nothing more (retention design amendment
// 2026-12-16, GitHub #1127). Every status in the CHECK must be in exactly one
// list; TestPushConfigStatusVocabulary fails until a new status is placed.
// Putting a status that can still push in the final list deletes a bearer
// token while that push is owed.
var (
	pushConfigNonFinalActionStatuses = []string{"staged", "pending", "approved", "executing", "unknown"}
	pushConfigFinalActionStatuses    = []string{"executed", "failed", "rejected", "expired", "discarded", "proposal_missing", "proposal_invalid"}
)

// pushConfigSettledWhere selects a2a_push_configs rows no push can still
// use (GitHub #1127, retention design amendment 2026-12-16): set before the
// cutoff, and either the task is gone, or the task is terminal since before
// the cutoff and no broker action of it is unsettled or settled since. Action
// pushes continue after the task ends, so task end alone is not enough.
// expires_at stands in for an expiry's time, which writes no timestamp. The
// expires_at term is deliberately status-agnostic: for an action settled
// otherwise it can only keep a row longer, never shorter, so do not narrow it
// to status 'expired'.
var pushConfigSettledWhere = `created_at < $1 AND (
	NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = a2a_push_configs.task_id)
	OR (
		EXISTS (SELECT 1 FROM tasks t WHERE t.id = a2a_push_configs.task_id
			AND t.status IN (` + persistence.EndedTaskStatusesSQL + `) AND t.updated_at < $1)
		AND NOT EXISTS (SELECT 1 FROM broker_actions b WHERE b.task_id = a2a_push_configs.task_id
			AND (b.status IN ('` + strings.Join(pushConfigNonFinalActionStatuses, "','") + `')
				OR b.decided_at >= $1 OR b.executed_at >= $1 OR b.expires_at >= $1))))`

// prunePushConfigs hard-deletes push targets, URL and bearer token, that no
// push can still use (pushConfigSettledWhere).
func (s *Sweeper) prunePushConfigs(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "a2a_push_configs", pushConfigSettledWhere, threshold, previewOnly)
}

// webChatDueWhere selects the web chats, of either key form, not written since $1
// and not of a person under an active Art 18 restriction. A link names a chat by
// "webchat/<id>", or by the bare id in rows written before that form.
var webChatDueWhere = `kind = 'webchat' AND updated_at < $1 AND ` + webChatNotRestricted

var webChatNotRestricted = persistence.LinkedRowNotRestrictedSQL(persistence.LinkedTableChannelSessions, `'webchat/' || channel_sessions.session_id`) + `
	AND ` + persistence.LinkedRowNotRestrictedSQL(persistence.LinkedTableChannelSessions, `channel_sessions.session_id`)

// pruneWebChats deletes the web chats past the threshold with the data-subject
// links that name them, in one statement (GitHub #1445, web-chat-design.md
// §11.4). The chats of the other channels stay (#1449). Postgres only: SQLite
// stores no chat.
func (s *Sweeper) pruneWebChats(ctx context.Context, threshold time.Time, previewOnly bool) (n, restricted int, err error) {
	present, err := s.tableExists(ctx, persistence.LinkedTableChannelSessions)
	if err != nil || !present {
		return 0, 0, err
	}
	q := `SELECT COUNT(*) FROM channel_sessions WHERE ` + webChatDueWhere
	if !previewOnly {
		q = `WITH gone AS (
			DELETE FROM channel_sessions WHERE ` + webChatDueWhere + ` RETURNING session_id
		), unlinked AS (
			DELETE FROM data_subject_links WHERE table_name = 'channel_sessions'
			AND row_id IN (SELECT 'webchat/' || session_id FROM gone UNION ALL SELECT session_id FROM gone)
		) SELECT COUNT(*) FROM gone`
	}
	if err := s.db.QueryRowContext(ctx, q, s.bindTime(threshold)).Scan(&n); err != nil {
		return 0, 0, fmt.Errorf("delete old web chats: %w", err)
	}
	restricted, err = s.countRestrictedWebChats(ctx, threshold)
	return n, restricted, err
}

// pruneCompanionEvents deletes companion events older than the threshold and
// records the highest id deleted as companion_events_floor.retention_floor,
// in one transaction (GitHub #1115, event-subscriptions design section B). A
// subscription whose cursor is below the floor has lost events.
//
// The delete is an id prefix: every event with id <= the newest id older
// than the threshold. Event ids commit in id order and created_at is written
// after the event lock, so the prefix is the rows older than the threshold;
// a prefix also keeps the floor exact, since no event at or below it
// survives. The floor only rises.
func (s *Sweeper) pruneCompanionEvents(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	const table = "companion_events"
	present, err := s.tableExists(ctx, table)
	if err != nil || !present {
		return 0, err
	}
	greatest := "GREATEST"
	if s.sqlite {
		greatest = "MAX" // SQLite's two-argument MAX is the scalar maximum
	}
	deleted := 0
	err = persistence.RunInTx(ctx, s.db, func(q persistence.DBTX) error {
		var cut int64
		if err := q.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(id), 0) FROM companion_events WHERE created_at < $1`, s.bindTime(threshold)).Scan(&cut); err != nil {
			return fmt.Errorf("find %s cut: %w", table, err)
		}
		if cut == 0 {
			return nil
		}
		if previewOnly {
			return q.QueryRowContext(ctx, `SELECT COUNT(*) FROM companion_events WHERE id <= $1`, cut).Scan(&deleted)
		}
		res, err := q.ExecContext(ctx, `DELETE FROM companion_events WHERE id <= $1`, cut)
		if err != nil {
			return fmt.Errorf("delete %s: %w", table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted = int(n)
		if _, err := q.ExecContext(ctx, `INSERT INTO companion_events_floor (id, retention_floor) VALUES (1, $1)
			ON CONFLICT (id) DO UPDATE SET retention_floor = `+greatest+`(companion_events_floor.retention_floor, excluded.retention_floor)`, cut); err != nil {
			return fmt.Errorf("record %s retention floor: %w", table, err)
		}
		return nil
	})
	return deleted, err
}

// pruneOAuthClients hard-deletes companion OAuth clients idle before the
// cutoff that hold no token row at all: stricter than the repository's
// DeleteIdleOAuthClients (no live token), so a client with a consumed but
// unexpired refresh token is kept. Codes are gone by then (one-day grace).
func (s *Sweeper) pruneOAuthClients(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "companion_oauth_clients",
		`COALESCE(last_used_at, created_at) < $1 AND NOT EXISTS (SELECT 1 FROM companion_oauth_tokens t WHERE t.client_id = companion_oauth_clients.id)`,
		threshold, previewOnly)
}

// pruneResponseCache evicts cold rows from llm_response_cache. The
// table is global (no project_id) so this isn't routed through
// pruneOlderThan's allowlist. last_hit_at is the eviction key — a
// row that's still being served on every replay stays warm
// indefinitely.
func (s *Sweeper) pruneResponseCache(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	// The existence probe guards against "older deployment without
	// migration 47" — the sweeper shouldn't 500 the whole retention
	// loop because the optional Phase E table isn't there. (SQLite has
	// no such table at all.)
	present, err := s.tableExists(ctx, "llm_response_cache")
	if err != nil {
		return 0, err
	}
	if !present {
		return 0, nil
	}
	if previewOnly {
		var n int
		err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM llm_response_cache WHERE last_hit_at < $1`,
			s.bindTime(threshold)).Scan(&n)
		if err != nil {
			return 0, fmt.Errorf("count llm_response_cache: %w", err)
		}
		return n, nil
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM llm_response_cache WHERE last_hit_at < $1`,
		s.bindTime(threshold))
	if err != nil {
		return 0, fmt.Errorf("delete llm_response_cache: %w", err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected for llm_response_cache: %w", err)
	}
	return int(aff), nil
}

// pruneEmbeddingCache evicts cold rows from embedding_cache. Like
// llm_response_cache the table is global (keyed on content_hash +
// model, no project_id), and last_hit_at is the eviction key — a row
// still served on every replay stays warm indefinitely. Eviction is
// always quality-safe: embeddings are deterministic per (content,
// model), so a dropped cold entry simply re-embeds on next use rather
// than returning a stale value. last_hit_at is NOT NULL DEFAULT NOW()
// (migration 41), so `last_hit_at < $1` can't silently skip rows.
func (s *Sweeper) pruneEmbeddingCache(ctx context.Context, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneGlobalByThreshold(ctx, "embedding_cache", "last_hit_at < $1", threshold, previewOnly)
}

func (s *Sweeper) run(ctx context.Context, p Policy, previewOnly bool) (Counts, error) {
	if s == nil || s.db == nil {
		return Counts{}, nil
	}
	var counts Counts
	var firstErr error

	now := s.clock()

	// 1. task_llm_usage — cost history.
	if n, err := s.pruneOlderThan(ctx,
		"task_llm_usage", "recorded_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.TaskLLMUsageDays),
		previewOnly,
	); err != nil {
		s.warn("task_llm_usage", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.TaskLLMUsage = n
	}

	// 2. tool_audit_log — debug entries.
	if n, err := s.pruneOlderThan(ctx,
		"tool_audit_log", "created_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.toolAuditWindow()), // floor re-applied: p may not have come through Resolve
		previewOnly,
	); err != nil {
		s.warn("tool_audit_log", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.ToolAudit = n
	}

	// 2b. agent_admin_refusals — follows tool_audit_log's window, floor
	//     included (retention design §5; agent-administered design §23.2).
	if n, err := s.pruneOlderThan(ctx,
		"agent_admin_refusals", "created_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.toolAuditWindow()),
		previewOnly,
	); err != nil {
		s.warn("agent_admin_refusals", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.AgentAdminRefusals = n
	}

	// 2c. memory_retrieval_audit — recall queries, retained personal data in
	//     tool_audit_log's category; its window, floor included (retention
	//     design §5a, GitHub #549).
	if n, err := s.pruneOlderThan(ctx,
		"memory_retrieval_audit", "retrieved_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.toolAuditWindow()),
		previewOnly,
	); err != nil {
		s.warn("memory_retrieval_audit", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.MemoryRetrievalAudit = n
	}

	// 2d. autonomy_evaluations — the accountability record of what autonomy
	//     decided, with observe mode's proposed prompt; tool_audit_log's
	//     window, floor included (retention design §5b, GitHub #870).
	if n, err := s.pruneOlderThan(ctx,
		"autonomy_evaluations", "created_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.toolAuditWindow()),
		previewOnly,
	); err != nil {
		s.warn("autonomy_evaluations", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.AutonomyEvaluations = n
	}

	// 2e. intent_verdicts — safety checks of tool calls, with the arguments;
	//     tool_audit_log's window, floor included (retention design, amendment
	//     2026-12-30, GitHub #1454).
	if n, err := s.pruneOlderThan(ctx,
		"intent_verdicts", "created_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.toolAuditWindow()),
		previewOnly,
	); err != nil {
		s.warn("intent_verdicts", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.IntentVerdicts = n
	}

	// 3. Artifacts — the file, then its row. Before the tasks and executions,
	//    whose deletion takes the artifact rows along (foreign keys): this step
	//    covers those artifacts too, or their files would stay without a row.
	due := artifactsDue{
		artifacts:  now.AddDate(0, 0, -p.ArtifactsDays),
		executions: now.AddDate(0, 0, -p.ExecutionsDays),
		tasks:      now.AddDate(0, 0, -p.TasksDays),
	}
	if err := s.pruneArtifacts(ctx, p.ProjectID, due, previewOnly, &counts); err != nil {
		s.warn("artifacts", err)
		if firstErr == nil {
			firstErr = err
		}
	}
	// What still has an artifact row has a file that could not be removed. It
	// stays, or the cascade would drop the only pointer to the file.
	tasksWhere := "project_id = $2 AND status IN (" + persistence.EndedTaskStatusesSQL + ") AND " + taskFree("tasks")
	executionsWhere := "project_id = $2 AND status IN (" + endedExecutionsSQL + ") AND " + executionFree("executions")
	if !previewOnly {
		tasksWhere += " AND NOT EXISTS (SELECT 1 FROM artifacts a JOIN executions e ON e.id = a.execution_id WHERE e.task_id = tasks.id)"
		executionsWhere += " AND NOT EXISTS (SELECT 1 FROM artifacts a WHERE a.execution_id = executions.id)"
	}

	// 4. Tasks — terminal only. Cascades to executions via FK.
	//
	// TERMINAL-ONLY IS A CONTRACT, not an optimisation: the chat_audit_log
	// prune below protects any row a task still references, and that guard is
	// only sound because a task whose row survives is a task that might still
	// deliver. Widening this filter to non-terminal statuses would silently
	// start collecting the origin records of tasks that can still deliver.
	// See chatAuditLiveTaskWhere.
	if n, err := s.pruneOlderThan(ctx,
		"tasks", "updated_at",
		tasksWhere,
		p.ProjectID,
		due.tasks,
		previewOnly,
	); err != nil {
		s.warn("tasks", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.Tasks = n
	}

	// 5. Executions — stand-alone terminal ones whose task already got
	//    pruned or that outlived the tasks window on their own.
	if n, err := s.pruneOlderThan(ctx,
		"executions", "created_at",
		executionsWhere,
		p.ProjectID,
		due.executions,
		previewOnly,
	); err != nil {
		s.warn("executions", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.Executions = n
	}

	// 5a. What belongs to a run goes with it (GitHub #1450). No foreign key ties
	//     these rows to their run, so they are found by its absence, which also
	//     reaches the rows of runs that an earlier sweep removed.
	counts.RunRows = map[string]int{}
	for _, t := range persistence.RunTablesFor(!s.sqlite) {
		n, err := s.inPortions(ctx, t.Name, t.Key, t.OwnerGone(), "DELETE FROM "+t.Name, previewOnly)
		counts.RunRows[t.Name] = n
		if err != nil {
			s.warn(t.Name, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	n, err := s.inPortions(ctx, "execution_step_outcomes", "id", persistence.StepOutcomeWordsLeft(),
		"UPDATE execution_step_outcomes SET "+persistence.StepOutcomeEmpty(), previewOnly)
	counts.StepOutcomesEmptied = n
	if err != nil {
		s.warn("execution_step_outcomes", err)
		if firstErr == nil {
			firstErr = err
		}
	}

	// 5b. step_prompts — content-addressed parts of each step's first model
	//     request (step-prompt persistence design §6). No horizon of its own:
	//     a part lives exactly as long as an execution_step_outcomes row
	//     references it. Step 5a emptied the references of the runs that are
	//     gone, so this runs after it and removes what nothing points
	//     at any more. Project-agnostic by construction — a hash is shared
	//     across projects when the bytes are, and it is unreferenced only when
	//     no project's outcome references it.
	if n, err := s.pruneUnreferencedStepPrompts(ctx, previewOnly); err != nil {
		s.warn("step_prompts", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.StepPrompts = n
	}

	// 5c. chat_audit_log — the per-turn chat record, past its horizon AND
	//     not referenced by a live task (chat-audit retention and redaction
	//     design §4.1). Runs before the prompt-body prune below, which
	//     collects whatever these rows were the last reference to.
	if n, err := s.pruneChatAuditLog(ctx, p.ProjectID,
		now.AddDate(0, 0, -p.ChatAuditDays), previewOnly); err != nil {
		s.warn("chat_audit_log", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.ChatAuditLog = n
	}

	// 5d. chat_system_prompts — content-addressed prompt bodies. Same shape
	//     as step_prompts above: no horizon, project-agnostic, removes what
	//     nothing has pointed at for StepPromptGrace.
	if n, err := s.pruneUnreferencedChatPrompts(ctx, previewOnly); err != nil {
		s.warn("chat_system_prompts", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.ChatSystemPrompts = n
	}

	// 5e. llm_exchanges — the recorded model exchanges of agent steps
	//     (llm-exchange record/replay design §3). No horizon of its own: a
	//     row lives exactly as long as its execution, and this sweep — not a
	//     foreign key, which SQLite does not enforce — is what removes the
	//     rows whose execution step 5 (or any other path) deleted. Project-
	//     agnostic: an orphan is an orphan whichever project owned it.
	if n, err := s.pruneExecutionOrphans(ctx, "llm_exchanges", previewOnly); err != nil {
		s.warn("llm_exchanges", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.LLMExchanges = n
	}

	// 5f. llm_call_failures — one row per failed model call of an execution
	//     (GitHub #996, agent-quality benchmark design §12.46.6): code and
	//     step only. The same rule as 5e: a row lives as long as its
	//     execution, and this sweep removes the rows whose execution is gone.
	if n, err := s.pruneExecutionOrphans(ctx, "llm_call_failures", previewOnly); err != nil {
		s.warn("llm_call_failures", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.LLMCallFailures = n
	}

	// 6. task_messages — independent prune, only when explicitly
	//    enabled (TaskMessagesDays > 0). task_messages has no direct
	//    project_id column — we join via tasks. Cascade from
	//    parent-task retention (step 4) already handles the default
	//    "messages live as long as their task" case.
	if p.TaskMessagesDays > 0 {
		if n, err := s.pruneTaskMessages(ctx, p.ProjectID,
			now.AddDate(0, 0, -p.TaskMessagesDays), previewOnly,
		); err != nil {
			s.warn("task_messages", err)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			counts.TaskMessages = n
		}
	}
	if !previewOnly && counts.Tasks+counts.TaskMessages > 0 {
		if err := s.unlinkDeletedMessages(ctx); err != nil {
			s.warn("data_subject_links", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}

	// 7. project_memory_chunks — operator escape hatch (default off).
	//    The class taxonomy's per-class TTL is the primary retention
	//    mechanism; this lets operators apply a hard ceiling on top
	//    when their chunk table grows unbounded.
	if p.MemoryChunksDays > 0 && !p.MemoryRequireApproval {
		if n, parked, err := s.pruneChunksOlderThan(ctx, p.ProjectID,
			now.AddDate(0, 0, -p.MemoryChunksDays), previewOnly,
		); err != nil {
			s.warn("project_memory_chunks", err)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			counts.MemoryChunks = n
			counts.addQuarantined(parked)
		}
	}

	// 7b. project_memory_chunks — always-on expires_at sweep (chat
	//     memory-write design §5 / parent §6.4). Hard-deletes chunks
	//     whose per-class TTL has elapsed, so a TTL actually DELETES
	//     rather than only hiding the row behind the retrieval filter
	//     (routing.go's `expires_at IS NULL OR expires_at > NOW()`).
	//     Always on (not the opt-in MemoryChunksDays ceiling): a class
	//     TTL that only hides is a compliance gap (Art 17 "without undue
	//     delay"), not a product knob. Runs every retention cycle (6h
	//     cadence, container_autonomy.go initRetention). data_subject_links
	//     do NOT cascade on chunk delete (polymorphic (table_name,row_id),
	//     no FK), so pruneExpiredChunks removes the paired links first.
	if !p.MemoryRequireApproval {
		if n, parked, err := s.pruneExpiredChunks(ctx, p.ProjectID, now, previewOnly); err != nil {
			s.warn("project_memory_chunks(expires_at)", err)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			counts.MemoryExpired = n
			counts.addQuarantined(parked)
		}
	}

	// 7c. The parked graph rows, once their grace has run out. Parking removes
	//     a row from retrieval; it does not remove the personal data in it, and
	//     the chunk's TTL already made the storage-limitation decision. Without
	//     this the sweeper would trade one unbounded population (published
	//     stranded rows) for another (parked ones).
	if n, err := s.purgeQuarantinedGraph(ctx, p, now, previewOnly); err != nil {
		s.warn("knowledge_graph(quarantined)", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.MemoryGraphPurged = n
	}

	// 8. memory_ingest_audit — always-on (default 90d). Both ingest
	//    paths (companion + agent) write here; without a sweep the
	//    deposit trail grows forever (mitigation plan §7.3 / §8.3).
	if n, err := s.pruneOlderThan(ctx,
		"memory_ingest_audit", "ingested_at",
		"project_id = $2", p.ProjectID,
		now.AddDate(0, 0, -p.MemoryIngestAuditDays),
		previewOnly,
	); err != nil {
		s.warn("memory_ingest_audit", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.MemoryIngestAudit = n
	}

	// 9. memory_policy_evaluations — always-on, split windows. Allow
	//    rows are dense (one per chunk per recall) and swept
	//    aggressively (30d default); block rows are the compliance
	//    trail and live a year (365d default). Without this the
	//    firewall audit table grows forever (drift-mitigation §8.3).
	//    Migration 80's partial indexes (allow-only on evaluated_at,
	//    non-allow on (decision, evaluated_at)) keep both queries fast.
	if n, err := s.pruneOlderThan(ctx,
		"memory_policy_evaluations", "evaluated_at",
		"project_id = $2 AND decision = 'allow'", p.ProjectID,
		now.AddDate(0, 0, -p.MemoryPolicyEvalAllowDays),
		previewOnly,
	); err != nil {
		s.warn("memory_policy_evaluations(allow)", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.MemoryPolicyEvalAllow = n
	}
	if n, err := s.pruneOlderThan(ctx,
		"memory_policy_evaluations", "evaluated_at",
		"project_id = $2 AND decision <> 'allow'", p.ProjectID,
		now.AddDate(0, 0, -p.MemoryPolicyEvalBlockDays),
		previewOnly,
	); err != nil {
		s.warn("memory_policy_evaluations(block)", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.MemoryPolicyEvalBlock = n
	}

	// 10. memory_eviction_audit + memory_eviction_runs — always-on (default
	//     365d). Both are erasure-EXEMPT under Art 17(3)(b) and were swept by
	//     nothing, so they grew without bound. Exempt from erasure is not exempt
	//     from retention (chat memory-write LLD §5.3.4). Ordered last because it
	//     is the newest step and the sweep's order is an observable contract.
	if n, err := s.pruneEvictionEvidence(ctx, p, now, previewOnly); err != nil {
		s.warn("memory_eviction_audit", err)
		if firstErr == nil {
			firstErr = err
		}
	} else {
		counts.MemoryEvictionAudit = n.tombstones
		counts.MemoryEvictionRuns = n.headers
	}

	// 11. What was due and stays because of a restriction (GitHub #1474).
	if counts.Restricted, err = s.countRestricted(ctx, p, now); err != nil {
		s.warn("data_subject_restrictions", err)
		if firstErr == nil {
			firstErr = err
		}
	}

	return counts, firstErr
}

// pruneTaskMessages handles the special case for the task_messages
// table — it lacks a project_id column, so we constrain via the
// parent task's project_id. This is a separate function from
// pruneOlderThan because the SQL shape differs (JOIN / IN
// subquery), and the table allowlist in pruneOlderThan would have
// to relax to admit it.
func (s *Sweeper) pruneTaskMessages(ctx context.Context, projectID string, threshold time.Time, previewOnly bool) (int, error) {
	if previewOnly {
		var n int
		err := s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM task_messages tm
			JOIN tasks t ON t.id = tm.task_id
			WHERE t.project_id = $1 AND tm.created_at < $2 AND `+messageFree, projectID, s.bindTime(threshold)).Scan(&n)
		if err != nil {
			return 0, fmt.Errorf("count task_messages: %w", err)
		}
		return n, nil
	}
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM task_messages
		WHERE id IN (
			SELECT tm.id FROM task_messages tm
			JOIN tasks t ON t.id = tm.task_id
			WHERE t.project_id = $1 AND tm.created_at < $2 AND `+messageFree+`
		)
	`, projectID, s.bindTime(threshold))
	if err != nil {
		return 0, fmt.Errorf("delete task_messages: %w", err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected for task_messages: %w", err)
	}
	return int(aff), nil
}

// pruneExpiredChunks hard-deletes project_memory_chunks whose
// per-class TTL has elapsed (expires_at < now), for one project. This
// is the mechanism that makes a class TTL actually erase rather than
// only hide the row (chat memory-write design §5, parent §6.4).
//
// The FK cascade is verified, not assumed (review C2). Against
// project_memory_chunks:
//   - entity_mentions.chunk_id, memory_embed_queue.chunk_id and
//     memory_embed_dlq.chunk_id carry ON DELETE CASCADE, so those child
//     rows go automatically with the chunk.
//   - data_subject_links does NOT: it is polymorphic
//     (table_name, row_id) with no foreign key to any one table, so a
//     chunk delete would ORPHAN its links. Erasure's DeleteRow removes
//     the paired links for exactly this reason; the sweep must do the
//     same, in the SAME transaction, deleting the links FIRST so there
//     is never a link pointing at a chunk that is already gone.
//
// Runs even in preview (COUNT only) without touching either table.
func (s *Sweeper) pruneExpiredChunks(
	ctx context.Context, projectID string, now time.Time, previewOnly bool,
) (int, graphsweep.QuarantineCounts, error) {
	return s.pruneChunks(ctx, projectID,
		`expires_at IS NOT NULL AND expires_at < $2`, now, previewOnly)
}

// pruneChunksOlderThan is the operator-level created_at ceiling.
//
// It routes through pruneChunks rather than the generic pruneOlderThan, which
// is what it used to call. That divergence was a bug in two ways: the generic
// helper deletes the chunk rows and nothing else, so this path left orphaned
// data_subject_links (the fix for that landed on the expires_at sweep only,
// review C2) AND left the knowledge graph stranded. One chunk-deletion path
// means one set of consequences.
func (s *Sweeper) pruneChunksOlderThan(
	ctx context.Context, projectID string, threshold time.Time, previewOnly bool,
) (int, graphsweep.QuarantineCounts, error) {
	return s.pruneChunks(ctx, projectID, `created_at < $2`, threshold, previewOnly)
}

// pruneChunks hard-deletes the chunks matching `where` and settles everything
// that pointed at them.
//
// $1 is the project id and $2 the timestamp, so `where` is a constant fragment
// written at the two call sites above — never operator input.
//
// THREE consequences, in an order that is load-bearing:
//
//  1. data_subject_links go first. They are polymorphic ((table_name, row_id))
//     with no foreign key, so nothing cascades them and a deleted chunk would
//     leave a link asserting a person appears in a row that no longer exists.
//  2. What the chunks derived is CAPTURED before they go: entity_mentions
//     cascades with the chunk, so afterwards nothing can say which entities
//     this deletion was responsible for.
//  3. The graph is settled AFTER the delete, so the keep rule is evaluated
//     against the state the deletion produced.
//
// The graph rows are QUARANTINED, not deleted — see graphsweep.Quarantine.
// Retention removed a source because its TTL elapsed; that is not a subject's
// erasure request, so the rows are parked (out of every retrieval path, still
// auditable, still reversible) rather than destroyed.
func (s *Sweeper) pruneChunks(
	ctx context.Context, projectID, where string, threshold time.Time, previewOnly bool,
) (int, graphsweep.QuarantineCounts, error) {
	var parked graphsweep.QuarantineCounts
	if projectID == "" {
		return 0, parked, nil
	}
	due := where
	where += " AND " + chunkFree
	countEligible := func() (int, error) {
		var n int
		if err := s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM project_memory_chunks
			WHERE project_id = $1 AND `+where,
			projectID, s.bindTime(threshold)).Scan(&n); err != nil {
			return 0, fmt.Errorf("count chunks for retention: %w", err)
		}
		return n, nil
	}
	// SQLite: the batch below needs row locks (FOR UPDATE) and the graph
	// settlement in graphsweep is written in Postgres array operators, so the
	// chunk sweep does not run here (design §4.2 D5). It still EXAMINES: zero
	// eligible rows is a clean answer, and any eligible row is reported as
	// kept — in preview too, because a preview must not promise a deletion
	// the sweep will not make.
	if s.sqlite {
		n, err := countEligible()
		if err != nil {
			return 0, parked, err
		}
		if n > 0 {
			return 0, parked, fmt.Errorf("%d project_memory_chunks row(s) of project %q are past their retention horizon and were KEPT: %w (chunk retention settles the knowledge graph with Postgres arrays)",
				n, projectID, ErrPostgresOnly)
		}
		return 0, parked, nil
	}
	if previewOnly {
		n, err := countEligible()
		return n, parked, err
	}

	// BATCHED, one transaction per batch.
	//
	// The graph settlement locks every knowledge_edges row citing a deleted
	// chunk and every candidate entity, and it holds those locks for the whole
	// transaction. Sweeping a project in one go therefore scales the lock set
	// with the project rather than with the work, and ingestion competes for
	// exactly those rows.
	//
	// Measured on production 2026-08-21: only 16 chunks are past their TTL
	// right now, so the always-on sweep is trivial in steady state. The case
	// that is not trivial is a FIRST run — an operator setting
	// MemoryChunksDays on the largest project (8,770 chunks) deletes thousands
	// at once, and so does a TTL sweep after the daemon has been down or a
	// class TTL has been shortened. Batching costs a few more transactions in
	// the common case to bound the uncommon one.
	//
	// Partial progress is real progress and is returned even on failure: each
	// batch commits on its own, so a mid-sweep error leaves the batches that
	// succeeded applied, and the counts must say so.
	total := 0
	for round := 0; ; round++ {
		if round > chunkSweepMaxRounds {
			return total, parked, fmt.Errorf(
				"chunk sweep still finding rows after %d batches of %d for project %q — "+
					"refusing to loop further; %d chunk(s) were deleted, re-run to continue",
				chunkSweepMaxRounds, chunkSweepBatchSize, projectID, total)
		}
		n, got, err := s.pruneChunkBatch(ctx, projectID, due, threshold)
		total += n
		parked.Edges += got.Edges
		parked.Entities += got.Entities
		if err != nil {
			return total, parked, err
		}
		if n == 0 {
			return total, parked, nil
		}
	}
}

const (
	// chunkSweepBatchSize bounds how many chunks one transaction deletes, and
	// with them how many graph rows it locks. Matches the orphaned-entity
	// backfill's batch for the same reason.
	chunkSweepBatchSize = 500
	// chunkSweepMaxRounds backstops a pathological loop — a predicate that
	// keeps matching rows the delete does not remove. 500 × 2000 is far beyond
	// any real project.
	chunkSweepMaxRounds = 2000
)

// pruneChunkBatch deletes up to chunkSweepBatchSize chunks and settles what
// pointed at them, in one transaction.
//
// EVERYTHING IS KEYED BY THE IDS READ AT THE TOP, not by re-running the
// predicate. That is a correctness fix as much as a batching mechanism: the
// unbatched version evaluated the same `where` three times — once for the link
// delete, once for the capture, once for the chunk delete — and under READ
// COMMITTED each statement takes its own snapshot, so a chunk committed by an
// ingest mid-transaction with an already-elapsed TTL could be deleted by the
// third statement without having been captured by the second, stranding its
// graph rows. Pinning the set closes that.
//
// Order within the batch is load-bearing: links first (polymorphic, no FK to
// cascade them), then capture (entity_mentions cascades with the chunk, so
// afterwards nothing can say which entities this deletion was responsible for),
// then the delete, then the graph settlement against the state it produced.
func (s *Sweeper) pruneChunkBatch(
	ctx context.Context, projectID, where string, threshold time.Time,
) (int, graphsweep.QuarantineCounts, error) {
	var parked graphsweep.QuarantineCounts
	if s.sqlite {
		// Both callers refuse on SQLite before reaching here; this keeps a
		// future caller from meeting a syntax error instead of the reason.
		return 0, parked, ErrPostgresOnly
	}
	where += " AND " + chunkFree // also for a deletion approved on the phone

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, parked, fmt.Errorf("begin chunk sweep: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// ORDER BY id so two sweeps racing on one project take the rows in the
	// same order and queue rather than deadlock.
	chunkIDs, err := scanIDs(ctx, tx, `
		SELECT id FROM project_memory_chunks
		WHERE project_id = $1 AND `+where+`
		ORDER BY id
		LIMIT $3 FOR UPDATE`, projectID, s.bindTime(threshold), chunkSweepBatchSize)
	if err != nil {
		return 0, parked, fmt.Errorf("collect chunks for retention: %w", err)
	}
	if len(chunkIDs) == 0 {
		if err := tx.Commit(); err != nil {
			return 0, parked, fmt.Errorf("commit empty chunk sweep: %w", err)
		}
		return 0, parked, nil
	}
	ids := pq.Array(chunkIDs)

	// Links first — no FK cascade backs them (review C2).
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM data_subject_links
		WHERE table_name = 'project_memory_chunks' AND row_id = ANY($1)`,
		ids); err != nil {
		return 0, parked, fmt.Errorf("delete pruned-chunk subject links: %w", err)
	}

	entityIDs, err := graphsweep.CaptureEntities(ctx, tx, chunkIDs)
	if err != nil {
		return 0, parked, err
	}

	// The predicate is RE-CHECKED here, and the delete RETURNS what it actually
	// removed. Both halves matter:
	//
	//   - Re-checking means a chunk that stopped matching between the id read
	//     and now (a TTL extended, a row restored) is not deleted on the
	//     strength of a stale read. The id set can only NARROW.
	//   - Returning the removed ids means the graph settlement runs on exactly
	//     those. Passing the read-time set would prune a still-live chunk's id
	//     out of its edges' source_chunks — destroying provenance for a chunk
	//     that still exists, which is worse than the stranding this fixes.
	// Parameter order is $1 project, $2 threshold, $3 ids — the `where`
	// fragment is written against $2 and is shared with the id read above, so
	// the threshold must keep that position in both statements.
	deleted, err := scanIDs(ctx, tx, `
		DELETE FROM project_memory_chunks
		WHERE project_id = $1 AND id = ANY($3) AND `+where+`
		RETURNING id`, projectID, s.bindTime(threshold), ids)
	if err != nil {
		return 0, parked, fmt.Errorf("delete chunks for retention: %w", err)
	}
	if len(deleted) == 0 {
		if err := tx.Commit(); err != nil {
			return 0, parked, fmt.Errorf("commit chunk sweep: %w", err)
		}
		return 0, parked, nil
	}

	if parked, err = graphsweep.Quarantine(ctx, tx, deleted, entityIDs); err != nil {
		return 0, parked, err
	}

	if err := tx.Commit(); err != nil {
		return 0, parked, fmt.Errorf("commit chunk sweep: %w", err)
	}
	return len(deleted), parked, nil
}

// purgeQuarantinedGraph hard-deletes graph rows parked longer than the horizon.
//
// Always-on with a compiled default, like the expires_at chunk sweep and for
// the same reason: a TTL that only hides is a compliance gap rather than a
// product knob, and a parked row that never expires is that gap one level down.
func (s *Sweeper) purgeQuarantinedGraph(
	ctx context.Context, p Policy, now time.Time, previewOnly bool,
) (int, error) {
	// Negative DISABLES the purge outright — the legal-hold escape hatch. An
	// always-on default is the compliance-forward posture, but "preserve
	// everything pending a dispute" is a real instruction and an operator who
	// receives one needs a way to obey it that is not recompiling. Zero still
	// means "use the default", matching every other always-on window here.
	if p.GraphQuarantineDays < 0 {
		return 0, nil
	}
	// SQLite: nothing can be parked. Parking happens only inside the chunk
	// sweep's graph settlement, which does not run on SQLite (pruneChunks), and
	// SQLite's knowledge graph has no quarantine columns to park into — so
	// there is nothing to purge (design §4.2 D5). The second half is CHECKED,
	// not assumed: if the columns ever appear on SQLite, a parking path may
	// follow, and this step must then say it cannot purge rather than report a
	// clean zero (review-20261013-fa9b finding 3).
	if s.sqlite {
		var cols int
		if err := s.db.QueryRowContext(ctx, `
			SELECT (SELECT COUNT(*) FROM pragma_table_info('knowledge_entities') WHERE name = 'quarantined_at')
			     + (SELECT COUNT(*) FROM pragma_table_info('knowledge_edges') WHERE name = 'quarantined_at')`).Scan(&cols); err != nil {
			return 0, fmt.Errorf("probe knowledge graph quarantine columns: %w", err)
		}
		if cols > 0 {
			return 0, fmt.Errorf("the SQLite knowledge graph now has quarantine columns, but the quarantined-graph purge is not implemented for it: %w", ErrPostgresOnly)
		}
		return 0, nil
	}
	days := p.EffectiveGraphQuarantineDays()
	before := now.AddDate(0, 0, -days)

	if previewOnly {
		// The SAME predicates the purge applies, including the keep-rule
		// re-check on entities and the evidence-less condition on edges.
		// Counting every parked row past the horizon would overstate: rows
		// that regained evidence while parked are not purged, and a preview
		// that promises a bigger deletion than happens is a small lie about
		// personal data.
		var n int
		if err := s.db.QueryRowContext(ctx, `
			SELECT
			  (SELECT COUNT(*) FROM knowledge_entities ke
			     WHERE ke.project_id = $1 AND ke.lifecycle_state = 'quarantined'
			       AND ke.quarantined_at IS NOT NULL AND ke.quarantined_at < $2
			       AND NOT (`+graphsweep.StillEvidenced+`) AND `+graphsweep.EntityFree+`)
			+ (SELECT COUNT(*) FROM knowledge_edges
			     WHERE project_id = $1 AND lifecycle_state = 'quarantined'
			       AND quarantined_at IS NOT NULL AND quarantined_at < $2
			       AND cardinality(source_chunks) = 0 AND `+graphsweep.EdgeFree+`)
		`, p.ProjectID, s.bindTime(before)).Scan(&n); err != nil {
			return 0, fmt.Errorf("count quarantined graph rows: %w", err)
		}
		return n, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin quarantined-graph purge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	counts, err := graphsweep.PurgeQuarantined(ctx, tx, p.ProjectID, before)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit quarantined-graph purge: %w", err)
	}
	return counts.Total(), nil
}

// scanIDs reads a single-column id query into a slice.
func scanIDs(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

type evictionSweepCounts struct {
	tombstones int
	headers    int
}

// pruneEvictionEvidence sweeps memory_eviction_audit and memory_eviction_runs on
// one horizon (design: the chat memory-write LLD §5.3.4 rule that an audit table
// exempt from ERASURE is not exempt from RETENTION).
//
// ORDER IS LOAD-BEARING, and the schema enforces it. memory_eviction_audit.run_id
// references memory_eviction_runs ON DELETE RESTRICT, so a sweep that reached the
// headers first would FAIL rather than orphan or cascade — which is the intended
// direction, but only if we never rely on it. Tombstones go first, deliberately.
//
// THE TWO TABLES EXPIRE TOGETHER, on one window rather than two. They are halves
// of one record: a header says what an eviction removed beyond the chunks, and
// the tombstones account for the chunks. Independent windows would leave a
// header whose tombstones are gone (an eviction with no evidence of what it
// evicted) or tombstones whose header is gone (chunks accounted for by no
// operation) — both worse than keeping or dropping the pair.
//
// A HEADER IS ONLY REMOVED ONCE NOTHING REFERENCES IT. Within one window the
// tombstones and their header share an evicted_at, so they age out together; but
// a header written just before the cutoff with tombstones written just after it
// would otherwise hit the RESTRICT and fail the whole sweep. The NOT EXISTS makes
// that case a no-op this run and a clean delete the next, instead of an error
// every run forever.
//
// KNOWN LIMIT, stated rather than left to be discovered. The item that prompted
// this ("The eviction audit tables have no retention horizon", 2026-08-21;
// shipped 37c2e9ae8) also asks for evictions tied to a DATA-SUBJECT REQUEST to expire with
// that request's own record. Nothing links them today — neither table carries a
// request id and no producer writes one — so implementing that half would mean
// inventing a column nothing fills, which is worse than the fixed horizon. The
// horizon here is the operator-accountability one; the request-linked variant
// needs the linkage first (Enterprise tracker issue
// #333). Analysed 2026-10-13 in the GDPR rights LLD §4.18: an Art 17 erasure
// writes no eviction rows at all (its evidence is the request's own
// report_json), so there is nothing to link yet; the remaining choices are
// operator decisions recorded there as Q1/Q2.
func (s *Sweeper) pruneEvictionEvidence(ctx context.Context, p Policy, now time.Time, previewOnly bool) (evictionSweepCounts, error) {
	var out evictionSweepCounts
	cutoff := now.AddDate(0, 0, -p.MemoryEvictionAuditDays)

	tomb, err := s.pruneOlderThan(ctx,
		"memory_eviction_audit", "evicted_at",
		"project_id = $2", p.ProjectID,
		cutoff, previewOnly,
	)
	if err != nil {
		return out, err
	}
	out.tombstones = tomb

	// In preview the tombstones above were counted, not deleted, so a header
	// still has referencing rows and the NOT EXISTS would report zero. Count the
	// headers that WOULD become unreferenced once the tombstone sweep lands —
	// otherwise a preview understates its own effect, which is the one thing a
	// preview must not do.
	headerWhere := `project_id = $2 AND NOT EXISTS (
		SELECT 1 FROM memory_eviction_audit a
		 WHERE a.run_id = memory_eviction_runs.id`
	if previewOnly {
		headerWhere += ` AND a.evicted_at >= $1`
	}
	headerWhere += `)`

	heads, err := s.pruneOlderThan(ctx,
		"memory_eviction_runs", "evicted_at",
		headerWhere, p.ProjectID,
		cutoff, previewOnly,
	)
	if err != nil {
		return out, err
	}
	out.headers = heads
	return out, nil
}

// pruneOlderThan runs a COUNT or DELETE on table rows older than threshold
// matching extraWhere. $1 is the timestamp threshold; $2+ are bound to
// extraWhereArgs. previewOnly switches DELETE → COUNT.
func (s *Sweeper) pruneOlderThan(ctx context.Context, table, tsCol, extraWhere string, extraWhereArg string, threshold time.Time, previewOnly bool) (int, error) {
	// P0: Strict allowlist for table and column names to prevent SQL injection.
	// These are internal constants in this package today, but we guard them
	// defensively.
	allowedTables := map[string]bool{
		"task_llm_usage":            true,
		"tool_audit_log":            true,
		"agent_admin_refusals":      true, // tool_audit_log's window — retention design §5
		"memory_retrieval_audit":    true, // tool_audit_log's window — retention design §5a
		"autonomy_evaluations":      true, // tool_audit_log's window — retention design §5b
		"intent_verdicts":           true, // tool_audit_log's window — retention design, 2026-12-30
		"tasks":                     true,
		"executions":                true,
		"step_prompts":              true,
		"chat_audit_log":            true,
		"project_memory_chunks":     true,
		"memory_ingest_audit":       true,
		"memory_policy_evaluations": true,
		"memory_eviction_audit":     true,
		"memory_eviction_runs":      true,
		"config_apply_journal":      true, // terminal rows only — see pruneConfigApplyJournal
	}
	allowedCols := map[string]bool{
		"ts":           true,
		"recorded_at":  true,
		"created_at":   true,
		"updated_at":   true,
		"ingested_at":  true,
		"evaluated_at": true,
		"evicted_at":   true,
		"terminal_at":  true,
		"retrieved_at": true, // memory_retrieval_audit, §5a
	}
	if evidenceTables[table] {
		return 0, fmt.Errorf("refusing to prune %s: conformity evidence trail (AI Act Art 50 / Art 99) — see evidenceTables", table)
	}
	if !allowedTables[table] {
		return 0, fmt.Errorf("forbidden table name: %s", table)
	}
	if !allowedCols[tsCol] {
		return 0, fmt.Errorf("forbidden timestamp column: %s", tsCol)
	}

	// SQLite: probe first. The SQLite schema does not carry every table the
	// per-project steps name (memory_eviction_audit / _runs exist only on
	// Postgres); an absent table holds no rows, so there is nothing to retain.
	// Postgres does not probe: its tables are migration-guaranteed, and a
	// missing one must keep failing loudly (design §4.2 D2).
	if s.sqlite {
		present, err := s.tableExists(ctx, table)
		if err != nil {
			return 0, err
		}
		if !present {
			return 0, nil
		}
	}
	args := []any{s.bindTime(threshold), extraWhereArg}
	if previewOnly {
		q := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s < $1 AND %s", table, tsCol, extraWhere)
		var n int
		if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			return 0, fmt.Errorf("count %s: %w", table, err)
		}
		return n, nil
	}
	// SQLite runs with foreign_keys(OFF): a parent with children in the
	// cascade graph (tasks, executions) takes them with it explicitly, in one
	// transaction, as Postgres's ON DELETE CASCADE / SET NULL does (GitHub
	// #361; design §6). Postgres keeps the plain statement below.
	if s.sqlite && persistence.SQLiteCascadeParent(table) {
		n, err := persistence.SQLiteDeleteCascadingTx(ctx, s.db, table,
			fmt.Sprintf("%s < $1 AND %s", tsCol, extraWhere), args...)
		if err != nil {
			return 0, fmt.Errorf("delete %s: %w", table, err)
		}
		return int(n), nil
	}
	q := fmt.Sprintf("DELETE FROM %s WHERE %s < $1 AND %s", table, tsCol, extraWhere)
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("delete %s: %w", table, err)
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected for %s: %w", table, err)
	}
	return int(aff), nil
}

// endedExecutionsSQL lists the statuses of an execution that has ended.
const endedExecutionsSQL = "'COMPLETED','FAILED','CANCELLED'"

// artifactsDue holds the three thresholds that make an artifact due.
type artifactsDue struct{ artifacts, executions, tasks time.Time }

// artifactFilesLimit bounds the file deletions of one project in one run, so
// a store that answers slowly does not hold up the other projects.
const artifactFilesLimit = 30 * time.Minute

type artifactRow struct{ id, project, path string }

// pruneArtifacts removes the files of the artifacts that are due, then the
// rows whose file is gone (GitHub #1423). An artifact is due by its own age, or
// because its execution is about to be deleted.
func (s *Sweeper) pruneArtifacts(ctx context.Context, projectID string, due artifactsDue, previewOnly bool, counts *Counts) error {
	rows, err := s.artifactsDueRows(ctx, projectID, due)
	if err != nil {
		return err
	}
	dueIDs := make(map[string]bool, len(rows))
	for _, r := range rows {
		dueIDs[r.id] = true
	}
	if previewOnly {
		return s.previewArtifacts(ctx, projectID, rows, dueIDs, counts)
	}
	fctx, cancel := context.WithTimeout(ctx, artifactFilesLimit)
	defer cancel()
	var failed artifactFileFailures
	for start := 0; start < len(rows); start += artifactDeleteBatch {
		batch := rows[start:min(start+artifactDeleteBatch, len(rows))]
		kept, err := s.pathsStillNamed(ctx, batch, dueIDs)
		if err != nil {
			return err
		}
		n, err := s.deleteArtifactRows(ctx, s.removeArtifactFiles(fctx, batch, kept, counts, &failed))
		counts.Artifacts += n
		if err != nil {
			return err
		}
	}
	s.logArtifactFileFailures(projectID, counts.ArtifactFilesFailed, failed)
	return nil
}

// previewArtifacts counts what pruneArtifacts would remove.
func (s *Sweeper) previewArtifacts(ctx context.Context, projectID string, rows []artifactRow, dueIDs map[string]bool, counts *Counts) error {
	counts.Artifacts = len(rows)
	files, err := s.filesToRemove(ctx, rows, dueIDs)
	if err != nil {
		return err
	}
	counts.ArtifactFiles, err = s.countFiles(ctx, files)
	if err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).Msg("retention preview: the artifact files could not be counted")
		counts.ArtifactFilesUncounted = true
	}
	return nil
}

// artifactFileFailures keeps the first error of a run and the first path that
// lies outside the store.
type artifactFileFailures struct {
	first       error
	outsidePath string
}

// removeArtifactFiles removes the files of one batch and returns the ids of the
// rows that can go. A row whose file could not be removed is not among them.
func (s *Sweeper) removeArtifactFiles(ctx context.Context, batch []artifactRow, kept map[string]bool, counts *Counts, failed *artifactFileFailures) []string {
	var gone []string
	for _, r := range batch {
		if kept[r.path] {
			gone = append(gone, r.id) // the row alone: the file is the other row's
			continue
		}
		removed, err := s.removeFile(ctx, r)
		if err != nil {
			counts.ArtifactFilesFailed++
			if failed.first == nil {
				failed.first = err
			}
			if failed.outsidePath == "" && errors.Is(err, artifacts.ErrOutsideStore) {
				failed.outsidePath = r.path
			}
			continue
		}
		if removed {
			counts.ArtifactFiles++
		}
		gone = append(gone, r.id)
	}
	return gone
}

func (s *Sweeper) logArtifactFileFailures(projectID string, files int, failed artifactFileFailures) {
	if failed.first != nil {
		s.logger.Warn().Err(failed.first).Str("project", projectID).Int("files", files).
			Msg("retention: artifact files could not be removed; their rows stay and the next run tries again")
	}
	if failed.outsidePath != "" {
		s.logger.Warn().Str("project", projectID).Str("outside_path", failed.outsidePath).
			Msg("retention: this file is outside storage.artifacts_path, so Vornik does not delete it, and its artifact, execution and task stay; " +
				"set the folder back or move the files (storage and retention guide, \"When a file cannot be deleted\")")
	}
}

// pathsStillNamed returns the paths of batch that an artifact row outside dueIDs
// names too. A step that writes one output name twice leaves two rows with one
// path: the file has the newer row's content and must stay for it.
func (s *Sweeper) pathsStillNamed(ctx context.Context, batch []artifactRow, dueIDs map[string]bool) (map[string]bool, error) {
	marks, args := make([]string, len(batch)), make([]any, len(batch))
	for i, r := range batch {
		marks[i], args[i] = fmt.Sprintf("$%d", i+1), r.path
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, storage_path FROM artifacts WHERE storage_path IN (`+strings.Join(marks, ", ")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("query shared artifact files: %w", err)
	}
	defer func() { _ = rows.Close() }()
	kept := map[string]bool{}
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil, fmt.Errorf("query shared artifact files: %w", err)
		}
		if !dueIDs[id] {
			kept[path] = true
		}
	}
	return kept, rows.Err()
}

// filesToRemove is what the preview counts: each path once, without those that
// a row that is not due names too.
func (s *Sweeper) filesToRemove(ctx context.Context, rows []artifactRow, dueIDs map[string]bool) ([]artifactRow, error) {
	var out []artifactRow
	seen := map[string]bool{}
	for start := 0; start < len(rows); start += artifactDeleteBatch {
		batch := rows[start:min(start+artifactDeleteBatch, len(rows))]
		kept, err := s.pathsStillNamed(ctx, batch, dueIDs)
		if err != nil {
			return nil, err
		}
		for _, r := range batch {
			if !kept[r.path] && !seen[r.path] {
				seen[r.path] = true
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func (s *Sweeper) artifactsDueRows(ctx context.Context, projectID string, due artifactsDue) ([]artifactRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, storage_path FROM artifacts
		WHERE ((project_id = $1 AND created_at < $2)
		   OR execution_id IN (SELECT e.id FROM executions e
			WHERE e.project_id = $1 AND e.status IN (`+endedExecutionsSQL+`) AND e.created_at < $3 AND `+executionFree("e")+`)
		   OR execution_id IN (SELECT e.id FROM executions e JOIN tasks t ON t.id = e.task_id
			WHERE t.project_id = $1 AND t.status IN (`+persistence.EndedTaskStatusesSQL+`) AND t.updated_at < $4 AND `+taskFree("t")+`))
		  AND `+artifactFree,
		projectID, s.bindTime(due.artifacts), s.bindTime(due.executions), s.bindTime(due.tasks))
	if err != nil {
		return nil, fmt.Errorf("query artifacts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []artifactRow
	for rows.Next() {
		var r artifactRow
		if err := rows.Scan(&r.id, &r.project, &r.path); err != nil {
			return nil, fmt.Errorf("query artifacts: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Sweeper) removeFile(ctx context.Context, r artifactRow) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.files != nil {
		return s.files.RemoveFile(ctx, r.project, r.path)
	}
	if _, err := os.Lstat(r.path); r.path != "" && !errors.Is(err, os.ErrNotExist) {
		return false, errors.New("retention: no artifact store is configured, and the file exists")
	}
	return false, nil
}

// countFiles uses at most half of the caller's time, so that a listing that
// does not answer leaves the rest of the preview its share.
func (s *Sweeper) countFiles(ctx context.Context, rows []artifactRow) (int, error) {
	if s.files == nil || len(rows) == 0 {
		return 0, nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	byProject := map[string][]string{}
	for _, r := range rows {
		byProject[r.project] = append(byProject[r.project], r.path)
	}
	total := 0
	for project, paths := range byProject {
		n, err := s.files.CountFiles(ctx, project, paths)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// deleteArtifactRows deletes the rows by id.
func (s *Sweeper) deleteArtifactRows(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if s.sqlite {
		return s.deleteArtifactsIn(ctx, ids)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM artifacts WHERE id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return 0, fmt.Errorf("delete artifacts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected for artifacts: %w", err)
	}
	return int(n), nil
}

// artifactDeleteBatch is how many files are removed before their rows are
// deleted. It also bounds the ids one SQLite delete binds, far under SQLite's
// limit (32766 since 3.32).
const artifactDeleteBatch = 500

// deleteArtifactsIn is the SQLite artifact delete: SQLite has no array type
// and no ANY, so the ids of one batch are bound as an IN list (design §4.2
// D4). The artifacts' children (project_ingest_queue) go with them, in one
// transaction (GitHub #361; design §6).
func (s *Sweeper) deleteArtifactsIn(ctx context.Context, ids []string) (int, error) {
	marks := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		marks[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	n, err := persistence.SQLiteDeleteCascadingTx(ctx, s.db, "artifacts",
		`id IN (`+strings.Join(marks, ", ")+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("delete artifacts: %w", err)
	}
	return int(n), nil
}

func (s *Sweeper) warn(table string, err error) {
	if s == nil {
		return
	}
	s.logger.Warn().Err(err).Str("table", table).Msg("retention sweep failed on table")
}

// chatAuditLiveTaskWhere protects a chat_audit_log row that some task still
// points at. A chat-originated task carries the row's PK in
// tasks.chat_turn_id, and chatorigin resolves it to decide where the finished
// result is delivered; nothing backfills it, so a pruned row makes the
// deliverable permanently unsendable.
//
// Keyed on the task ROW existing, not on its status. `tasks` is pruned
// terminal-only (see the tasks step in run()), so a task that could still
// deliver is a task whose row is still there — and once its row goes, there is
// nothing left to deliver from and the origin row protects nothing. The two
// disappear together, in that order.
//
// PERFORMANCE: the correlated NOT EXISTS is only cheap because
// tasks.chat_turn_id is indexed on both drivers — `idx_tasks_chat_turn_id`
// (migration `tasks_chat_turn_id`) and `idx_tasks_chat_turn` (sqlite schema,
// partial on NOT NULL). Without one, this walks tasks once per candidate row.
// Verified 2026-09-04 on review; if either index is ever dropped, this prune
// is where it will be felt.
//
// THE TASKS PRUNE BEING TERMINAL-ONLY IS LOAD-BEARING HERE. Widening it to
// non-terminal rows would silently start collecting origin records for tasks
// that can still deliver. Design §4.1.
const chatAuditLiveTaskWhere = `
	NOT EXISTS (SELECT 1 FROM tasks t WHERE t.chat_turn_id = chat_audit_log.id)`

// pruneChatAuditLog removes (or, in preview, counts) chat_audit_log rows past
// the horizon for one project, except those a task still references.
func (s *Sweeper) pruneChatAuditLog(ctx context.Context, projectID string, threshold time.Time, previewOnly bool) (int, error) {
	return s.pruneOlderThan(ctx,
		"chat_audit_log", "ts",
		"project_id = $2 AND"+chatAuditLiveTaskWhere+" AND "+chatTurnFree,
		projectID, threshold, previewOnly)
}

// pruneUnreferencedChatPrompts removes (or, in preview, counts) the
// chat_system_prompts rows that no turn names and that were last saved longer ago
// than StepPromptGrace: a turn saves its prompt before its own row (GitHub #1475).
// Like the step texts they belong to no project: a prompt is shared when the bytes are.
func (s *Sweeper) pruneUnreferencedChatPrompts(ctx context.Context, previewOnly bool) (int, error) {
	return s.inPortions(ctx, "chat_system_prompts", "hash", "created_at < $1 AND "+persistence.ChatPromptUnnamed,
		"DELETE FROM chat_system_prompts", previewOnly, s.bindTime(s.clock().Add(-persistence.StepPromptGrace)))
}

// pruneUnreferencedStepPrompts removes (or, in preview, counts) the step_prompts
// rows that no outcome row names and that were last saved longer ago than
// StepPromptGrace: a step saves its texts before the row that names them
// (GitHub #1475). A preview must not understate
// its own effect: step 5a of a real sweep empties the references of gone runs
// first, so the preview does not count those as references.
func (s *Sweeper) pruneUnreferencedStepPrompts(ctx context.Context, previewOnly bool) (int, error) {
	and := ""
	if previewOnly {
		and = " AND EXISTS (SELECT 1 FROM executions e WHERE e.id = o.execution_id)"
	}
	where := "created_at < $1 AND " + persistence.StepPromptUnnamed(and)
	return s.inPortions(ctx, "step_prompts", "hash", where, "DELETE FROM step_prompts", previewOnly,
		s.bindTime(s.clock().Add(-persistence.StepPromptGrace)))
}

// runSweepPortion is how many rows one transaction of inPortions changes. At
// 1,000 a delete took 17 ms (median) on a table of a million rows and a writer
// beside it was not slowed; at 5,000 it took 283 ms (retention design,
// amendment 2026-12-26).
var runSweepPortion = 1000

// inPortions applies change ("DELETE FROM t", "UPDATE t SET …") to the rows of
// table that match where, in one pass over key, each portion its own
// transaction. In preview it counts them. table, key, where and change are
// constants of this program, never input; args are the parameters of where.
func (s *Sweeper) inPortions(ctx context.Context, table, key, where, change string, previewOnly bool, args ...any) (int, error) {
	if previewOnly {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+where, args...).Scan(&n); err != nil {
			return 0, fmt.Errorf("count %s: %w", table, err)
		}
		return n, nil
	}
	portion := fmt.Sprintf(`SELECT MAX(k) FROM (SELECT %s AS k FROM %s WHERE %s AND %s > $%d ORDER BY %s LIMIT %d) p`,
		key, table, where, key, len(args)+1, key, runSweepPortion)
	// where comes first: SQLite numbers parameters in the order they appear.
	apply := fmt.Sprintf(`%s WHERE %s AND %s > $%d AND %s <= $%d`, change, where, key, len(args)+1, key, len(args)+2)
	from, total := "", 0
	if table == "execution_live_events" {
		from = "0" // its key is a number
	}
	for {
		var to sql.NullString
		if err := s.db.QueryRowContext(ctx, portion, append(slices.Clone(args), from)...).Scan(&to); err != nil {
			return total, fmt.Errorf("find the next portion of %s: %w", table, err)
		}
		if !to.Valid {
			return total, nil
		}
		res, err := s.db.ExecContext(ctx, apply, append(slices.Clone(args), from, to.String)...)
		if err != nil {
			return total, fmt.Errorf("sweep %s: %w", table, err)
		}
		if n, err := res.RowsAffected(); err == nil {
			total += int(n)
		}
		from = to.String
	}
}

// executionOrphanedWhere selects a table's rows whose execution row is gone.
// table is one of the constant names the sweep passes, never input.
func executionOrphanedWhere(table string) string {
	return ` NOT EXISTS (SELECT 1 FROM executions e WHERE e.id = ` + table + `.execution_id)`
}

// pruneExecutionOrphans is retention steps 5e (llm_exchanges) and 5f
// (llm_call_failures, GitHub #996): reference-bound, on both backends,
// guarded by to_regclass-free syntax so a database that somehow lacks the
// table fails loudly rather than silently reporting zero.
func (s *Sweeper) pruneExecutionOrphans(ctx context.Context, table string, previewOnly bool) (int, error) {
	where := executionOrphanedWhere(table)
	if previewOnly {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE`+where).Scan(&n); err != nil {
			return 0, fmt.Errorf("count orphaned %s: %w", table, err)
		}
		return n, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE`+where)
	if err != nil {
		return 0, fmt.Errorf("delete orphaned %s: %w", table, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, nil
	}
	return int(n), nil
}
