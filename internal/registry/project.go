// Package registry provides in-memory registries for projects, swarms, and workflows.
package registry

import (
	"encoding/base64"
	"net/netip"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/memoryscope"

	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/persistence"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/safepath"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/trading"
)

// Project represents a project definition loaded from projects/*.yaml
type Project struct {
	// ID is the unique identifier for the project (required)
	ID string `yaml:"projectId" doc:"Unique identifier for the project; required."`
	// DisplayName is a human-readable name for the project
	DisplayName string `yaml:"displayName" doc:"Human-readable name for the project."`
	// Description is the operator-facing prose summary surfaced on
	// the per-project homepage (2026.6.0 SaaS-readiness). Multi-line
	// markdown is welcome — the homepage renders it as plain text.
	// Empty falls back to the DisplayName / ID so older project
	// files don't show a blank hero block.
	Description string `yaml:"description" doc:"Operator-facing summary shown on the project's homepage; multi-line Markdown is welcome and rendered as plain text. Empty falls back to the display name or project ID."`
	// SwarmID references the swarm definition this project uses (required)
	SwarmID string `yaml:"swarmId" doc:"References the swarm definition this project uses; required."`
	// DefaultWorkflowID is the default workflow for tasks in this project (required)
	DefaultWorkflowID string `yaml:"defaultWorkflowId" doc:"Default workflow for tasks in this project; required."`
	// AdaptiveCandidateWorkflows is the menu the lead picks from when
	// running the adaptive workflow's strict-router step. The lead
	// emits {"selected_workflow": "<id>"} and the executor validates
	// the choice against this list before delegating to a child task
	// with that workflow. An empty/nil list keeps the legacy behaviour
	// (the lead's free-form plan is honoured). Listed names must each
	// resolve to a known workflow; unknown entries surface at registry-
	// load validation rather than runtime.
	AdaptiveCandidateWorkflows []string `yaml:"adaptiveCandidateWorkflows" doc:"Menu of workflow IDs the lead may choose during the adaptive workflow's strict-router step. Empty keeps the legacy behaviour of honouring the lead's free-form plan; every listed ID must resolve to a known workflow or registry-load validation fails."`
	// DefaultPriority is the default priority for tasks (0-100, lower = more urgent)
	DefaultPriority int `yaml:"defaultPriority" doc:"Default priority for tasks, from 0 to 100; lower values are more urgent."`
	// MaxConcurrentTasks limits parallel execution within this project
	MaxConcurrentTasks int `yaml:"maxConcurrentTasks" doc:"Limits parallel execution within this project to this many tasks."`
	// Autonomy controls autonomous task creation for this project
	Autonomy ProjectAutonomy `yaml:"autonomy"`
	// Missions limits what the project's missions may start (GitHub #1262).
	Missions ProjectMissions `yaml:"missions,omitempty"`
	// Permissions defines project-level permissions
	Permissions ProjectPermissions `yaml:"permissions"`
	// MCP configures Model Context Protocol servers for this project
	MCP ProjectMCP `yaml:"mcp"`
	// Broker marks this project as a broker project: the place that holds
	// credentials a front-end agent (Hermes, OpenClaw, …) must never see.
	// Every companion key on it is broker-only — no memory, no skills,
	// broker workflows only — and broker workflows run nowhere else. See
	// https://docs.vornik.io
	Broker bool `yaml:"broker,omitempty" since:"2026.10.1" doc:"Marks this project as a broker project, which holds credentials that a front-end agent must never see. Every companion key on it is broker-only, with no memory or skills, and broker workflows run only on broker projects."`
	// APIs are per-project REST providers (agent-administered Vornik
	// design §8.3). Agent-namespace projects only in this release.
	APIs []ProjectAPI `yaml:"apis,omitempty" since:"2026.10.2"`
	// CompanionPush configures completion push for this project's companion
	// tasks. See the broker write-actions design §7a.
	CompanionPush CompanionPushConfig `yaml:"companion_push,omitempty" since:"2026.10.1"`
	// Companion holds the project's companion hint controls (#634; companion
	// hardening design §13 H6).
	Companion ProjectCompanionConfig `yaml:"companion,omitempty" since:"2026.11.2"`
	// Budget caps LLM spend for this project. Zero values disable the cap.
	Budget ProjectBudget `yaml:"budget"`
	// Chat configures per-project chat behaviour. Currently only a system
	// prompt prefix — operator-controlled copy prepended to every session
	// started on this project (useful for role guidance, compliance notes,
	// or project-specific tool-use hints without forking the default prompt).
	Chat ProjectChat `yaml:"chat"`
	// Recording opts the project's agent steps into instruments that cost
	// storage: every model exchange of a step, kept for replay
	// (llm-exchange record/replay design §6). Off by default; read per
	// request from the registry snapshot, so a reload takes effect at a
	// step's next model call.
	Recording ProjectRecording `yaml:"recording"`
	// Retention caps how long historical data is kept for this project.
	// Each field is a day count; zero means "inherit global default from
	// the daemon config". project_memory_chunks is NEVER pruned regardless
	// of these values — it's the product, not operational state.
	Retention ProjectRetention `yaml:"retention"`
	// RepoScope is the default repo_scope stamped on memory chunks this
	// project produces when the task payload carries none.
	//
	// The scope partitions one project's RAG so an operator's many repos don't
	// cross-pollute each other's recall (migration 75/76). Before this field
	// existed the scope came ONLY from the task payload, which only the
	// companion delegate handler populates — so every chunk from a task created
	// any other way (chat, REST POST /tasks, an autonomy tick in any of its
	// three modes, Telegram/Slack/email) landed NULL. A census on 2026-07-30
	// found five projects at 100% NULL, none of which had ever been written to
	// through a companion call.
	//
	// LEAVE IT EMPTY for a project that is not repo-bound — a job hunt, a
	// trading account, a marketing feed. NULL is correct there, not a gap:
	// unscoped chunks surface under every scoped recall, so they are
	// un-partitioned rather than lost. Set "*" only for a corpus that should
	// deliberately surface in every repo's recall.
	//
	// An explicit per-task repo_scope always wins over this
	// (memoryscope.Resolve): the caller knew which repo the work concerned;
	// this is only a guess about the common case.
	RepoScope string `yaml:"repo_scope" doc:"Default repository scope stamped on memory chunks this project produces when the task payload carries none, partitioning recall so multiple repositories do not cross-contaminate each other. Leave empty for a project that is not repository-bound, or set * to surface the corpus in every repository's recall; an explicit per-task scope always wins."`
	// Dependencies declares the project's package dependencies, which the
	// daemon materialises into a content-addressed cache OUTSIDE the
	// agent container and mounts read-only (LLD
	// 2026-09-19-project-dependency-provisioning-design.md).
	//
	// It exists because the image's "the coder pip-installs them per
	// task" assumption is true of exactly ONE role. A reviewer is handed
	// a diff and asked to judge it: it never runs an install step, so it
	// cannot run the suite it is reviewing and cannot tell "the tests
	// pass" from "the tests did not run". The same gap at the deployment
	// level is what makes an air-gapped dev swarm impossible.
	//
	// Empty is the common case and costs nothing: a project with no
	// manifest gets NO mount and NO env injection at all — not an empty
	// variable, not a path that does not exist.
	Dependencies []projectdeps.Entry `yaml:"dependencies" since:"2026.9.6"`
	// RateLimit caps task-creation frequency for the project.
	RateLimit ProjectRateLimit `yaml:"rate_limit"`
	// TradingRateLimit caps how fast this project may place orders
	// via the broker→daemon trading audit channel
	// (POST /api/v1/internal/trading-orders). Independent of
	// RateLimit (task creation) and enforced with its own sliding
	// window. Zero values disable that dimension (unlimited). A
	// PRE-LIVE blocker before onboarding a 2nd trading project.
	TradingRateLimit ProjectTradingRateLimit `yaml:"trading_rate_limit"`
	// Webhooks configures signed external event ingestion for this project.
	Webhooks ProjectWebhooks `yaml:"webhooks"`
	// GitHubApp configures the per-project GitHub App channel
	// (issues.labeled → task, @vornik mention → reply,
	// pull_request.opened → review task). Zero value disables the
	// channel for this project; the daemon still loads other
	// projects normally.
	GitHubApp ProjectGitHubApp `yaml:"github_app"`
	// GitHub configures GitHub App credentials used to mint short-lived
	// installation access tokens for agent outbound (git push / gh pr review /
	// gh pr create). Independent of the GitHubApp conversational channel: set
	// this to give a project's agents a least-privilege GH_TOKEN without
	// enabling the channel. Zero value = no token injected.
	GitHub ProjectGitHub `yaml:"github"`
	// Git controls the git-over-HTTPS workspace-access feature for this
	// project. When Enabled is true the daemon exposes the project's
	// workspace via HTTPS git (clone/push) at the path derived from
	// server.public_base_url. Default false = opt-out; operators must
	// explicitly enable per-project. See
	// https://docs.vornik.io
	Git ProjectGit `yaml:"git"`
	// Workspace controls what the executor does to the project's clone before
	// a task's worktree is branched off it. See ProjectWorkspace and
	// https://docs.vornik.io §9.6 (GitHub #400).
	Workspace ProjectWorkspace `yaml:"workspace,omitempty" since:"2026.10.7"`
	// Forge configures the provider-discriminated forge automation (issue →
	// change request, CR reviews) used by the forge.* system steps. Provider
	// selects github|gitlab|gitea. For GitHub the top-level `github:` block above
	// is honoured as a back-compat alias when this is unset, so existing configs
	// keep working. Zero value = forge automation disabled for this project.
	Forge ProjectForge `yaml:"forge"`
	// Email configures the per-project email ConversationChannel
	// (IMAP polling for inbound, SMTP for outbound). Zero value
	// disables the channel for this project; same one-project-wins
	// rule as GitHubApp in slice 1.
	Email ProjectEmail `yaml:"email"`
	// Web configures per-project supervised web write actions. Its
	// WriteAllowlist is the deny-by-default operator gate on which hosts
	// web_submit may write to (when the daemon web.writes toggle is "on").
	// See https://docs.vornik.io
	Web ProjectWeb `yaml:"web"`
	// Slack configures the per-project Slack ConversationChannel
	// (Events API webhook inbound, chat.postMessage outbound). Zero
	// value disables the channel for this project. Mirrors
	// ProjectEmail's per-project routing — every project with a
	// configured `slack` block gets its own channel instance pinned
	// to its workspace team_id.
	Slack ProjectSlack `yaml:"slack"`
	// Voice configures per-project STT / TTS providers for the
	// async voice-message MVP (Telegram voice + Slack audio clips).
	// Zero value disables voice handling — inbound audio is treated
	// as a non-voice attachment and outbound replies stay text.
	// See https://docs.vornik.io Has no effect
	// today: the daemon's own voice block is the one in force (#1472).
	Voice ProjectVoice `yaml:"voice"`
	// Memory configures durable chat memory-write for this project
	// (chat memory-write design §5.1). Its WriteChannels is the
	// deny-by-default opt-in: a channel name listed here may write
	// durable project memory via the chat `remember` tool. Empty (the
	// zero value) = no channel may write — the safe default. See
	// ProjectMemory and CanWriteMemory.
	Memory ProjectMemory `yaml:"memory"`
	// Firewall overrides daemon-level memory firewall settings
	// for this project. Phase D follow-on of the Policy-Aware
	// Memory Firewall (LLD: https://docs.vornik.io
	// memory-firewall-design.md § "Rollout Plan"). Zero value
	// = inherit daemon default (advisory). Per-project enforce
	// mode is the typical compliance path — strict mode on the
	// project storing personal data, advisory on the rest.
	Firewall ProjectFirewall `yaml:"firewall"`
	// TaintLineage overrides the daemon-default taint-lineage enforcement mode
	// for this project (taint-lineage-tracking-design.md §7). Zero value =
	// inherit the daemon default (advisory). Per-project enforce is the typical
	// opt-in: enforce on the project whose autonomous agents open forge PRs /
	// issue query_api writes, advisory on the rest. Never LLM-settable.
	TaintLineage ProjectTaintLineage `yaml:"taint_lineage"`
	// Verifiers is the Phase 2 hallucination-detection list:
	// declarative outcome checks that run after each agent step
	// finalises. A failing verifier fails the step so the
	// scheduler retries it. Empty list = no verifiers configured.
	// See internal/verifier for the schema and the supported
	// types (artifact_min_entries, no_status_429_in_audit, etc.).
	// Decoded as []map[string]any here to avoid importing the
	// verifier package into registry; the executor passes them
	// to verifier.Run after type-asserting at the call site.
	Verifiers []map[string]any `yaml:"verifiers" doc:"List of declarative outcome checks that run after each agent step finalises; an empty list configures none. A failing verifier fails the step so the scheduler retries it."`
	// Trading is the per-project broker policy block. Mirrors what
	// the broker MCP's safety envelope enforces, but lets the
	// operator set caps in the project YAML rather than as broker-
	// global env vars. The daemon attaches Trading.Caps to every
	// place_order call routed through the broker MCP via the
	// X-Project-Caps header; the broker reads that header to scope
	// caps per request, falling back to its env-var defaults when
	// the header is missing (back-compat for projects that haven't
	// migrated yet, and for tools/calls that the broker can route
	// without the daemon's mcp.Manager — e.g. direct curl probes).
	Trading ProjectTrading `yaml:"trading"`
	// Brief is the parsed PROJECT.md companion. Nil when no
	// PROJECT.md exists for this project; non-nil when the loader
	// found and parsed a matching `projects/<id>.md`. Not loaded
	// from YAML — populated by LoadProjects after the YAML pass.
	// See https://docs.vornik.io
	Brief *ProjectBrief `yaml:"-"`
	// Assistant is the per-project override for the prompt-
	// writing assistant (Phase 2 of the web-authoring UX work).
	// Lets operators pin a specific model for "AI Assist" calls
	// independently of the swarm's worker models. Empty fields
	// fall through to the swarm leadRole's model and then to
	// the daemon default.
	Assistant ProjectAssistant `yaml:"assistant"`
	// HallucinationJudge is the Phase 3 LLM-as-judge config. When
	// Enabled is true, every completed task gets evaluated by an
	// LLM judge after termination; the verdict is persisted in
	// task_judge_verdicts and surfaced on the task UI. Model is
	// the LLM model identifier (operators usually pick a smaller,
	// cheaper model than the worker roles). Prompt overrides the
	// default judge prompt — empty falls back to the package
	// default. Disabled by default so the layer is pure opt-in;
	// the rolllout flow is enable-on-one-project, watch verdicts
	// for a week, then enable everywhere.
	HallucinationJudge ProjectHallucinationJudge `yaml:"hallucinationJudge"`
	// Pedantic, when set true, disables the swarm-recovery flow for
	// every task under this project: on_fail routing falls straight
	// through to the configured terminal failure target instead of
	// surfacing a `decision` checkpoint with proposed alternatives.
	// Set this on trading / compliance / high-precision projects
	// where "fail loudly on any deviation" is the contract. Pointer
	// so an absent field reads as nil (recovery on, the default for
	// every other project); workflow- and task-level pedantic flags
	// can override per-execution. See
	// https://docs.vornik.io §6.
	Pedantic *bool `yaml:"pedantic,omitempty" doc:"When true, disables swarm recovery for every task under this project: on_fail routing goes straight to the configured terminal failure target instead of surfacing a decision checkpoint with proposed alternatives. Unset leaves recovery on, and workflow- and task-level flags can override this setting."`
	// ConfigAssistantEnabled is the configuration assistant's LEVEL-2
	// (per-subject) kill switch (2026-09-13 config-assistant design §8.2):
	// only an explicit `false` disables the assistant for this project;
	// absent or unparseable leaves it ENABLED, because a parse failure that
	// silently disabled the assistant would be indistinguishable from it
	// working (design test 16).
	ConfigAssistantEnabled *bool `yaml:"config_assistant_enabled,omitempty" doc:"Per-project kill switch for the configuration assistant. Only an explicit false disables it; absent or unparseable values leave it enabled."`
	// AcceptCallsFrom gates inter-project orchestration (Phase A
	// LLD: https://docs.vornik.io
	// design.md §4.4). When another project's `call_project`
	// step targets this project, the executor checks the
	// caller's project ID against this list:
	//
	//   - empty list (default) → closed; all cross-project
	//     calls are rejected. Operators opt in explicitly.
	//   - ["*"] → wildcard, accepts from any project in the
	//     tenant. Emits a load-time warning; discouraged.
	//   - ["projectA", "team-*"] → exact + glob matches. Glob
	//     uses path.Match semantics; "team-*" matches any
	//     caller project ID with that prefix.
	//
	// See AcceptsCallsFrom() for the matcher implementation.
	AcceptCallsFrom []string `yaml:"acceptCallsFrom,omitempty" doc:"Allowlist of caller project IDs that may invoke this project with a call_project step. Empty rejects all cross-project calls; [\"*\"] accepts any project in the tenant with a load-time warning, and entries may be exact IDs or path.Match-style globs such as \"team-*\"."`

	// CanCallProjects is the CALLER-side outbound allowlist — the
	// complement to AcceptCallsFrom. When this project's workflow runs a
	// `call_project` step, the executor checks the TARGET project ID
	// against this list:
	//
	//   - empty / unset (default) → ["*"] semantics: may call any
	//     project (back-compatible; the callee's AcceptCallsFrom is
	//     still the binding consent gate).
	//   - ["projectA", "team-*"] → exact + glob (path.Match) matches;
	//     any other target is refused with CROSS_PROJECT_REJECTED.
	//
	// Lets operators lock down a critical caller (e.g. a trading or
	// compliance project) so a hallucinating planner can't fan calls out
	// to arbitrary projects that happen to accept from a wildcard. See
	// CanCall() for the matcher.
	CanCallProjects []string `yaml:"canCallProjects,omitempty" doc:"Outbound allowlist of project IDs this project may target with a call_project step. Empty allows any target, subject to the callee's acceptCallsFrom gate; entries may be exact IDs or path.Match-style globs, and other targets are refused."`

	// AllowSpawn gates Phase B's spawn_project step. When this
	// project's workflow tries to spawn a new project from a
	// template, the executor checks the requested template
	// against AllowSpawn.Templates and the per-day count
	// against AllowSpawn.MaxSpawnsPerDay. Zero-value means the
	// project cannot spawn — same secure default as
	// AcceptCallsFrom.
	AllowSpawn ProjectAllowSpawn `yaml:"allowSpawn,omitempty"`

	// MaxCallDepth caps inter-project call chain depth
	// originating from this project. The depth counter starts
	// at 0 on a task created by the operator (or the autonomy
	// loop), increments by 1 on every call_project hop, and is
	// checked at the call site: a hop that would push the depth
	// above this cap is refused with DEPTH_EXCEEDED. Defends
	// against a hallucinating LLM in a planning role fanning out
	// N levels deep before the bottom of the chain times out.
	//
	// Zero / unset falls back to DefaultMaxCallDepth (8). Set to
	// 1 to forbid any further hop, or to a higher number for
	// legitimate long orchestrator → sub-orchestrator → leaf
	// chains.
	//
	// See "Later — Inter-project cycle detection + depth limit"
	// in https://docs.vornik.io.
	MaxCallDepth int `yaml:"maxCallDepth,omitempty" doc:"Caps inter-project call-chain depth originating from this project; the counter starts at 0 for an operator- or autonomy-created task and increases by one per call_project hop. A hop that would exceed the cap is refused with DEPTH_EXCEEDED; zero or unset uses the default of 8, and 1 forbids any further hop."`

	// Lifecycle drives the archive → scheduled-deletion flow.
	// When Status is "archived" the daemon stops dispatching
	// work for this project; once ScheduledDeleteAt elapses the
	// archived-project sweeper deletes the project YAML +
	// PROJECT.md, every project-scoped DB row, and every
	// artifact blob on disk. Zero value (omitted block) keeps
	// the project active — same default-on shape every existing
	// project file already has. See
	// https://docs.vornik.io
	Lifecycle ProjectLifecycle `yaml:"lifecycle,omitempty"`
	// BacklogDeposits caps how many BACKLOG.md-style items a
	// single task may deposit via the backlog-deposit endpoint
	// (autonomous-development-loop design). Zero-value struct
	// resolves to the package default via ResolveMaxPerTask.
	BacklogDeposits ProjectBacklogDeposits `yaml:"backlogDeposits" json:"backlogDeposits,omitempty"`

	// Narrator configures per-project Narrated Execution behaviour
	// (task 2.3, https://docs.vornik.io
	// §5.7/§9 Q3). Zero value keeps the package default: narration ON
	// (gated globally by the daemon's narrator.enabled), chat push OFF.
	Narrator ProjectNarrator `yaml:"narrator" json:"narrator,omitempty"`
}

// ProjectNarrator is the per-project Narrated Execution opt-in/opt-out
// block. Distinct from config.NarratorConfig (daemon-wide worker knobs:
// enabled/model/debounce/caps) — this struct holds the two choices the
// design reserves per PROJECT rather than per daemon: whether milestone
// lines get pushed to chat (opt-in, more intrusive than the UI story panel)
// and whether narration runs at all for this project (opt-out, §9 Q3 — some
// projects may want zero narration regardless of the daemon default).
type ProjectNarrator struct {
	// ChatPush opts this project's chat-originated tasks into pushing
	// milestone narration lines back to the task's originating chat
	// channel (design §5.7). Default false — chat push is strictly more
	// intrusive than the UI's default-open story panel, so it must be
	// chosen explicitly per project. Has no effect when NoNarration is
	// true (nothing to push) or when the task isn't chat-originated (the
	// chatorigin resolver returns ok=false; never an error).
	ChatPush bool `yaml:"chat_push" json:"chat_push,omitempty" doc:"Opts this project's chat-originated tasks into pushing milestone narration lines back to the originating chat channel. Default false; it has no effect when no_narration is true or when the task is not chat-originated."`

	// NoNarration suppresses the Narrated Execution worker entirely for
	// this project (design §9 Q3): no lines are persisted or published,
	// so the story view falls back to the existing technical view and
	// ChatPush is moot. Default false (narration on, matching the
	// daemon's narrator.enabled default). Independent of the daemon-wide
	// narrator.enabled flag — that gates the whole worker; this gates one
	// project within an enabled worker.
	NoNarration bool `yaml:"no_narration" json:"no_narration,omitempty" doc:"Suppresses the Narrated Execution worker for this project, so no narration lines are persisted or published, the story view falls back to the technical view, and chat_push is moot. Default false; it is independent of the daemon-wide narrator.enabled flag, which gates the whole worker."`
}

// ProjectBacklogDeposits caps autonomous backlog-deposit volume
// per task (autonomous-development-loop design, Task 5's deposit
// endpoint). Keeping this as its own struct — rather than a bare
// int on Project — leaves room for future per-deposit knobs
// (e.g. a dedup window) without another top-level Project field.
type ProjectBacklogDeposits struct {
	// MaxPerTask caps how many backlog lines a single task may
	// append in one deposit call. 0 (unset) resolves to the
	// package default of 10 via ResolveMaxPerTask — generous
	// enough for a real planning burst, tight enough that a
	// runaway loop can't flood BACKLOG.md in one shot.
	MaxPerTask int `yaml:"maxPerTask" json:"maxPerTask,omitempty" doc:"Caps how many backlog lines a single task may append in one deposit call. Zero resolves to the package default of 10."`
}

// ResolveMaxPerTask returns the effective per-task backlog-
// deposit cap: the configured value when positive, otherwise the
// package default of 10. Nil-safe so callers can invoke it on a
// zero-value ProjectBacklogDeposits without a prior nil check.
func (b *ProjectBacklogDeposits) ResolveMaxPerTask() int {
	const defaultMaxPerTask = 10
	if b == nil || b.MaxPerTask <= 0 {
		return defaultMaxPerTask
	}
	return b.MaxPerTask
}

// ProjectLifecycle holds the archival state for a project. An
// empty struct means "active"; only the archive flow populates
// these fields. Persisted directly in the project YAML so the
// file is the single source of truth (operators can grep
// configs/projects/*.yaml to inventory pending deletions, and
// version control captures the audit trail).
type ProjectLifecycle struct {
	// Status is one of "" / "active" (default) or "archived".
	// The sweeper / dispatch gates only check IsArchived(); any
	// other value is treated as active so a partial future
	// state ("deleting") doesn't accidentally re-activate a
	// project mid-removal.
	Status string `yaml:"status,omitempty" doc:"Lifecycle state: empty or active is the default, and archived marks the project archived. The sweeper and dispatch gates only test for archived, so any other value is treated as active."`

	// ArchivedAt records when the operator flipped the project
	// to archived. RFC3339 string in the file; parsed lazily.
	// Zero value when not archived.
	ArchivedAt string `yaml:"archivedAt,omitempty" doc:"Records when the operator archived the project, as an RFC3339 timestamp string parsed lazily. Zero value when the project is not archived."`

	// ScheduledDeleteAt is when the sweeper will hard-delete
	// every trace of the project. Set at archive time as
	// archivedAt + graceDuration. RFC3339 string. Zero value
	// when not archived. Sweeper compares against time.Now() —
	// rows past their scheduledDeleteAt get wiped on the next
	// tick.
	ScheduledDeleteAt string `yaml:"scheduledDeleteAt,omitempty" doc:"The time when the sweeper will hard-delete the project, set at archive time as archivedAt plus the grace period and stored as an RFC3339 string. Zero when not archived; a project past this time is wiped on the next sweeper tick."`

	// Reason is the operator-supplied free-text justification
	// for the archive. Optional; surfaces in the project-detail
	// banner so a teammate auditing the archived list sees
	// *why*.
	Reason string `yaml:"reason,omitempty" doc:"Optional free-text justification for the archive, shown in the project-detail banner so a reviewer can see why it was archived."`

	// ArchivedBy is the principal that triggered the archive
	// (API key label, operator email — whatever the admin
	// surface stashes in adminPrincipal). Optional. Empty when
	// archived via a path that doesn't capture identity (CLI
	// without admin gate).
	ArchivedBy string `yaml:"archivedBy,omitempty" doc:"Identifies the principal that triggered the archive, such as an API key label or operator email, when the admin surface captures it. Empty when the archive path does not capture identity, such as the CLI without an admin gate."`

	// RestrictedDeletionConfirmedBy is who confirmed that the deletion may
	// remove records under a restriction (Art 18, GitHub #1474). Only
	// delete-now writes it; without it such a deletion waits.
	RestrictedDeletionConfirmedBy string `yaml:"restrictedDeletionConfirmedBy,omitempty" doc:"Who confirmed, with delete-now, that the deletion may remove records under a restriction (GDPR Art 18). Written by delete-now, not by hand. Without it the deletion of a project with such records waits."`
}

// IsArchived reports whether the project has been flipped to
// the archived state. Treats any non-"archived" status as
// active so a typo / partial future enum doesn't accidentally
// keep work running on a project the operator believes is
// shutting down. Nil-receiver-safe (zero ProjectLifecycle is
// IsArchived=false).
func (p *Project) IsArchived() bool {
	if p == nil {
		return false
	}
	return p.Lifecycle.Status == "archived"
}

// ScheduledDeletion returns the parsed scheduledDeleteAt and
// true when set. Zero time + false means the project isn't
// archived (or the YAML doesn't carry a deletion deadline,
// which the archive handler is supposed to enforce — the
// sweeper treats a missing deadline as "do nothing yet").
func (p *Project) ScheduledDeletion() (time.Time, bool) {
	if p == nil || p.Lifecycle.ScheduledDeleteAt == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, p.Lifecycle.ScheduledDeleteAt)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// ArchivedAtTime returns the parsed archivedAt timestamp and
// true when set. Mirrors ScheduledDeletion's defensive parsing.
func (p *Project) ArchivedAtTime() (time.Time, bool) {
	if p == nil || p.Lifecycle.ArchivedAt == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, p.Lifecycle.ArchivedAt)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// DeletionDue reports whether the project is archived AND its
// scheduled-delete-at moment has elapsed relative to `now`.
// Sweeper-facing helper — calling at every tick so the sweeper
// stays declarative.
func (p *Project) DeletionDue(now time.Time) bool {
	if !p.IsArchived() {
		return false
	}
	t, ok := p.ScheduledDeletion()
	if !ok {
		return false
	}
	return !t.After(now)
}

// ProjectAllowSpawn is the spawn_project authorisation block.
// See LLD §7 ("Spawn authorization").
type ProjectAllowSpawn struct {
	// Templates is the per-template allowlist. A spawn_project
	// step whose `template:` doesn't match any entry here is
	// rejected with TEMPLATE_NOT_ALLOWED. ["*"] is the
	// permissive wildcard; ["sales-campaign", "partner-onboard"]
	// is the recommended shape (explicit list of approved
	// templates).
	Templates []string `yaml:"templates,omitempty" doc:"Allowlist of templates a spawn_project step may use; a template not listed is rejected with TEMPLATE_NOT_ALLOWED. [\"*\"] allows any template, while an explicit list of approved templates is the recommended shape."`
	// MaxSpawnsPerDay caps how many projects this project can
	// spawn in any rolling 24-hour window. Zero disables the
	// cap (no per-day limit). Default-suggested value is 5 —
	// stops a hallucinating LLM that loops through
	// spawn_project from materialising hundreds of empty
	// projects.
	MaxSpawnsPerDay int `yaml:"maxSpawnsPerDay,omitempty" doc:"Maximum number of projects this project can spawn in a rolling 24-hour window. Zero disables the per-day cap."`
}

// ProjectTrading is the per-project broker / safety-envelope
// configuration. Caps are surfaced to the broker MCP on every
// place_order call so the per-project YAML is the authoritative
// source of position / turnover / rate limits — not a broker-
// wide env var. Mode is informational on the daemon side
// (paper/live promotion is still gated at the broker process
// itself); KillSwitch when true short-circuits orders for this
// project at the broker.
type ProjectTrading struct {
	// Mode is "paper" or "live" — informational on the project
	// page; the broker enforces the live-promotion gate
	// independently via VORNIK_BROKER_LIVE_ENABLED.
	Mode string `yaml:"mode" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// KillSwitch, when true, makes the broker refuse any
	// place_order routed under this project's caps. Reset to
	// false to resume.
	KillSwitch bool `yaml:"killSwitch" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// Caps mirror the broker.Caps shape — operator-configured
	// limits the safety envelope checks before forwarding the
	// order to the underlying provider. Zero values mean
	// "unlimited" / "off" for that dimension, matching broker
	// semantics so the YAML and runtime agree.
	Caps TradingCaps `yaml:"caps"`
	// Watchlist is the symbols the daemon pre-warms quotes for
	// before the strategist runs. Pre-fix the strategist made
	// 16 sequential get_quote calls per tick — burning ~30% of
	// its tool-call budget on what's effectively a batch read.
	// Listing the symbols here lets the daemon fetch them once
	// in parallel and inject the result as a structured block
	// in the strategist's context, freeing iterations for TA
	// + news work.
	//
	// Empty list disables pre-warming — the strategist falls
	// back to per-symbol get_quote calls (back-compat).
	Watchlist []string `yaml:"watchlist" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// EntryPolicy limits new proposals/approvals without preventing exits.
	EntryPolicy trading.EntryPolicy `yaml:"entry_policy"`
	// AnalysisEvidence makes the strategist step prove, from its own tool
	// audit, that it examined every held, benchmark and entry-universe symbol
	// (2026-09-10). Dark by default.
	AnalysisEvidence trading.AnalysisEvidence `yaml:"analysis_evidence"`
	// Rules says who decides the tick's opens: the strategist model
	// ("shadow", the default: the rule engine only records what it would
	// have done) or the rule engine ("engine"). GitHub #717.
	Rules TradingRules `yaml:"rules"`

	// NotifyFillsChatID is the Telegram chat that receives a
	// per-fill notification when the broker reports a fill on
	// this project. Zero disables fill notifications. The bot's
	// debouncer collapses partial-fill bursts (multiple
	// `trading_fills` rows for the same order arriving within a
	// 2s window) into a single message so a 4-leg partial fill
	// doesn't spam the operator's chat.
	NotifyFillsChatID int64 `yaml:"notify_fills_chat_id" internal:"Part of the trading feature, which is withheld from the public documentation."`

	// Scorecard gates entries behind a minimum composite score.
	// Dark by default (Enabled false) — the strategist's existing
	// entry path is unaffected until an operator opts in per
	// project. Consumed by the Task 9 entry-floor verifier.
	Scorecard TradingScorecard `yaml:"scorecard"`

	// Regime gates entries/long-side exposure behind a market-
	// regime read (e.g. risk-on/risk-off breadth across
	// us/eu/apac). Dark by default (Enabled false). Consumed by
	// the Task 9 entry-floor verifier.
	Regime TradingRegime `yaml:"regime"`

	// HoldRefresh is the baseline strategy: hold a quarterly target list in
	// equal slots (GitHub #1160; trading strategy catalogue design §4).
	HoldRefresh trading.HoldRefresh `yaml:"hold_refresh"`

	// ProtectedSymbols lists tickers the strategist must never
	// submit a closing/reducing order for regardless of scorecard
	// or regime state — e.g. RSU-LOCKUP positions the operator
	// holds for reasons outside the strategy's model. Consumed by
	// the Task 9 entry-floor verifier.
	ProtectedSymbols []string `yaml:"protected_symbols" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// TradingScorecard configures the composite entry-score gate. When
// Enabled, the Task 9 entry-floor verifier rejects entries whose
// scorecard total falls below MinEntryTotal.
type TradingScorecard struct {
	Enabled       bool `yaml:"enabled" internal:"Part of the trading feature, which is withheld from the public documentation."`
	MinEntryTotal int  `yaml:"min_entry_total" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// TradingRegime configures the market-regime entry/exposure gate.
// When Enabled, the Task 9 entry-floor verifier consults the
// regime read before allowing new long entries (BlockLongInRiskOff)
// and applies StaleBehavior once the regime read is older than
// MaxStalenessDays. MinComponentCount sets, per region key (e.g.
// "us", "eu", "apac"), the minimum number of breadth components
// required for the regime read to be considered valid rather than
// degraded.
type TradingRegime struct {
	Enabled            bool `yaml:"enabled" internal:"Part of the trading feature, which is withheld from the public documentation."`
	BlockLongInRiskOff bool `yaml:"block_long_in_risk_off" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// BlockLongAtScore: with BlockLongInRiskOff, a long open is blocked
	// when the region is RISK_OFF with a score at or below this value.
	// Unset means -1 (every RISK_OFF read); -2 blocks only a strong
	// RISK_OFF. A pointer so an explicit 0 is refused, not defaulted
	// (GitHub #716). Read it through LongBlockScore.
	BlockLongAtScore *int `yaml:"block_long_at_score" since:"2026.11.4" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// MaxStalenessDays is parsed and defaulted (3, see LoadProjects)
	// but NOT YET plumbed through to the sidecar regime tool, which
	// computes `stale` at a hardcoded 3-day window. Setting a
	// non-default value here currently has no effect on staleness
	// detection.
	// TODO(go-live): wire to the sidecar before relying on non-default values.
	MaxStalenessDays int `yaml:"max_staleness_days" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// StaleBehavior governs what the verifier does once the regime
	// read exceeds MaxStalenessDays: "block_opens" (default),
	// "neutral", or "last_known".
	StaleBehavior     string         `yaml:"stale_behavior" internal:"Part of the trading feature, which is withheld from the public documentation."`
	MinComponentCount map[string]int `yaml:"min_component_count" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// TradingRules configures the rule engine (GitHub #598, #717).
type TradingRules struct {
	// Authority is "shadow" (or unset) or "engine".
	Authority string `yaml:"authority" since:"2026.11.4" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// RecoveryTrial also admits opens while SPY is below its SMA200 but back
	// above its SMA20, at half the planned risk (GitHub #1158). Paper only.
	RecoveryTrial bool `yaml:"recovery_trial" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// EngineDecides reports whether the rule engine decides the opens.
func (r TradingRules) EngineDecides() bool { return r.Authority == "engine" }

// LongBlockScore is the effective block_long_at_score: -1 when unset.
func (r TradingRegime) LongBlockScore() int {
	if r.BlockLongAtScore == nil {
		return -1
	}
	return *r.BlockLongAtScore
}

// TradingCaps is the per-project subset of broker.Caps that the
// operator owns from project YAML. Stop-loss policy
// (require_stop_loss, default_stop_loss_pct) lives broker-wide
// for now — strategy-specific stop policy can move here later
// if a project ever needs to diverge.
type TradingCaps struct {
	MaxPositionUSD            float64 `yaml:"max_position_usd" internal:"Part of the trading feature, which is withheld from the public documentation."`
	MaxDailyTurnoverUSD       float64 `yaml:"max_daily_turnover_usd" internal:"Part of the trading feature, which is withheld from the public documentation."`
	MaxOrdersPerHour          int     `yaml:"max_orders_per_hour" internal:"Part of the trading feature, which is withheld from the public documentation."`
	MaxOrdersPerMinute        int     `yaml:"max_orders_per_minute" internal:"Part of the trading feature, which is withheld from the public documentation."`
	DrawdownCircuitBreakerPct float64 `yaml:"drawdown_circuit_breaker_pct" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// DailyLossCircuitBreakerPct flips the broker kill switch when
	// today's equity drops by this percentage from the UTC-day-start
	// baseline. Plumbed per-project to the broker via X-Project-Caps
	// so the order-path breaker uses the project's threshold (audit
	// T4). Zero disables. 0–100.
	DailyLossCircuitBreakerPct float64 `yaml:"daily_loss_circuit_breaker_pct" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// ProjectAssistant is the per-project override block for the
// web-authoring prompt-writing assistant. Today it only holds
// a Model override; future fields (max-tokens cap, separate
// budget cap) land here too without re-shaping the schema.
type ProjectAssistant struct {
	// Model overrides the assistant's default model resolution.
	// Empty falls through to swarm leadRole.model then to the
	// daemon default. Lets operators run authoring on a stronger
	// model than their worker swarm uses (or a cheaper one).
	Model string `yaml:"model" doc:"Overrides the assistant's default model resolution. Empty falls through to the swarm lead role's model and then to the daemon default."`
}

// ProjectHallucinationJudge is the per-project config for the
// Phase 3 LLM-as-judge runner.
type ProjectHallucinationJudge struct {
	Enabled bool   `yaml:"enabled" doc:"Runs the LLM judge on this project's finished tasks; its verdicts appear on the task. Off by default."`
	Model   string `yaml:"model" doc:"Model the judge uses. Empty uses the daemon's default judge model."`
	Prompt  string `yaml:"prompt" doc:"Judge prompt. Empty uses the built-in prompt."`
}

// ProjectWebhooks configures signed webhook sources for a project.
type ProjectWebhooks struct {
	Sources []ProjectWebhookSource `yaml:"sources"`
}

// Webhook source verification modes (ProjectWebhookSource.Verify).
const (
	WebhookVerifyHMAC             = "hmac"
	WebhookVerifyStandardWebhooks = "standard_webhooks"
	WebhookVerifyGitLabToken      = "gitlab_token"
)

// StandardWebhookKey decodes a Standard Webhooks signing token (whsec_ plus
// a base64 key) into the HMAC key.
func StandardWebhookKey(secret string) ([]byte, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(secret), "whsec_")
	if !ok {
		return nil, false
	}
	key, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || len(key) == 0 {
		return nil, false
	}
	return key, true
}

// ValidStandardWebhookSecret reports whether secret is a signing token.
func ValidStandardWebhookSecret(secret string) bool {
	_, ok := StandardWebhookKey(secret)
	return ok
}

// ProjectWebhookSource maps one signed source to a task template.
type ProjectWebhookSource struct {
	Name      string `yaml:"name" doc:"Name of the source, unique within the project; deliveries are posted to /api/v1/webhooks/<project>/<name>."`
	Secret    string `yaml:"secret" doc:"HMAC secret the sender signs each delivery with (X-Vornik-Signature or X-Hub-Signature-256). Prefer secret_env, which keeps it out of the file. With neither, every delivery is rejected."`
	SecretEnv string `yaml:"secret_env" doc:"Name of the environment variable or stored credential holding the HMAC secret, used when secret is empty."`
	// Verify selects how a delivery proves it knows the secret (GitHub
	// #1133, forge-provider-design.md §10.1.3).
	Verify           string `yaml:"verify" since:"2026.12.5" doc:"How deliveries are verified: hmac (the default) checks an HMAC-SHA256 of the body in X-Vornik-Signature or X-Hub-Signature-256; standard_webhooks checks the webhook-signature header of the Standard Webhooks scheme, which GitLab sends when the hook has a signing token (the secret is that whsec_ token), and refuses a delivery more than 5 minutes old; gitlab_token compares the X-Gitlab-Token header with the secret, for a GitLab instance that cannot sign. A token proves the sender knows the secret but, unlike a signature, not that the body is unaltered."`
	EventIDPath      string `yaml:"event_id_path" doc:"Path in the event JSON to its unique id, used to drop repeated deliveries. When it resolves to nothing, the delivery header id is used, then a hash of the body."`
	TaskTypeTemplate string `yaml:"task_type_template" doc:"Task type of created tasks, with ${path} references filled from the event JSON (for example issue-${issue.number}). Empty gives \"webhook event\"."`
	WorkflowID       string `yaml:"workflow_id" doc:"Workflow for tasks the source creates. Empty uses the project's defaultWorkflowId."`
	Priority         int    `yaml:"priority" doc:"Priority of tasks the source creates. 0 uses the project's defaultPriority."`
	// ForwardPayload, when true, places the raw verified webhook body into the
	// created task's Context as {"prompt": <body>} so the agent can act on the
	// specific event (e.g. which PR/issue). Off by default — existing sources
	// keep creating context-less tasks identified only by task_type.
	ForwardPayload bool `yaml:"forward_payload" doc:"When true, places the raw verified webhook body into the created task's context as {\"prompt\": <body>} so the agent can act on the specific event. Off by default, leaving tasks context-less and identified only by task type."`
	// Filter, when set, gates task creation on the event JSON. Forms:
	//   ${path}            — match when the path resolves to a non-empty value
	//   ${path}=a,b,c      — match when the path's value is one of the listed values
	// A non-matching delivery is acknowledged 200 and recorded as a "filtered"
	// webhook_event with no task created. Empty = no filter (every verified
	// delivery creates a task, the prior behaviour).
	Filter string `yaml:"filter" doc:"Gates task creation on the event JSON: ${path} matches when the path resolves to a non-empty value, and ${path}=a,b,c matches when its value is one of the listed values. A non-matching delivery is acknowledged and recorded as filtered with no task created; empty applies no filter."`
	// AllowSecrets opts out of the secret-leak Block-mode scan for
	// this source. Used when the signed payload format legitimately
	// contains long high-entropy tokens (signed JWTs, encoded delivery
	// IDs) that the detector would flag. Off by default so unconfigured
	// sources benefit from the protection.
	AllowSecrets bool `yaml:"allow_secrets" doc:"Opts this source out of the secret-leak Block-mode scan, for signed payloads that legitimately contain long high-entropy tokens. Off by default, so unconfigured sources keep the protection."`
	// ChangeRequestWorkflowID routes deliveries the forge classifier flags as a
	// change request (an opened PR/MR) to a distinct workflow — e.g. a review
	// flow — while issues use WorkflowID. Empty = every delivery uses WorkflowID.
	// Provider-neutral: keys off the classified forge_job, not an event name.
	// ReplyWorkflowID answers a comment that mentions the bot but names no
	// command (GitHub #1134, forge-provider-design.md §10.3a).
	ReplyWorkflowID         string `yaml:"reply_workflow_id" since:"2026.12.5" doc:"Workflow that answers a comment mentioning the bot without a command; its last step posts the answer in the comment's thread. Only authors with Developer standing get an answer. GitLab only: on GitHub the App channel answers mentions and this key does nothing. Empty filters such mentions, as before."`
	ChangeRequestWorkflowID string `yaml:"change_request_workflow_id" doc:"Workflow that receives deliveries the forge classifier flags as a change request, such as an opened PR or MR, while issues use workflow_id. Empty sends every delivery to workflow_id."`

	// CIWorkflowID routes a completed CI run
	// (2026-09-08-forge-ci-outcomes-design.md §3.2). Without it a CI job falls
	// to WorkflowID — the ISSUE workflow — because a CI run is not a change
	// request, which is the same silent misrouting the App-channel path's
	// routeOf exists to prevent.
	CIWorkflowID string `yaml:"ci_workflow_id,omitempty" doc:"Workflow that receives a completed CI run. Without it, a CI job falls through to workflow_id, the issue workflow."`
	// RequireForgeEvent drops (filters) a verified delivery that the forge
	// classifier does NOT recognise as an actionable forge job — issues.closed,
	// pull_request.synchronize, an unlabeled issue, etc. — so they never create
	// a task with no forge_job. Use on a single GitHub webhook source that must
	// act only on labeled issues + opened change requests.
	RequireForgeEvent bool `yaml:"require_forge_event" doc:"Drops a verified delivery that the forge classifier does not recognise as an actionable forge job, so it never creates a task without a forge_job. Use on a source that must act only on labeled issues and opened change requests."`
	// Repos is the source's repository scope ("owner/repo"; compared
	// case-insensitively against the delivery's repository.full_name). Unset
	// = the project's forge repos (Project.ForgeRepos); ["*"] = every
	// repository. A delivery for a repository outside the scope is filtered
	// before classification (GitHub #407).
	// see LLD § https://docs.vornik.io "Generic webhook sources: repository scope (2026-10-16, GitHub #407)"
	Repos []string `yaml:"repos,omitempty" doc:"Repository scope as owner/repo entries (or a GitLab group/subgroup/project path), compared case-insensitively with the delivery's repository.full_name, or for GitLab its project.path_with_namespace. Unset uses the project's forge repositories; [\"*\"] allows every repository, and deliveries outside the scope are filtered before classification."`
}

// ProjectGitHubApp configures the per-project GitHub App
// conversation channel (slice 4D of the ConversationChannel
// rollout). See https://docs.vornik.io
//
// Enabled (the channel loads the project) when WebhookSecretEnv is set
// and RepoAllowlist is non-empty: the inbound pair. The outbound triple
// (AppID, PrivateKeyPath, InstallationID) is optional and all-or-nothing
// (validated below); without it the channel receives, and Send returns
// github.ErrOutboundNotConfigured.
type ProjectGitHubApp struct {
	// UseRegistration routes this project's repository through the
	// instance's App and its signed binding (GitHub #800): no webhook
	// secret, App fields or repo_allowlist of its own.
	UseRegistration bool `yaml:"use_registration,omitempty" since:"2026.11.7" doc:"Routes this project's repository through the instance's registered app and its signed binding, so the project needs no webhook secret, app fields, or repo_allowlist of its own."`
	// AppID is the GitHub App's numeric identifier. Required for
	// outbound replies; can be 0 if only inbound is needed.
	AppID int64 `yaml:"app_id" doc:"Numeric identifier of the GitHub App. Required for outbound replies; can be 0 when only inbound handling is needed."`

	// PrivateKeyPath is the filesystem path to the PEM-encoded
	// private key downloaded from the GitHub App settings page.
	// Required for outbound replies; empty disables outbound.
	PrivateKeyPath string `yaml:"private_key_path" doc:"Filesystem path to the PEM-encoded private key downloaded from the GitHub App settings page. Required for outbound replies; empty disables outbound."`

	// InstallationID is the GitHub App installation ID for the
	// target org / user account. Required for outbound replies.
	InstallationID int64 `yaml:"installation_id" doc:"GitHub App installation id for the target organization or user account. Required for outbound replies."`

	// APIBaseURL overrides the GitHub REST endpoint. Empty
	// defaults to `https://api.github.com`. Set to
	// `https://github.example.com/api/v3` for GitHub Enterprise
	// installations.
	APIBaseURL string `yaml:"api_base_url" doc:"Overrides the GitHub REST API endpoint, for example for GitHub Enterprise. Empty defaults to https://api.github.com."`

	// AutoReviewOnPush controls whether a new commit pushed to a PR
	// branch (pull_request.synchronize) triggers a fresh review.
	//
	// A *bool because the zero value must NOT mean off: unset resolves to
	// true, which is the behaviour docs/public/features/forge.md documents.
	// Set false for the pre-2026.9 quiet behaviour; per-PR there is also the
	// pause command.
	AutoReviewOnPush *bool `yaml:"auto_review_on_push" doc:"Controls whether a new commit pushed to a pull-request branch triggers a fresh review. Unset resolves to true; set false for the older quiet behaviour, with the per-PR pause command also available."`

	// ReviewDraftPRs opts INTO auto-reviewing draft pull requests. Default
	// false: a draft is work in progress and ready_for_review is the
	// transition that starts review.
	ReviewDraftPRs bool `yaml:"review_draft_prs" doc:"Opts into automatically reviewing draft pull requests. False by default, leaving drafts unreviewed until the ready-for-review transition."`

	// WebhookSecretEnv names an environment variable holding the
	// HMAC secret GitHub uses to sign every delivery. Required for
	// the inbound webhook handler (the channel rejects every
	// delivery when not configured). The env-var indirection
	// mirrors ProjectWebhookSource.SecretEnv so operators never
	// embed secrets in YAML.
	WebhookSecretEnv string `yaml:"webhook_secret_env" doc:"Names the environment variable holding the HMAC secret used to sign every inbound webhook delivery. Required by the inbound webhook handler, which rejects every delivery when it is unset; the indirection keeps the secret out of YAML."`

	// RepoAllowlist is the set of `owner/repo` full names this
	// channel accepts events from. Required (defensive default:
	// deny-all so a misconfigured channel rejects every
	// delivery).
	RepoAllowlist []string `yaml:"repo_allowlist" doc:"Set of owner/repo full names this channel accepts events from. Required; the defensive default denies every delivery when it is missing."`

	// TaskLabels are the issue labels that, when applied, fire
	// the task-creation path. Empty disables that path.
	TaskLabels []string `yaml:"task_labels" doc:"Issue labels that fire the task-creation path when applied. Empty disables that path."`

	// PRReviewLabels are the labels that gate the `pull_request.opened`
	// review-task path. Empty means every opened PR triggers a
	// review task. Non-empty means at least one listed label must
	// be present.
	PRReviewLabels []string `yaml:"pr_review_labels" doc:"Labels that gate the pull-request-opened review-task path. Empty means every opened pull request triggers a review task; non-empty requires at least one listed label."`

	// SenderAllowlist lists GitHub logins allowed to trigger the
	// @vornik reply path. Empty allows every login (dev mode).
	SenderAllowlist []string `yaml:"sender_allowlist" doc:"GitHub logins allowed to trigger the @-mention reply path. Empty allows EVERY login, on any installation: fill it in when others can comment on the repository."`

	// ReplyWorkflowID names the workflow GitHub-App-driven tasks run
	// under. Empty falls back to the project's DefaultWorkflowID. Lets
	// an operator route GitHub interactions (label tasks, PR reviews,
	// @vornik replies) through a workflow distinct from the project's
	// default without changing the project-wide default.
	// See https://docs.vornik.io (Config Surface).
	ReplyWorkflowID string `yaml:"reply_workflow_id,omitempty" doc:"Workflow that GitHub-App-driven tasks run under, allowing GitHub interactions to use a workflow distinct from the project default. Empty falls back to the project's default workflow id."`

	// PRReviewWorkflowID names the workflow that `pull_request.opened`
	// tasks run under, distinct from the issue-task router so a PR review
	// (fetch diff → review → post) and an issue→change-request flow can be
	// separate workflows. Empty falls back to EffectiveReplyWorkflowID.
	PRReviewWorkflowID string `yaml:"pr_review_workflow_id,omitempty" doc:"Workflow that pull-request-opened tasks run under, separate from the issue-task router. Empty falls back to the effective reply workflow."`

	// CIWorkflowID names the workflow a completed CI run runs under
	// (2026-09-08-forge-ci-outcomes-design.md). Empty falls back to the PR
	// review workflow — a CI outcome is about code, so the reply workflow is
	// the wrong default even when nothing is configured.
	CIWorkflowID string `yaml:"ci_workflow_id,omitempty" doc:"Workflow that a completed CI run runs under. Empty falls back to the pull-request review workflow, since a CI outcome is about code."`
}

// EffectiveReplyWorkflowID returns the workflow GitHub-App-driven
// tasks should run under: the configured ReplyWorkflowID when set,
// otherwise the project's DefaultWorkflowID passed in by the caller.
func (g ProjectGitHubApp) EffectiveReplyWorkflowID(projectDefault string) string {
	if id := strings.TrimSpace(g.ReplyWorkflowID); id != "" {
		return id
	}
	return projectDefault
}

// EffectivePRReviewWorkflowID returns the workflow an opened-PR review task runs
// under: the configured PRReviewWorkflowID when set, otherwise the reply/router
// workflow (so a deployment that doesn't separate them keeps working).
func (g ProjectGitHubApp) EffectivePRReviewWorkflowID(projectDefault string) string {
	if id := strings.TrimSpace(g.PRReviewWorkflowID); id != "" {
		return id
	}
	return g.EffectiveReplyWorkflowID(projectDefault)
}

// EffectiveCIWorkflowID resolves the workflow a completed CI run runs.
//
// The fallback is the CALLER's, not the reply workflow: a CI outcome is about
// code, and the caller passes the review workflow so an unconfigured
// deployment answers CI with a review rather than with chat
// (2026-09-08-forge-ci-outcomes-design.md §3.2).
func (g ProjectGitHubApp) EffectiveCIWorkflowID(fallback string) string {
	if id := strings.TrimSpace(g.CIWorkflowID); id != "" {
		return id
	}
	return fallback
}

// ProjectGitHub holds GitHub App credentials for minting short-lived
// installation access tokens for agent outbound. All three of AppID,
// InstallationID, and PrivateKeyPath are required together (Enabled());
// validation enforces the all-or-nothing rule.
type ProjectGitHub struct {
	// UseRegistration takes the App from the instance's registration and
	// the installation id from the App's signed binding (GitHub #800); the
	// block then names no App fields itself. Resolve through
	// Project.EffectiveGitHub.
	UseRegistration bool   `yaml:"use_registration,omitempty" since:"2026.11.7" doc:"Takes the App from the instance's GitHub App registration and the installation id from its signed binding; the block then names no App fields itself."`
	AppID           int64  `yaml:"app_id" doc:"Numeric id of the GitHub App that mints short-lived installation tokens. Tokens are minted only when app_id, installation_id and private_key_path are all set."`
	InstallationID  int64  `yaml:"installation_id" doc:"Installation id of the GitHub App for the target organisation or account."`
	PrivateKeyPath  string `yaml:"private_key_path" doc:"Path of the GitHub App's PEM private key."`
	// APIBaseURL overrides the GitHub REST base (GitHub Enterprise). Empty →
	// https://api.github.com.
	APIBaseURL string `yaml:"api_base_url" doc:"GitHub REST API base URL, for GitHub Enterprise. Empty means https://api.github.com."`
	// Repo is the primary owner/repo for outbound work not tied to an
	// inbound event — e.g. backlog-autonomy draft PRs, where no webhook
	// names the target repo. Lives on this block (not github_app) because
	// event-less outbound needs exactly what this block provides: a
	// mintable installation token; the autonomy backlog tick gates its
	// forge-job stamp on Enabled() + ResolveOutboundRepo(). Empty disables
	// event-less outbound (inbound-driven flows are unaffected — their
	// repo comes from the event).
	Repo string `yaml:"repo" doc:"Primary owner/repo for outbound work not tied to an inbound event, such as backlog-autonomy draft pull requests. Empty disables event-less outbound work; inbound flows still take their repository from the event."`
}

// ResolveOutboundRepo returns the owner/repo to target for outbound forge
// work that has no inbound event to name a repo (backlog-autonomy change
// requests): the explicit Repo when set, else "" — an unset repo is never
// guessed, so the caller skips event-less outbound.
func (g ProjectGitHub) ResolveOutboundRepo() string {
	return strings.TrimSpace(g.Repo)
}

// Enabled reports whether the project has complete GitHub App credentials for
// token minting.
func (g ProjectGitHub) Enabled() bool {
	return g.AppID != 0 && g.InstallationID != 0 && strings.TrimSpace(g.PrivateKeyPath) != ""
}

// ResolvedAPIBaseURL returns the configured GitHub REST base or the public
// default.
func (g ProjectGitHub) ResolvedAPIBaseURL() string {
	if s := strings.TrimSpace(g.APIBaseURL); s != "" {
		return s
	}
	return "https://api.github.com"
}

// toForge maps the registry's GitHub creds onto the provider-neutral forge
// config block.
func (g ProjectGitHub) toForge() forge.GitHubConfig {
	c := forge.GitHubConfig{
		AppID:          g.AppID,
		InstallationID: g.InstallationID,
		PrivateKeyPath: g.PrivateKeyPath,
		APIBaseURL:     g.APIBaseURL,
		AppBacked:      g.UseRegistration,
	}
	if r := strings.TrimSpace(g.Repo); r != "" {
		c.Repositories = []string{r} // #820: the block's repo, or the binding's
	}
	return c
}

// ProjectForge is the provider-discriminated forge configuration. Provider picks
// the implementation; the matching credential block is populated. New providers
// add a field here (and an impl package) with no change to callers.
type ProjectForge struct {
	Provider string        `yaml:"provider" doc:"Forge provider to use for this project: github or gitlab. Any other value is refused."`
	GitHub   ProjectGitHub `yaml:"github"`
	GitLab   ProjectGitLab `yaml:"gitlab" since:"2026.12.5"`

	// MentionHandle is the bot handle comment commands are addressed to,
	// WITHOUT the leading @ ("vornik-companion"). Empty falls back to
	// forgereview.DefaultHandle, which is this App's own slug.
	//
	// docs/public/features/forge.md and the 2026.9.1 release notes both told
	// operators to set `mention_handle`, and forge.Config has carried the field
	// since bd862ee6 — but no YAML key resolved to it, so the setting did not
	// exist and every deployment ran on the default. Found by the 2026-09-03
	// audit alongside the same handle being hardcoded on the App channel.
	MentionHandle string `yaml:"mention_handle" doc:"Bot handle that comment commands are addressed to, without the leading @. Empty falls back to the forge review default handle, which is the App's own slug."`

	// AutoReviewOnPush and ReviewDraftPRs are the two review-trigger knobs,
	// held HERE rather than under `github_app:` because they are decisions
	// about reviewing, not about one ingress.
	//
	// They lived on ProjectGitHubApp until 2026-09-13 and so reached only the
	// GitHub App channel. The generic `webhooks.sources` relay — the ingress
	// this deployment actually receives deliveries through — had neither, and
	// an operator who wanted "review on open, never on push" there had only
	// the per-PR `pause` command or a source event filter that also drops the
	// deliveries carrying comment commands. Same shape as MentionHandle above:
	// one setting, both ingresses, resolved in one place (Project.ForgeReview).
	//
	// Both are *bool because the zero value must not mean "off" for the first
	// and must be distinguishable from "unset" for the second — unset falls
	// back to the `github_app:` spelling, so every deployed config keeps
	// working, and only then to the default.
	AutoReviewOnPush *bool `yaml:"auto_review_on_push" doc:"Controls whether a new commit pushed to a pull-request branch triggers a fresh review. Unset falls back to the github_app spelling, then to the default of true; false keeps later pushes quiet, while the per-PR pause command remains available."`
	ReviewDraftPRs   *bool `yaml:"review_draft_prs" doc:"Whether draft pull requests are reviewed automatically. Unset falls back to github_app.review_draft_prs, then to false."`

	// CI configures reading completed CI runs
	// (2026-09-08-forge-ci-outcomes-design.md §8).
	CI     ProjectForgeCI     `yaml:"ci"`
	Issues ProjectForgeIssues `yaml:"issues" since:"2026.10.6"`
	// Canary sets the floors of the App review's planted canary (GitHub #873;
	// github-app-channel design, "The review measures itself"). Unset floors
	// measure only: the canary reports and never fails.
	Canary ProjectForgeCanary `yaml:"canary" since:"2026.11.8"`
}

// ProjectGitLab is the forge.gitlab block (GitHub #1133,
// forge-provider-design.md §10.2).
type ProjectGitLab struct {
	BaseURL      string   `yaml:"base_url" since:"2026.12.5" doc:"GitLab instance URL. Empty uses https://gitlab.com; set it for a self-managed instance. Use https: over http the access token travels unencrypted, and the daemon logs a warning at start."`
	TokenEnv     string   `yaml:"token_env" since:"2026.12.5" doc:"Name of the variable in the daemon's secrets that holds a project or group access token with the api and write_repository scopes. Empty uses GITLAB_TOKEN."`
	AllowedCIDRs []string `yaml:"allowed_cidrs" since:"2026.12.5" doc:"Private address ranges the GitLab client may reach, for a self-managed instance on a private network. Every other private, loopback and link-local address stays refused."`
	LabelsOnOpen bool     `yaml:"labels_on_open" since:"2027.1.0" doc:"Lets an issue that is opened with a label already on it start the issue workflow, when its author has the Developer role or higher. Off by default: only a label that is added to an existing issue starts one."`
}

// Defaults for the forge.gitlab block.
const (
	defaultGitLabBaseURL  = "https://gitlab.com"
	defaultGitLabTokenEnv = "GITLAB_TOKEN"
)

// toForge resolves the block's defaults.
func (g ProjectGitLab) toForge() forge.GitLabConfig {
	c := forge.GitLabConfig{
		BaseURL:      strings.TrimRight(strings.TrimSpace(g.BaseURL), "/"),
		TokenEnv:     strings.TrimSpace(g.TokenEnv),
		AllowedCIDRs: append([]string(nil), g.AllowedCIDRs...),
		LabelsOnOpen: g.LabelsOnOpen,
	}
	if c.BaseURL == "" {
		c.BaseURL = defaultGitLabBaseURL
	}
	if c.TokenEnv == "" {
		c.TokenEnv = defaultGitLabTokenEnv
	}
	return c
}

// validate returns the field and message of the block's first error.
func (g ProjectGitLab) validate() (field, msg string) {
	if b := strings.TrimSpace(g.BaseURL); b != "" {
		u, err := url.Parse(b)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return "forge.gitlab.base_url", "must be an http(s) URL with a host and no user info, e.g. https://gitlab.example.org"
		}
	}
	if e := strings.TrimSpace(g.TokenEnv); e != "" && !envNameRE.MatchString(e) {
		return "forge.gitlab.token_env", "must be a variable name (letters, digits and _)"
	}
	// The same rule as companion_push.allowed_cidrs: only private ranges
	// may be opened, never loopback, link-local or public ones.
	if _, err := companionpush.ParseAllowedCIDRs(g.AllowedCIDRs); err != nil {
		return "forge.gitlab.allowed_cidrs", err.Error()
	}
	return "", ""
}

// envNameRE is a portable environment variable name.
var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ProjectForgeCI configures CI-outcome ingestion.
//
// Enabled defaults FALSE and that is load-bearing: the feature needs a NEW
// GitHub App permission (actions:read) which every repository owner must
// re-accept, so a daemon that upgrades must behave exactly as before until
// somebody asks for it.
type ProjectForgeCI struct {
	Enabled bool `yaml:"enabled" doc:"Turns on CI run ingestion for the project. Off by default, because it needs a GitHub App permission each repository owner must accept."`

	// ArtifactName opts INTO content. Empty records conclusions only, which is
	// the whole trigger decision and needs no pipeline change. Naming an
	// artifact is the pipeline author's deliberate act — the consent signal
	// reading raw job logs would lack.
	ArtifactName string `yaml:"artifact_name" doc:"Name of a CI artifact to download from completed runs. Empty records conclusions only; naming an artifact opts into reading its content."`

	// MaxArtifactBytes refuses a download above this size, BEFORE reading it.
	MaxArtifactBytes int64 `yaml:"max_artifact_bytes" doc:"Maximum CI artifact size in bytes accepted for download; larger artifacts are refused before reading."`
	// MaxExcerptBytes is the most that is stored; anything longer is truncated
	// with the fact recorded rather than silently.
	MaxExcerptBytes int `yaml:"max_excerpt_bytes" doc:"Maximum number of bytes of CI artifact content stored; longer content is truncated and the truncation is recorded."`

	// ReviewOnFailure lets a failed run trigger a review, coalesced through the
	// same coordinator a push burst uses.
	ReviewOnFailure bool `yaml:"review_on_failure" doc:"Lets a failed CI run trigger a review, coalesced through the same coordinator as a push burst."`

	// SuccessWorkflowID fires on a GREEN run, once per run. Empty is off. Not
	// coalesced: a deposit is about that run's output, and collapsing several
	// would lose the thing being deposited.
	//
	// A workflow that needs a pull request (its steps include forge.fetch_diff,
	// forge.post_review or forge.open_change_request) runs only for runs that
	// have one; a green push to the default branch is recorded and starts
	// nothing (CI-outcomes design §18). So naming the review workflow here is
	// legitimate: it reviews green pull requests and leaves merged main alone.
	SuccessWorkflowID string `yaml:"success_workflow_id" doc:"Workflow to start once per successful CI run. Empty disables the success trigger; a workflow requiring a pull request runs only for runs that have one, while a green run without one is recorded and starts nothing."`

	// CommentOnFailure posts a factual status comment when a failure lands on a
	// head whose review is already posted, where a review would only be refused
	// (design §13).
	//
	// A *bool because the zero value must not mean off: DEFAULTS TRUE, unlike
	// every sibling here. The asymmetry tracks the failure mode rather than the
	// feature set — the others do something unwanted when enabled, while this
	// one loses a signal silently when disabled, which is the bug it fixes.
	CommentOnFailure *bool `yaml:"comment_on_failure" doc:"Posts a factual status comment when a failure lands on a commit whose review is already posted and a new review would be refused. Defaults to true; false loses that signal."`

	// BlockApprovalOnFailure withholds an APPROVE while a recorded run for the
	// reviewed head has FAILED: the review posts as a non-gating comment naming
	// the failing workflow instead (design §16).
	//
	// A *bool because the zero value must not mean off — DEFAULTS TRUE, like
	// CommentOnFailure and for the same asymmetry. Off, a false approval
	// reaches the pull request and can satisfy branch protection; three were
	// posted on one PR in one afternoon, each looking like a considered
	// verdict, and the third came after the reviewer's prompt was given an
	// explicit rule against it. On, an approval is withheld on a repo whose CI
	// is red for unrelated reasons — visible, self-explaining, and recoverable
	// by a human. A nuisance against a wrong answer in the uniform of a right
	// one.
	BlockApprovalOnFailure *bool `yaml:"block_approval_on_failure" doc:"Withholds an APPROVE while a recorded run for the reviewed commit has failed, posting a non-gating comment naming the failing workflow instead. Defaults to true; false lets an approval reach the pull request despite failing CI."`

	// WorkflowPaths limits ingestion to these workflow FILES. Matched on path
	// rather than display name: a name is text an author can change without
	// noticing anything depends on it. Empty records every workflow.
	WorkflowPaths []string `yaml:"workflow_paths" doc:"Workflow file paths whose CI runs are ingested, matched by path rather than display name. Empty records every workflow."`

	// TriggerWorkflowPaths limits which INGESTED runs may trigger, separately
	// from which are recorded. Empty = every ingested run may trigger, which is
	// the behaviour before this key existed.
	//
	// WHY TWO KEYS. One filter cannot answer both questions, and a real pull
	// request needs different answers. A repo running five workflows per PR
	// either records all five — and then a green push fires the success trigger
	// five times, because §5 makes that trigger per-run by design — or records
	// one, and then forge.fetch_ci renders ONE workflow's outcome and the review
	// can report "CI passed" while another workflow is red. The second is worse
	// than having no CI integration.
	//
	// Narrowing only: a run excluded from ingestion cannot be made to trigger by
	// naming it here, and Validate rejects that combination rather than letting
	// a trigger silently never fire.
	//
	// Design: 2026-09-08-forge-ci-outcomes-design.md §14.
	TriggerWorkflowPaths []string `yaml:"trigger_workflow_paths" doc:"Workflow file paths whose ingested runs may trigger actions, narrowing the runs selected by workflow_paths. Empty lets every ingested run trigger; a path excluded from ingestion cannot be made to trigger here."`
}

// ProjectForgeCanary holds the planted canary's floors (GitHub #873). A nil
// field is unset: with both unset the canary measures and never fails.
type ProjectForgeCanary struct {
	// FloorDetections fails a canary run that detects fewer plants.
	FloorDetections *int `yaml:"floor_detections" since:"2026.11.8" doc:"Minimum number of planted findings a canary run must detect; a run detecting fewer fails."`
	// CeilingDecoys fails a canary run that flags more decoys.
	CeilingDecoys *int `yaml:"ceiling_decoys" since:"2026.11.8" doc:"Maximum number of decoy findings a canary run may flag before it fails."`
}

// CIDefaults fills the zero values a partially-specified ci block leaves.
//
// Called after load so an operator who writes `ci: {enabled: true}` gets the
// documented ceilings rather than zero ones — and a zero MaxArtifactBytes would
// mean "no limit" at the provider, which is the opposite of what an unset
// ceiling should mean.
func (c *ProjectForgeCI) CIDefaults() {
	if c.MaxArtifactBytes <= 0 {
		c.MaxArtifactBytes = 1 << 20 // 1 MiB
	}
	if c.MaxExcerptBytes <= 0 {
		c.MaxExcerptBytes = 64 << 10 // 64 KiB
	}
}

// CommentsOnFailure resolves the tri-state: unset means TRUE (design §13.7).
func (c ProjectForgeCI) CommentsOnFailure() bool {
	return c.CommentOnFailure == nil || *c.CommentOnFailure
}

// BlocksApprovalOnFailure resolves the tri-state: unset means TRUE (design §16.4).
//
// Same shape as CommentsOnFailure, deliberately: these are the two switches in
// this block that default true, and both do so because their OFF state loses
// something silently rather than doing something unwanted.
func (c ProjectForgeCI) BlocksApprovalOnFailure() bool {
	return c.BlockApprovalOnFailure == nil || *c.BlockApprovalOnFailure
}

// ProjectGit controls the git-over-HTTPS workspace-access feature.
// Default (zero value) is off — operators must set enabled: true to expose
// the project workspace via HTTPS git. The clone URL is derived at runtime:
// <server.public_base_url>/api/v1/git/<projectID>.git; it is never stored here.
type ProjectGit struct {
	// Enabled opts this project into git-over-HTTPS access. When false (the
	// default) the daemon returns 404 for all git routes on this project.
	Enabled bool `yaml:"enabled" doc:"Opts this project into git-over-HTTPS access. False by default, in which case the daemon returns 404 for all git routes on the project."`
}

// ProjectWorkspace is the per-project pre-work refresh opt-in (executor design
// 06-executor.md §9.6, GitHub #400). Off by default: only forge tasks reset the
// clone to origin. With RefreshBeforeWork, a SCHEDULED (task-kind reminder,
// broker schedule) or AUTONOMOUS task that is not a forge task gets the forge
// path's own reset (fetch, back up local-only commits, reset --hard
// origin/<branch>) before its worktree is branched.
type ProjectWorkspace struct {
	// RefreshBeforeWork opts the project in. The clone then becomes origin's,
	// as on a forge project: a commit that reached only the workspace is moved
	// off HEAD (kept in a refs/vornik/discarded ref) at the next scheduled task.
	RefreshBeforeWork bool `yaml:"refresh_before_work" since:"2026.10.7" doc:"Opts the project into refreshing its clone before scheduled work. The clone then becomes origin's: a commit that reached only the workspace is moved off HEAD and kept in a refs/vornik/discarded ref at the next scheduled task."`
	// RefreshBranch names the branch to reset to. Empty uses the clone's
	// current branch; a detached HEAD is then skipped, never guessed.
	RefreshBranch string `yaml:"refresh_branch,omitempty" since:"2026.10.7" doc:"Branch to reset to during the workspace refresh. Empty uses the clone's current branch; a detached HEAD is then skipped rather than guessed."`
}

// validate applies §9.6's three rules. autonomyMode is the project's
// normalized autonomy mode.
func (w ProjectWorkspace) validate(filename, autonomyMode string) error {
	if w.RefreshBranch != "" {
		if !w.RefreshBeforeWork {
			return ProjectValidationError{File: filename, Field: "workspace.refresh_branch",
				Message: "is set but workspace.refresh_before_work is not true, so it would do nothing"}
		}
		if reason := plainBranchNameProblem(w.RefreshBranch); reason != "" {
			return ProjectValidationError{File: filename, Field: "workspace.refresh_branch",
				Message: fmt.Sprintf("%q is not a plain branch name: %s", w.RefreshBranch, reason)}
		}
	}
	if w.RefreshBeforeWork && autonomyMode == AutonomyModeBacklog {
		return ProjectValidationError{File: filename, Field: "workspace.refresh_before_work",
			Message: "cannot be combined with autonomy.mode: backlog, whose tick already refreshes the workspace and keeps its consumption marks across that refresh; a second reset at task start could drop them and re-run an item"}
	}
	return nil
}

// plainBranchNameProblem returns why name is not a plain branch name, or ""
// when it is. Stricter than git check-ref-format where it matters here: the
// name is an argument to `git fetch origin <name>`, so a leading "-" (read as
// an option) is refused first. The rest mirrors check-ref-format: no
// whitespace or control characters, no leading or trailing "/", no trailing
// ".lock" or ".", no "..", "//" or "@{", and none of ~ ^ : ? * [ \.
func plainBranchNameProblem(name string) string {
	switch {
	case strings.HasPrefix(name, "-"):
		return `it starts with "-", which git would read as an option`
	case strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/"):
		return `it starts or ends with "/"`
	case strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, "."):
		return `it ends with ".lock" or "."`
	case strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{"):
		return `it contains "..", "//" or "@{"`
	case name == "@":
		return `"@" is not a branch`
	}
	for _, r := range name {
		if r <= ' ' || r == 0x7f {
			return "it contains whitespace or a control character"
		}
		if strings.ContainsRune(`~^:?*[\`, r) {
			return `it contains one of ~ ^ : ? * [ \`
		}
	}
	return ""
}

// ResolveForge returns the effective provider-neutral forge.Config for the
// project and whether forge automation is enabled. Resolution order:
//
//  1. An explicit `forge:` block (provider set) wins. For github, credentials
//     fall back to the top-level `github:` block when the nested one is empty,
//     so an operator can opt into a provider name without duplicating creds.
//  2. Otherwise the top-level `github:` block is honoured as a back-compat alias
//     (provider = github), so configs predating the forge block keep working.
//  3. Otherwise forge automation is disabled (ok = false).
func (p *Project) ResolveForge() (forge.Config, bool) {
	if prov := strings.TrimSpace(p.Forge.Provider); prov != "" {
		cfg := forge.Config{Provider: prov, MentionHandle: p.MentionHandle()}
		if prov == forge.ProviderGitHub {
			gh := p.resolveGitHub(p.Forge.GitHub)
			if !gh.Enabled() && p.EffectiveGitHub().Enabled() {
				gh = p.EffectiveGitHub() // back-compat: creds in the top-level block
			}
			cfg.GitHub = gh.toForge()
			if !gh.Enabled() {
				if ic, ok := p.resolveIssuesForge(); ok { // GitHub #976
					cfg.GitHub = ic
				}
			}
		}
		if prov == forge.ProviderGitLab {
			cfg.GitLab = p.Forge.GitLab.toForge()
		}
		return cfg, true
	}
	if g := p.EffectiveGitHub(); g.Enabled() {
		return forge.Config{
			Provider:      forge.ProviderGitHub,
			MentionHandle: p.MentionHandle(),
			GitHub:        g.toForge(),
		}, true
	}
	return forge.Config{}, false
}

// MentionHandle is the project's configured bot handle, WITHOUT the leading @,
// or "" when unset (each consumer applies forgereview.DefaultHandle).
//
// Read through this accessor rather than off the forge block directly: the
// handle is ONE project-level setting shared by both forge ingresses — the
// generic webhook provider and the GitHub App channel — and reading it from two
// places is how the App channel ended up hardcoding it (2026-09-03 audit). It
// is spelled under `forge:` because that is where the rest of the forge
// behaviour lives, and it applies even to a project whose credentials come from
// the back-compat top-level `github:` block.
func (p *Project) MentionHandle() string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p.Forge.MentionHandle), "@"))
}

// ForgeReview resolves the project's review-trigger policy, for EVERY forge
// ingress. One function, so the two doors cannot disagree about whether a push
// triggers a review — which is exactly what they did until 2026-09-13.
//
// Precedence, most specific first:
//
//  1. `forge.auto_review_on_push` / `forge.review_draft_prs` — the ingress-
//     neutral spelling, and the one to write in new config.
//  2. `github_app.auto_review_on_push` / `github_app.review_draft_prs` — the
//     spelling that shipped in 2026.9.1. Kept because deployed configs use it;
//     it now reaches both ingresses rather than only the App channel, which is
//     a widening of where an EXISTING setting applies and is the point.
//  3. The defaults: push reviews ON (what docs/public/features/forge.md
//     promises), draft reviews OFF (a draft is work nobody has said is ready).
func (p *Project) ForgeReview() ForgeReviewPolicy {
	out := ForgeReviewPolicy{AutoReviewOnPush: true, ReviewDraftPRs: false}
	if p == nil {
		return out
	}
	switch {
	case p.Forge.AutoReviewOnPush != nil:
		out.AutoReviewOnPush = *p.Forge.AutoReviewOnPush
	case p.GitHubApp.AutoReviewOnPush != nil:
		out.AutoReviewOnPush = *p.GitHubApp.AutoReviewOnPush
	}
	switch {
	case p.Forge.ReviewDraftPRs != nil:
		out.ReviewDraftPRs = *p.Forge.ReviewDraftPRs
	case p.GitHubApp.ReviewDraftPRs:
		out.ReviewDraftPRs = true
	}
	return out
}

// ForgeReviewPolicy is the resolved form of the two knobs. Plain bools: every
// "unset means X" question is already answered by ForgeReview, so nothing
// downstream has to know the fallback order or can get it differently wrong.
type ForgeReviewPolicy struct {
	AutoReviewOnPush bool
	ReviewDraftPRs   bool
}

// Enabled reports whether the GitHub App channel is configured
// enough to load. WebhookSecretEnv + RepoAllowlist are the bare
// minimum; outbound creds are separate and optional at this gate.
func (g ProjectGitHubApp) Enabled() bool {
	if g.UseRegistration {
		return true
	}
	return strings.TrimSpace(g.WebhookSecretEnv) != "" && len(g.RepoAllowlist) > 0
}

// ProjectEmail configures the per-project email
// ConversationChannel — IMAP polling for inbound, SMTP for outbound.
// Mirrors ProjectGitHubApp's shape; secrets are read from env vars
// (IMAPPasswordEnv / SMTPPasswordEnv) so YAML stays secret-free.
//
// Enabled at the project level when IMAPHost + IMAPUsername +
// IMAPPasswordEnv are all set. Outbound (SMTP*) is optional in
// slice 1 — operators who only want inbound notifications can
// leave the SMTP block empty and Channel.Send returns
// email.ErrOutboundNotConfigured.
// ProjectWeb configures per-project supervised web write actions.
type ProjectWeb struct {
	// WriteAllowlist is the deny-by-default operator allowlist of hosts that
	// web_submit may write to when the daemon web.writes toggle is "on". Empty
	// (the default) means NO writes for this project. Entries are matched by the
	// strict write matcher — exact host or label-anchored "*.domain" wildcard
	// only (no apex/www equivalence, bare "*" rejected), punycode-normalized
	// with mixed-script/homograph rejection. A "*.domain" entry makes every
	// subdomain writable (incl. a compromised/dangling one) — the loader warns.
	WriteAllowlist []string `yaml:"write_allowlist" doc:"Deny-by-default list of hosts web_submit may write to when the daemon web.writes toggle is on; empty, the default, means no writes for this project. Entries are exact hosts or label-anchored *.domain wildcards, where a wildcard covers every subdomain; apex/www equivalence is not applied and a bare * is rejected."`
}

type ProjectEmail struct {
	// IMAPHost is the IMAP server hostname (e.g. imap.gmail.com).
	// Required.
	IMAPHost string `yaml:"imap_host" doc:"Hostname of the IMAP server used for inbound mail, for example imap.gmail.com. Required for the email channel."`

	// IMAPPort is the IMAP server port. Zero defaults to 993 (TLS).
	IMAPPort int `yaml:"imap_port" doc:"TCP port of the IMAP server. Zero defaults to 993 with TLS."`

	// IMAPUsername is the IMAP login username. Required.
	IMAPUsername string `yaml:"imap_username" doc:"Login username for the IMAP server. Required for the email channel."`

	// IMAPPasswordEnv names the env var holding the IMAP login
	// password. The daemon reads it at boot and passes the
	// resolved value to the channel. Required for inbound.
	IMAPPasswordEnv string `yaml:"imap_password_env" doc:"Name of the environment variable holding the IMAP login password; the daemon resolves it at boot. Required for inbound mail."`

	// IMAPMailbox is the IMAP folder to poll. Empty defaults to
	// "INBOX".
	IMAPMailbox string `yaml:"imap_mailbox" doc:"IMAP folder the channel polls for inbound mail. Empty defaults to INBOX."`

	// SMTPHost is the SMTP server hostname (e.g. smtp.gmail.com).
	// Empty disables outbound; Channel.Send returns the channel's
	// ErrOutboundNotConfigured sentinel.
	SMTPHost string `yaml:"smtp_host" doc:"Hostname of the SMTP server used for outbound mail, for example smtp.gmail.com. Empty disables outbound sending."`

	// SMTPPort is the SMTP server port. Zero defaults to 587
	// (STARTTLS).
	SMTPPort int `yaml:"smtp_port" doc:"TCP port of the SMTP server. Zero defaults to 587 with STARTTLS."`

	// SMTPUsername is the SMTP login username.
	SMTPUsername string `yaml:"smtp_username" doc:"Login username for the SMTP server."`

	// SMTPPasswordEnv names the env var holding the SMTP login
	// password. Required for outbound.
	SMTPPasswordEnv string `yaml:"smtp_password_env" doc:"Name of the environment variable holding the SMTP login password. Required for outbound mail."`

	// FromAddress is the From: header on outbound mail. Required
	// for outbound.
	FromAddress string `yaml:"from_address" doc:"From header for outbound mail. Required for outbound mail."`

	// SenderAllowlist filters inbound. Entries are either full
	// addresses ("alice@example.com") or bare domains
	// ("example.com"). Empty allows every sender (dev-mode
	// pass-through, matching GitHubApp's SenderAllowlist semantics).
	SenderAllowlist []string `yaml:"sender_allowlist" doc:"Filters inbound mail by full sender address or bare domain. Empty allows EVERY sender, on any installation."`

	// PollInterval is the IMAP poll cadence as a Go duration string
	// ("60s", "2m"). Empty defaults to "60s". Sub-second values are
	// accepted but discouraged.
	PollInterval string `yaml:"poll_interval" doc:"How often the channel polls IMAP, as a Go duration string such as 60s or 2m. Empty defaults to 60s; sub-second values are accepted but discouraged."`

	// AttachmentSizeCapBytes refuses inbound messages whose total
	// attachment payload exceeds this byte count. Zero means
	// unlimited. Mirrors maxWebhookBodyBytes's defensive style: we
	// refuse early so the channel never has to babysit a multi-MiB
	// inbound through the rest of the pipeline. Slice-2 default
	// suggestion is 25 MiB — Gmail's per-message inbound cap.
	AttachmentSizeCapBytes int64 `yaml:"attachment_size_cap_bytes" doc:"Refuses inbound messages whose total attachment payload exceeds this many bytes. Zero means unlimited."`

	// AttachmentStoreDir is the local directory under which inbound
	// attachment bytes land (one subdir per Message-ID). Empty takes a
	// folder per project under the daemon's default
	// (Container.emailAttachmentDir).
	AttachmentStoreDir string `yaml:"attachment_store_dir" doc:"Local directory under which inbound attachment bytes are stored, with one subdirectory per Message-ID. Empty: a folder for the project under email-inbound in storage.artifacts_path."`

	// VerifyInboundAuth turns on the slice-3 HeaderAuthVerifier — the
	// channel consults Authentication-Results and Received-SPF
	// headers stamped by upstream MTAs and rejects mail whose SPF/
	// DKIM verdicts fail policy. Default false keeps the slice-1/2
	// pass-everything behaviour for operators not yet ready to gate
	// inbound on relay verdicts.
	VerifyInboundAuth bool `yaml:"verify_inbound_auth" doc:"Enables checking Authentication-Results and Received-SPF headers from upstream mail relays, rejecting mail whose SPF or DKIM verdicts fail policy. False by default, which leaves inbound mail ungated by relay verdicts."`

	// AuthPolicy selects the HeaderAuthVerifier strictness when
	// VerifyInboundAuth is true. "relaxed" (default) rejects only
	// explicit SPF/DKIM fail; "strict" additionally requires a pass
	// for the From domain (GitHub #1720).
	AuthPolicy string `yaml:"auth_policy" doc:"Selects header-authentication strictness when inbound authentication verification is enabled: relaxed (the default) rejects only an explicit SPF or DKIM failure, while strict also requires a DMARC pass, or an SPF or DKIM pass for the domain of the From address."`

	// TrustedAuthServers lists the authserv-ids whose
	// Authentication-Results headers vornik trusts (RFC 8601 §5),
	// typically the operator's terminating relay (e.g. "mx.example.com").
	// When set, A-R headers stamped by any other authserv-id are
	// ignored, closing the spoof where an attacker embeds a forged
	// `Authentication-Results: …; dkim=pass` in the message they send.
	// When empty, every A-R header is consulted (legacy behaviour).
	TrustedAuthServers []string `yaml:"trusted_auth_servers" doc:"Authserv-ids whose Authentication-Results headers are trusted, typically the terminating mail relay. When set, headers stamped by any other authserv-id are ignored; when empty, every Authentication-Results header is consulted."`
}

// Enabled reports whether the email channel is configured enough
// to load. IMAP host + username + password env are the bare
// minimum; outbound (SMTP*) is optional.
func (e ProjectEmail) Enabled() bool {
	return strings.TrimSpace(e.IMAPHost) != "" &&
		strings.TrimSpace(e.IMAPUsername) != "" &&
		strings.TrimSpace(e.IMAPPasswordEnv) != ""
}

// ProjectSlack configures the per-project Slack ConversationChannel
// (Events API webhook inbound, chat.postMessage outbound). Mirrors
// ProjectGitHubApp's shape — webhook signing secret + per-workspace
// allowlists live here; outbound bot token rides via env var so
// secrets stay out of YAML.
//
// Enabled at the project level when SigningSecretEnv + TeamID are
// both set. Outbound (BotTokenEnv) is optional in v1 — operators
// who only want the bot to observe events can leave it empty and
// Channel.Send returns slack.ErrOutboundNotConfigured.
type ProjectSlack struct {
	// TeamID is the Slack workspace ID (T…). Required. Events from
	// other workspaces sharing this app are dropped (multi-workspace
	// installs land each one on its own project YAML).
	TeamID string `yaml:"team_id" doc:"The workspace ID (T...), required. Events from other workspaces sharing this app are dropped; multi-workspace installs map each workspace to its own project YAML."`

	// SigningSecretEnv names the env var holding the Slack App's
	// signing secret. The daemon reads it at boot and passes the
	// resolved value to the channel for HMAC verification. Required
	// — an empty signing secret would accept every inbound payload,
	// which the channel rejects at construction.
	SigningSecretEnv string `yaml:"signing_secret_env" doc:"Names the environment variable holding the app's signing secret, which the daemon resolves at boot for HMAC verification. Required: an empty signing secret would accept every inbound payload, so the channel rejects it at construction."`

	// BotTokenEnv names the env var holding the workspace bot token
	// (xoxb-…). The daemon resolves it at boot and the channel uses
	// it for outbound chat.postMessage calls. Empty disables outbound
	// (Send returns slack.ErrOutboundNotConfigured); inbound webhook
	// reception still works.
	BotTokenEnv string `yaml:"bot_token_env" doc:"Names the environment variable holding the workspace bot token (xoxb-...) used for outbound chat.postMessage calls. Empty disables outbound while inbound webhook reception still works."`

	// ChannelAllowlist filters inbound. Entries are Slack channel
	// IDs (C…). Empty DENIES every shared channel as of 2026-08-05
	// (DMs are exempt) — see AllowUnlistedSenders for the deliberate
	// opt-back into the old pass-through. Set this so a misclick in
	// Slack's "install to channel" picker doesn't expose the bot to
	// unrelated channels.
	ChannelAllowlist []string `yaml:"channel_allowlist" doc:"Filters inbound shared channels by channel ID (C...); empty denies every shared channel, with DMs exempt, unless allow_unlisted_senders restores fail-open behaviour. Set it so the bot is not exposed to unrelated channels."`

	// SenderAllowlist filters inbound by Slack user_id (U…). Empty
	// DENIES every user as of 2026-08-05 — see AllowUnlistedSenders.
	// Non-empty rejects unknown users without burning LLM budget.
	SenderAllowlist []string `yaml:"sender_allowlist" doc:"Filters inbound messages by user ID (U...); empty denies every user unless allow_unlisted_senders restores fail-open behaviour. A non-empty list rejects unknown users without consuming LLM budget."`

	// AllowUnlistedSenders restores the old fail-OPEN behaviour where an
	// empty ChannelAllowlist / SenderAllowlist admitted everyone.
	//
	// The default flipped because a Slack bot is addressable by every member
	// of the workspace it is installed in, so an unconfigured allowlist did
	// not mean "not yet restricted" — it meant "the whole workspace can drive
	// this project's dispatcher, spend its budget and reach its tools", with
	// nothing in the config saying so. Set this true only for a workspace
	// where that is genuinely intended.
	AllowUnlistedSenders bool `yaml:"allow_unlisted_senders" doc:"Restores fail-open behaviour in which empty channel or sender allowlists admit everyone. Leave false unless every member of the workspace is intentionally allowed to drive the project's dispatcher, spend its budget, and reach its tools."`

	// VerifyInboundSignature is read by nothing (#1472): the signature and
	// the replay window are always checked. Keep it so.
	VerifyInboundSignature *bool `yaml:"verify_inbound_signature,omitempty" doc:"Has no effect today: the Slack signature and the replay window of each inbound request are always checked, also with false."`

	// PostMessageRPS / PostMessageBurst tune the per-(team, channel)
	// outbound rate limiter. Zero values fall back to Slack's
	// documented Tier-3 cap (1 msg/sec, burst 1). Operators on a
	// higher-tier app can raise these.
	PostMessageRPS   int `yaml:"post_message_rps" doc:"Sets the sustained outbound message rate per workspace and channel, in messages per second. Zero uses the Tier-3 default of 1 message per second."`
	PostMessageBurst int `yaml:"post_message_burst" doc:"Sets the outbound message burst allowance per workspace and channel, as a count of messages. Zero uses the Tier-3 default burst of 1."`

	// SlashCommand is the slash command this deployment answers, e.g.
	// "/vornik" (the default when unset) or "/helper" for a
	// differently-branded instance. A leading slash is optional; the
	// resolver adds one. The value must match the command registered
	// in the Slack app manifest — Slack decides what it sends, this
	// only decides what the daemon accepts.
	SlashCommand string `yaml:"slash_command,omitempty" doc:"The slash command this deployment answers, such as /vornik (the default) or /helper for a differently branded instance. A leading slash is optional and added by the resolver; the value must match the command registered in the chat app's manifest, and this setting only controls which command the daemon accepts."`

	// ProgressSignal controls the "working on it…" placeholder that
	// stands in for the typing indicator Slack does not give bots. A
	// turn takes 10-60 seconds and Slack shows nothing meanwhile, so a
	// working bot is indistinguishable from a broken one. Default is
	// ON; set false to opt out and accept the silence. Pointer so a
	// missing-from-YAML field keeps the default.
	ProgressSignal *bool `yaml:"progress_signal,omitempty" doc:"Controls the working-on-it placeholder that stands in for a typing indicator during a turn. Default on; unset keeps it enabled, and false opts out and accepts the silence."`

	// ProgressSignalGap is how long a turn may run before the
	// placeholder appears (a Go duration, e.g. "2s"). Empty takes the
	// channel default. Raising it suppresses the placeholder for
	// medium-length turns; lowering it makes the bot look busier.
	ProgressSignalGap string `yaml:"progress_signal_gap,omitempty" doc:"How long a turn may run before the placeholder appears, as a Go duration such as 2s. Empty uses the channel default; raising it suppresses the placeholder for medium-length turns, and lowering it makes the bot appear busier."`
}

// Enabled reports whether the Slack channel is configured enough to
// load. SigningSecretEnv + TeamID are the bare minimum; outbound
// (BotTokenEnv) is optional, mirroring ProjectGitHubApp's gate.
func (s ProjectSlack) Enabled() bool {
	return strings.TrimSpace(s.SigningSecretEnv) != "" &&
		strings.TrimSpace(s.TeamID) != ""
}

// ProjectMemory is the per-project durable chat memory-write opt-in
// (chat memory-write design §5.1). The channel-level grant is what
// makes a dispatcher-level write defensible: someone with config access
// decided this conversation may write durably, and the set of writing
// channels is an auditable config fact rather than an emergent property
// of who talked to the bot.
type ProjectMemory struct {
	// WriteChannels lists the channel names (as conversation.Channel.Name()
	// reports them — "slack", "telegram", "github", "web") that may write
	// durable project memory through the chat `remember` tool. Empty =
	// none (the deny-by-default safe state).
	//
	// Email is deliberately not recommended here: an email From: header is
	// spoofable, so a shared-scope acknowledgement over email is only as
	// good as the sending domain's SPF/DKIM posture, which this design does
	// not check (design §5.6.5). Personal-scope writes are fine on any
	// listed channel.
	WriteChannels []string `yaml:"write_channels" doc:"Lists channel names (slack, telegram, github, web) that may change durable project memory from a chat, with the remember, memory_correct and memory_forget tools; empty allows none. Personal-scope writes are allowed on any listed channel, while email is not recommended because its sender authentication is not checked."`

	// ProvenanceClone is an absolute path to a clone of the project's
	// repository that only the daemon reads (GitHub #499, operator decision
	// A18; design 22, "Amendment 2026-10-21 (#482)", part 8g). The memory
	// provenance verifier reads it instead of the project workspace, and the
	// hourly provenance sweep fetches its trusted branch. It must exist, be
	// a non-bare clone, and have an origin whose normalised URL is
	// repo_scope; it must not lie under the project workspace root (where
	// agents' worktrees live). Empty: the verifier reads the workspace and
	// nothing is fetched.
	ProvenanceClone string `yaml:"provenance_clone,omitempty" since:"2026.10.7" doc:"Absolute path to a daemon-only clone of the project's repository that the memory provenance verifier reads instead of the workspace and whose trusted branch the hourly sweep fetches. It must exist, be non-bare, have an origin whose normalised URL equals repo_scope, and lie outside the project workspace root; empty reads the workspace and fetches nothing."`
	// ProvenanceBranch names the clone's trusted branch. Empty uses
	// workspace.refresh_branch; either way it is checked against the
	// clone's origin/HEAD.
	ProvenanceBranch string `yaml:"provenance_branch,omitempty" since:"2026.10.7" doc:"Names the clone's trusted branch. Empty uses workspace.refresh_branch; either way the branch is checked against the clone's origin/HEAD."`
	// MirrorPaths lists repository path prefixes (each ending in "/") whose
	// Markdown files the hourly provenance sweep ingests into this project's
	// memory from the trusted branch, verified by provenance (#639; design
	// 22, "Amendment 2026-11-04 (#639)"). A file marked disclosure: never
	// is skipped. Needs repo_scope. Empty: nothing is mirrored.
	MirrorPaths []string `yaml:"mirror_paths,omitempty" since:"2026.11.2" doc:"Repository path prefixes, each ending in /, whose Markdown files the hourly provenance sweep ingests into this project's memory from the trusted branch and verifies by provenance. Files with a disclosure mark of never, an unreadable mark or excluded sections are kept out, and earlier versions of them leave this memory, unless mirror_marked_files is on; this requires repo_scope, and empty mirrors nothing."`
	// MirrorMarkedFiles says that whoever can ask this project's memory may
	// see the files that disclosure marks keep from customers (#1316). Off,
	// the marks keep a file out and retire the versions held (#657).
	MirrorMarkedFiles bool `yaml:"mirror_marked_files,omitempty" since:"2027.1.0" doc:"Also mirrors the files that disclosure marks keep out: marked never, with an unreadable mark, or with excluded sections, which are then served whole. For a project that only the repository's own team can ask, never one that answers customers. Off by default; switched off again, those files leave the memory after the next restart or when they change."`
	// SharedWithNamespace makes an agent project read and write its
	// namespace's shared memory (<ns>--home) instead of its own (agent-
	// administered design part 24 §24.6, GitHub #920). Rendered by the admin
	// verbs, approved on the phone; refused on an operator project and on
	// the home project itself.
	SharedWithNamespace bool `yaml:"shared_with_namespace,omitempty" since:"2026.11.8" doc:"Makes an agent project read and write its namespace's shared memory (<ns>--home) instead of its own. It is rendered by admin verbs and approved on the phone, and is refused for an operator project and for the home project itself."`
}

// TrustedBranch is the configured branch memory provenance trusts:
// memory.provenance_branch, else workspace.refresh_branch, else "".
func (p *Project) TrustedBranch() string {
	if p == nil {
		return ""
	}
	if b := strings.TrimSpace(p.Memory.ProvenanceBranch); b != "" {
		return b
	}
	return strings.TrimSpace(p.Workspace.RefreshBranch)
}

// ProjectCompanionConfig is a project's control of the companion's
// just-in-time hints (#634 H6). Hints is "on" (the default when empty) or
// "off"; Mute lists catalogue ids the daemon withholds when it serves the
// catalogue to this project's companion keys.
type ProjectCompanionConfig struct {
	Hints string   `yaml:"hints,omitempty" since:"2026.11.2" doc:"The companion's just-in-time hints for this project: on (the default when empty) or off."`
	Mute  []string `yaml:"mute,omitempty" since:"2026.11.2" doc:"Catalogue ids withheld when the catalogue is served to this project's companion keys."`
}

// HintsEnabled reports whether the project serves companion hints.
func (p *Project) HintsEnabled() bool {
	return p == nil || strings.TrimSpace(p.Companion.Hints) != "off"
}

// hintIDRe is a catalogue id's shape: lowercase words, dots and underscores.
var hintIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// validateCompanionHints is the strict loader's check of the companion block.
// It checks shape only: an id the catalogue does not hold is ignored when the
// catalogue is served, so a catalogue that drops a hint never breaks a load.
func (p *Project) validateCompanionHints(filename string) error {
	switch strings.TrimSpace(p.Companion.Hints) {
	case "", "on", "off":
	default:
		return ProjectValidationError{File: filename, Field: "companion.hints", Message: "must be on or off"}
	}
	for _, id := range p.Companion.Mute {
		if !hintIDRe.MatchString(id) {
			return ProjectValidationError{File: filename, Field: "companion.mute", Message: fmt.Sprintf("%q is not a hint id", id)}
		}
	}
	return nil
}

// validateMemoryMirror is the strict loader's check of memory.mirror_paths
// (#639): each entry a valid source prefix, and a repo_scope to mirror from.
func (p *Project) validateMemoryMirror(filename string) error {
	if len(p.Memory.MirrorPaths) == 0 {
		if p.Memory.MirrorMarkedFiles {
			return ProjectValidationError{File: filename, Field: "memory.mirror_marked_files", Message: "needs memory.mirror_paths: without it nothing is mirrored"}
		}
		return nil
	}
	if strings.TrimSpace(p.RepoScope) == "" {
		return ProjectValidationError{File: filename, Field: "memory.mirror_paths", Message: "needs repo_scope: the mirror reads that repository's trusted branch"}
	}
	for _, sp := range p.Memory.MirrorPaths {
		if !persistence.ValidSourcePrefix(sp) {
			return ProjectValidationError{File: filename, Field: "memory.mirror_paths", Message: fmt.Sprintf("%q is not a repository path prefix: it must end in \"/\" and have no \".\" or \"..\" segment", sp)}
		}
	}
	return nil
}

// validateProvenanceClone is the strict loader's check of
// memory.provenance_clone (#499): an absolute path to an existing, non-bare
// clone whose origin is the project's repo_scope. It reads files only; it
// runs no git.
func (p *Project) validateProvenanceClone(filename string) error {
	path := strings.TrimSpace(p.Memory.ProvenanceClone)
	if b := strings.TrimSpace(p.Memory.ProvenanceBranch); b != "" {
		if reason := plainBranchNameProblem(b); reason != "" {
			return ProjectValidationError{File: filename, Field: "memory.provenance_branch",
				Message: fmt.Sprintf("%q is not a plain branch name: %s", b, reason)}
		}
	}
	if path == "" {
		return nil
	}
	field := "memory.provenance_clone"
	if !filepath.IsAbs(path) {
		return ProjectValidationError{File: filename, Field: field, Message: fmt.Sprintf("%q is not an absolute path", path)}
	}
	if strings.TrimSpace(p.RepoScope) == "" || p.RepoScope == "*" {
		return ProjectValidationError{File: filename, Field: field, Message: "needs repo_scope set to the clone's repository"}
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return ProjectValidationError{File: filename, Field: field, Message: fmt.Sprintf("%q is not an existing directory", path)}
	}
	gfi, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil || !gfi.IsDir() {
		return ProjectValidationError{File: filename, Field: field,
			Message: fmt.Sprintf("%q is not a non-bare clone (no .git directory)", path)}
	}
	url, err := gitConfigOriginURL(filepath.Join(path, ".git", "config"))
	if err != nil || url == "" {
		return ProjectValidationError{File: filename, Field: field, Message: fmt.Sprintf("%q has no origin remote", path)}
	}
	if got := memoryscope.NormalizeRemote(url); got != p.RepoScope {
		return ProjectValidationError{File: filename, Field: field,
			Message: fmt.Sprintf("the clone's origin is %q, not repo_scope %q", got, p.RepoScope)}
	}
	return nil
}

// gitConfigOriginURL reads [remote "origin"] url from a git config file.
func gitConfigOriginURL(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	in := false
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") {
			in = strings.EqualFold(strings.Join(strings.Fields(line), " "), `[remote "origin"]`)
			continue
		}
		if !in {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.EqualFold(strings.TrimSpace(k), "url") {
			return strings.TrimSpace(v), nil
		}
	}
	return "", nil
}

// GrantsMemoryWrite reports whether this project has granted the named
// channel durable memory-write. Case-sensitive exact match against the
// configured channel names.
func (m ProjectMemory) GrantsMemoryWrite(channel string) bool {
	if channel == "" {
		return false
	}
	for _, c := range m.WriteChannels {
		if c == channel {
			return true
		}
	}
	return false
}

// ProjectVoice has no effect today (#1472): voice is configured once, by the
// `voice:` block of the daemon's config.yaml. The fields stay so that existing
// files load. See https://docs.vornik.io
type ProjectVoice struct {
	// STT is the speech-to-text provider block.
	STT ProjectVoiceSTT `yaml:"stt"`
	// TTS is the text-to-speech provider block.
	TTS ProjectVoiceTTS `yaml:"tts"`
}

// ProjectVoiceSTT configures the speech-to-text provider.
type ProjectVoiceSTT struct {
	// Provider names the implementation. "whisper-local" is the only
	// supported value in the MVP; "deepgram" / "openai-whisper" parse
	// for forward compat and are ignored until slice 7. Empty disables
	// inbound transcription for the project.
	Provider string `yaml:"provider" doc:"Has no effect today (set voice in config.yaml). Speech-to-text implementation; whisper-local is the only supported value, while deepgram and openai-whisper are accepted but ignored. Empty disables inbound transcription for the project."`
	// Model is provider-specific. For whisper-local it's the model
	// file path or a known whisper.cpp model name ("base", "small",
	// "medium", "large-v3").
	Model string `yaml:"model" doc:"Has no effect today (set voice in config.yaml). Provider-specific speech-recognition model: for whisper-local, a model file path or a known whisper.cpp model name such as base, small, medium, or large-v3."`
	// BinaryPath is the absolute path to the whisper.cpp `main` CLI
	// binary. Empty asks exec.LookPath("whisper-cpp") then
	// exec.LookPath("main").
	BinaryPath string `yaml:"binary_path" doc:"Has no effect today (set voice in config.yaml). Absolute path to the whisper.cpp main CLI binary. Empty looks up whisper-cpp, then main, on PATH."`
	// FFmpegPath is the absolute path to ffmpeg. Empty asks
	// exec.LookPath. Used to normalise inbound audio (OGG/Opus from
	// Telegram, MP4/M4A from Slack) into the 16 kHz mono PCM that
	// whisper.cpp expects.
	FFmpegPath string `yaml:"ffmpeg_path" doc:"Has no effect today (set voice in config.yaml). Absolute path to ffmpeg, used to normalise inbound audio to the 16 kHz mono PCM that whisper.cpp expects. Empty looks up ffmpeg on PATH."`
	// LanguageHint is an optional BCP-47 nudge for the recogniser.
	// Empty means English: whisper-cli gets no language and does not detect one.
	LanguageHint string `yaml:"language_hint" doc:"Has no effect today (set voice in config.yaml). Optional BCP-47 language hint for the recogniser."`
}

// ProjectVoiceTTS configures the text-to-speech provider.
type ProjectVoiceTTS struct {
	// Provider names the implementation. "piper" is the only
	// supported value in the MVP; "elevenlabs" / "openai" /
	// "coqui-xtts" parse for forward compat and are ignored until
	// slice 7. Empty disables outbound synthesis for the project.
	Provider string `yaml:"provider" doc:"Has no effect today (set voice in config.yaml). Text-to-speech implementation; piper is the only supported value. Empty disables outbound synthesis for the project."`
	// Voice is the voice-model identifier. For Piper it's the
	// .onnx file path (or a name the operator's wrapper resolves).
	Voice string `yaml:"voice" doc:"Has no effect today (set voice in config.yaml). Voice-model identifier; for Piper it is the .onnx file path or a name the operator's wrapper resolves."`
	// BinaryPath is the absolute path to the piper binary. Empty
	// asks exec.LookPath("piper").
	BinaryPath string `yaml:"binary_path" doc:"Has no effect today (set voice in config.yaml). Absolute path to the piper binary. Empty looks up piper on PATH."`
	// FFmpegPath is the absolute path to ffmpeg. Empty asks
	// exec.LookPath. Used to transcode Piper's WAV output into the
	// channel-native format (ogg-opus for Telegram, mp4-aac for
	// Slack).
	FFmpegPath string `yaml:"ffmpeg_path" doc:"Has no effect today (set voice in config.yaml). Absolute path to ffmpeg, used to transcode Piper's WAV output into the channel-native audio format. Empty looks up ffmpeg on PATH."`
	// Speed tunes the playback speed (1.0 = natural). Range
	// 0.5–2.0; values outside that are clipped at synthesis time.
	// Zero falls back to 1.0.
	Speed float64 `yaml:"speed" doc:"Has no effect today (set voice in config.yaml). Playback-speed multiplier; 1.0 is natural speed. Values outside 0.5-2.0 are clipped at synthesis time, and zero falls back to 1.0."`
	// MaxTextRunes caps the per-call text length. Zero falls back
	// to the provider default (1500 runes ~ 90s at conversational
	// pace, which trips the 1-minute Telegram cap with a small
	// safety margin).
	MaxTextRunes int `yaml:"max_text_runes" doc:"Has no effect today (set voice in config.yaml). Maximum text length per synthesis call, in runes. Zero uses the provider default of 1500 runes."`
}

// Enabled reports whether the voice block is configured enough to be
// wired. Either STT or TTS being non-empty is sufficient — operators
// might want transcription-only (replies stay text) or
// synthesis-only (per-session /voice on, slice 5).
func (v ProjectVoice) Enabled() bool {
	return strings.TrimSpace(v.STT.Provider) != "" ||
		strings.TrimSpace(v.TTS.Provider) != ""
}

// ProjectFirewall overrides daemon-level Memory Firewall
// settings for this project. Phase D follow-on of the
// Policy-Aware Memory Firewall (LLD:
// https://docs.vornik.io).
// Zero value means "inherit daemon default" — Mode unset is the
// signal to fall through to VORNIK_MEMORY_FIREWALL_MODE.
//
// Typical compliance shape: the project storing personal data
// runs `enforce`, every other project stays on `advisory`.
type ProjectFirewall struct {
	// Mode is "off" | "advisory" | "enforce" | "" (inherit).
	// Empty / unknown / unset falls through to the daemon
	// default; the daemon's resolver normalises operator
	// typos via memoryfirewall.NormalizeMode-equivalent logic
	// in the service container.
	Mode string `yaml:"mode" doc:"Project memory-firewall mode: off, advisory, enforce, or empty to inherit the daemon default. Empty or an unknown value falls through to the daemon default."`
}

// Enabled reports whether the per-project override should be
// applied. Empty Mode = "inherit daemon default"; any
// non-empty value means the operator authored an explicit
// override.
func (f ProjectFirewall) Enabled() bool {
	return strings.TrimSpace(f.Mode) != ""
}

// ProjectTaintLineage overrides the daemon-default taint-lineage
// enforcement mode for a project (taint-lineage-tracking-design.md §7).
// Zero value means "inherit daemon default" — Mode unset falls through
// to config.TaintLineage.EnforcementMode.
type ProjectTaintLineage struct {
	// Mode is "off" | "advisory" | "enforce" | "judge" | "" (inherit). The
	// loader refuses any other value.
	Mode string `yaml:"mode" doc:"Taint-lineage mode: off, advisory, enforce, judge, or empty to inherit. Empty or unset uses the daemon default; a project file with any other value is refused. judge without a judge_model here or on the daemon runs as enforce."`
	// JudgeModel overrides taint_lineage.judge_model.
	JudgeModel string `yaml:"judge_model,omitempty" doc:"The model that decides this project's held writes in mode judge. Empty uses the daemon's. It must be of another model family than the models that do the work, and it receives the goal, the action and the outside text." since:"2027.1.0"`
	// IncludeSubtasks adds to taint_lineage.include_subtasks; it cannot switch the daemon's off.
	IncludeSubtasks bool `yaml:"include_subtasks,omitempty" doc:"In mode enforce or judge, also hold a task's write when only a task below it read the outside text: a delegated or routed child, or a task it called in another project. advisory marks such a write. true here adds it to this project; false does not switch off the daemon's. Recommended for a new project with enforce or judge." since:"2027.1.0"`
}

// Enabled reports whether the per-project taint override should be
// applied. Empty Mode = "inherit daemon default".
func (t ProjectTaintLineage) Enabled() bool {
	return strings.TrimSpace(t.Mode) != ""
}

// ProjectRateLimit caps how fast tasks can be created for the project.
// Enforced at autonomy evaluate(), dispatcher create_task, and API
// POST /tasks — each gate consults the same shared counter so a project
// can't dodge its cap by routing through a different entry point. Zero
// values disable that dimension (unlimited).
type ProjectRateLimit struct {
	TasksPerMinute int `yaml:"tasks_per_minute" doc:"Most tasks created for the project per minute, counted across autonomy, the dispatcher and the API. 0 means no limit."`
	TasksPerHour   int `yaml:"tasks_per_hour" doc:"Most tasks created for the project per hour, counted across autonomy, the dispatcher and the API. 0 means no limit."`
}

// ProjectTradingRateLimit caps how fast a project may place trading
// orders through the daemon audit channel. Separate from
// ProjectRateLimit so a trading project can have a tight order cap
// without throttling its task creation (or vice versa). Zero values
// disable that dimension (unlimited).
type ProjectTradingRateLimit struct {
	OrdersPerMinute int `yaml:"orders_per_minute" internal:"Part of the trading feature, which is withheld from the public documentation."`
	OrdersPerHour   int `yaml:"orders_per_hour" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// ProjectRetention controls per-project pruning thresholds in days.
type ProjectRetention struct {
	// MemoryRequireApproval protects automatic RAG deletion behind paired-phone approval.
	MemoryRequireApproval bool `yaml:"memory_require_approval" since:"2026.10.5" doc:"When true, protects automatic RAG deletion for this project behind approval from a paired phone."`
	// MemoryIdleDays defaults to 365 in approval mode; longer chunk TTLs win.
	MemoryIdleDays   int `yaml:"memory_idle_days" since:"2026.10.5" doc:"Idle window in days for automatic memory deletion in approval mode; it defaults to 365 days in that mode, and a longer chunk TTL takes precedence."`
	TaskLLMUsageDays int `yaml:"task_llm_usage_days" doc:"Days to retain per-task LLM cost history; default 90 days."`                                                        // cost history; default 90
	ToolAuditDays    int `yaml:"tool_audit_days" doc:"Days to retain tool-call audit rows; default 180 days, and a shorter time is raised to the daemon's floor (180 days)."` // audit rows; default and floor 180
	ChatAuditDays    int `yaml:"chat_audit_days" doc:"Days to retain chat turns and their prompt bodies; default 90 days."`                                                   // chat turns + their prompt bodies; default 90
	TasksDays        int `yaml:"tasks_days" doc:"Days to retain terminal tasks and their cascaded executions; default 60 days."`                                              // terminal tasks + cascaded executions; default 60
	ExecutionsDays   int `yaml:"executions_days" doc:"Days to retain terminal executions; default 60 days."`                                                                  // terminal executions; default 60
	ArtifactsDays    int `yaml:"artifacts_days" doc:"Days to retain artifact database records and files; default 60 days."`                                                   // artifact DB records + files; default 60
	// TaskMessagesDays prunes rows from task_messages independently
	// of the parent task. Default 0 → no independent prune (cascade
	// from tasks still applies). Useful when operators want chat
	// history trimmed faster than terminal-task retention.
	TaskMessagesDays int `yaml:"task_messages_days" doc:"Days to retain task_messages rows independently of the parent task. Default 0 disables independent pruning, though cascade from task retention still applies; set it to trim chat history faster than terminal tasks."`
	// MemoryChunksDays caps project_memory_chunks regardless of
	// per-class TTL. Default 0 → forever (class TTL only).
	MemoryChunksDays int `yaml:"memory_chunks_days" doc:"Caps the retention of project memory chunks regardless of per-class TTL. Default 0 keeps them forever, subject only to class TTL."`
	// MemoryIngestAuditDays bounds memory_ingest_audit for this
	// project. Zero → daemon default (90). Always-on. §7.3.
	MemoryIngestAuditDays int `yaml:"memory_ingest_audit_days" doc:"Days to retain this project's memory ingest audit. This retention is always on; zero uses the daemon default of 90 days."`
	// MemoryPolicyEvalAllowDays / MemoryPolicyEvalBlockDays bound the
	// firewall's memory_policy_evaluations audit trail for this
	// project. Zero → daemon defaults (allow 30, block 365).
	// Always-on. Drift-mitigation §8.3.
	MemoryPolicyEvalAllowDays int `yaml:"memory_policy_eval_allow_days" doc:"Days to retain allow entries in the firewall's memory policy evaluation audit trail for this project. This retention is always on; zero uses the daemon default of 30 days."`
	MemoryPolicyEvalBlockDays int `yaml:"memory_policy_eval_block_days" doc:"Days to retain block entries in the firewall's memory policy evaluation audit trail for this project. This retention is always on; zero uses the daemon default of 365 days."`
	// MemoryEvictionAuditDays bounds memory_eviction_audit and
	// memory_eviction_runs for this project. Always-on; zero → the
	// daemon default (365d). See config.RetentionConfig.
	MemoryEvictionAuditDays int `yaml:"memory_eviction_audit_days" doc:"Days to retain memory eviction audit records and eviction runs for this project. This retention is always on; zero uses the daemon default of 365 days."`
}

// ProjectChat holds per-project chat/dispatcher configuration.
// ProjectRecording is the per-project opt-in for recorded model exchanges.
type ProjectRecording struct {
	// LLMExchanges records every request/response pair of every agent step
	// at the chat proxy, redacted, one row per model call carrying the whole
	// conversation at that point: a 30-iteration step stores roughly 30x its
	// final context. Export with `vornikctl execution exchanges`.
	LLMExchanges bool `yaml:"llm_exchanges" doc:"When true, records every redacted request/response pair at the chat proxy, one row per model call carrying the whole conversation at that point, so a 30-iteration step stores roughly 30 times its final context. Export the recording with vornikctl execution exchanges."`
}

type ProjectChat struct {
	// SystemPrefix is prepended to the dispatcher's system prompt for any
	// session whose active project is this one. Plain text; newlines are
	// preserved. Empty (default) adds nothing.
	SystemPrefix string `yaml:"system_prefix" doc:"Text prepended to the dispatcher's system prompt for any session whose active project is this one; newlines are preserved. Empty adds nothing."`
}

// ProjectBudget defines soft and hard spending ceilings on LLM usage. All
// values are USD. Soft caps emit a warning log + metric when crossed; hard
// caps block new autonomous work, new chat-tool-driven task creation, and
// the API's POST /tasks. Zero means no limit for that dimension.
type ProjectBudget struct {
	DailySoftUSD   float64 `yaml:"daily_soft_usd" doc:"Daily warning level in USD; reaching it records a soft breach but does not block. 0 means none."`
	DailyHardUSD   float64 `yaml:"daily_hard_usd" doc:"Daily spending cap in USD; once the day's spend reaches it, new work is blocked. 0 means no cap."`
	MonthlySoftUSD float64 `yaml:"monthly_soft_usd" doc:"Monthly warning level in USD; reaching it records a soft breach but does not block. 0 means none."`
	MonthlyHardUSD float64 `yaml:"monthly_hard_usd" doc:"Monthly spending cap in USD; once the month's spend reaches it, new work is blocked. 0 means no cap."`
	// Timezone controls when daily/monthly windows reset. IANA tz string
	// ("Europe/Prague", "America/New_York"). Empty defaults to UTC.
	// Invalid zones fall back to UTC with a warning so a typo in config
	// doesn't silently miscount spend.
	Timezone string `yaml:"timezone" doc:"IANA time zone that controls when daily and monthly budget windows reset, such as Europe/Prague. Empty defaults to UTC; an invalid zone falls back to UTC with a warning."`
	// ReservationEstimateUSD is the per-task headroom claimed against the
	// hard cap at admission, before the task's real spend lands (the
	// reservation-ledger TOCTOU fix, trading-hardening §1). Over-estimating
	// is safe-side — it refuses sooner, never later; the reservation is
	// dropped (settled) when the task terminates and its real cost is what
	// actually counts. Zero falls back to budget.DefaultReservationEstimateUSD.
	// Used when a hard cap is set, and for the cap of an API key, which counts
	// each open task of the key with it (GitHub #1757).
	ReservationEstimateUSD float64 `yaml:"reservation_estimate_usd" doc:"Per-task headroom in USD claimed against the hard cap at admission, before actual spend lands. Zero uses the package default, 1 dollar. An API key's spending cap counts each open task of the key with the same figure. For the project itself it is only meaningful when a hard cap is set, and the reservation is settled when the task ends so its real cost is what counts."`

	// DefaultTaskBudgetUSD is the per-task LIFETIME cost ceiling applied to
	// every task in this project that carries no explicit override. Zero (the
	// default) disables the per-task governor entirely — backward-compatible,
	// today's behaviour. When > 0 the step-boundary governor parks a task
	// AWAITING_INPUT once its cumulative task_llm_usage spend reaches this
	// ceiling, and the pre-flight forecast refuses a task whose predicted run
	// cost alone already exceeds it. See
	// https://docs.vornik.io §3.1.
	DefaultTaskBudgetUSD float64 `yaml:"default_task_budget_usd" doc:"Per-task lifetime cost ceiling in USD applied to every task without an explicit override. Zero disables the per-task governor; when positive, a task that reaches the ceiling is parked awaiting input, and pre-flight refuses a task whose predicted run cost alone exceeds it."`

	// MaxTaskBudgetUSD is an OPTIONAL security ceiling on per-task overrides
	// (mirrors the existing max_factor pattern). When > 0 any per-task
	// budget_usd override — including one set by an admin — is clamped to
	// min(requested, MaxTaskBudgetUSD), so even a compromised admin key can't
	// grant one task an unbounded ceiling. Zero means no clamp.
	MaxTaskBudgetUSD float64 `yaml:"max_task_budget_usd" doc:"Optional security ceiling in USD on per-task budget overrides. When positive, every per-task budget_usd override, including one set by an admin, is clamped to the lower of the request and this value; zero means no clamp."`

	// TaskSoftFraction is the fraction of the effective per-task budget at
	// which the governor emits a warn-only soft-breach signal (Notifier event
	// + metric + log). Zero falls back to DefaultTaskSoftFraction (0.80).
	// Must be in (0, 1] when set.
	TaskSoftFraction float64 `yaml:"task_soft_fraction" doc:"Fraction of the effective per-task budget at which the governor emits a warn-only soft-breach signal through a notifier event, metric, and log. Zero defaults to 0.80; when set it must be greater than 0 and at most 1."`
}

// ProjectAutonomy controls autonomous task creation settings
type ProjectAutonomy struct {
	// Enabled allows the swarm to create tasks autonomously
	Enabled bool `yaml:"enabled" doc:"Allows the swarm to create tasks autonomously."`
	// Goal is the high-level objective the swarm lead works toward.
	// The autonomous loop gives this to the LLM along with current project
	// state so it can decide what to schedule next.
	Goal string `yaml:"goal" doc:"High-level objective the swarm lead works toward. The autonomous loop gives it to the LLM along with current project state so the lead can decide what to schedule next."`
	// MaxTasksPerHour limits autonomous task creation rate
	MaxTasksPerHour int `yaml:"maxTasksPerHour" doc:"Limits autonomous task creation to this many tasks per hour."`
	// AllowedTaskTypes restricts what types of tasks can be created autonomously
	AllowedTaskTypes []string `yaml:"allowedTaskTypes" doc:"Restricts the types of tasks that can be created autonomously."`
	// RequireApproval gates autonomous tasks for manual approval
	RequireApproval bool `yaml:"requireApproval" doc:"Gates autonomous tasks for manual approval."`
	// Observe runs the loop without starting anything: a tick that passes
	// every gate records WOULD_START, with the prompt it would have
	// submitted, and creates no task (GitHub #602; design 11, amendment
	// 2026-11-20). Absent means false, so an existing project keeps acting.
	Observe bool `yaml:"observe" since:"2026.11.8" doc:"Runs the autonomy loop without starting tasks: a tick that passes every gate records WOULD_START with the prompt it would have submitted and creates no task. Absent means false, so an existing project keeps acting."`
	// PollInterval is how often the lead evaluates the project (default "5m")
	PollInterval string `yaml:"pollInterval" doc:"How often the lead evaluates the project, as a duration string. Defaults to 5m."`
	// EvaluateTimeout bounds a single evaluation tick's LLM + DB work.
	// Must be long enough for the lead model to complete a plan — slow
	// local models can take several minutes. Go duration string
	// (e.g. "5m", "15m"). Default "5m". The evaluation context derives
	// from the project loop's shutdown context so SIGTERM cancels
	// in-flight HTTP calls promptly.
	EvaluateTimeout string `yaml:"evaluate_timeout" doc:"Bounds one autonomy evaluation tick's LLM and database work, as a Go duration string such as 5m or 15m. Defaults to 5m; allow enough time for the lead model to finish a plan, especially with slow local models."`
	// PreCheck names a deterministic pre-LLM gate that runs
	// BEFORE the autonomy LLM call. Skips the tick (records as
	// SKIPPED with the gate's reason) without burning an LLM
	// call when conditions fail. Today supports:
	//   - "trading-rth": refuses ticks outside US Eastern
	//     market hours (Mon-Fri 09:30-16:00 ET, no holidays)
	//     OR when the remaining minutes-until-close is less
	//     than the configured PreCheckWorkflowMinDuration. The
	//     latter prevents scheduling a tick whose execution
	//     would drag past close. Calls into the broker MCP's
	//     /caps endpoint to verify reachability — broker down
	//     also skips the tick.
	// Empty disables the gate (existing behaviour).
	PreCheck string `yaml:"preCheck" doc:"Names a deterministic gate that runs before the autonomy LLM call and skips the tick with a reason when its conditions fail, without spending an LLM call. Empty disables the gate."`
	// PreCheckWorkflowMinDuration is the wall-clock buffer the
	// trading-rth pre-check requires between "now" and market
	// close. If less remains, the tick is skipped because the
	// workflow's executor would land orders into a closed
	// market. Go duration string; default "12m" matches the
	// trading workflow's maxWallClock cap.
	PreCheckWorkflowMinDuration string `yaml:"preCheckWorkflowMinDuration" doc:"Wall-clock buffer the market-hours pre-check requires between now and market close; if less remains, the tick is skipped so the workflow does not run past the close. Go duration string; defaults to 12m."`
	// PreCheckAlertAfter is how many consecutive ticks must find a service
	// the pre-check probes unreachable before the operator is alerted
	// (GitHub #1166). Absent or 0 means DefaultPreCheckAlertAfter. Ticks the
	// pre-check refuses for another reason (market closed) do not count.
	PreCheckAlertAfter int `yaml:"preCheckAlertAfter" since:"2027.1.0" doc:"How many consecutive ticks must find a service the pre-check needs unreachable before the operator is alerted. Absent or 0 means 2; at most 100. Ticks skipped for another reason, such as a closed market, do not count. Alerts go to steering_operator_alert."`

	// ContextFilePath is the workspace-relative path the daemon
	// reads when injecting project context into the autonomy
	// lead's prompt. Default ".autonomy/PROJECT_CONTEXT.md" — a
	// hidden namespace so the daemon's bookkeeping doesn't
	// collide with the project's own files. Override per-project
	// when an existing convention is in place.
	//
	// Empty string keeps the default; explicitly set to
	// "PROJECT_CONTEXT.md" to use the legacy root-level path.
	ContextFilePath string `yaml:"contextFilePath" doc:"Workspace-relative path the daemon reads when injecting project context into the autonomy lead's prompt. Empty keeps the default .autonomy/PROJECT_CONTEXT.md; set it to PROJECT_CONTEXT.md to use the legacy root-level path."`

	// Feeds declares the recurring slugs an llm-mode goal rotates
	// through and the cadence each is expected to hold. Optional:
	// a project that omits it behaves exactly as before, and the
	// health surface reports its cadence as "not declared" rather
	// than OK (design §6, the honesty rule).
	//
	// Declaring a feed does NOT schedule it. The lead still picks
	// which slug runs; this is the expectation that picking is
	// measured against. Slug must match the "<slug>: " prefix the
	// goal already uses to correlate a task with its feed.
	//
	// This is the daemon's ONLY machine-readable cadence source.
	// PROJECT_CONTEXT.md and the goal prose stay prose — nothing
	// parses a cadence out of either (manager.go:968 injects the
	// context file as untrusted text).
	Feeds []AutonomyFeed `yaml:"feeds,omitempty"`

	// UserContextFilePath is the workspace-relative path the
	// daemon stamps on agent containers running tasks created
	// with creation_source = USER. ContextFilePath above is
	// the autonomy procedure (narrow, prescriptive); this one
	// is the looser ad-hoc reference the agent should read for
	// user-initiated requests. Default empty — agents fall back
	// to ContextFilePath when no user-specific guidance is
	// configured.
	//
	// Concretely the daemon stamps two env vars on the agent
	// container: VORNIK_TASK_CREATION_SOURCE=USER and
	// VORNIK_USER_CONTEXT_PATH=<resolved path>. Role
	// systemPrompts can branch on those to read the right
	// file (e.g. "If $VORNIK_TASK_CREATION_SOURCE = USER and
	// $VORNIK_USER_CONTEXT_PATH is set, read that file; else
	// read .autonomy/PROJECT_CONTEXT.md").
	//
	// Same path-safety rules as ContextFilePath: absolute paths
	// and `..` segments are rejected.
	UserContextFilePath string `yaml:"userContextFilePath" doc:"Workspace-relative path made available to agent containers for tasks created by a user. Empty falls back to contextFilePath; absolute paths and .. segments are rejected."`

	// DuplicateWindow is how long after a matching task COMPLETES
	// the autonomy scheduler refuses to re-schedule the same
	// (taskType, workflow, normalized prompt) tuple. Default
	// "24h" — appropriate for backlog-style projects where each
	// item is unique. Set to "0" for cron-style projects (e.g.
	// trading) whose autonomy goal deliberately produces the
	// same prompt every tick; the active-task check still
	// prevents two concurrent runs.
	//
	// Go duration string. "0", "0s", or empty-with-explicit-zero
	// disable the completion-window block; the default applies
	// when the field is unset.
	DuplicateWindow string `yaml:"duplicateWindow" doc:"Go duration controlling how long after a matching task completes before the same task type, workflow, and normalized prompt may be scheduled again. Defaults to 24h; set 0 or 0s to disable the completion-window block, while the active-task check still prevents concurrent runs."`

	// Mode selects the autonomy tick's decision engine:
	//   - "llm" (default): the lead model evaluates state +
	//     goal and decides whether to schedule. Best for fuzzy
	//     procedures (multi-portal job hunt, ad-hoc backlogs)
	//     where the right next step isn't a pure function of
	//     a flat list.
	//   - "cron": every tick fires Goal verbatim as the task
	//     prompt. No LLM evaluation, no NO_ACTION path. Best
	//     for deterministic, time-driven loops (trading
	//     windows, scheduled scrapes) where "evaluate" is
	//     dead-weight ceremony. Pre-checks, rate limits,
	//     budgets, and duplicateWindow still apply.
	//   - "backlog": every tick reads the top non-empty,
	//     non-completed line from BacklogFilePath (default
	//     "BACKLOG.md") and fires it as the prompt. Operator
	//     edits the file with normal git workflows;
	//     completion is marked by checking the box (`- [x]`)
	//     so the next tick picks up the next item.
	//
	// Empty defaults to "llm" for backward compat. Unknown
	// values are rejected at registry-load.
	Mode string `yaml:"mode" doc:"Selects the autonomy tick's decision engine: llm (the default) has the lead model evaluate state and goal; cron fires goal verbatim as the task prompt each tick; backlog takes the top non-empty, uncompleted line from backlogFilePath. Unknown values are rejected at registry load; pre-checks, rate limits, budgets, and duplicateWindow still apply in every mode."`

	// BacklogFilePath is the workspace-relative path of the
	// BACKLOG.md-style file consumed when Mode = "backlog".
	// Empty defaults to "BACKLOG.md". Same safety rules as
	// ContextFilePath: absolute paths and `..` segments
	// rejected at resolve time.
	BacklogFilePath string `yaml:"backlogFilePath" doc:"Workspace-relative path of the backlog file read when mode is backlog. Empty defaults to BACKLOG.md; absolute paths and .. segments are rejected."`

	// CronTaskType is the task type assigned to tasks created
	// by Mode="cron" ticks. Empty defaults to the first entry
	// in AllowedTaskTypes (or "task" when that list is empty).
	// The cron path doesn't use an LLM to pick a type, so the
	// operator pins it here.
	CronTaskType string `yaml:"cronTaskType" doc:"Task type assigned to tasks created by cron-mode ticks. Empty uses the first entry in allowedTaskTypes, or task when that list is empty."`

	// WorkflowID names the workflow the Mode="backlog" tick
	// dispatches to (autonomous-development-loop design, Task
	// 6's backlog tick). Empty keeps the existing behaviour of
	// falling back to the project's DefaultWorkflowID. Set this
	// when the backlog procedure needs a different workflow than
	// the project's default (e.g. a lighter-weight review-only
	// workflow for backlog grooming). An id that doesn't resolve
	// to a known workflow is a load-time operator typo: it logs
	// loudly and surfaces as a registry validation warning, but
	// does NOT strip the project. At tick time the autonomy manager
	// re-checks the id against the loaded workflows. If it no longer
	// resolves, the manager SKIPS the tick (the item stays pending)
	// instead of dispatching under the default. Only an EMPTY
	// workflow_id falls through to DefaultWorkflowID.
	WorkflowID string `yaml:"workflow_id" json:"workflowId,omitempty" doc:"Workflow that a backlog-mode tick dispatches to. Empty falls back to the project's defaultWorkflowId; an unknown ID logs and produces a registry validation warning, and at tick time the manager skips the tick and leaves the item pending rather than using the default."`
}

// AutonomyMode* constants enumerate the legal values of
// ProjectAutonomy.Mode. Empty defaults to ModeLLM at resolve
// time; only canonical values are accepted by validation.
const (
	AutonomyModeLLM     = "llm"
	AutonomyModeCron    = "cron"
	AutonomyModeBacklog = "backlog"
)

// AcceptsCallsFrom reports whether a `call_project` step from
// the given caller project should be admitted by this project.
//
// Matching rules (see LLD §4.4):
//   - empty list (default) → false (closed; no cross-project
//     calls accepted).
//   - entry equal to "*" → true (wildcard).
//   - entry equal to callerID → true (exact match).
//   - entry containing '*' or '?' → glob match via
//     path.Match; matches like "team-*" cover any callerID
//     with that prefix.
//
// Designed to be cheap on the hot path — caller passes a single
// string, no allocation in the no-match path beyond the for-
// range itself.
//
// Returns false on nil receiver, empty callerID, or any malformed
// glob pattern (a pattern that fails to compile is treated as a
// non-match rather than crashing the runtime).
// DefaultMaxCallDepth is the fallback cap for inter-project call
// chains when a project's YAML doesn't set maxCallDepth. Eight
// hops is generous for legitimate orchestrator → sub-orchestrator
// patterns and tight enough that a hallucinating LLM fanning out
// "delegate one more time" gets stopped before burning the
// underlying budget. Per-project YAML overrides via maxCallDepth.
const DefaultMaxCallDepth = 8

// EffectiveMaxCallDepth returns the depth cap applicable to chains
// originating from this project. Falls through to
// DefaultMaxCallDepth when MaxCallDepth is zero / negative. Nil
// receiver returns the default — callers that pass an unknown
// project still get the secure-by-default cap.
func (p *Project) EffectiveMaxCallDepth() int {
	if p == nil || p.MaxCallDepth <= 0 {
		return DefaultMaxCallDepth
	}
	return p.MaxCallDepth
}

// CanCall reports whether this project (the caller) is permitted to make
// a call_project call to calleeID. Empty/unset CanCallProjects means
// allow-all (the secure consent decision lives on the callee's
// AcceptCallsFrom); a non-empty list restricts outbound calls to exact +
// glob matches. A nil receiver or empty calleeID is refused.
func (p *Project) CanCall(calleeID string) bool {
	if p == nil || calleeID == "" {
		return false
	}
	if len(p.CanCallProjects) == 0 {
		return true // default: no caller-side restriction
	}
	for _, pat := range p.CanCallProjects {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if pat == "*" || pat == calleeID {
			return true
		}
		if strings.ContainsAny(pat, "*?[") {
			if matched, err := path.Match(pat, calleeID); err == nil && matched {
				return true
			}
		}
	}
	return false
}

func (p *Project) AcceptsCallsFrom(callerID string) bool {
	if p == nil || callerID == "" {
		return false
	}
	for _, pat := range p.AcceptCallsFrom {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if pat == "*" {
			return true
		}
		if pat == callerID {
			return true
		}
		if strings.ContainsAny(pat, "*?[") {
			matched, err := path.Match(pat, callerID)
			if err == nil && matched {
				return true
			}
		}
	}
	return false
}

// AllowsSpawnTemplate reports whether this project is permitted
// to spawn a new project from the named template (LLD §7).
// Returns false on nil receiver, empty template name, or an
// empty AllowSpawn.Templates list (the secure default).
//
// Matching is identical to AcceptsCallsFrom: exact match,
// "*" wildcard, and path.Match-style globs (e.g. "sales-*").
func (p *Project) AllowsSpawnTemplate(template string) bool {
	if p == nil || strings.TrimSpace(template) == "" {
		return false
	}
	for _, pat := range p.AllowSpawn.Templates {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if pat == "*" {
			return true
		}
		if pat == template {
			return true
		}
		if strings.ContainsAny(pat, "*?[") {
			matched, err := path.Match(pat, template)
			if err == nil && matched {
				return true
			}
		}
	}
	return false
}

// Bounds of autonomy.preCheckAlertAfter.
const (
	DefaultPreCheckAlertAfter = 2
	MaxPreCheckAlertAfter     = 100
)

// ResolvePreCheckAlertAfter returns autonomy.preCheckAlertAfter, or its
// default when the project does not set it.
func (p *Project) ResolvePreCheckAlertAfter() int {
	if p == nil || p.Autonomy.PreCheckAlertAfter <= 0 {
		return DefaultPreCheckAlertAfter
	}
	return p.Autonomy.PreCheckAlertAfter
}

// NormalizedAutonomyMode returns the project's autonomy mode
// after defaulting and case-normalising. Always returns one of
// the AutonomyMode* constants for a project that passed
// registry-load validation.
func (p *Project) NormalizedAutonomyMode() string {
	if p == nil {
		return AutonomyModeLLM
	}
	m := strings.ToLower(strings.TrimSpace(p.Autonomy.Mode))
	switch m {
	case AutonomyModeCron, AutonomyModeBacklog:
		return m
	default:
		return AutonomyModeLLM
	}
}

// ResolveBacklogFilePath returns the cleaned workspace-relative
// path of the backlog file for Mode="backlog" projects, or "" if
// the configured value fails the safety check (absolute path,
// `..` traversal). Defaults to "BACKLOG.md" when unset.
func (p *Project) ResolveBacklogFilePath() string {
	if p == nil {
		return ""
	}
	v := strings.TrimSpace(p.Autonomy.BacklogFilePath)
	if v == "" {
		v = "BACKLOG.md"
	}
	if filepath.IsAbs(v) {
		return ""
	}
	cleaned := filepath.Clean(v)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return ""
	}
	// Never into the repository's git directory: the deposit and the tick
	// write this file, and git runs what .git/hooks holds on the host
	// (process-spawn law design §3, git http-backend precondition, 2026-09-26).
	if safepath.HasGitDirSegment(cleaned) {
		return ""
	}
	return cleaned
}

// AutonomyFeed is one declared recurring feed: the prompt-prefix slug
// that identifies its tasks, and how often it is expected to run.
type AutonomyFeed struct {
	// Slug is the "<slug>: " prompt prefix identifying this feed's tasks.
	Slug string `yaml:"slug" doc:"Prompt prefix identifying this feed's tasks, written as the slug followed by a colon and a space."`
	// Cadence is a Go duration string (e.g. "12h", "168h"). Must parse
	// to a strictly positive duration; validated at registry load.
	Cadence string `yaml:"cadence" doc:"Cadence for this autonomy feed, as a Go duration string such as 12h or 168h. It must be strictly positive and is validated at registry load."`
}

// ResolvedFeed is an AutonomyFeed with its cadence parsed. Produced by
// ResolveFeeds after load-time validation has already guaranteed every
// cadence parses and is positive, so callers need no error path.
type ResolvedFeed struct {
	Slug    string
	Cadence time.Duration
}

// ResolveFeeds returns the project's declared feeds with cadences parsed.
// Returns empty (never nil-panics) when no feeds are declared. Any feed
// whose cadence fails to parse is skipped rather than returned as a zero
// cadence — Validate refuses those at load, so reaching this branch means
// the registry was constructed in a test without validation, and a zero
// cadence would make every lag a breach.
func (p *Project) ResolveFeeds() []ResolvedFeed {
	if p == nil || len(p.Autonomy.Feeds) == 0 {
		return nil
	}
	out := make([]ResolvedFeed, 0, len(p.Autonomy.Feeds))
	for _, f := range p.Autonomy.Feeds {
		d, err := time.ParseDuration(strings.TrimSpace(f.Cadence))
		if err != nil || d <= 0 {
			continue
		}
		out = append(out, ResolvedFeed{Slug: strings.TrimSpace(f.Slug), Cadence: d})
	}
	return out
}

// ResolveCronTaskType returns the task type to assign for
// Mode="cron" ticks. Falls back through CronTaskType →
// AllowedTaskTypes[0] → "task" so a minimally-configured cron
// project still produces well-typed work.
func (p *Project) ResolveCronTaskType() string {
	if p == nil {
		return "task"
	}
	if v := strings.TrimSpace(p.Autonomy.CronTaskType); v != "" {
		return v
	}
	for _, t := range p.Autonomy.AllowedTaskTypes {
		if v := strings.TrimSpace(t); v != "" {
			return v
		}
	}
	return "task"
}

// ResolveUserContextFilePath returns the cleaned workspace-
// relative path for USER-initiated task context, or "" when
// none is configured / the configured value fails the safety
// check (absolute path, `..` traversal). Used by the executor
// to stamp VORNIK_USER_CONTEXT_PATH on agent containers; the
// autonomy package has its own copy of this helper for the
// legacy (non-USER) path which must keep its existing default
// fallback.
func (p *Project) ResolveUserContextFilePath() string {
	if p == nil {
		return ""
	}
	v := strings.TrimSpace(p.Autonomy.UserContextFilePath)
	if v == "" {
		return ""
	}
	if filepath.IsAbs(v) {
		return ""
	}
	cleaned := filepath.Clean(v)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return ""
	}
	return cleaned
}

// ProjectMCP configures MCP (Model Context Protocol) servers for a project.
// Tools discovered from these servers are available to the dispatcher and agents.
type ProjectMCP struct {
	// Servers lists the MCP servers to connect to for this project.
	Servers []MCPServerConfig `yaml:"servers"`
	// ToolRateLimits caps how fast individual MCP tools may be invoked
	// — keyed by either the bare tool name (e.g. "place_order") or the
	// "server.tool" form (e.g. "broker.place_order") for disambiguation
	// when two servers expose the same tool name. Empty disables
	// per-tool throttling for this project (existing back-compat
	// behaviour). Defensive ceiling: when the upstream MCP server's
	// own rate limits are slack or absent, this keeps a misbehaving
	// agent from hammering broker.place_order or scraper.web_fetch.
	//
	// Match precedence inside the daemon's MCP client:
	//   1. "server.tool" entry wins (most specific)
	//   2. bare "tool" entry wins next (server-agnostic ceiling)
	//   3. no entry → unlimited (the legacy default)
	//
	// Violations emit vornik_mcp_tool_rate_limited_total{project,
	// server,tool} and return a rate_limit_error to the agent with
	// a Retry-After hint so it can back off / re-queue.
	ToolRateLimits map[string]ToolRateLimitSpec `yaml:"toolRateLimits"`
}

// ToolRateLimitSpec is the per-MCP-tool token-bucket configuration.
// RPS is the sustained rate (tokens added per second); Burst is the
// maximum number of in-flight calls the bucket can hold. Both must
// be > 0 for the spec to be active — a zero or negative value
// disables enforcement (treated the same as "no entry").
type ToolRateLimitSpec struct {
	RPS   int `yaml:"rps" doc:"Sustained calls per second allowed to this tool. Must be above 0, together with burst, for the limit to apply."`
	Burst int `yaml:"burst" doc:"Most calls to this tool the bucket can hold at once. Must be above 0, together with rps, for the limit to apply."`
}

// Enabled reports whether this spec is configured strictly enough
// to actually enforce a limit. Mirrors the keybucket's "rps≤0 OR
// burst≤0 = no limit" contract so callers can pre-filter without
// reaching into the limiter.
func (s ToolRateLimitSpec) Enabled() bool {
	return s.RPS > 0 && s.Burst > 0
}

// MCPServerConfig defines a single MCP server connection.
type MCPServerConfig struct {
	// Name is a unique identifier for this server within the project.
	Name string `yaml:"name" doc:"Unique identifier for this server within the project."`
	// Transport is "stdio" (subprocess) or "sse" (HTTP).
	Transport string `yaml:"transport" doc:"How the server is reached: stdio (a subprocess), sse or streamable-http."`
	// Command is the executable to run (stdio transport only).
	Command string `yaml:"command" doc:"The executable to run for this server, for the stdio transport only."`
	// Args are command-line arguments (stdio transport only).
	Args []string `yaml:"args" doc:"Command-line arguments passed to the server executable, for the stdio transport only."`
	// Env are environment variables for the subprocess (stdio only).
	// Values support ${VAR} expansion from the daemon's environment.
	Env map[string]string `yaml:"env" doc:"Environment variables for the server subprocess, for the stdio transport only, as string key/value pairs. Values support ${VAR} expansion from the daemon's environment."`
	// URL is the SSE endpoint (sse transport only).
	URL string `yaml:"url" doc:"The server's endpoint URL, for the sse and streamable-http transports."`
	// AllowedTools optionally restricts which tools from this server are
	// exposed to the dispatcher and agents. When empty, all tools the
	// server advertises are exposed. When non-empty, only tools whose
	// names are listed are visible in Tools() and callable via Execute().
	//
	// Useful to shrink the LLM's tool catalog when a server advertises
	// many tools the project doesn't need (smaller payload = faster
	// completion and fewer spurious tool-name collisions). Also a
	// per-project scope knob when the same MCP server is used across
	// multiple projects with different intended capabilities.
	AllowedTools []string `yaml:"allowed_tools" doc:"Restricts which tools from this server are exposed to the dispatcher and agents. Empty exposes every tool the server advertises; a non-empty list exposes only the named tools, shrinking the model's tool catalogue and scoping a shared server per project."`
	// TimeoutSeconds overrides the per-request HTTP timeout (SSE /
	// streamable-http) for this server's tool calls. 0 = the 30s
	// default. Raise it for servers with legitimately long-running
	// tools (e.g. scraper web_fetch against slow / anti-bot sites).
	TimeoutSeconds int `yaml:"timeout_seconds" doc:"Overrides the per-request HTTP timeout for this server's tool calls, in seconds, for SSE and streamable HTTP. Zero uses the 30-second default; raise it for servers with legitimately long-running tools."`
	// Auth configures how Vornik authenticates to this server (a bearer or
	// API-key header, OAuth 2.1), or how it hands a stdio subprocess its own
	// upstream credentials. The zero value is mode "none" — byte-for-byte
	// today's unauthenticated behaviour. Credential fields hold
	// `secret://<name>` references, never literals, and every referenced
	// name must appear in this project's permissions.secrets.
	//
	// The identical shape and YAML keys exist on the daemon-level
	// config.MCPServerConfig, so a server is configured the same way whether
	// it is project-scoped or daemon-scoped.
	// See https://docs.vornik.io §4.
	Auth mcpauth.Auth `yaml:"auth,omitempty"`
	// BrokerReadOnly is the operator's declaration that every tool listed
	// in AllowedTools only reads. A broker workflow's role may hold an MCP
	// tool only from a server that declares it (and only a tool the list
	// names), and a mission may call those tools (GitHub #1230), except in an
	// agent-namespace project, where the daemon writes this key itself. The
	// daemon cannot prove an external server is read-only, so
	// the claim is explicit and per server. See the broker design §4.2.
	BrokerReadOnly bool `yaml:"broker_read_only,omitempty" doc:"Declares that every tool listed in allowed_tools only reads, allowing a broker workflow role to hold those listed tools and a mission of the project to call them with nobody watching. A mission may run on a remote model, whose provider then receives what the tools return. In a project an agent administers, missions ignore this key. The daemon cannot verify that an external server is read-only, so the declaration is explicit and per server; unset makes no such declaration."`
	// OperatorAuthored declares that this server serves only content the
	// operator wrote. A broker workflow may declare first_party egress only
	// when every server in its project says so; absent means third party.
	OperatorAuthored bool `yaml:"operator_authored,omitempty" doc:"Declares that this server serves only content the operator wrote. A broker workflow may declare first_party egress only when every server in its project says so; absent means third party."`
	// BrokerWrite declares that the tools in AllowedTools write, and may be
	// called by the daemon to execute a broker action a human approved. No
	// broker role may hold them: an agent never calls a write tool. Mutually
	// exclusive with BrokerReadOnly. See the broker write-actions design §4.2.
	BrokerWrite bool `yaml:"broker_write,omitempty" doc:"Declares that the tools in allowed_tools write and may be called by the daemon to execute a broker action approved by a human. No broker role may hold them and an agent never calls a write tool; this is mutually exclusive with broker_read_only."`
	// GuardedWrites is the operator's statement that the server approves or
	// limits each write itself; the taint gate then leaves its writes alone
	// (GitHub #1289; taint-lineage design 17.3).
	GuardedWrites bool `yaml:"guarded_writes,omitempty" since:"2027.1.0" doc:"States that this server approves or limits each write itself, such as a broker with order limits. With taint_lineage enforce, its writes are then not refused after the task read outside text. Vornik cannot check the statement."`
	// RequireDeclaredTools: see mcp.ServerConfig (GitHub #1290).
	RequireDeclaredTools bool `yaml:"require_declared_tools,omitempty" since:"2027.1.0" doc:"Refuses to register this server while it offers a tool that may change something and allowed_tools is empty. A subscription by name also takes the setting from the daemon's entry."`
	// Account is the label of the account this connection acts as, for an
	// agent-namespace project only (agent-administered design §22.2.1;
	// GitHub #119 item 8). Absent means the default account. The agent load
	// rule checks its form and refuses it in an operator project.
	Account string `yaml:"account,omitempty" doc:"Labels the account this connection acts as, for an agent-namespace project only. Absent uses the default account; the agent load rule checks its form and refuses it in an operator project."`
}

// ProjectMissions limits what the project's missions may start.
type ProjectMissions struct {
	Workflows    []string `yaml:"workflows,omitempty" since:"2027.1.0" doc:"The workflows a mission of this project may start; any other is refused. Empty allows every workflow the project can run. A workflow it starts may still hand work to others."`
	CallProjects []string `yaml:"call_projects,omitempty" since:"2027.1.0" doc:"IDs of the projects that a mission's task running in this project may call with a call_project step. Empty allows none. canCallProjects here and acceptCallsFrom in the called project still apply."`
	MaxOpenTasks int      `yaml:"max_open_tasks,omitempty" since:"2027.1.0" doc:"How many tasks one mission of this project may have open at a time, 1 to 5. 0 or unset means 5."`
	// MaxDraftRounds: GitHub #1344, missions design 10.24.
	MaxDraftRounds int `yaml:"max_draft_rounds,omitempty" since:"2027.1.0" doc:"How many times one mission may work on the comments and failed checks of one draft it opened before each further round waits for your approval, 1 to 10. 0 or unset means 3. Needs forge.issues.open_change_requests."`
}

const maxDraftRounds = 10

// DraftRounds is how many rounds on one draft start without an approval.
func (m ProjectMissions) DraftRounds() int {
	if m.MaxDraftRounds == 0 {
		return 3
	}
	return m.MaxDraftRounds
}

// ProjectPermissions defines project-level access and permissions
type ProjectPermissions struct {
	// Secrets lists secret names this project can access
	Secrets []string `yaml:"secrets" doc:"Lists the names of secrets this project can access."`
	// AllowedTools narrows what the project's roles may use: a tool needs
	// this list and the role's own (GitHub #1275; enforced since 2027.1.0).
	// Read it through ToolAllowlist, never on its own. The doctor's
	// project_tool_list check names the tools it takes from a role.
	AllowedTools []string `yaml:"allowedTools" doc:"Restricts which tools the project's agents can use: a role can use a tool only when this list and its own roles[].permissions.allowedTools in the swarm file both allow it. It gives no role a tool. Entries are tool names, mcp__<server>__<tool>, mcp__<server>__* or mcp__*. Empty means no restriction by the project. memory_search, skill_fetch, current_time, tool_result_read and tool_search are never taken away. The chat assistant and missions are not roles and are not restricted by it. Before 2027.1.0 this list was not enforced."`
	// APIProviders is the project's allowlist of query_api/list_apis
	// provider names (matched against the daemon's gateway.providers
	// config). Unset/empty (nil) means the project may discover + call
	// ALL globally registered providers — the same empty-means-all
	// convention as AllowedTools/AllowedProjects elsewhere. A non-empty
	// list restricts the project to exactly the named providers. This
	// field is currently inert data: dispatcher enforcement lands in a
	// later task (query_api provider-discovery design §4.2).
	APIProviders []string `yaml:"api_providers" doc:"Providers (from the daemon's gateway.providers) the project may list and call with list_apis and query_api. Empty allows every provider, and the daemon logs a warning once per project."`
}

// ToolAllowlist is what role may use in this project: its own list and the
// project's (GitHub #1275). A nil project adds no restriction.
func (p *Project) ToolAllowlist(role SwarmRole) agenttools.Allowlist {
	a := agenttools.Allowlist{Role: role.Permissions.AllowedTools}
	if p != nil {
		a.Project = p.Permissions.AllowedTools
	}
	return a
}

// ProjectValidationError represents a validation error for a project
type ProjectValidationError struct {
	File    string
	Field   string
	Message string
}

func (e ProjectValidationError) Error() string {
	return fmt.Sprintf("project validation error in %s: %s - %s", e.File, e.Field, e.Message)
}

// Validate validates a Project struct
// CompanionPushConfig is a project's companion_push block.
type CompanionPushConfig struct {
	// AllowedCIDRs lists the private ranges (RFC 1918, fc00::/7,
	// 100.64.0.0/10) that pushes for this project's tasks may reach. Empty:
	// public addresses only. List the narrowest range that reaches the
	// front agent.
	AllowedCIDRs []string `yaml:"allowed_cidrs,omitempty" since:"2026.10.1" doc:"Private address ranges, such as RFC 1918, fc00::/7, or 100.64.0.0/10, that pushes for this project's tasks may reach. Empty allows public addresses only; list the narrowest range that reaches the front agent."`
}

// CompanionPushAllowed returns the parsed allowlist, or nil. Validate has
// already refused a malformed or out-of-range entry.
func (p *Project) CompanionPushAllowed() []netip.Prefix {
	if p == nil || len(p.CompanionPush.AllowedCIDRs) == 0 {
		return nil
	}
	out, err := companionpush.ParseAllowedCIDRs(p.CompanionPush.AllowedCIDRs)
	if err != nil {
		return nil
	}
	return out
}

func (p *Project) Validate(filename string) error {
	for _, repo := range p.Forge.Issues.Repos {
		if err := p.validateForgeRepo(repo); err != nil {
			return ProjectValidationError{File: filename, Field: "forge.issues", Message: err.Error()}
		}
	}
	if err := p.Forge.Issues.Validate(); err != nil {
		return ProjectValidationError{File: filename, Field: "forge.issues", Message: err.Error()}
	}

	if p.Retention.MemoryIdleDays < 0 || p.Retention.MemoryIdleDays > 36500 {
		return ProjectValidationError{File: filename, Field: "retention.memory_idle_days", Message: "must be between 0 (365-day default) and 36500"}
	}
	if err := p.Workspace.validate(filename, p.NormalizedAutonomyMode()); err != nil {
		return err
	}
	if err := p.validateProvenanceClone(filename); err != nil {
		return err
	}
	if err := p.validateMemoryMirror(filename); err != nil {
		return err
	}
	if err := p.validateSharedMemory(filename); err != nil {
		return err
	}
	if err := p.validateCompanionHints(filename); err != nil {
		return err
	}
	if _, err := companionpush.ParseAllowedCIDRs(p.CompanionPush.AllowedCIDRs); err != nil {
		return ProjectValidationError{File: filename, Field: "companion_push.allowed_cidrs", Message: err.Error()}
	}
	if p.ID == "" {
		return ProjectValidationError{File: filename, Field: "projectId", Message: "projectId is required"}
	}
	if p.SwarmID == "" {
		return ProjectValidationError{File: filename, Field: "swarmId", Message: "swarmId is required"}
	}
	if p.DefaultWorkflowID == "" {
		return ProjectValidationError{File: filename, Field: "defaultWorkflowId", Message: "defaultWorkflowId is required"}
	}
	if err := validateAPIs(filename, p); err != nil {
		return err
	}
	if p.DefaultPriority < 0 || p.DefaultPriority > 100 {
		return ProjectValidationError{File: filename, Field: "defaultPriority", Message: "must be between 0 and 100"}
	}
	if p.MaxConcurrentTasks < 0 {
		return ProjectValidationError{File: filename, Field: "maxConcurrentTasks", Message: "cannot be negative"}
	}
	if p.Autonomy.MaxTasksPerHour < 0 {
		return ProjectValidationError{File: filename, Field: "autonomy.maxTasksPerHour", Message: "cannot be negative"}
	}
	if n := p.Missions.MaxOpenTasks; n < 0 || n > persistence.MissionMaxOpenTasks {
		return ProjectValidationError{File: filename, Field: "missions.max_open_tasks",
			Message: fmt.Sprintf("must be between 0 and %d (0 means %d)", persistence.MissionMaxOpenTasks, persistence.MissionMaxOpenTasks)}
	}
	if n := p.Missions.MaxDraftRounds; n < 0 || n > maxDraftRounds {
		return ProjectValidationError{File: filename, Field: "missions.max_draft_rounds",
			Message: fmt.Sprintf("must be between 0 and %d (0 means 3)", maxDraftRounds)}
	}
	if n := p.Autonomy.PreCheckAlertAfter; n < 0 || n > MaxPreCheckAlertAfter {
		return ProjectValidationError{File: filename, Field: "autonomy.preCheckAlertAfter",
			Message: fmt.Sprintf("must be between 0 and %d (0 means %d)", MaxPreCheckAlertAfter, DefaultPreCheckAlertAfter)}
	}
	if err := (projectdeps.Manifest{Entries: p.Dependencies}).Validate(); err != nil {
		return ProjectValidationError{File: filename, Field: "dependencies", Message: err.Error()}
	}
	if p.RateLimit.TasksPerMinute < 0 {
		return ProjectValidationError{File: filename, Field: "rate_limit.tasks_per_minute", Message: "cannot be negative"}
	}
	if p.RateLimit.TasksPerHour < 0 {
		return ProjectValidationError{File: filename, Field: "rate_limit.tasks_per_hour", Message: "cannot be negative"}
	}
	if p.Budget.DailySoftUSD < 0 {
		return ProjectValidationError{File: filename, Field: "budget.daily_soft_usd", Message: "cannot be negative"}
	}
	if p.Budget.DailyHardUSD < 0 {
		return ProjectValidationError{File: filename, Field: "budget.daily_hard_usd", Message: "cannot be negative"}
	}
	if p.Budget.MonthlySoftUSD < 0 {
		return ProjectValidationError{File: filename, Field: "budget.monthly_soft_usd", Message: "cannot be negative"}
	}
	if p.Budget.MonthlyHardUSD < 0 {
		return ProjectValidationError{File: filename, Field: "budget.monthly_hard_usd", Message: "cannot be negative"}
	}
	if p.Budget.DailySoftUSD > 0 && p.Budget.DailyHardUSD > 0 && p.Budget.DailySoftUSD > p.Budget.DailyHardUSD {
		return ProjectValidationError{File: filename, Field: "budget.daily_soft_usd", Message: "cannot exceed budget.daily_hard_usd"}
	}
	if p.Budget.MonthlySoftUSD > 0 && p.Budget.MonthlyHardUSD > 0 && p.Budget.MonthlySoftUSD > p.Budget.MonthlyHardUSD {
		return ProjectValidationError{File: filename, Field: "budget.monthly_soft_usd", Message: "cannot exceed budget.monthly_hard_usd"}
	}
	if p.Budget.DefaultTaskBudgetUSD < 0 {
		return ProjectValidationError{File: filename, Field: "budget.default_task_budget_usd", Message: "cannot be negative"}
	}
	if p.Budget.MaxTaskBudgetUSD < 0 {
		return ProjectValidationError{File: filename, Field: "budget.max_task_budget_usd", Message: "cannot be negative"}
	}
	if p.Budget.TaskSoftFraction < 0 || p.Budget.TaskSoftFraction > 1 {
		return ProjectValidationError{File: filename, Field: "budget.task_soft_fraction", Message: "must be in (0, 1]"}
	}
	if p.Budget.MaxTaskBudgetUSD > 0 && p.Budget.DefaultTaskBudgetUSD > p.Budget.MaxTaskBudgetUSD {
		return ProjectValidationError{File: filename, Field: "budget.default_task_budget_usd", Message: "cannot exceed budget.max_task_budget_usd"}
	}
	if err := p.Trading.EntryPolicy.Validate(); err != nil {
		return ProjectValidationError{File: filename, Field: "trading.entry_policy", Message: err.Error()}
	}
	if err := p.Trading.AnalysisEvidence.Validate(); err != nil {
		return ProjectValidationError{File: filename, Field: "trading.analysis_evidence", Message: err.Error()}
	}
	if p.Trading.EntryPolicy.Sleeve && p.Trading.Mode != "paper" {
		return ProjectValidationError{File: filename, Field: "trading.entry_policy.sleeve", Message: "needs trading.mode: paper (sleeves give up the account-wide exposure cap)"}
	}
	if err := p.Trading.HoldRefresh.Validate(p.Trading.EntryPolicy); err != nil {
		return ProjectValidationError{File: filename, Field: "trading.hold_refresh", Message: err.Error()}
	}
	if a := p.Trading.Rules.Authority; a != "" && a != "shadow" && a != "engine" {
		return ProjectValidationError{File: filename, Field: "trading.rules.authority", Message: "must be shadow (the default) or engine"}
	}
	if p.Trading.Rules.RecoveryTrial && (p.Trading.Mode != "paper" || !p.Trading.Rules.EngineDecides()) {
		return ProjectValidationError{File: filename, Field: "trading.rules.recovery_trial", Message: "needs trading.mode: paper and trading.rules.authority: engine"}
	}
	if v := p.Trading.Regime.BlockLongAtScore; v != nil && *v != -1 && *v != -2 {
		return ProjectValidationError{File: filename, Field: "trading.regime.block_long_at_score", Message: "must be -1 (every RISK_OFF read) or -2 (strong RISK_OFF only)"}
	}
	if p.Trading.Caps.MaxPositionUSD < 0 {
		return ProjectValidationError{File: filename, Field: "trading.caps.max_position_usd", Message: "cannot be negative"}
	}
	if p.Trading.Caps.MaxDailyTurnoverUSD < 0 {
		return ProjectValidationError{File: filename, Field: "trading.caps.max_daily_turnover_usd", Message: "cannot be negative"}
	}
	if p.Trading.Caps.MaxOrdersPerHour < 0 {
		return ProjectValidationError{File: filename, Field: "trading.caps.max_orders_per_hour", Message: "cannot be negative"}
	}
	if p.Trading.Caps.MaxOrdersPerMinute < 0 {
		return ProjectValidationError{File: filename, Field: "trading.caps.max_orders_per_minute", Message: "cannot be negative"}
	}
	if p.Trading.Caps.DrawdownCircuitBreakerPct < 0 || p.Trading.Caps.DrawdownCircuitBreakerPct > 100 {
		return ProjectValidationError{File: filename, Field: "trading.caps.drawdown_circuit_breaker_pct", Message: "must be between 0 and 100"}
	}
	if p.Trading.Caps.DailyLossCircuitBreakerPct < 0 || p.Trading.Caps.DailyLossCircuitBreakerPct > 100 {
		return ProjectValidationError{File: filename, Field: "trading.caps.daily_loss_circuit_breaker_pct", Message: "must be between 0 and 100"}
	}
	if p.Trading.Mode != "" && p.Trading.Mode != "paper" && p.Trading.Mode != "live" {
		return ProjectValidationError{File: filename, Field: "trading.mode", Message: "must be 'paper' or 'live' (or unset)"}
	}
	// Taint-lineage per-project override: hard-error on an invalid value at load
	// (M4), mirroring the daemon-default validation in config.go. Without this a
	// typo like "enfroce" would silently coerce to advisory in EffectiveMode —
	// a project the operator set to enforce would run UNPROTECTED with no error.
	if _, ok := taintlineage.NormalizeMode(p.TaintLineage.Mode); !ok {
		return ProjectValidationError{File: filename, Field: "taint_lineage.mode", Message: "must be 'off', 'advisory', 'enforce' or 'judge' (or unset)"}
	}
	// Webhook sources require a name + a secret. The auth middleware
	// admits unauthenticated webhook requests only when they bear an
	// HMAC signature header; verifying that signature requires a
	// per-source secret, so a source without one would silently
	// degrade the route to "anyone can POST" — matching the audit
	// finding that flagged the previous "all webhooks public" behaviour.
	// GitHub App config: validate the cross-field requirements so a
	// half-filled block fails fast at boot rather than at first
	// delivery. WebhookSecretEnv-without-repos and outbound-creds-
	// without-AppID are the two common misconfig shapes.
	if err := validateUseRegistration(filename, p); err != nil {
		return err
	}
	if err := validateInstanceAppKey(filename, p); err != nil {
		return err
	}
	if g := p.GitHubApp; !g.UseRegistration && (g.WebhookSecretEnv != "" || g.AppID != 0 || g.PrivateKeyPath != "" || g.InstallationID != 0 || len(g.RepoAllowlist) > 0) {
		if strings.TrimSpace(g.WebhookSecretEnv) == "" {
			return ProjectValidationError{File: filename, Field: "github_app.webhook_secret_env", Message: "required when any github_app field is set"}
		}
		if len(g.RepoAllowlist) == 0 {
			return ProjectValidationError{File: filename, Field: "github_app.repo_allowlist", Message: "must contain at least one repo (defensive deny-all default)"}
		}
		// Outbound is all-or-nothing: setting one of (AppID,
		// PrivateKeyPath, InstallationID) requires all three.
		set := 0
		if g.AppID != 0 {
			set++
		}
		if strings.TrimSpace(g.PrivateKeyPath) != "" {
			set++
		}
		if g.InstallationID != 0 {
			set++
		}
		if set != 0 && set != 3 {
			return ProjectValidationError{
				File:    filename,
				Field:   "github_app",
				Message: "app_id, private_key_path, and installation_id must all be set together (or all be empty for inbound-only mode)",
			}
		}
	}
	// Forge config: a known provider, and (for an explicit github forge block)
	// the App credential trio all-or-nothing — so a half-filled block fails fast
	// at boot rather than at first publish. The back-compat path (no forge block,
	// top-level github:) is already validated by the github_app rules above.
	if prov := strings.TrimSpace(p.Forge.Provider); prov != "" {
		// Only a provider this binary implements (GitHub #1133): a
		// named-but-unbuilt one used to validate and fail at the first event.
		if !forge.Built(prov) {
			return ProjectValidationError{File: filename, Field: "forge.provider", Message: fmt.Sprintf("provider %q is not built into this binary (built: %s)", prov, strings.Join(forge.BuiltProviders(), ", "))}
		}
		if prov == forge.ProviderGitLab {
			if field, msg := p.Forge.GitLab.validate(); field != "" {
				return ProjectValidationError{File: filename, Field: field, Message: msg}
			}
		}
		if prov == forge.ProviderGitHub {
			g := p.Forge.GitHub
			// An explicit nested github block must be complete; if it's empty we
			// fall back to the top-level github: block at resolve time, so only a
			// partially-filled nested block is an error here.
			set := 0
			if g.AppID != 0 {
				set++
			}
			if strings.TrimSpace(g.PrivateKeyPath) != "" {
				set++
			}
			if g.InstallationID != 0 {
				set++
			}
			if set != 0 && set != 3 {
				return ProjectValidationError{File: filename, Field: "forge.github", Message: "app_id, private_key_path, and installation_id must all be set together"}
			}
		}
	}
	// A trigger path that ingestion excludes can NEVER fire. Rejected at load
	// rather than left as a quiet no-op: a control that silently never fires is
	// the same defect the workflow loader rejects a `gates:` block on a system
	// step for, and it is worth catching in the one place an operator will see
	// it. Design: 2026-09-08-forge-ci-outcomes-design.md §14.2.
	if watched := p.Forge.CI.WorkflowPaths; len(watched) > 0 {
		for _, trig := range p.Forge.CI.TriggerWorkflowPaths {
			if !slices.Contains(watched, trig) {
				return ProjectValidationError{
					File:  filename,
					Field: "forge.ci.trigger_workflow_paths",
					Message: fmt.Sprintf("%q is not in forge.ci.workflow_paths, so it is never ingested and could never trigger; "+
						"add it there, or leave workflow_paths empty to record every workflow", trig),
				}
			}
		}
	}
	// Email config: same all-or-nothing posture as GitHubApp.
	// When any IMAP* field is set, the trio (host/username/password
	// env) must all be present. Outbound SMTP* is independent — its
	// trio (host/username/password env) is all-or-nothing on its own.
	if e := p.Email; e.IMAPHost != "" || e.IMAPUsername != "" || e.IMAPPasswordEnv != "" ||
		e.SMTPHost != "" || e.SMTPUsername != "" || e.SMTPPasswordEnv != "" || e.FromAddress != "" {
		if strings.TrimSpace(e.IMAPHost) == "" {
			return ProjectValidationError{File: filename, Field: "email.imap_host", Message: "required when any email field is set"}
		}
		if strings.TrimSpace(e.IMAPUsername) == "" {
			return ProjectValidationError{File: filename, Field: "email.imap_username", Message: "required when any email field is set"}
		}
		if strings.TrimSpace(e.IMAPPasswordEnv) == "" {
			return ProjectValidationError{File: filename, Field: "email.imap_password_env", Message: "required when any email field is set"}
		}
		// SMTP all-or-nothing.
		smtpSet := 0
		if strings.TrimSpace(e.SMTPHost) != "" {
			smtpSet++
		}
		if strings.TrimSpace(e.SMTPUsername) != "" {
			smtpSet++
		}
		if strings.TrimSpace(e.SMTPPasswordEnv) != "" {
			smtpSet++
		}
		if strings.TrimSpace(e.FromAddress) != "" {
			smtpSet++
		}
		if smtpSet != 0 && smtpSet != 4 {
			return ProjectValidationError{
				File:    filename,
				Field:   "email",
				Message: "smtp_host, smtp_username, smtp_password_env, and from_address must all be set together (or all be empty for inbound-only mode)",
			}
		}
	}
	// ToolRateLimits: negative values are nonsensical and almost
	// certainly a typo; fail at boot rather than silently treating
	// them as "no limit" (which is the runtime behaviour for ≤0,
	// but that's the bypass-by-design path, not what an operator
	// who explicitly wrote -1 meant).
	if err := validateProjectSecretsNamespace(p); err != nil {
		return ProjectValidationError{File: filename, Field: "permissions.secrets", Message: err.Error()}
	}
	// MCP auth blocks: fail at load, not at the first tool call. A malformed
	// block otherwise presents as an unauthenticated request the server
	// rejects — indistinguishable from a permissions problem at the vendor.
	for i, s := range p.MCP.Servers {
		if err := s.Auth.Validate(s.Transport); err != nil {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("mcp.servers[%d].auth", i),
				Message: err.Error(),
			}
		}
		// permissions.secrets is enforced here — an auth block must not
		// reach a credential the project was never granted.
		if err := s.Auth.ValidateSecretGrants(p.Permissions.Secrets); err != nil {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("mcp.servers[%d].auth", i),
				Message: err.Error(),
			}
		}
	}
	for name, spec := range p.MCP.ToolRateLimits {
		if spec.RPS < 0 {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("mcp.toolRateLimits[%q].rps", name),
				Message: "cannot be negative",
			}
		}
		if spec.Burst < 0 {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("mcp.toolRateLimits[%q].burst", name),
				Message: "cannot be negative",
			}
		}
	}
	for i, src := range p.Webhooks.Sources {
		if strings.TrimSpace(src.Name) == "" {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("webhooks.sources[%d].name", i),
				Message: "name is required",
			}
		}
		if strings.TrimSpace(src.Secret) == "" && strings.TrimSpace(src.SecretEnv) == "" {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("webhooks.sources[%d].secret", i),
				Message: "secret or secret_env is required so HMAC verification has something to compare against",
			}
		}
		switch src.Verify {
		case "", WebhookVerifyHMAC, WebhookVerifyGitLabToken:
		case WebhookVerifyStandardWebhooks:
			if sec := strings.TrimSpace(src.Secret); sec != "" && !ValidStandardWebhookSecret(sec) {
				return ProjectValidationError{
					File:    filename,
					Field:   fmt.Sprintf("webhooks.sources[%d].secret", i),
					Message: "a standard_webhooks secret is the signing token: whsec_ followed by a base64 key",
				}
			}
		default:
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("webhooks.sources[%d].verify", i),
				Message: fmt.Sprintf("unknown verify mode %q (want %s, %s or %s)", src.Verify, WebhookVerifyHMAC, WebhookVerifyStandardWebhooks, WebhookVerifyGitLabToken),
			}
		}
		if f := strings.TrimSpace(src.Filter); f != "" && !strings.Contains(f, "${") {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("webhooks.sources[%d].filter", i),
				Message: `filter must reference an event field, e.g. "${action}=opened,labeled"`,
			}
		}
		if msg := validateWebhookSourceRepos(src.Repos); msg != "" {
			return ProjectValidationError{
				File:    filename,
				Field:   fmt.Sprintf("webhooks.sources[%d].repos", i),
				Message: msg,
			}
		}
	}
	// GitHub App token-minting credentials are all-or-nothing.
	if g := p.GitHub; g.AppID != 0 || g.InstallationID != 0 || strings.TrimSpace(g.PrivateKeyPath) != "" {
		if g.AppID == 0 || g.InstallationID == 0 || strings.TrimSpace(g.PrivateKeyPath) == "" {
			return ProjectValidationError{
				File:    filename,
				Field:   "github",
				Message: "app_id, installation_id, and private_key_path are all required when any github field is set",
			}
		}
	}
	return nil
}

// LoadProjects loads all project YAML files from the specified directory
// and attaches any PROJECT.md brief companions found alongside.
func LoadProjects(dir string) (map[string]*Project, error) {
	return loadProjects(dir, nil)
}

// loadProjects is LoadProjects recording each file's outcome into the index
// (nil-safe): accepted files by id, refused files with the decoder's error.
func loadProjects(dir string, index *TreeIndex) (map[string]*Project, error) {
	projects := make(map[string]*Project)

	projectsDir := filepath.Join(dir, "projects")
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return projects, nil // No projects directory is ok
		}
		return nil, fmt.Errorf("failed to read projects directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}

		path := filepath.Join(projectsDir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("failed to read project file %s: %w", name, err)
		}

		// STRICT: a key matching no field is an error, not a silent drop.
		//
		// The hazard is measured and specific. This schema declares the SAME
		// concept under two spellings — `allowed_tools` narrows one MCP
		// server's tools (:1781), `allowedTools` is the agent permission
		// (:1806) — so there is no convention to infer, only two facts to
		// remember. Under lenient decoding, using the wrong one dropped the
		// key and left an EMPTY allowlist, which the MCP gate reads as
		// unrestricted. All 10 shipped configs decode strictly clean, so this
		// costs nothing today.
		//
		// Note what strictness composes with here: a rejected file is SKIPPED,
		// so a typo now removes the whole project rather than silently
		// widening one role's permissions. That is the fail-CLOSED direction
		// and is deliberate — a missing project fails its tasks loudly, while
		// an over-permissive one fails nothing and says nothing.
		//
		// Design: https://docs.vornik.io
		project, err := decodeProject(data)
		if err != nil {
			// Skip files with syntax errors rather than failing the entire
			// registry. A corrupted or hand-edited file should not prevent
			// other projects from loading.
			//
			// DIAGNOSED, not merely reported (2026-09-13). This used to print
			// the decoder's error and nothing else, which is how a ~30-minute
			// outage on 2026-09-10 surfaced as "my project is gone" rather
			// than "the upgrade rejected a key": `field feeds not found in
			// type registry.ProjectAutonomy` does not say that the whole file
			// was skipped, that `assistant` therefore does not exist, or what
			// to do about it. The diagnosis says all three, and distinguishes
			// a misspelt key (fix the line) from a key this binary has never
			// heard of (the config is ahead of the binary — deploy ordering).
			diag := DiagnoseProjectDecodeError(name, data, err)
			fmt.Fprintf(os.Stderr, "vornik/registry: skipping %s\n%s", name, diag.Detail())
			index.reject("project", filepath.Join("projects", name), errors.New(diag.Detail()))
			continue
		}

		// Regime staleness defaults: an operator who sets
		// trading.regime.enabled=true without spelling out every
		// knob should still get a safe verifier behavior rather
		// than a zero-value StaleBehavior ("" is not one of the
		// verifier's recognized modes) or a zero-day staleness
		// window (which would treat every regime read as stale).
		if project.Trading.Regime.StaleBehavior == "" {
			project.Trading.Regime.StaleBehavior = "block_opens"
		}
		if project.Trading.Regime.MaxStalenessDays == 0 {
			project.Trading.Regime.MaxStalenessDays = 3
		}

		// Validate the project
		if err := project.Validate(name); err != nil {
			return nil, err
		}

		// Check for duplicate IDs
		if _, exists := projects[project.ID]; exists {
			return nil, ProjectValidationError{
				File:    name,
				Field:   "projectId",
				Message: fmt.Sprintf("duplicate projectId: %s", project.ID),
			}
		}

		projects[project.ID] = &project
		index.source("project", project.ID, filepath.Join("projects", name))
	}

	if err := checkSleeves(projects); err != nil {
		return nil, err
	}
	if err := attachProjectBriefs(projectsDir, projects); err != nil {
		return nil, err
	}

	return projects, nil
}

// checkSleeves holds the sleeve rules that span projects (GitHub #1160;
// trading strategy catalogue design §3): no symbol in two sleeves, and no
// project with an enabled entry policy outside a sleeve beside one, because
// a sleeve's gates cannot see that project's positions.
func checkSleeves(projects map[string]*Project) error {
	ids := make([]string, 0, len(projects))
	for id := range projects {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	owner := map[string]string{}
	var plain string
	for _, id := range ids {
		ep := projects[id].Trading.EntryPolicy
		if !ep.Enabled {
			continue
		}
		if !ep.Sleeve {
			plain = id
			continue
		}
		for _, s := range ep.AllowedSymbols {
			sym := strings.ToUpper(strings.TrimSpace(s))
			if other, taken := owner[sym]; taken && other != id {
				return ProjectValidationError{File: id, Field: "trading.entry_policy.allowed_symbols",
					Message: fmt.Sprintf("%s is in the sleeves of both %s and %s; a symbol belongs to one sleeve", sym, other, id)}
			}
			owner[sym] = id
		}
	}
	if plain != "" && len(owner) > 0 {
		return ProjectValidationError{File: plain, Field: "trading.entry_policy.sleeve",
			Message: "another project is a sleeve, so every project with an enabled entry policy must be one"}
	}
	return nil
}

// WarnUnknownAPIProviders logs a WARNING (never an error) for every
// (project, provider) pair where a project's permissions.api_providers
// allowlist names a provider absent from knownProviders — the set of names
// currently registered under the daemon's gateway.providers config.
// query_api provider-discovery design §4.3: this is diagnostic only. The
// named provider may simply not be added yet, and a missing name is never
// surfaced to the agent as an error — it is silently filtered out of
// discovery/dispatch at call time (a later task wires that enforcement).
// The daemon must still boot on a stale or typo'd allowlist entry, so this
// function has no error return and is nil-safe on every argument.
//
// projects takes a []*Project (not map[string]*Project) — Registry.ListProjects
// already returns projects sorted by ID as a slice, so the caller passes that
// straight through with no map adapter (Task-2 review finding).
//
// Projects and their allowlist entries are each walked in sorted order so
// output — and therefore test assertions on it — is deterministic, even if
// the caller passes an unsorted slice.
func WarnUnknownAPIProviders(logger zerolog.Logger, projects []*Project, knownProviders map[string]bool) {
	sorted := make([]*Project, 0, len(projects))
	for _, p := range projects {
		if p != nil {
			sorted = append(sorted, p)
		}
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	for _, p := range sorted {
		providers := append([]string(nil), p.Permissions.APIProviders...)
		sort.Strings(providers)
		for _, provider := range providers {
			if knownProviders[provider] {
				continue
			}
			logger.Warn().
				Str("project", p.ID).
				Str("provider", provider).
				Msg("permissions.api_providers names a provider absent from gateway.providers")
		}
	}
}

// attachProjectBriefs scans projectsDir for `*.md` PROJECT.md
// companions, parses each one, and merges the brief into the
// matching *Project. Orphan briefs (PROJECT.md whose projectId
// doesn't match any loaded project) are a hard error so a typo
// surfaces at boot.
//
// Conflict resolution (see web-authoring-ux-design.md):
//   - displayName: brief frontmatter wins when set; else project.yaml.
//   - description: brief preamble wins when non-empty; else project.yaml.
//   - autonomy.goal: project.yaml wins when set; brief fills only when
//     YAML is empty (operational source of truth stays in YAML).
func attachProjectBriefs(projectsDir string, projects map[string]*Project) error {
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to re-read projects directory for briefs: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		path := filepath.Join(projectsDir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read project brief %s: %w", name, err)
		}
		brief, err := ParseProjectMarkdown(data, name)
		if err != nil {
			return err
		}
		project, ok := projects[brief.ProjectID]
		if !ok {
			return ProjectValidationError{
				File:    name,
				Field:   "projectId",
				Message: fmt.Sprintf("PROJECT.md references projectId %q but no project.yaml with that ID was loaded", brief.ProjectID),
			}
		}
		if project.Brief != nil {
			return ProjectValidationError{
				File:    name,
				Field:   "projectId",
				Message: fmt.Sprintf("duplicate PROJECT.md for projectId %q", brief.ProjectID),
			}
		}
		project.Brief = brief
		if brief.DisplayName != "" {
			project.DisplayName = brief.DisplayName
		}
		if brief.Description != "" {
			project.Description = brief.Description
		}
		if strings.TrimSpace(project.Autonomy.Goal) == "" && brief.Goal != "" {
			project.Autonomy.Goal = brief.Goal
		}
	}
	return nil
}

// validateProjectSecretsNamespace applies the agent namespace rule to the
// allowlist itself (agent-administered Vornik design §8.1): an agent project
// lists only <ns>/<NAME>, an operator project lists none of those.
func validateProjectSecretsNamespace(p *Project) error {
	ns, _ := agentns.FromID(p.ID)
	err := mcpauth.CheckNamespace(p.Permissions.Secrets, ns)
	if err != nil && ns != "" {
		// Name the reservation, so an operator whose ID happens to contain
		// "--" learns why (design §5), rather than reading a bare refusal.
		return fmt.Errorf("%w (project IDs containing \"--\" are reserved for agent namespaces; %q reads as namespace %q)", err, p.ID, ns)
	}
	return err
}

// validateSharedMemory refuses memory.shared_with_namespace where it has no
// meaning: an operator project has no namespace, and <ns>--home holds the
// shared memory (part 24 §24.6 S1).
func (p *Project) validateSharedMemory(filename string) error {
	if !p.Memory.SharedWithNamespace {
		return nil
	}
	ns, ok := agentns.FromID(p.ID)
	if !ok {
		return ProjectValidationError{File: filename, Field: "memory.shared_with_namespace", Message: "only an agent project can share its namespace's memory"}
	}
	if p.ID == agentns.ID(ns, "home") {
		return ProjectValidationError{File: filename, Field: "memory.shared_with_namespace", Message: "the home project holds the shared memory; set this on the projects that share it"}
	}
	return nil
}

// MemoryProject is the project whose memory this project's tasks read and
// write (part 24 §24.6 S2).
func (p *Project) MemoryProject() string {
	if p == nil {
		return ""
	}
	return agentns.MemoryProject(p.ID, p.Memory.SharedWithNamespace)
}
