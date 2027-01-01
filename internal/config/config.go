// Package config provides configuration loading and validation for vornik.
package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/imageref"
	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/mediakind"
)

// Config represents the top-level vornik configuration.
// NamedSecret is an operator-declared credential injected into agent
// containers, gated by project. Value is ${VAR}-expanded at config load.
type NamedSecret struct {
	// Name is the environment variable name the agent sees (e.g. BROKER_API_KEY).
	Name string `yaml:"name" json:"name" doc:"Environment variable name the agent sees for this secret."`
	// Value is the secret. Use ${VAR} to pull it from the daemon environment
	// rather than committing plaintext to YAML.
	Value string `yaml:"value" json:"value" doc:"The secret's value. Write ${VAR} to take it from the daemon's environment instead of storing it in the file."`
	// AllowedProjects scopes injection. Empty = every project (all-access,
	// matching the AllowedTools convention); otherwise only the listed
	// projects' agents receive the value.
	AllowedProjects []string `yaml:"allowed_projects" json:"allowed_projects" doc:"Projects whose agents receive this secret. Empty: every project."`
}

// SteeringOperatorAlertConfig names a single operator chat recipient to alert
// when an ownerless autonomy task enters a steering state (the chat/DM
// notifier can only reach chat-originated tasks). Empty Channel disables it.
type SteeringOperatorAlertConfig struct {
	// Channel is the conversation channel to alert ("telegram"/"slack"/"email").
	Channel string `yaml:"channel" json:"channel" doc:"Channel the alert is sent on: \"telegram\", \"slack\" or \"email\"."`
	// Session is the native session id within that channel (e.g. a Telegram chat_id).
	Session string `yaml:"session" json:"session" doc:"The channel's own conversation ID the alert is sent to, for example a chat ID."`
	// Address is the email recipient, required only when Channel == "email".
	Address string `yaml:"address" json:"address" doc:"Email recipient for the alert. Required only when channel is \"email\"."`
}

// RegistryConfig is the deployed-tree loading policy — loader-validator
// agreement design §13.1.
type RegistryConfig struct {
	// RefuseStartOnRejectedProject makes a file the loader could not read a
	// FATAL boot error instead of a dark project.
	//
	// DEFAULT FALSE, and the default is the decision. At boot there is no
	// last-known-good to keep, so refusing turns one dark project into a dark
	// deployment — a larger outage than the one it prevents. A degraded boot is
	// not silent: the loader prints the skew diagnosis and the
	// project_config_skew doctor check reports it at ERROR.
	//
	// It exists as a key because that judgement is not universal. A regulated
	// deployment may prefer a daemon that does not start over one serving a
	// configuration it cannot fully load, and that is the kind of thing such a
	// customer states in advance rather than discovers.
	//
	// The RELOAD refusal (§12) is unconditional by contrast, and the asymmetry
	// is deliberate: there, refusing can never leave the operator worse off,
	// because the running configuration keeps serving.
	RefuseStartOnRejectedProject bool `yaml:"refuse_start_on_rejected_project" json:"refuse_start_on_rejected_project" doc:"Refuse to START when a deployed config file cannot be loaded, instead of starting with that project dark. Default false."`
}

// ClusterConfig holds cluster-diagnostics knobs. ExpectedEndpoints declares
// externals the daemon can't infer from its own profile (notably the public
// webhook ingress URL) so the cluster monitor + `vornikctl cluster check` can
// validate they're reachable and correctly configured. Empty = monitor only
// the config-derived endpoints.
type ClusterConfig struct {
	ExpectedEndpoints []ExpectedEndpointConfig `yaml:"expected_endpoints" json:"expected_endpoints" doc:"Endpoints the cluster should expose, validated by the cluster monitor and cluster check."`
	// MonitorIntervalSeconds is the continuous-monitor probe cadence. 0 → 30s.
	MonitorIntervalSeconds int `yaml:"monitor_interval_seconds" json:"monitor_interval_seconds" doc:"Cluster endpoint monitor probe interval in seconds. 0 means 30."`
}

// ExpectedEndpointConfig is one operator-declared endpoint to validate.
type ExpectedEndpointConfig struct {
	Name string `yaml:"name" json:"name" doc:"A name for this endpoint, used in the cluster monitor's and the cluster check's reports."`
	URL  string `yaml:"url" json:"url" doc:"The endpoint's URL, which the cluster monitor and the cluster check probe."`
	Kind string `yaml:"kind" json:"kind" doc:"https | readyz | mtls-relay | db"`
}

// ControlPlaneConfig holds control-plane worker knobs (LLD 2026-07-08-control-
// plane-self-healing-design). Self-healing is opt-in: when enabled AND a
// diagnose LLM is wired, a sustained per-project failed-rate breach
// auto-invokes the Diagnoser and files a review-only diagnosis proposal (and
// the Tune worker yields the failed-rate signal to it). Default false leaves
// the generic Tune failed-rate proposal behaviour unchanged.
type ControlPlaneConfig struct {
	SelfHealEnabled bool `yaml:"self_heal_enabled" json:"self_heal_enabled" doc:"Auto-run the diagnoser on a sustained per-project failed-rate breach and file a review-only diagnosis proposal. Opt-in; default false."`
	// SystemProjectID, when set, is never self-diagnosed (loop-safety). In the
	// current architecture the diagnoser is a synchronous in-daemon LLM call
	// that spawns no task/execution, so it cannot feed the failed-rate metric —
	// this is defensive and normally left empty.
	SystemProjectID string `yaml:"system_project_id" json:"system_project_id" doc:"Project id the self-healer must never diagnose (loop-safety). Usually empty."`
	// MaxIncidentsPerHour globally caps auto-opened incidents (0 → default 3).
	MaxIncidentsPerHour int `yaml:"max_incidents_per_hour" json:"max_incidents_per_hour" doc:"Global cap on self-heal incidents opened per rolling hour. 0 means 3."`

	// CostTuningEnabled turns on the propose-only cost/quality prompt-token-
	// budget detector (LLD 2026-07-21-cost-quality-tuning-loop). It files
	// human-gated DRAFT proposals only; it never applies. Opt-in; default false.
	CostTuningEnabled bool `yaml:"cost_tuning_enabled" json:"cost_tuning_enabled" doc:"Enable the propose-only cost/quality prompt-token-budget detector (files review-only DRAFT proposals). Opt-in; default false."`

	// CostTuningCanary configures the cost/quality canary + regression
	// auto-rollback guard (LLD 2026-07-24-cost-quality-canary-rollback §D). After
	// a cost-tuning config proposal is APPLIED, it opens a canary on the affected
	// (swarm, role), compares a pre-apply baseline to a post-apply window, and on
	// a statistically-guarded regression AUTO-ROLLS-BACK + marks the proposal
	// REGRESSED + opens a cooldown. Ships OFF; live-reloadable; trading excluded.
	CostTuningCanary CostTuningCanaryConfig `yaml:"cost_tuning_canary" json:"cost_tuning_canary" doc:"Cost/quality canary + regression auto-rollback guard: after an applied cost-tuning proposal, watch quality and auto-roll-back a regression. Opt-in; default off."`

	// CostTuningAutoApply configures Phase 4 auto-apply (LLD
	// 2026-07-24-cost-quality-auto-apply §D). It auto-approves+acks+applies a
	// DRAFT cost-quality-detector proposal ONLY when its (swarm,role,knob) has
	// >=K canary-PASSED applies AND the most-recent apply was human (M=1
	// re-seed). Leader-gated; crosses the no-silent-mutation line. Ships OFF;
	// empty allow-list = NONE (safety inversion); requires the canary guard.
	CostTuningAutoApply CostTuningAutoApplyConfig `yaml:"cost_tuning_auto_apply" json:"cost_tuning_auto_apply" doc:"Cost/quality Phase-4 auto-apply: auto-apply a proven-safe (>=K passed canaries, M=1) cost-tuning proposal without a human. Opt-in; default off; empty swarms allow-list means NONE; requires cost_tuning_canary.enabled."`
}

// CostTuningAutoApplyConfig is the Phase-4 auto-apply tuning surface (design §3
// D3). Ships enabled:false with an EMPTY swarms allow-list that means NONE (a
// safety inversion vs the canary guard's empty=all, because auto-apply ACTS
// rather than just watches). K (MinPassedCanaries) is floored at 1 by Validate.
type CostTuningAutoApplyConfig struct {
	// Enabled gates the whole worker. False (default) => no auto-apply.
	// Live-reloadable + re-checked at apply time. Also requires the canary guard
	// (cost_tuning_canary.enabled) to be on — auto-apply without the rollback net
	// is refused (design D4).
	Enabled bool `yaml:"enabled" json:"enabled" doc:"Enable cost/quality Phase-4 auto-apply. Opt-in; default false. Live-reloadable, re-checked at apply time. Also requires cost_tuning_canary.enabled."`
	// Swarms is the per-swarm allow-list. EMPTY MEANS NONE (safety inversion):
	// auto-apply is opt-in per swarm, so a fresh deploy auto-applies nothing even
	// with enabled:true.
	Swarms []string `yaml:"swarms" json:"swarms" doc:"Per-swarm allow-list for auto-apply. EMPTY MEANS NONE (safety inversion) — auto-apply is opt-in per swarm."`
	// MinPassedCanaries is K: the number of prior canary-PASSED applies a
	// (swarm,role,knob) needs before it is trusted for auto-apply. 0 => 2;
	// Validate floors it at 1 (0 would auto-apply an unproven knob).
	MinPassedCanaries int `yaml:"min_passed_canaries" json:"min_passed_canaries" doc:"K: prior canary-PASSED applies a knob needs before auto-apply. 0 means 2; must be >= 1."`
	// ScanInterval is the worker's tick cadence. Empty => 15m.
	ScanInterval string `yaml:"scan_interval" json:"scan_interval" doc:"Auto-apply worker scan interval (Go duration). Empty means 15m."`
}

// ResolvedCostTuningAutoApply is CostTuningAutoApplyConfig with defaults filled.
type ResolvedCostTuningAutoApply struct {
	Enabled           bool
	Swarms            []string
	MinPassedCanaries int
	ScanInterval      time.Duration
}

// Resolved fills defaults (K=2, scan 15m). Assumes Validate vetted the strings.
func (c CostTuningAutoApplyConfig) Resolved() ResolvedCostTuningAutoApply {
	k := c.MinPassedCanaries
	if k < 1 {
		k = 2
	}
	return ResolvedCostTuningAutoApply{
		Enabled:           c.Enabled,
		Swarms:            c.Swarms,
		MinPassedCanaries: k,
		ScanInterval:      parseDurationOr(c.ScanInterval, 15*time.Minute),
	}
}

// Validate rejects a non-positive K (0 is legal — it resolves to the default 2;
// a NEGATIVE value is the error) and an unparseable/non-positive scan_interval.
// Note the K floor: even the default resolves to >= 1, so an unproven knob
// (0 passed canaries) is never auto-applied.
func (c CostTuningAutoApplyConfig) Validate() error {
	if c.MinPassedCanaries < 0 {
		return fmt.Errorf("control_plane.cost_tuning_auto_apply.min_passed_canaries must be >= 0 (0 resolves to the default 2), got %d", c.MinPassedCanaries)
	}
	if c.ScanInterval != "" {
		d, err := time.ParseDuration(c.ScanInterval)
		if err != nil {
			return fmt.Errorf("control_plane.cost_tuning_auto_apply.scan_interval: invalid duration %q: %w", c.ScanInterval, err)
		}
		if d <= 0 {
			return fmt.Errorf("control_plane.cost_tuning_auto_apply.scan_interval must be positive, got %q", c.ScanInterval)
		}
	}
	return nil
}

// CostTuningCanaryConfig is the cost/quality canary guard's tuning surface
// (design 2026-07-24 §8). Ships enabled:false. Duration fields are Go-duration
// strings ("15m", "168h"); Resolved() fills any omitted field with its design
// default and Validate() rejects unparseable/incoherent values at load.
type CostTuningCanaryConfig struct {
	// Enabled gates the whole guard. False (default) => no discovery, no
	// evaluation, no rollback. Live-reloadable + re-checked at trip time.
	Enabled bool `yaml:"enabled" json:"enabled" doc:"Enable the cost/quality canary + regression auto-rollback guard. Opt-in; default false. Live-reloadable and re-checked at trip time."`
	// Swarms is the per-swarm rollout allow-list; empty means all non-trading
	// swarms. Consulted at discover AND trip time.
	Swarms []string `yaml:"swarms" json:"swarms" doc:"Per-swarm allow-list for the canary guard; empty means every swarm the canary covers by default. Consulted at discover and trip time."`
	// ScanInterval is the guard's tick cadence. Empty => 15m.
	ScanInterval string `yaml:"scan_interval" json:"scan_interval" doc:"Canary guard scan/tick interval (Go duration). Empty means 15m."`
	// Window (W) is both the baseline look-back and the post-apply watch window.
	// Empty => 168h.
	Window string `yaml:"window" json:"window" doc:"Canary baseline look-back and post-apply watch window W (Go duration). Empty means 168h."`
	// MinSamples is the per-window A1 min-sample floor. 0 => 20.
	MinSamples int `yaml:"min_samples" json:"min_samples" doc:"Per-window A1 (step-tier) min-sample floor. 0 means 20."`
	// A2MinSamples is the per-series A2 min-sample floor. 0 => 10.
	A2MinSamples int `yaml:"a2_min_samples" json:"a2_min_samples" doc:"Per-series A2 (task-tier) min-sample floor. 0 means 10."`
	// A2Subwindows is how many equal sub-windows the A2 backstop must find
	// sustained regression across. 0 => 4.
	A2Subwindows int `yaml:"a2_subwindows" json:"a2_subwindows" doc:"Number of equal sub-windows the A2 backstop must find regression sustained across. 0 means 4."`
	// MarginA1 is the A1 quality-rate drop margin. 0 => 0.05.
	MarginA1 float64 `yaml:"margin_a1" json:"margin_a1" doc:"A1 quality-rate drop margin that trips a regression. 0 means 0.05. Must be < margin_a2."`
	// MarginA2 is the (larger) A2 quality-rate drop margin. 0 => 0.10.
	MarginA2 float64 `yaml:"margin_a2" json:"margin_a2" doc:"A2 (task-tier) quality-rate drop margin (larger than margin_a1). 0 means 0.10."`
	// MarginCost is the EffectiveCost increase margin. 0 => 0.15.
	MarginCost float64 `yaml:"margin_cost" json:"margin_cost" doc:"EffectiveCost increase margin that trips a cost regression. 0 means 0.15."`
	// Cooldown is the per-(swarm,role,knob) suppression after a regressed
	// rollback. Empty => 336h.
	Cooldown string `yaml:"cooldown" json:"cooldown" doc:"Per-(swarm,role,knob) detector cooldown after a regressed rollback (Go duration). Empty means 336h."`
	// MaxCanaryAge force-closes an open canary older than this to
	// insufficient_data so the detector is never frozen. Empty => 336h.
	MaxCanaryAge string `yaml:"max_canary_age" json:"max_canary_age" doc:"Failsafe: an open canary older than this force-closes to insufficient_data (Go duration). Empty means 336h."`
}

// ResolvedCostTuningCanary is CostTuningCanaryConfig with every omitted field
// filled with its design default and durations parsed. The container hands these
// concrete values to the guard worker.
type ResolvedCostTuningCanary struct {
	Enabled      bool
	Swarms       []string
	ScanInterval time.Duration
	Window       time.Duration
	MinSamples   int
	A2MinSamples int
	A2Subwindows int
	MarginA1     float64
	MarginA2     float64
	MarginCost   float64
	Cooldown     time.Duration
	MaxCanaryAge time.Duration
}

func parseDurationOr(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}
	return def
}

// Resolved fills defaults (design §8) and parses durations. Assumes Validate has
// already vetted the strings; an unparseable duration falls back to its default.
func (c CostTuningCanaryConfig) Resolved() ResolvedCostTuningCanary {
	posOr := func(v, def int) int {
		if v > 0 {
			return v
		}
		return def
	}
	fOr := func(v, def float64) float64 {
		if v > 0 {
			return v
		}
		return def
	}
	return ResolvedCostTuningCanary{
		Enabled:      c.Enabled,
		Swarms:       c.Swarms,
		ScanInterval: parseDurationOr(c.ScanInterval, 15*time.Minute),
		Window:       parseDurationOr(c.Window, 168*time.Hour),
		MinSamples:   posOr(c.MinSamples, 20),
		A2MinSamples: posOr(c.A2MinSamples, 10),
		A2Subwindows: posOr(c.A2Subwindows, 4),
		MarginA1:     fOr(c.MarginA1, 0.05),
		MarginA2:     fOr(c.MarginA2, 0.10),
		MarginCost:   fOr(c.MarginCost, 0.15),
		Cooldown:     parseDurationOr(c.Cooldown, 336*time.Hour),
		MaxCanaryAge: parseDurationOr(c.MaxCanaryAge, 336*time.Hour),
	}
}

// Validate rejects unparseable durations, non-positive/negative numeric knobs,
// margins outside (0,1), and the MarginA1 >= MarginA2 incoherence (design §4.2:
// MarginA1 < MarginA2). Empty/zero fields are legal — they resolve to defaults.
func (c CostTuningCanaryConfig) Validate() error {
	for name, s := range map[string]string{
		"scan_interval": c.ScanInterval, "window": c.Window,
		"cooldown": c.Cooldown, "max_canary_age": c.MaxCanaryAge,
	} {
		if s == "" {
			continue
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("control_plane.cost_tuning_canary.%s: invalid duration %q: %w", name, s, err)
		}
		if d <= 0 {
			return fmt.Errorf("control_plane.cost_tuning_canary.%s must be positive, got %q", name, s)
		}
	}
	for name, v := range map[string]int{
		"min_samples": c.MinSamples, "a2_min_samples": c.A2MinSamples, "a2_subwindows": c.A2Subwindows,
	} {
		if v < 0 {
			return fmt.Errorf("control_plane.cost_tuning_canary.%s must be >= 0, got %d", name, v)
		}
	}
	for name, v := range map[string]float64{
		"margin_a1": c.MarginA1, "margin_a2": c.MarginA2, "margin_cost": c.MarginCost,
	} {
		if v < 0 || v >= 1 {
			return fmt.Errorf("control_plane.cost_tuning_canary.%s must be in [0,1), got %v", name, v)
		}
	}
	r := c.Resolved()
	if r.MarginA1 >= r.MarginA2 {
		return fmt.Errorf("control_plane.cost_tuning_canary.margin_a1 (%v) must be < margin_a2 (%v)", r.MarginA1, r.MarginA2)
	}
	if r.A2Subwindows < 1 {
		return fmt.Errorf("control_plane.cost_tuning_canary.a2_subwindows must be >= 1")
	}
	return nil
}

type Config struct {
	// unresolvedPlaceholders holds the ${VAR} names referenced by config.yaml
	// that were not set in the environment when it was loaded. Populated by
	// LoadFromPath and used by Validate to explain WHY a required field came
	// out empty — the field is present in the file, its placeholder just
	// expanded to nothing. Unexported: diagnostic state, never serialised.
	unresolvedPlaceholders []string
	// credentialCandidates and shadowedCredentials: the ${NAME}s referenced
	// outside the database block, and those whose environment value won
	// over a different stored credential (GitHub #626). Names only.
	credentialCandidates []string
	shadowedCredentials  []string
	// undeclaredKeys: the file's keys the struct does not declare
	// (UnknownKeys, GitHub #869). The decode accepts them silently, so the
	// daemon logs each at startup.
	undeclaredKeys []string

	// SteeringNotificationsEnabled pushes a prompt to the originating
	// chat/DM when a task that was created there enters a steering state
	// (AWAITING_INPUT / AWAITING_APPROVAL), so the operator doesn't have to
	// watch the UI inbox. Default true; set false to silence. See
	// https://docs.vornik.io
	SteeringNotificationsEnabled bool `yaml:"steering_notifications_enabled" json:"steering_notifications_enabled" doc:"Push a chat/DM prompt when a task needs operator steering (input/approval). Default true."`

	// SteeringOperatorAlert is the fallback recipient for steering on
	// ownerless autonomy tasks — those the chat/DM notifier can't reach
	// because no chat originated them. Without it, an autonomy task that
	// parks at AWAITING_APPROVAL notifies nobody and stalls silently. Unset
	// (empty channel) by default, so behaviour is unchanged unless an
	// operator opts in. Gated by SteeringNotificationsEnabled.
	SteeringOperatorAlert SteeringOperatorAlertConfig `yaml:"steering_operator_alert" json:"steering_operator_alert" doc:"Fallback chat recipient alerted when an ownerless autonomy task needs steering (channel/session[/address])."`

	// Cluster holds cluster-diagnostics knobs (expected endpoints to validate,
	// monitor cadence). Optional; empty = config-derived endpoints only.
	Cluster ClusterConfig `yaml:"cluster" json:"cluster" doc:"Cluster-diagnostics: expected endpoints + monitor interval."`

	// ControlPlane holds control-plane worker knobs. Opt-in; the default
	// (self_heal_enabled=false) leaves the Tune detector filing generic
	// failed-rate proposals exactly as before.
	ControlPlane ControlPlaneConfig `yaml:"control_plane" json:"control_plane" doc:"Control-plane worker knobs (self-healing incident detection)."`

	Registry RegistryConfig `yaml:"registry" json:"registry" doc:"Config-tree loading policy (what a rejected project file does at boot)."`

	// InstanceRole is what the operator says this instance is: production,
	// test or dev; empty when unsaid. The companion whoami reports it so a
	// model does not guess the role from the database name (GitHub #1045:
	// a production database with "test" in its name drew a warning on every
	// call).
	InstanceRole string `yaml:"instance_role" json:"instance_role" doc:"What this instance is: production, test or dev. Empty (the default) means unspecified. Reported by the companion whoami tool, which tells models to trust it over the database, project or host name and, when it is unspecified, not to infer a role from those names. Restart to apply." since:"2026.12.4"`

	// NamedSecrets are operator-declared secrets injected into agent
	// containers ONLY for the projects each one allows — a per-secret
	// allowlist so one project's swarm can't bind another's credential. The
	// `value` is ${VAR}-expanded from the daemon environment at config load
	// (so the plaintext stays out of YAML). An empty allowed_projects means
	// "all projects" (mirrors the AllowedTools empty-means-all convention).
	// Distinct from `secrets:` (SecretsConfig) below, which is the leak
	// DETECTOR, not a store.
	NamedSecrets []NamedSecret `yaml:"named_secrets" json:"named_secrets" doc:"Per-secret allowlist of env credentials injected into agent containers, scoped by project."`

	// Doctor holds the tunable numeric bounds of the doctor checks. Every one
	// of them was a Go literal until 2026-09-13; see doctor.go for which
	// bounds are tunable and which deliberately are not.
	Doctor DoctorConfig `yaml:"doctor" json:"doctor"`

	Telemetry TelemetryConfig `yaml:"telemetry,omitempty" json:"telemetry,omitempty" doc:"Anonymous install and project-creation telemetry. Enabled by default; set enabled=false to opt out."`
	Server    ServerConfig    `yaml:"server"`
	Database  DatabaseConfig  `yaml:"database"`
	Storage   StorageConfig   `yaml:"storage"`
	Artifacts StorageConfig   `yaml:"artifacts"`
	Runtime   RuntimeConfig   `yaml:"runtime"`
	Scheduler SchedulerConfig `yaml:"scheduler"`
	Watchdog  WatchdogConfig  `yaml:"watchdog"`
	// EffectiveCost configures the $/success drift monitor.
	EffectiveCost EffectiveCostConfig `yaml:"effective_cost"`
	// Secrets configures the secret-leak detector.
	Secrets   SecretsConfig   `yaml:"secrets"`
	Retention RetentionConfig `yaml:"retention"`

	// AIDisclosure tunes the EU AI Act Art 50(1) notice. Note there is
	// deliberately NO enabled/disabled key — see aidisclosure.Config.
	AIDisclosure aidisclosure.Config `yaml:"ai_disclosure"`

	// WorkspaceIngest governs automatic ingestion of Google Workspace
	// documents. Off by default, and ingest-on-request is unaffected by it.
	// See LLD 2026-07-29-authenticated-mcp-google-workspace-design.md §4.1.
	WorkspaceIngest WorkspaceIngestConfig `yaml:"workspace_ingest" json:"workspace_ingest"`
	Metrics         MetricsConfig         `yaml:"metrics"`
	Tracing         TracingConfig         `yaml:"tracing"`
	Logging         LoggingConfig         `yaml:"logging"`
	API             APIConfig             `yaml:"api"`
	// A2A configures outbound agent-to-agent federation: the peers this
	// instance can consult (each materialised as an agent-callable
	// consult_<name> tool) and the consult guardrails. Inbound A2A (this
	// instance as a published agent) is governed by workflow a2a.publish
	// + the API-key layer, not here. See
	// https://docs.vornik.io
	A2A A2AConfig `yaml:"a2a,omitempty" json:"a2a,omitempty" doc:"Outbound A2A federation: consultable peer instances + consult guardrails."`
	// Trading configures the daemon side of the broker→daemon
	// trading audit channel — specifically the HMAC request-auth
	// guarding the /api/v1/internal/trading-* endpoints. Empty
	// (Auth.Enabled=false) keeps today's bearer-only behaviour.
	Trading  TradingConfig  `yaml:"trading" json:"trading"`
	Chat     ChatConfig     `yaml:"chat"`
	Autonomy AutonomyConfig `yaml:"autonomy"`
	Telegram TelegramConfig `yaml:"telegram"`
	Memory   MemoryConfig   `yaml:"memory"`
	// Instinct configures the continuous-learning instinct layer
	// (migrations 85/86). Opt-in, off by default — with it disabled
	// the daemon never constructs the extraction worker and behaviour
	// is byte-for-byte today's. See
	// https://docs.vornik.io
	Instinct InstinctConfig `yaml:"instinct"`
	// Intentjudge configures the two-tier risk judge. Empty leaves
	// both tiers wired with sensible defaults — operators only
	// need to override when pinning a specific LLM refiner model.
	Intentjudge IntentjudgeConfig `yaml:"intentjudge"`
	// MCP declares MCP (Model Context Protocol) servers visible at the
	// daemon level. This block is PURELY a discovery surface: the
	// servers listed here populate /api/v1/mcp/servers and /ui/mcp so
	// operators can see what's installed without pulling each
	// project's YAML. Daemon-level entries do NOT silently get
	// granted to projects — agents still see only the MCP servers
	// their PROJECT's mcp.servers block declares. The separation is
	// intentional: operators who want a daemon-level server exposed
	// to a given project must add it to that project's mcp.servers
	// list explicitly. Same shape as the per-project block, so
	// operators can copy entries either direction.
	MCP MCPConfig `yaml:"mcp"`
	// Admin gates the daemon-level admin UI surface (`/ui/admin/*`).
	// Disabled by default — slice 1 of admin-ui-design.md ships the
	// gate dark so the new routes return 404 (not 403) until an
	// operator opts in.
	Auth  AuthSettings `yaml:"auth"`
	Admin AdminConfig  `yaml:"admin"`
	// Voice configures the local STT + TTS providers used by the
	// Telegram and Slack channel adapters for voice-message round-
	// trip. Empty disables voice across all channels — inbound voice
	// drops through to the legacy attachment path and outbound
	// replies stay text. See https://docs.vornik.io
	Voice VoiceConfig `yaml:"voice"`
	// Media bounds how media attachments travel: how large a raw media
	// file may be when staged into an agent container alongside its
	// (lossy) extraction, and later how much image data may ride on a
	// dispatcher turn. See
	// https://docs.vornik.io
	Media MediaConfig `yaml:"media"`
	// SandboxTools bounds the one-shot tool runs (document rendering, and
	// extraction and voice as they move there) in the pinned agent image:
	// per-feature memory and timeout, and how many run at once. See
	// https://docs.vornik.io §7.
	SandboxTools SandboxToolsConfig `yaml:"sandbox_tools"`
	// Extractors configures the document extractors that need an operator
	// choice: today the whisper model audio extraction runs in the sandbox.
	// See https://docs.vornik.io §7.
	Extractors ExtractorsConfig `yaml:"extractors"`
	// ToolBudget configures dynamic per-role tool-use limits: a planner
	// emits a complexity tier and the daemon scales each role's static
	// VORNIK_MAX_TOOL_ITERATIONS by a config-capped factor. Opt-in, off
	// by default — disabled, Resolve is a passthrough and behaviour is
	// byte-for-byte today's. See
	// https://docs.vornik.io
	ToolBudget ToolBudgetConfig `yaml:"tool_budget"`
	// Node configures role-specialized deployment. Empty / absent →
	// every capability is on, exactly today's single-process behavior.
	// See https://docs.vornik.io §1.
	Node NodeConfig `yaml:"node"`

	// Hosting selects self-hosted (the default) or managed hosting, where the
	// daemon serves customers it is not operated by (GitHub #560; SaaS MVP
	// design 2.2; 18-security-and-tenancy.md "Amendment 2026-10-28 (#560,
	// slice M1a)").
	Hosting HostingConfig `yaml:"hosting" json:"hosting"`
	// Blackbox configures the Autonomy Black Box counterfactual replay
	// engine. Empty → the replay-safe classifier seeds from the curated
	// built-in default (blackbox.DefaultReplaySafeTools). See
	// https://docs.vornik.io § Phase C.
	Blackbox BlackboxConfig `yaml:"blackbox"`
	// Bench marks a benchmark daemon and carries the learning study's
	// bench-only switches (GitHub #809; bench_809.go).
	Bench BenchConfig `yaml:"bench" doc:"Benchmark-instance marker and the learning study's bench-only switches." since:"2026.11.7"`
	// Companion configures the companion endpoint beyond its keys: the
	// OAuth surface for an org-wide connector (GitHub #673;
	// companion_oauth_673.go).
	Companion CompanionConfig `yaml:"companion" doc:"Companion-endpoint settings: the OAuth surface for an org-wide Claude connector." since:"2026.12.2"`
	// Integrations configures the Guided Integrations Hub (task 5.4). See
	// https://docs.vornik.io §6.
	Integrations IntegrationsConfig `yaml:"integrations"`
	// Narrator configures the Narrated Execution worker (task 2.1). See
	// https://docs.vornik.io §5.
	Narrator NarratorConfig `yaml:"narrator"`
	// Composer configures the NL Automation Composer (wizard tier-3).
	// Empty / absent → disabled (Enabled defaults false until the
	// feature completes its soak, design §9). See
	// https://docs.vornik.io §5.4.
	Composer ComposerConfig `yaml:"composer"`
	// Identity is the CE identity core — accounts, channel bindings and
	// key ownership (2026-09-13 plan §2/§4/§5; review R1–R5). Off by
	// default; federated login stays under auth.providers (Enterprise).
	Identity IdentityConfig `yaml:"identity" json:"identity" doc:"CE identity core: user accounts, channel→account linking, key→account ownership."`
	// ConfigAssistant is the configuration and troubleshooting assistant in
	// the control plane (2026-09-13 design). Off by default; enable via the
	// feature doctor so its prerequisites are checked first.
	ConfigAssistant AssistantConfig `yaml:"config_assistant" json:"config_assistant" doc:"Configuration assistant: natural-language config edits filed as reviewable proposals."`
	// Scraper groups daemon-side scraper features (the scraper itself is a
	// separate MCP service). See
	// https://docs.vornik.io
	Scraper ScraperConfig `yaml:"scraper"`
	// Web gates supervised web write actions (form fill+submit) daemon-wide.
	// See https://docs.vornik.io
	Web WebDaemonConfig `yaml:"web"`
	// Broker gates write actions proposed by broker workflows daemon-wide.
	// See https://docs.vornik.io
	Broker BrokerDaemonConfig `yaml:"broker"`
	// AgentAdmin gates the agent admin verbs: an agent configuring Vornik
	// for its user, every widening of its reach approved on the user's
	// approver device. See
	// https://docs.vornik.io
	AgentAdmin AgentAdminConfig `yaml:"agent_admin"`
	// GitHubAppRegistration is the instance's GitHub App, written by the
	// console's one-click create (GitHub #802). See
	// https://docs.vornik.io, "One-click App
	// creation".
	GitHubAppRegistration GitHubAppRegistration `yaml:"github_app_registration" json:"github_app_registration"`
	// GitHubAppRegistrations are further registered Apps (GitHub #975): an
	// install may hold a personal account's App and an organisation's. Read
	// together with the single github_app_registration block through
	// Config.GitHubApps(). See the github-app-channel design, "Several Apps
	// per install".
	GitHubAppRegistrations []GitHubAppRegistration `yaml:"github_app_registrations,omitempty" json:"github_app_registrations,omitempty"`
	// Gateway configures the local API gateway (Kong DB-less) that fronts
	// authenticated third-party HTTP APIs for the query_api tool. See
	// https://docs.vornik.io
	Gateway GatewayConfig `yaml:"gateway" json:"gateway"`
	// TaintLineage governs the daemon-default enforcement mode for
	// taint-lineage tracking of autonomous writes. See
	// https://docs.vornik.io
	TaintLineage TaintLineageConfig `yaml:"taint_lineage" json:"taint_lineage"`
	// Missions switches missions on (GitHub #1230). Off by default. See
	// https://docs.vornik.io, section 10.
	Missions MissionsConfig `yaml:"missions" json:"missions"`
}

// MissionsConfig is the missions switch.
type MissionsConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled" doc:"Run missions: long work with a goal that continues over many turns and restarts, started and steered with vornikctl mission. Default false. Restart to apply." since:"2027.1.0"`
}

// TaintLineageConfig is the daemon-default taint-lineage enforcement policy.
// Per-project overrides live in the project registry (registry.ProjectTaintLineage).
// Audit (recording the taint columns) is ALWAYS on regardless of this value;
// the mode governs only whether a tainted write is parked/refused (D4).
type TaintLineageConfig struct {
	// EnforcementMode is off | advisory (default) | enforce | judge. Validated at load
	// (hard error on any other value, matching how gateway.agent_writes
	// validates its tri-state). Never LLM-settable.
	EnforcementMode string `yaml:"enforcement_mode" json:"enforcement_mode" doc:"Daemon-default taint-lineage enforcement for autonomous writes: off (record only, never park/refuse), advisory (default; record + flag, never park/refuse), enforce (park the opening of a change request for operator review; refuse query_api writes and connected tools that may change something, except on a server declared guarded_writes; comments and reviews are not held), judge (hold what enforce holds, and let the model in judge_model decide first; what it cannot decide is held as in enforce). Per-project overridable. Audit is always recorded regardless. Never LLM-settable."`
	// JudgeModel decides held writes in mode judge (GitHub #1288).
	JudgeModel string `yaml:"judge_model" json:"judge_model" doc:"The model that decides held writes in mode judge. It must be of another model family than the models that do the work, else every held write waits as in enforce. It receives the goal, the action and the outside text the task has read, so a remote model sends them to its provider. No default: the daemon does not start in mode judge without one. Per-project overridable. Never LLM-settable." since:"2027.1.0"`
	// IncludeSubtasks counts for a task what the tasks below it have read
	// (GitHub #1311). A project can add it, not switch it off.
	IncludeSubtasks bool `yaml:"include_subtasks" json:"include_subtasks" doc:"In mode enforce or judge, also hold a task's write when only a task below it read the outside text: a delegated or routed child, or a task it called in another project. advisory marks such a write and holds nothing. Default false: outside missions such a write goes ahead unheld. Recommended for new installations that use enforce or judge. A project can switch it on for itself, not off. Restart to apply. Never LLM-settable." since:"2027.1.0"`
}

// TaintLineageMode validates taint_lineage.enforcement_mode and returns the
// normalized mode (off|advisory|enforce). Empty ≡ advisory (the observe-first
// default); any other value is a hard load error, never a silent fall-through
// (matching gateway.agent_writes). Single validation path for the YAML value +
// the VORNIK_TAINT_LINEAGE_MODE env override.
func (c TaintLineageConfig) TaintLineageMode() (string, error) {
	switch strings.ToLower(strings.TrimSpace(c.EnforcementMode)) {
	case "", "advisory":
		return "advisory", nil
	case "off":
		return "off", nil
	case "enforce":
		return "enforce", nil
	case "judge":
		if strings.TrimSpace(c.JudgeModel) == "" {
			return "", errors.New("taint_lineage.enforcement_mode: judge needs taint_lineage.judge_model")
		}
		return "judge", nil
	default:
		return "", fmt.Errorf("taint_lineage.enforcement_mode: unknown value %q (want off|advisory|enforce|judge)", c.EnforcementMode)
	}
}

// GatewayConfig configures the local API gateway (Kong DB-less) that fronts
// authenticated third-party HTTP APIs. See
// https://docs.vornik.io
type GatewayConfig struct {
	Enabled   bool                      `yaml:"enabled" json:"enabled" doc:"Turn the query_api gateway integration on."`
	Address   string                    `yaml:"address" json:"address" doc:"Base URL the daemon uses to reach the local gateway, e.g. http://127.0.0.1:8010."`
	Token     string                    `yaml:"token" json:"token" doc:"Internal daemon↔gateway key-auth secret (prefer token_file)."`
	TokenFile string                    `yaml:"token_file" json:"token_file" doc:"Path to a file holding the gateway token (preferred over inline token)."`
	Providers map[string]ProviderConfig `yaml:"providers" json:"providers" doc:"Registered API providers the agent may call by name."`
	// AgentWrites is the daemon-wide tri-state policy for query_api writes
	// issued from WITHIN a task (the agent surface), independent of the
	// operator-chat direct path. See AgentWritesMode + LLD
	// 2026-07-22-agent-query-api-write-policy-design.md.
	AgentWrites string `yaml:"agent_writes" json:"agent_writes" doc:"Tri-state policy for query_api writes from task-executing agents: off (default; task-originated writes refused — chat-direct writes unaffected), user (permit only when the task's request-root creation_source is USER, i.e. a human-initiated tree; autonomous/scheduled/route-rooted trees stay read-only), all (any task-originated write permitted). Always AND-gated by the provider's writes_enabled and the gateway route allowlist. 'all' is broad (a prompt-injected autonomous agent can write to every writes_enabled provider) and emits a load-time warning."`
}

// AgentWritesMode validates gateway.agent_writes and returns the
// normalized mode (off|user|all). Single validation path for both the
// YAML value and the VORNIK_GATEWAY_AGENT_WRITES env override: the value
// is trimmed + lowercased, so "User ", "ALL" normalize; empty ≡ off; any
// other value (including "true"/"1"/"yes") is a hard load error, never a
// silent fall-through to off (review I2). LLD
// 2026-07-22-agent-query-api-write-policy-design.md §5.1.
func (c GatewayConfig) AgentWritesMode() (string, error) {
	switch strings.ToLower(strings.TrimSpace(c.AgentWrites)) {
	case "", "off":
		return "off", nil
	case "user":
		return "user", nil
	case "all":
		return "all", nil
	default:
		return "", fmt.Errorf("gateway.agent_writes: unknown value %q (want off|user|all)", c.AgentWrites)
	}
}

// ProviderConfig is one registered upstream provider. The gateway route set is
// the authoritative allowlist; this is a conservative daemon-side pre-filter.
type ProviderConfig struct {
	BasePath       string   `yaml:"base_path" json:"base_path" doc:"Path prefix under the gateway for this provider's routes."`
	AllowedMethods []string `yaml:"allowed_methods" json:"allowed_methods" doc:"HTTP methods permitted; GET/HEAD always allowed, writes require writes_enabled."`
	WritesEnabled  bool     `yaml:"writes_enabled" json:"writes_enabled" doc:"When false (default) only GET/HEAD are permitted regardless of allowed_methods. When true, writes are permitted for query_api calls the operator-chat dispatcher makes directly in its own turn; whether a call executed from WITHIN a task (the agent surface) may also write is governed by the separate daemon-wide gateway.agent_writes policy (off|user|all) — this per-provider flag and gateway.agent_writes are AND-gated, so a write needs BOTH. With gateway.agent_writes: off (the default) task-originated writes stay read-only regardless of this flag."`
	Description    string   `yaml:"description" json:"description" doc:"Human/LLM-facing description of what this provider offers."`
	// Examples surfaces optional endpoint hints via the list_apis dispatcher
	// tool (query_api provider-discovery design §4.1). Omit for well-known
	// public APIs the model already understands; add a couple for internal/
	// custom APIs so the agent can discover how to call them.
	Examples []string `yaml:"examples" json:"examples" doc:"Optional endpoint hints surfaced by list_apis, e.g. \"/geocode/json?address= — geocode an address\". Omit for APIs the model already knows."`

	// Disclosure marks this provider as a human-facing PUBLICATION surface and
	// makes the EU AI Act Art 50(1) notice a precondition of every write.
	Disclosure ProviderDisclosureConfig `yaml:"disclosure" json:"disclosure" doc:"Marks this provider as a human-facing publication surface: writes are refused unless the request body carries the AI-disclosure notice."`
}

// ProviderDisclosureConfig governs Art 50(1) enforcement on a gateway provider
// that publishes to humans — a social platform, a forum, anything where the
// reader is a natural person rather than a machine.
//
// The gateway cannot inject the notice: that would require knowing which field
// of an arbitrary third-party JSON body carries human-facing prose, per provider
// and per route. So it enforces by REFUSAL — the agent composes the content, and
// a write whose content does not carry the notice does not leave the daemon.
// The agent is already instructed to disclose; this makes the instruction a
// control rather than a hope.
//
// Design: https://docs.vornik.io §5
type ProviderDisclosureConfig struct {
	// Required turns the gate on. Default false: every provider that is not a
	// publication surface is unaffected and pays no inspection cost.
	Required bool `yaml:"required" json:"required" doc:"When true, a write to this provider is refused unless the AI-disclosure notice appears in one of content_fields."`

	// ContentFields names the top-level JSON body keys that must carry the
	// notice. Naming them explicitly is what stops the notice being smuggled
	// into a key no reader ever sees. There is deliberately NO default: a
	// silent default would let a misconfigured provider look gated while
	// inspecting the wrong field.
	ContentFields []string `yaml:"content_fields" json:"content_fields" doc:"Top-level JSON body keys that must contain the disclosure, e.g. [\"content\"]. Required when required=true."`

	// Paths limits the gate to the routes that actually publish text, as path
	// prefixes matched against the request path (e.g. ["/posts", "/comments"]).
	//
	// Not every write to a publication surface says anything to a reader: an
	// upvote or a follow carries no content field and no Art 50(1) obligation,
	// and gating it would refuse legitimate work for a duty that does not apply.
	//
	// EMPTY MEANS GATE EVERY WRITE. That is the fail-closed default: a provider
	// that does nothing but publish needs no path list, and forgetting to write
	// one over-enforces rather than under-enforces.
	Paths []string `yaml:"paths" json:"paths" doc:"Path prefixes this gate applies to, e.g. [\"/posts\", \"/comments\"]. Empty gates EVERY write to the provider (fail-closed). Use it to exempt non-publishing writes such as votes or follows."`
}

// ValidateDisclosure rejects a publication-surface provider that would inspect
// nothing. required=true with no usable content_fields is the silent-misconfig
// case: the gate appears armed and passes every write.
func (c GatewayConfig) ValidateDisclosure() error {
	for name, p := range c.Providers {
		if !p.Disclosure.Required {
			continue
		}
		if len(p.Disclosure.ContentFields) == 0 {
			return fmt.Errorf(
				"gateway.providers.%s.disclosure: required=true needs at least one content_fields entry "+
					"(e.g. [\"content\"]) — otherwise the Art 50(1) gate inspects nothing and passes every write",
				name)
		}
		for _, f := range p.Disclosure.ContentFields {
			if strings.TrimSpace(f) == "" {
				return fmt.Errorf(
					"gateway.providers.%s.disclosure.content_fields: contains a blank field name — "+
						"a blank name matches nothing and would silently disarm the Art 50(1) gate",
					name)
			}
		}
	}
	return nil
}

// ScraperConfig groups daemon-side scraper-adjacent behaviour.
type ScraperConfig struct {
	// BlockNotify pushes a proactive Telegram alert when the scraper hits a
	// solvable gate (captcha/login_wall/auth_required) on a curated portal.
	BlockNotify BlockNotifyConfig `yaml:"block_notify"`
	// Screenshot holds the operator ceilings for web_screenshot (GitHub
	// #1059); see scraper_screenshot_1059.go.
	Screenshot ScreenshotCeilingsConfig `yaml:"screenshot"`
}

// WebDaemonConfig gates supervised web write actions daemon-wide (LLD
// 2026-07-21-supervised-web-write-actions). Read-egress is agent-controlled, so
// write authorization is an INDEPENDENT operator gate — this daemon toggle plus
// each project's deny-by-default Web.WriteAllowlist.
//
//	off      — writes refused daemon-wide (default; empty ≡ off).
//	on       — writes permitted, gated by the per-project WriteAllowlist.
//	insecure — bypasses the WriteAllowlist (dev/testing ONLY); every OTHER gate
//	           (human approval, SSRF, request interception, no-evasion) still
//	           applies, each such write is audited insecure_bypass=true. Requires
//	           the separate InsecureAck co-flag so it can't be set by one value.
type WebDaemonConfig struct {
	Writes      string `yaml:"writes" doc:"Web write-action mode: off (default), on (per-project write_allowlist), or insecure (bypass the allowlist — dev only, requires insecure_ack)."`
	InsecureAck bool   `yaml:"insecure_ack" doc:"Must be true to activate web.writes=insecure. A deliberate second flag so the allowlist bypass cannot be enabled by a single value."`

	// SubmitSecret is the daemon↔scraper web_submit capability secret (shared
	// C1 contract). The daemon attaches it as `daemon_auth` on every web_submit
	// MCP call (preview + submit); the scraper (env SCRAPER_WEB_SUBMIT_SECRET)
	// rejects any web_submit whose daemon_auth does not match. This is what stops
	// an agent from calling mcp__scraper__web_submit directly and bypassing the
	// human approval gate — only the daemon knows the secret. Prefer
	// submit_secret_file (a secrets-dir path) over an inline value.
	// json:"-": the resolved secret must never serialize outward via the config
	// API (defense-in-depth alongside the redaction layer).
	SubmitSecret     string `yaml:"submit_secret" json:"-" doc:"Daemon↔scraper web_submit capability secret attached as daemon_auth (prefer submit_secret_file). Required when web.writes is on/insecure."`
	SubmitSecretFile string `yaml:"submit_secret_file" json:"submit_secret_file" doc:"Path to a file holding the web_submit capability secret (preferred over inline submit_secret)."`
}

// ResolvedSubmitSecret returns the daemon↔scraper web_submit capability secret:
// the inline SubmitSecret when set, otherwise the trimmed contents of
// SubmitSecretFile. Returns ("", nil) when neither is configured (the caller
// decides whether that is an error — see Config.Validate). An unreadable
// SubmitSecretFile is a hard error so the daemon fails closed rather than
// booting with the capability secret silently unset.
func (c WebDaemonConfig) ResolvedSubmitSecret() (string, error) {
	if s := strings.TrimSpace(c.SubmitSecret); s != "" {
		return s, nil
	}
	if c.SubmitSecretFile == "" {
		return "", nil
	}
	data, err := os.ReadFile(c.SubmitSecretFile)
	if err != nil {
		return "", fmt.Errorf("web.submit_secret_file %q: %w", c.SubmitSecretFile, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// WritesMode validates web.writes and enforces the insecure co-flag. Returns
// the normalized mode (off|on|insecure) or an error the daemon fails startup on.
func (c WebDaemonConfig) WritesMode() (string, error) {
	switch c.Writes {
	case "", "off":
		return "off", nil
	case "on":
		return "on", nil
	case "insecure":
		if !c.InsecureAck {
			return "", fmt.Errorf("web.writes=insecure requires web.insecure_ack: true")
		}
		return "insecure", nil
	default:
		return "", fmt.Errorf("web.writes: unknown value %q (want off|on|insecure)", c.Writes)
	}
}

// AgentAdminConfig configures the agent admin verbs (agent-administered
// Vornik design §5–§7).
type AgentAdminConfig struct {
	Enabled                 *bool   `yaml:"enabled,omitempty" doc:"Offer the agent admin verbs to agent admin keys on the companion endpoint. On by default: nothing is reachable without an agent admin key, which only an operator mints (vornikctl agent connect) and only after an approver device is paired (vornikctl pair-device). Set false to turn the verbs off, and with them every schedule: the agents' own, and those a broker key proposed."`
	DefaultProjectBudgetUSD float64 `yaml:"default_project_budget_usd" doc:"Monthly budget of a project an agent creates (default 2). Raising a project's budget needs approval on an approver device."`
	NamespaceBudgetUSD      float64 `yaml:"namespace_budget_usd" doc:"Ceiling on the sum of an agent's project budgets until a device approves more (default 10)."`
	AgentImage              string  `yaml:"agent_image" doc:"Runtime image of the roles an agent defines (default the standard agent image)."`
	// Models is the catalogue of models an agent's roles may name
	// (agent-administered design §18.6 item 2). Empty: no model is offered.
	// PrivateAPIHosts are intranet hosts an agent project's approved https
	// API or MCP server may reach on a private address (agent-administered
	// design part 06, §6.7, GitHub #734; §6.8, GitHub #740). Self-hosted only;
	// folded at load. Not renamed when it gained MCP servers: it shipped in
	// 2026.11.5.
	// Since GitHub #403 (§6.12) an item is a string or a mapping
	// (PrivateAPIHost); PrivateHosts() is the parsed list.
	PrivateAPIHosts []PrivateAPIHost   `yaml:"private_api_hosts" doc:"Intranet hosts an agent project's approved API or MCP server may reach on a private (RFC 1918, ULA or CGNAT 100.64.0.0/10) address. Each item is a host name or an IP literal, either with :port; an IPv6 literal takes its port in brackets. Hosts are compared without case or a trailing dot. The URL must be https, and an item with a port covers that port only. An item may instead be a mapping. host is as above. addresses lists CIDRs or addresses: every dial of the host must resolve inside them, public or private. projects lists the agent project IDs the item serves; absent, it serves every agent project, so name projects when more than one agent project exists. A listed host never reaches loopback, link-local or a metadata address, which cannot be listed. Each API or server still needs its approval on an approver device, which records the grant. Read at daemon start. Empty (the default): agent APIs and MCP servers reach public addresses only. Refused under hosting.mode managed."`
	Models          []AgentModelConfig `yaml:"models" doc:"Models an agent's roles may choose (empty, the default: none; every agent role runs on the global agent model). Whether each is local or remote is computed from where the chat router sends it: local only for an HTTP endpoint on a loopback or private address. A role on a remote model needs approval on an approver device, once per destination (sub-provider and endpoint host). Entries served by a command-line provider, with no route, or remote without an exact pricing.yaml entry are not offered; vornikctl doctor names them (agent_model_catalogue)."`
	// The caps on what the admin verbs may set (agent-administered design
	// part 06 §6.9, GitHub #798, #805); accessors in agent_admin_limits_798.go.
	MaxConcurrentTasks    int `yaml:"max_concurrent_tasks" doc:"Highest maxConcurrentTasks update_project may set on an agent project (default 2, below the scheduler's default cap of 4, so one project cannot take every slot). scheduler.max_concurrent_tasks still caps all projects together. Raising a project's value needs approval on an approver device."`
	MaxRoleTokens         int `yaml:"max_role_tokens" doc:"Highest max_tokens define_swarm may set on an agent role (default 32768). A value above the role's current one needs approval on an approver device."`
	MaxRoleToolIterations int `yaml:"max_role_tool_iterations" doc:"Highest max_tool_iterations define_swarm may set on an agent role (default 120). It caps the role's base budget; with tool_budget.enabled the executor may scale that base by up to tool_budget.max_factor. A value above the role's current one (30 when unset) needs approval on an approver device."`
	// The preview of a workflow that waits for approval (part 09, correction
	// 2026-12-25, GitHub #992); accessors in agent_admin_previews_992.go.
	PreviewsEnabled *bool   `yaml:"previews_enabled,omitempty" doc:"Offer Preview on the phone page of a workflow that waits for approval: one run on the user's data that files and sends nothing, and of which only a record without content stays. On by default; only a person with an approver device can start one, and it needs api.auth_enabled. Set false to remove it."`
	PreviewUSD      float64 `yaml:"preview_usd" doc:"Most a preview may spend on model calls, in USD (default 0.50, at most 5). Checked before each call, so one call can pass it. A model without a price counts as 0; a preview also stops after 10 minutes."`
	PreviewsPerDay  int     `yaml:"previews_per_day" doc:"Previews an agent's namespace may have in any 24 hours, counted when they start (default 5)."`
}

// PrivateAPIHost is one agent_admin.private_api_hosts item (agent-administered
// design part 06 §6.12, GitHub #403): a plain string sets Host only.
type PrivateAPIHost struct {
	Host      string   `yaml:"host" doc:"Host name or IP literal, optionally with :port (an IPv6 literal takes its port in brackets); compared without case or a trailing dot. An item written as a plain string sets only this field."`
	Addresses []string `yaml:"addresses,omitempty" doc:"CIDRs or addresses that every dial of this host must resolve inside, public or private. Not allowed for an IP-literal host, whose address is already fixed. Empty: no address pin."`
	Projects  []string `yaml:"projects,omitempty" doc:"Agent project IDs (<namespace>--<project>) this host serves. Empty: every agent project, so name the projects when more than one agent project exists."`
}

// UnmarshalYAML accepts a string (the form shipped in 2026.11.5) or a
// mapping with host, addresses and projects; any other key is refused, since
// the loader's unknown-key check skips a type that decodes itself.
func (h *PrivateAPIHost) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*h = PrivateAPIHost{Host: n.Value}
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("agent_admin.private_api_hosts: line %d: an item is a host or a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch k := n.Content[i].Value; k {
		case "host", "addresses", "projects":
		default:
			return fmt.Errorf("agent_admin.private_api_hosts: line %d: unknown key %q (host, addresses, projects)", n.Content[i].Line, k)
		}
	}
	type plain PrivateAPIHost
	var p plain
	if err := n.Decode(&p); err != nil {
		return fmt.Errorf("agent_admin.private_api_hosts: %w", err)
	}
	*h = PrivateAPIHost(p)
	return nil
}

// AgentModelConfig is one model of agent_admin.models.
type AgentModelConfig struct {
	ID      string `yaml:"id" doc:"The model id as the chat router routes it (e.g. qwen3:35b, google/gemini-2.5-pro)."`
	GoodFor string `yaml:"good_for" doc:"One plain line saying what the model is good for; describe_installation shows it to the agent."`
}

// ModelIDs returns the catalogue's model ids.
func (a AgentAdminConfig) ModelIDs() []string {
	out := make([]string, 0, len(a.Models))
	for _, m := range a.Models {
		out = append(out, m.ID)
	}
	return out
}

// IsEnabled reports whether the agent admin verbs are offered: true unless
// the config says enabled: false (agent-administered Vornik plan P6.4).
func (a AgentAdminConfig) IsEnabled() bool { return a.Enabled == nil || *a.Enabled }

// EffectiveDefaultProjectBudget returns the configured or default cap.
func (a AgentAdminConfig) EffectiveDefaultProjectBudget() float64 {
	if a.DefaultProjectBudgetUSD > 0 {
		return a.DefaultProjectBudgetUSD
	}
	return 2
}

// EffectiveNamespaceBudget returns the configured or default ceiling.
func (a AgentAdminConfig) EffectiveNamespaceBudget() float64 {
	if a.NamespaceBudgetUSD > 0 {
		return a.NamespaceBudgetUSD
	}
	return 10
}

// EffectiveAgentImage returns the configured or default role image.
func (a AgentAdminConfig) EffectiveAgentImage(defaultImage string) string {
	if a.AgentImage != "" {
		// A setting written before the EaseIT-cz move names the legacy
		// repository (migration design §5.2).
		return imageref.CanonicalFrom(a.AgentImage, "agent_admin.agent_image")
	}
	return defaultImage
}

// BrokerDaemonConfig gates broker write actions: a write a broker workflow
// proposes, a human approves in /inbox, and the daemon then executes itself.
type BrokerDaemonConfig struct {
	Writes        string `yaml:"writes" doc:"Broker write-action mode: off (default; delegating a workflow that proposes writes is refused and nothing approved executes) or on (writes execute after approval in /inbox, each also gated by its MCP server's broker_write declaration)."`
	ActionTimeout string `yaml:"action_timeout" doc:"Bound on one approved write's tool call (default 60s, at most 10m). A call that times out is recorded as unknown, never retried."`
	// StandingGrants bounds standing grants (broker write-actions design,
	// tier 2): lower only.
	StandingGrants BrokerStandingGrantsConfig `yaml:"standing_grants"`
}

// Standing-grant ceilings (broker write-actions design, tier 2 revised item
// 9). registry.StandingMaxDays/StandingMaxUses/StandingMaxLivePerProject
// state the same numbers for the loader; a service test pins that they agree.
const (
	StandingGrantCeilingDays = 7
	StandingGrantCeilingUses = 20
	StandingGrantCeilingLive = 10
)

// BrokerStandingGrantsConfig lowers the standing-grant bounds. Zero keeps the
// ceiling; a value above it is refused at load (the bounds are not the
// person's, or the operator's, to raise past).
type BrokerStandingGrantsConfig struct {
	MaxDays           int `yaml:"max_days" doc:"Longest standing grant a person may set, in days (default and ceiling 7)."`
	MaxUses           int `yaml:"max_uses" doc:"Most writes one standing grant may cover (default and ceiling 20)."`
	MaxLivePerProject int `yaml:"max_live_per_project" doc:"Most live standing grants per project (default and ceiling 10)."`
}

// Effective resolves the bounds, refusing a value above its ceiling.
func (c BrokerStandingGrantsConfig) Effective() (days, uses, live int, err error) {
	pick := func(name string, v, ceiling int) (int, error) {
		switch {
		case v < 0 || v > ceiling:
			return 0, fmt.Errorf("broker.standing_grants.%s must be 0 (the default, %d) or between 1 and %d (it may only lower the ceiling), got %d", name, ceiling, ceiling, v)
		case v == 0:
			return ceiling, nil
		}
		return v, nil
	}
	if days, err = pick("max_days", c.MaxDays, StandingGrantCeilingDays); err != nil {
		return 0, 0, 0, err
	}
	if uses, err = pick("max_uses", c.MaxUses, StandingGrantCeilingUses); err != nil {
		return 0, 0, 0, err
	}
	if live, err = pick("max_live_per_project", c.MaxLivePerProject, StandingGrantCeilingLive); err != nil {
		return 0, 0, 0, err
	}
	return days, uses, live, nil
}

// WritesMode validates broker.writes and returns off|on, or an error the
// daemon fails startup on.
func (c BrokerDaemonConfig) WritesMode() (string, error) {
	switch c.Writes {
	case "", "off":
		return "off", nil
	case "on":
		return "on", nil
	default:
		return "", fmt.Errorf("broker.writes: unknown value %q (want off|on)", c.Writes)
	}
}

// EffectiveActionTimeout resolves broker.action_timeout (default 60s,
// between 1s and 10m).
func (c BrokerDaemonConfig) EffectiveActionTimeout() (time.Duration, error) {
	if c.ActionTimeout == "" {
		return 60 * time.Second, nil
	}
	d, err := time.ParseDuration(c.ActionTimeout)
	if err != nil {
		return 0, fmt.Errorf("broker.action_timeout: %w", err)
	}
	if d < time.Second || d > 10*time.Minute {
		return 0, fmt.Errorf("broker.action_timeout must be between 1s and 10m, got %s", d)
	}
	return d, nil
}

// BlockNotifyConfig — proactive operator notification on a scraper block.
// Off by default; inert unless Enabled and Portals is non-empty. See the
// block→Telegram notify design (2026-07-19).
type BlockNotifyConfig struct {
	// Enabled turns the Manager.Execute notify hook on. Default false → inert.
	Enabled bool `yaml:"enabled" doc:"Sends a notification when the scraper is blocked on a listed portal. Default false."`
	// Cooldown is the minimum gap between notifications for the same
	// (project, portal), as a Go duration string ("6h"). Empty/invalid → 6h.
	Cooldown string `yaml:"cooldown" doc:"Least time, as a duration, between two block notifications for the same project and portal. Empty or invalid means 6h."`
	// Portals is the curated host allowlist — only a block on one of these
	// hosts (or a subdomain) fires a notification. Empty → nothing fires
	// (no noise until the operator curates the list).
	Portals []string `yaml:"portals" doc:"Hosts a block notification is sent for; a subdomain counts. Empty: none is sent."`
}

// ComposerConfig tunes the NL Automation Composer — the wizard's
// tier-3 free-form synthesis path. Off by default (design §9); the
// feature-doctor registry gates activation. See
// https://docs.vornik.io §5.1/§5.4/§5.8.
type ComposerConfig struct {
	// Enabled turns on tier-3 composition. Default false until Phase 3
	// soak completes.
	Enabled bool `yaml:"enabled" doc:"Activate the NL automation composer (wizard tier-3)."`
	// MaxTier caps the tier the composer will emit fleet-wide. Default
	// 3 (full free-form synthesis); set 2 to disable free-form
	// synthesis while keeping template+addons composition (§5.1).
	MaxTier int `yaml:"max_tier" doc:"Highest composer tier allowed (2 disables free-form synthesis; 3 = full)."`
	// DefaultBudget is the conservative budget block the composer fills
	// into every composed project when the LLM omits one (§5.4). Zero
	// values fall back to the shipped defaults at load time.
	DefaultBudget ComposerBudget `yaml:"default_budget"`
	// MaxTier3Turns caps the number of expensive tier-3 turns per
	// session (§5.8). Default 10.
	MaxTier3Turns int `yaml:"max_tier3_turns" doc:"Per-session cap on expensive tier-3 composer turns."`
}

// ComposerBudget mirrors the registry ProjectBudget soft/hard caps the
// composer stamps onto composed projects. Kept as its own type (rather
// than importing registry.ProjectBudget) so internal/config stays a
// low-level leaf with no registry dependency; the composer maps this
// onto ProjectBudget at synthesis time. Zero = uncapped in
// ProjectBudget semantics, and the composer never emits a zero cap
// (§5.4), so the loader fills any zero here from the shipped defaults.
type ComposerBudget struct {
	DailySoftUSD   float64 `yaml:"daily_soft_usd" doc:"Daily soft spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it logs a warning. 0 means the shipped default, 1."`
	DailyHardUSD   float64 `yaml:"daily_hard_usd" doc:"Daily hard spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it blocks new work. 0 means the shipped default, 3."`
	MonthlySoftUSD float64 `yaml:"monthly_soft_usd" doc:"Monthly soft spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it logs a warning. 0 means the shipped default, 15."`
	MonthlyHardUSD float64 `yaml:"monthly_hard_usd" doc:"Monthly hard spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it blocks new work. 0 means the shipped default, 40."`
}

// Composer default constants (design §5.4 — deliberately tight).
const (
	ComposerDefaultMaxTier        = 3
	ComposerDefaultMaxTier3Turns  = 10
	ComposerDefaultDailySoftUSD   = 1.00
	ComposerDefaultDailyHardUSD   = 3.00
	ComposerDefaultMonthlySoftUSD = 15.00
	ComposerDefaultMonthlyHardUSD = 40.00
)

// applyDefaults fills unset (zero) fields with the shipped defaults.
// Called at load time so an operator who sets only `composer.enabled:
// true` still gets the full conservative default budget + caps.
func (c *ComposerConfig) applyDefaults() {
	if c.MaxTier == 0 {
		c.MaxTier = ComposerDefaultMaxTier
	}
	if c.MaxTier3Turns == 0 {
		c.MaxTier3Turns = ComposerDefaultMaxTier3Turns
	}
	if c.DefaultBudget.DailySoftUSD == 0 {
		c.DefaultBudget.DailySoftUSD = ComposerDefaultDailySoftUSD
	}
	if c.DefaultBudget.DailyHardUSD == 0 {
		c.DefaultBudget.DailyHardUSD = ComposerDefaultDailyHardUSD
	}
	if c.DefaultBudget.MonthlySoftUSD == 0 {
		c.DefaultBudget.MonthlySoftUSD = ComposerDefaultMonthlySoftUSD
	}
	if c.DefaultBudget.MonthlyHardUSD == 0 {
		c.DefaultBudget.MonthlyHardUSD = ComposerDefaultMonthlyHardUSD
	}
}

// Validate checks the composer config invariants (§5.4). Runs after
// applyDefaults so the zero-cap rule is meaningful — a composed bundle
// must never carry a zero (uncapped) budget cap, and soft must not
// exceed hard.
func (c ComposerConfig) Validate() error {
	if c.MaxTier < 1 || c.MaxTier > 3 {
		return fmt.Errorf("composer.max_tier must be between 1 and 3, got %d", c.MaxTier)
	}
	if c.MaxTier3Turns < 0 {
		return fmt.Errorf("composer.max_tier3_turns cannot be negative")
	}
	b := c.DefaultBudget
	caps := map[string]float64{
		"composer.default_budget.daily_soft_usd":   b.DailySoftUSD,
		"composer.default_budget.daily_hard_usd":   b.DailyHardUSD,
		"composer.default_budget.monthly_soft_usd": b.MonthlySoftUSD,
		"composer.default_budget.monthly_hard_usd": b.MonthlyHardUSD,
	}
	for key, v := range caps {
		if v < 0 {
			return fmt.Errorf("%s cannot be negative", key)
		}
		if v == 0 {
			return fmt.Errorf("%s must be > 0 (the composer never emits an uncapped budget, §5.4)", key)
		}
	}
	if b.DailySoftUSD > b.DailyHardUSD {
		return fmt.Errorf("composer.default_budget.daily_soft_usd cannot exceed daily_hard_usd")
	}
	if b.MonthlySoftUSD > b.MonthlyHardUSD {
		return fmt.Errorf("composer.default_budget.monthly_soft_usd cannot exceed monthly_hard_usd")
	}
	return nil
}

// NarratorConfig tunes the narrator worker — the bus subscriber that
// turns live execution events into plain-language, persisted, re-
// published narration lines. All durations are seconds in YAML;
// zero/absent values fall back to the design's defaults at
// construction time (see internal/narrator.Narrator + DefaultConfig
// below), so an empty NarratorConfig{} behaves exactly like the
// documented defaults.
type NarratorConfig struct {
	// Enabled turns the worker on. Default true (§9 Q1 — resolved
	// on, with conservative caps; worst-case spend is a fraction of
	// a cent per execution). false ⇒ the daemon never subscribes to
	// the live bus for narration and the story view has no rows to
	// seed from beyond what already exists.
	Enabled bool `yaml:"enabled" doc:"Activate the narrator worker."`
	// Model is the cheap-tier model used for narration LLM calls.
	// Empty leaves the chat router's default in place. Recommended
	// a small OSS / managed model — narration is one short sentence.
	Model string `yaml:"model" doc:"Model used for narration LLM calls (cheapest tier)."`
	// DebounceSeconds holds a step-start candidate line before
	// emitting it, so a fast start→complete pair collapses to the
	// completion line only. 0 → 2. YAML key matches the design
	// doc's `narrator.debounce` verbatim (§5.2).
	DebounceSeconds int `yaml:"debounce" doc:"Seconds a step-start line waits before emitting, to collapse into a fast completion."`
	// LongToolThresholdSeconds is how long a tool call must still be
	// running before the one-shot heartbeat line fires. 0 → 10.
	// YAML key matches `narrator.long_tool_threshold` (§5.2).
	LongToolThresholdSeconds int `yaml:"long_tool_threshold" doc:"Seconds before a still-running tool call gets a heartbeat line."`
	// MinLineIntervalSeconds bounds narration to at most one line
	// per execution per this many seconds. 0 → 3. YAML key matches
	// `narrator.min_line_interval` (§5.2).
	MinLineIntervalSeconds int `yaml:"min_line_interval" doc:"Minimum seconds between narration lines for the same execution."`
	// MaxLines caps lines per execution; beyond it narration stops
	// entirely for that execution (the hard backstop). 0 → 40.
	MaxLines int `yaml:"max_lines" doc:"Per-execution narration line cap."`
	// MaxCostUSD caps the narrator's OWN LLM spend per execution;
	// beyond it narration switches to deterministic template lines
	// only (no more LLM calls) for the rest of the execution. 0 (as
	// a float zero-value) → 0.02.
	MaxCostUSD float64 `yaml:"max_cost_usd" doc:"Per-execution narrator LLM spend cap in USD; switches to template-only on breach."`
	// ChatMilestoneKinds selects which narration trigger kinds are
	// eligible for the chat push (task 2.3, design §5.7) — a COARSER
	// cadence than the UI story, which shows every line. Values are the
	// narrator's internal trigger-kind strings: "step_started",
	// "tool_heartbeat", "step_completed", "completion". Empty (the
	// default) resolves to ["step_completed", "completion"] at
	// construction time. This is a daemon-wide cadence/cost knob (like
	// MaxLines/MaxCostUSD above) — separate from the PER-PROJECT
	// chat_push opt-in, which lives on registry.Project.Narrator
	// (whether a project pushes to chat at all, not which lines it
	// pushes once it does).
	ChatMilestoneKinds []string `yaml:"chat_milestone_kinds" doc:"Narration trigger kinds eligible for the chat push (default: step_completed, completion)."`
}

// IntegrationsConfig holds Guided Integrations Hub knobs.
type IntegrationsConfig struct {
	// AllowedHosts is an opt-in escape hatch mirroring
	// integrations.DialGuard.AllowedHosts: hostnames (not IPs — matched
	// against the dial address's original hostname, not the resolved IP)
	// permitted to bypass the probe/save SSRF guard's private/loopback/
	// link-local block, for self-hosted operators who run e.g. an
	// internal IMAP host or MCP server. Empty/absent (default) blocks
	// every private range outright — see design §6. Since 2026-10-21
	// (GitHub #433/#434) the same list governs the control-plane MCP Test
	// probe and the trading panel's broker /caps fetch. Since GitHub #494 it
	// also governs an operator project's MCP OAuth flow and the GitHub App
	// channel's API base.
	AllowedHosts []string `yaml:"allowed_hosts" json:"allowed_hosts" doc:"Hostnames allowed to bypass the daemon's private-range SSRF guard for operator-initiated dials: Integrations Hub probes/saves, the control-plane MCP Test probe, an operator project's MCP OAuth flow and the GitHub App API base. Empty = block all private/loopback/link-local destinations (secure default)."`
}

// BlackboxConfig tunes the counterfactual replay engine.
type BlackboxConfig struct {
	// ReplaySafeTools is the deny-by-default allow-list of tool names
	// that may execute LIVE during a counterfactual replay (read-only /
	// idempotent tools — broker/account reads, market-data + TA
	// queries, file reads). Every tool NOT on this list is stubbed with
	// a synthesized "skipped" envelope so a replay can't fire orders,
	// send messages, or write files. Nil / absent → seed from
	// blackbox.DefaultReplaySafeTools; an explicit empty list stubs
	// EVERY tool. Names may be bare (broker_get_orders) or fully
	// qualified (mcp__broker__get_orders) — both match.
	ReplaySafeTools []string `yaml:"replay_safe_tools" doc:"MCP tools allowed to run for real during a counterfactual replay (Enterprise): read-only or idempotent ones. Every other MCP tool returns a \"skipped\" result. A list written here replaces the built-in one; unset uses the built-in list; an empty list stubs every tool. Names may be bare or fully qualified. A configuration reload applies it."`
	// ChronicFailure is the opt-in chronic_failure detector class (GitHub
	// #1062 C; blackbox_1062.go).
	ChronicFailure ChronicFailureConfig `yaml:"chronic_failure" doc:"The opt-in chronic_failure trigger: fires on a lasting absolute execution failure rate, which the spike rule cannot see." since:"2026.12.3"`
}

// MCPConfig is the daemon-level MCP block. Mirrors the per-project
// shape in registry.ProjectMCP so operators write one and the same
// fields either at the daemon scope (discovery only) or per-project
// (active wiring). See the Config.MCP field comment for why the two
// scopes are separate.
type MCPConfig struct {
	// Servers lists MCP servers the daemon connects to at startup
	// for discovery purposes only — tools/list is invoked, the
	// catalog is cached with a 5-minute TTL, and the result is
	// exposed via /api/v1/mcp/servers and /ui/mcp. Servers that
	// fail to connect appear in the surface with reachable=false
	// + an error message so operators can diagnose.
	Servers []MCPServerConfig `yaml:"servers"`
	// MediaHandles keeps large tool outputs (e.g. encode_image's base64
	// data URIs) out of the agent's LLM context and output budget: a
	// "source" tool's oversized result is stashed daemon-side under a short
	// handle, and the payloads referenced by <img src="cid:HANDLE"> in a
	// "sink" tool's HTML arg are re-injected into that call's images arg.
	// Empty/omitted => disabled.
	MediaHandles *MediaHandlesConfig `yaml:"media_handles,omitempty"`
	// AgentReadRelistInterval is how often each connected agent read
	// server is listed again so a descriptor change between reloads is
	// judged (agent-administered design §6.5, amendment #481; operator
	// decision A7). Empty means 15m; read at daemon start.
	AgentReadRelistInterval string `yaml:"agent_read_relist_interval,omitempty" doc:"How often each connected agent-namespace MCP read server is listed again, so a tool its server now marks as changing things is suspended between reloads (Go duration, 1m to 24h). Empty means 15m. Read at daemon start: a change takes a restart."`
}

// Bounds and default of mcp.agent_read_relist_interval (design §6.5,
// amendment #481). There is no "off": the re-list is a security control.
const (
	DefaultAgentReadRelistInterval = 15 * time.Minute
	minAgentReadRelistInterval     = time.Minute
	maxAgentReadRelistInterval     = 24 * time.Hour
)

// AgentReadRelist returns the re-list interval: the default when empty.
// Validate has refused anything else unusable, so a parse failure here
// also falls back to the default.
func (c MCPConfig) AgentReadRelist() time.Duration {
	d := parseDurationOr(c.AgentReadRelistInterval, DefaultAgentReadRelistInterval)
	if d < minAgentReadRelistInterval || d > maxAgentReadRelistInterval {
		return DefaultAgentReadRelistInterval
	}
	return d
}

// Validate refuses an unparseable re-list interval or one outside 1m..24h.
func (c MCPConfig) Validate() error {
	if c.AgentReadRelistInterval == "" {
		return nil
	}
	d, err := time.ParseDuration(c.AgentReadRelistInterval)
	if err != nil {
		return fmt.Errorf("mcp.agent_read_relist_interval: invalid duration %q: %w", c.AgentReadRelistInterval, err)
	}
	if d < minAgentReadRelistInterval || d > maxAgentReadRelistInterval {
		return fmt.Errorf("mcp.agent_read_relist_interval must be between %s and %s, got %q", minAgentReadRelistInterval, maxAgentReadRelistInterval, c.AgentReadRelistInterval)
	}
	return nil
}

// MediaHandlesConfig configures the daemon-side media-handle mechanism
// (see internal/mediahandles). Empty sources+sinks => disabled.
type MediaHandlesConfig struct {
	// Sources are fully-qualified tool names whose result data_uri is
	// stashed (e.g. mcp__scraper__encode_image).
	Sources []string `yaml:"sources" doc:"Fully qualified names of tools whose image results (data URIs) are stashed by the daemon, so the agent handles a short reference instead of the image."`
	// Sinks are tools whose HTML arg is scanned for cid: refs and whose
	// images arg receives the matching payloads.
	Sinks []MediaSinkConfig `yaml:"sinks"`
	// MaxBytesPerImage caps a single stashed image (default 2_000_000).
	MaxBytesPerImage int64 `yaml:"max_bytes_per_image,omitempty" doc:"Largest image, in bytes, that is stashed. 0 means 2,000,000."`
	// MaxImagesPerTask caps stashed images per task (default 20).
	MaxImagesPerTask int `yaml:"max_images_per_task,omitempty" doc:"Most images stashed per task. 0 means 20."`
	// IdleTTL evicts a task's stashed media after this idle duration
	// (Go duration string, default 30m).
	IdleTTL string `yaml:"idle_ttl,omitempty" doc:"How long, as a duration, a task's stashed images are kept after their last use. Empty or invalid means 30m."`
}

// MediaSinkConfig maps a sink tool's HTML and images argument names.
type MediaSinkConfig struct {
	Tool      string `yaml:"tool" doc:"Fully qualified name of a tool that receives stashed images, for example an email or publishing tool."`
	HTMLArg   string `yaml:"html_arg" doc:"Argument of the sink tool holding HTML, which is scanned for cid: references to stashed images."`
	ImagesArg string `yaml:"images_arg" doc:"Argument of the sink tool that receives the images the HTML references."`
}

// MCPServerConfig defines one daemon-level MCP server. Field set
// matches registry.MCPServerConfig (the per-project shape) so YAML
// snippets are portable between the two scopes.
type MCPServerConfig struct {
	// Name is the unique identifier for this server within the
	// daemon-level catalog.
	Name string `yaml:"name" doc:"Unique server name in the catalog."`
	// Transport is "stdio" (subprocess), "sse" (legacy POST-JSON), or "streamable-http".
	Transport string `yaml:"transport" doc:"stdio, sse, or streamable-http."`
	// Command is the executable to run (stdio transport only).
	Command string `yaml:"command" doc:"Subprocess executable (stdio transport)."`
	// Args are command-line arguments (stdio transport only).
	Args []string `yaml:"args" doc:"Subprocess arguments (stdio transport)."`
	// Env are environment variables for the subprocess (stdio only).
	// Values support ${VAR} expansion from the daemon's environment.
	Env map[string]string `yaml:"env" doc:"Subprocess environment variables (stdio transport)."`
	// URL is the SSE endpoint (sse transport only).
	URL string `yaml:"url" doc:"Endpoint URL (sse transport)."`
	// AllowedTools optionally restricts which tools from this
	// server appear in the discovery catalog. Empty = all advertised
	// tools.
	AllowedTools []string `yaml:"allowed_tools" doc:"Restrict which advertised tools appear."`
	// RequireDeclaredTools refuses to register this server when it advertises a
	// mutating tool that allowed_tools does not name. Opt-in per server; see
	// mcp.ServerConfig for why it is not a global default.
	RequireDeclaredTools bool `yaml:"require_declared_tools" doc:"Refuse to register this server if it advertises a mutating (write/delete) tool that allowed_tools does not name. Use for third-party servers whose tool set can change under you — a later release adding a destructive tool then fails loudly instead of silently widening what agents can reach. Default false: existing expose-all servers with legitimately mutating tools keep working."`
	// GuardedWrites: see mcp.ServerConfig (GitHub #1289).
	GuardedWrites bool `yaml:"guarded_writes" since:"2027.1.0" doc:"States that this server approves or limits each write itself, such as a broker with order limits. With taint_lineage enforce, its writes are then not refused after the task read outside text. Vornik cannot check the statement."`
	// TimeoutSeconds overrides the per-request HTTP timeout (SSE /
	// streamable-http). 0 = the 30s default. Raise it for servers with
	// legitimately long-running tools (e.g. scraper web_fetch).
	TimeoutSeconds int `yaml:"timeout_seconds" doc:"Per-request HTTP timeout in seconds (0 = 30s default)."`
	// Auth configures how Vornik authenticates to this server. Identical
	// shape and YAML keys to the project-scoped registry.MCPServerConfig, so
	// a server is configured the same way in either scope. Zero value =
	// mode "none" = today's unauthenticated behaviour. Credential fields
	// hold `secret://<name>` references, never literals.
	//
	// Daemon-scope servers are reachable from EVERY project, so a credential
	// attached here shares one account with all of them — prefer a
	// project-scoped server for anything account-bearing.
	// See https://docs.vornik.io §4.
	Auth mcpauth.Auth `yaml:"auth,omitempty" doc:"How Vornik authenticates to this server: mode none|oauth|static|env, with secret:// references for every credential."`
}

// OperatorAlertActive reports whether operator alerts are actually sent: a
// channel is configured AND steering notifications are on. It is the ONE
// predicate for "is push configured?", shared by the daemon (approver-device
// pushes, the approver_devices doctor check) and vornikctl pair-device, so the
// two cannot disagree (review 20261002-ea5a F9: the daemon used to test the
// notifier's existence, which ignores the enabled flag).
func (c *Config) OperatorAlertActive() bool {
	return c != nil && c.SteeringNotificationsEnabled && c.SteeringOperatorAlert.Channel != ""
}

// PublicOrigin returns the externally-reachable origin of this daemon
// (scheme://host[:port]), with no trailing slash.
//
// ONE fact, two historical keys. `auth.external_base_url` came first and is
// required when a browser-login provider is configured; `server.public_base_url`
// was added for git clone/push URLs and adopted by the MCP OAuth callback. Both
// answer "where do we live from the outside", so every consumer must read them
// through here rather than picking one — two fields carrying one fact can
// disagree, and when they do, a vendor redirects to the wrong host with nothing
// complaining anywhere.
//
// Precedence: server.public_base_url wins (the more generic, server-level
// statement — operator decision 2026-08-04), falling back to
// auth.external_base_url so no existing deployment has to edit config. Validate
// rejects the case where both are set and disagree, so precedence never has to
// silently pick a winner in practice.
// see LLD § https://docs.vornik.io §6
func (c *Config) PublicOrigin() string {
	if v := strings.TrimRight(strings.TrimSpace(c.Server.PublicBaseURL), "/"); v != "" {
		return v
	}
	return strings.TrimRight(strings.TrimSpace(c.Auth.ExternalBaseURL), "/")
}

// AuthSettings holds daemon-wide authentication settings that sit
// above the legacy api block. Introduced by pluggable-auth slice 2;
// the OIDC + identity-core work (oidc-identity-permissions-design.md)
// extends this block in later phases.
type AuthSettings struct {
	// BootstrapAdmins lists channel identities ("channel:external_id",
	// e.g. "google:vadim@vornik.io") that are auto-granted admin on
	// FIRST provision — only consulted for identities with no
	// existing binding; removing an entry later does not demote the
	// user (group membership is the source of truth). Solves the
	// empty-DB chicken-and-egg for the identity core
	// (oidc-identity-permissions-design.md §3.3). The external_id
	// half may itself contain colons; the split is on the first.
	// Entries must be in exact canonical form — whitespace around the
	// entry or either side of the colon is a startup validation error
	// (a padded entry would silently never match at login).
	BootstrapAdmins []string `yaml:"bootstrap_admins" json:"bootstrap_admins" doc:"Channel identities (channel:external_id) auto-granted admin on first login."`

	// ExternalBaseURL is the public origin of this daemon as
	// browsers reach it (scheme://host[:port], no path). OAuth
	// callbacks are ExternalBaseURL + "/auth/<provider>/callback"
	// and MUST byte-match the URL registered with the provider.
	// Required when any provider is configured.
	// A trailing "/" is accepted and trimmed by consumers (the callback builder uses strings.TrimRight(base, "/") + path).
	ExternalBaseURL string `yaml:"external_base_url" json:"external_base_url" doc:"Public origin of the daemon (scheme://host[:port]). Required when a login provider is configured."`

	// Session controls browser-session policy (design §4.3).
	Session SessionSettings `yaml:"session" json:"session"`

	// Providers configures browser login providers. Absent block =
	// no provider button; none at all = /ui/login shows only the
	// break-glass key path.
	Providers ProviderSettings `yaml:"providers" json:"providers"`
}

// SessionSettings — browser session TTLs.
type SessionSettings struct {
	// Lifetime is the fixed session expiry from creation.
	// Defaulted to "168h" (7d) at load when empty.
	Lifetime string `yaml:"lifetime" json:"lifetime" doc:"Fixed session expiry."`
	// IdleTimeout cuts sessions idle longer than this. Empty/0 =
	// disabled.
	IdleTimeout string `yaml:"idle_timeout" json:"idle_timeout" doc:"Cut sessions idle longer than this."`

	// CredentialExchange opens POST /api/v1/auth/session, which trades an
	// authenticated API key for a bounded browser session
	// (ce-human-login-design §4). OFF by default.
	//
	// It is an explicit switch rather than something inferred from "the
	// identity core is present", because turning on a LOGIN SURFACE is a
	// deployment decision and should read as one in the config file. A
	// deployment that leaves it off answers 503 on the route, which says
	// "this door is not offered here" and leaks nothing about any
	// credential.
	CredentialExchange bool `yaml:"credential_exchange" json:"credential_exchange" since:"2026.9.6" doc:"Open POST /api/v1/auth/session, exchanging an API key for a browser session cookie."`

	// AllowInsecureExchange permits minting session cookies over plaintext
	// HTTP. Leave it false wherever TLS terminates in front of the daemon,
	// which is every supported topology.
	//
	// A session cookie in the clear IS the session: anything on the path
	// can take it and become that account for the cookie's lifetime. This
	// exists so a local development box can be told so knowingly, and its
	// name is deliberately unpleasant to type into a production file.
	AllowInsecureExchange bool `yaml:"allow_insecure_exchange" json:"allow_insecure_exchange" since:"2026.9.6" doc:"Permit session cookies over plaintext HTTP. Development only; a cookie in the clear is the whole session."`
}

// ProviderSettings — one optional block per login provider.
type ProviderSettings struct {
	GitHub *GitHubProviderSettings `yaml:"github" json:"github"`
	OIDC   *OIDCProviderSettings   `yaml:"oidc" json:"oidc"`
}

// OIDCProviderSettings is an OpenID Connect issuer, verified by discovery,
// its keys (JWKS), PKCE S256 and a nonce (GitHub #582 P1,
// operations-api-contract-design.md §6.2). A public client: no secret. In
// managed hosting the managed setup operation writes it, naming the control
// plane as the issuer.
type OIDCProviderSettings struct {
	Issuer   string `yaml:"issuer" json:"issuer" doc:"The OpenID issuer's https URL, exactly as its ID tokens state it in iss; discovery is read from <issuer>/.well-known/openid-configuration."`
	ClientID string `yaml:"client_id" json:"client_id" doc:"This instance's client id at the issuer; ID tokens must name it in aud."`
	Name     string `yaml:"name" json:"name" doc:"The provider's name: the login path (/auth/<name>/start) and the channel of every identity it binds, so auth.bootstrap_admins entries read <name>:<subject>. Lowercase letters, digits and hyphens; default vornikcloud. Do not change it once an owner is bound."`
}

// OIDCDefaultName is the OpenID provider's name when the config gives none.
const OIDCDefaultName = "vornikcloud"

// ChannelName is the provider's name, the default when unset.
func (o *OIDCProviderSettings) ChannelName() string {
	if o == nil || o.Name == "" {
		return OIDCDefaultName
	}
	return o.Name
}

// GitHubProviderSettings — GitHub OAuth App credentials. GitHub
// issues no ID tokens; this is plain OAuth2 + userinfo.
type GitHubProviderSettings struct {
	ClientID string `yaml:"client_id" json:"client_id" doc:"GitHub OAuth App client ID."`
	// ClientSecret inline, OR ClientSecretFile (preferred — the
	// secrets dir). Exactly one. The loader resolves the file
	// into ClientSecret after parse; downstream code reads only
	// ClientSecret.
	// json:"-": the resolved secret must never serialize outward (mirrors storage SecretAccessKey at config.go:527); the API redaction layer is defense-in-depth, not the only line.
	ClientSecret     string `yaml:"client_secret" json:"-" doc:"The GitHub OAuth app's client secret. Set this or the client-secret file, not both. Redacted from any config output."`
	ClientSecretFile string `yaml:"client_secret_file" json:"client_secret_file" doc:"Path to the GitHub OAuth client secret (preferred over inline)."`
	// Org enables the membership check (read:org scope). NON-members
	// still provision as awaiting-access (SOFT gate, agreed 2026-06-05)
	// with their status surfaced at login. Empty = no org check. By
	// itself this grants members NOTHING — see OrgMemberRole.
	Org string `yaml:"org" json:"org" doc:"Restrict/soft-gate login to a GitHub org."`
	// OrgMemberRole, when set, auto-grants a verified org member this
	// role on login (github-org-member-default-access-design.md). "" =
	// disabled (members land awaiting; an admin approves them).
	OrgMemberRole string `yaml:"org_member_role" json:"org_member_role" doc:"Auto-grant role for GitHub org members on login: empty (default, no auto-grant), 'user', or 'admin'. Requires 'org' set."`
	// OrgMemberProjects scopes the auto-granted 'user' role. Required
	// when OrgMemberRole is 'user'; '*' = all projects. Ignored for
	// 'admin' (instance-wide).
	OrgMemberProjects []string `yaml:"org_member_projects" json:"org_member_projects" doc:"Projects an auto-granted org member (user role) receives; '*' = all projects."`
}

// AdminConfig governs the daemon-level admin UI + admin CLI gate.
// Per admin-ui-design.md §10 the gate fails closed on every axis:
// when Enabled is false, every `/ui/admin/*` URL must return 404
// (not 403) so an attacker can't probe whether the surface exists.
// When Enabled is true, only keys in AllowedKeys get through.
//
// TODO(pluggable-auth-slice-2): the AllowedKeys list is a temporary
// shim until the auth refactor's Principal carries a role claim.
// Once that lands, swap the membership check for a "principal has
// admin role" check.
type AdminConfig struct {
	// Enabled gates the entire admin surface. When false, every
	// `/ui/admin/*` URL returns 404 NOT 403 (per design doc §10 —
	// hiding the surface from probes is the whole point).
	Enabled bool `yaml:"enabled" doc:"Turns the admin surface on. Default true: every admin page still needs an admin key, an admin session or, on a managed instance, the owner's read. Set false to hide it: every admin page then answers 404 rather than 403, so its existence is not disclosed."`
	// AllowedKeys lists the `sk-vornik-*` keys that have admin
	// scope. Static-keys map values (legacy) are matched against
	// this list verbatim; DB-backed keys are matched against the
	// key string the caller presented. Membership in this list is
	// what flips the rendered "Admin" nav link on for an operator.
	AllowedKeys []string `yaml:"allowed_keys" doc:"Operator API keys (sk-vornik-…) that carry admin scope. Only these keys see the admin pages and may perform admin actions."`
	// OperatorKeyIDs names which admin-class static keys are the
	// operator's own (GitHub #499, operator decision A19): a task started
	// with one counts as the operator's for memory verification (design 22,
	// "Amendment 2026-10-21 (#482)", part 8a). Each entry is the first 16
	// hex digits of the key's SHA-256 (`printf %s "$KEY" | sha256sum | cut
	// -c1-16`), never the key. The broker's and the A2A adapter's keys stay
	// out of this list and stay untrusted. Each must match a key in
	// allowed_keys.
	OperatorKeyIDs []string `yaml:"operator_key_ids,omitempty" since:"2026.10.7" doc:"Hash ids (first 16 hex digits of SHA-256) of the admin keys that are the operator's own; tasks they start count as the operator's for memory verification. Leave the broker's and the A2A keys out."`
}

// KeyHashID is a key's id: the first 16 hex digits of its SHA-256.
func KeyHashID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}

// IsOperatorKeyID reports whether a static key's hash id is listed in
// OperatorKeyIDs. False when the admin surface is off.
func (a AdminConfig) IsOperatorKeyID(id string) bool {
	if !a.Enabled || id == "" {
		return false
	}
	for _, k := range a.OperatorKeyIDs {
		if k == id {
			return true
		}
	}
	return false
}

// IsOperatorKey reports whether a presented static key is the operator's own:
// an admin key whose hash id OperatorKeyIDs lists. The one predicate the REST
// API, the UI form and the UI chat stamp a task's principal with.
func (a AdminConfig) IsOperatorKey(key string) bool {
	return a.IsAdminKey(key) && a.IsOperatorKeyID(KeyHashID(key))
}

// ValidateOperatorKeyIDs refuses an id that is not 16 lowercase hex digits or
// that names no key in AllowedKeys.
func (a AdminConfig) ValidateOperatorKeyIDs() error {
	known := map[string]bool{}
	for _, k := range a.AllowedKeys {
		known[KeyHashID(k)] = true
	}
	for _, id := range a.OperatorKeyIDs {
		if len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" {
			return fmt.Errorf("admin.operator_key_ids: %q is not 16 lowercase hex digits (the first 16 of the key's SHA-256)", id)
		}
		if !known[id] {
			return fmt.Errorf("admin.operator_key_ids: %q names no key in admin.allowed_keys", id)
		}
	}
	return nil
}

// IsAdminKey reports whether the supplied API key is in the
// allow-list. Returns false when Enabled is false so callers can
// use a single check at the call site without re-reading the
// Enabled flag (the admin middleware uses Enabled separately for
// the 404 vs 403 vs 200 decision).
func (a AdminConfig) IsAdminKey(key string) bool {
	if !a.Enabled || key == "" {
		return false
	}
	// Constant-time comparison. A naive `k == key` short-circuits on the
	// first differing byte and returns early on the first match, leaking
	// both per-byte and match-position timing that lets an attacker
	// recover a valid admin key byte-by-byte. SHA-256 both sides to a
	// fixed 32-byte length (so ConstantTimeCompare can't leak length via
	// its length-mismatch early-out) and scan the whole slice without an
	// early return, so total time is independent of which entry matched
	// or how many bytes are correct.
	presented := sha256.Sum256([]byte(key))
	found := 0
	for _, k := range a.AllowedKeys {
		stored := sha256.Sum256([]byte(k))
		if subtle.ConstantTimeCompare(stored[:], presented[:]) == 1 {
			found = 1
		}
	}
	return found == 1
}

// IntentjudgeConfig configures the two-tier risk judge for
// dispatcher tool calls. The heuristic tier (sub-ms rule table)
// always runs; the LLM refiner (async, seconds) re-evaluates
// medium+ risk verdicts when wired.
type IntentjudgeConfig struct {
	// RefinerModel pins the LLM model id the async refiner uses.
	// Empty leaves the chat router's default in place — recommend
	// a small OSS classifier like gpt-oss-20b or gemma-4-26b. The
	// refiner doesn't need a reasoning model.
	RefinerModel string `yaml:"refiner_model" doc:"Model the background refiner uses. Empty uses the chat router's default; a small classifier model is enough."`
}

// SecretsConfig declares the secret-leak detection layer. Empty/
// missing fields fall to compiled defaults inside internal/secrets:
// curated pattern list + default allowlist + entropy detector at
// 40-char/4.5-bit thresholds. The map of checkpoint → action lets
// operators tune per-channel policy without touching code.
//
// Disabled (Enabled: false) entirely no-ops the layer — useful for
// load testing or when running against a corpus where the
// false-positive rate is unbearable. Default is on.
type SecretsConfig struct {
	Enabled bool `yaml:"enabled" doc:"Turn detection on."`
	// Patterns lets operators add custom regexes alongside the
	// curated list and disable specific defaults.
	Patterns SecretsPatternsConfig `yaml:"patterns"`
	// Allowlist regex strings appended to the default allowlist.
	// Operators add narrow allow rules ("this specific token
	// shape is fine in our codebase") without disabling whole
	// patterns.
	Allowlist []string `yaml:"allowlist" doc:"Extra regexes appended to the default allowlist."`
	// Entropy controls the entropy-fallback detector.
	Entropy SecretsEntropyConfig `yaml:"entropy"`
	// Checkpoints maps a channel name (result_json, tool_audit,
	// container_logs, artifacts, telegram, webhook, memory) to an
	// action (detect / redact / block). Unset checkpoints inherit
	// per-channel compiled defaults — see internal/secrets.
	Checkpoints map[string]string `yaml:"checkpoints" doc:"Map a channel to an action: detect, redact, or block."`
	// TrustedOutputTools lists tool-name prefixes whose tool-audit OUTPUT is
	// exempt from HEURISTIC (generic_kv / entropy) redaction. Use ONLY for tools
	// whose output is a trusted daemon-proxied response the agent cannot forge
	// and which legitimately carries an operator-facing value — e.g.
	// "mcp__pages__pages_publish" (the viewing password). Strong,
	// prefix-anchored credential patterns (openai/anthropic/github/aws/jwt/…)
	// still redact even for these tools, and the agent-supplied INPUT is always
	// fully scanned, so this is not a labeled-exfil channel. Empty = no exemption.
	TrustedOutputTools []string `yaml:"trusted_output_tools" doc:"Tool-name prefixes whose tool-audit OUTPUT is exempt from generic_kv/entropy redaction (strong credential patterns still redact; input always scanned)."`
	// ToolCredentials maps a trusted tool to a field in its structured output
	// carrying an operator-facing access credential (e.g. a page's viewing
	// password). The daemon captures it deterministically — no LLM — stores it
	// provenance-tagged, and surfaces it code-formatted + copyable in the
	// completion notification and task detail. A tool listed here is implicitly
	// trusted-output for its captured field; a value matching a STRONG credential
	// pattern is never captured (it always redacts). Empty (default) = no capture.
	// See https://docs.vornik.io
	ToolCredentials []ToolCredentialConfig `yaml:"tool_credentials" doc:"Map a trusted tool to a credential field in its output to capture and surface code-formatted + copyable (strong-pattern values are never captured)."`
}

// ToolCredentialConfig is one tool→credential-field capture mapping. Tool and
// CredentialField are required; ArtifactField and Label are optional (Label
// defaults to "credential" when unset).
type ToolCredentialConfig struct {
	// Tool is the tool-name prefix whose output carries the credential
	// (e.g. "mcp__pages__pages_publish"). Matched by prefix, like
	// TrustedOutputTools.
	Tool string `yaml:"tool" doc:"Tool-name prefix whose output carries the credential."`
	// CredentialField is a dotted path into the tool result JSON to the
	// credential value (e.g. "password" or "data.credentials.password"). No
	// array indexing. A missing key at any level means no capture. Use this
	// for tools that return a JSON object.
	CredentialField string `yaml:"credential_field" doc:"Dotted path, in the tool's JSON result, to the credential. No array indexes; a missing key means nothing is captured."`
	// ArtifactField is an optional dotted path to the URL the credential
	// unlocks, tying the two together in the surfaced output.
	ArtifactField string `yaml:"artifact_field" doc:"Dotted path, in the tool's JSON result, to the URL the credential unlocks, so the two are shown together."`
	// CredentialPattern is a regexp with one capture group extracting the
	// credential from a tool's HUMAN-READABLE TEXT output (e.g.
	// "Password:\\s*(\\S+)"). Use this for tools that return
	// prose rather than JSON. Takes precedence over CredentialField.
	CredentialPattern string `yaml:"credential_pattern" doc:"Regular expression with one capture group that extracts the credential from the tool's text output; used instead of credential_field when both are set. An entry needs this or credential_field."`
	// ArtifactPattern is an optional regexp (one capture group) extracting the
	// artifact URL from text output (e.g. "View:\\s*(\\S+)").
	ArtifactPattern string `yaml:"artifact_pattern" doc:"Regular expression with one capture group that extracts, from the tool's text output, the URL the credential unlocks."`
	// Label is the operator-facing name for the credential ("viewing password").
	Label string `yaml:"label" doc:"What to call the credential when it is shown, for example \"viewing password\". Empty means \"credential\"."`
}

// NormalizedToolCredentials returns the capture mappings with invalid entries
// dropped (Tool or CredentialField empty) and Label defaulted to "credential"
// when unset. Whitespace is trimmed. It is the single accessor the wiring uses,
// so a malformed entry silently no-ops rather than breaking config load.
func (s SecretsConfig) NormalizedToolCredentials() []ToolCredentialConfig {
	if len(s.ToolCredentials) == 0 {
		return nil
	}
	out := make([]ToolCredentialConfig, 0, len(s.ToolCredentials))
	for _, tc := range s.ToolCredentials {
		tc.Tool = strings.TrimSpace(tc.Tool)
		tc.CredentialField = strings.TrimSpace(tc.CredentialField)
		tc.ArtifactField = strings.TrimSpace(tc.ArtifactField)
		tc.CredentialPattern = strings.TrimSpace(tc.CredentialPattern)
		tc.ArtifactPattern = strings.TrimSpace(tc.ArtifactPattern)
		tc.Label = strings.TrimSpace(tc.Label)
		// Need a tool and at least one extractor (JSON field or text pattern).
		if tc.Tool == "" || (tc.CredentialField == "" && tc.CredentialPattern == "") {
			continue
		}
		if tc.Label == "" {
			tc.Label = "credential"
		}
		out = append(out, tc)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SecretsPatternsConfig is the patterns substructure: a list of
// custom regexes + a list of default-pattern names to disable.
type SecretsPatternsConfig struct {
	Custom  []SecretsPatternConfig `yaml:"custom"`
	Disable []string               `yaml:"disable" doc:"Names of built-in patterns to turn off."`
}

// SecretsPatternConfig is one operator-supplied pattern. It is added
// to the built-in ones, also under a name one of them has: both then
// run, and patterns.disable of that name turns off the built-in one.
type SecretsPatternConfig struct {
	Name        string `yaml:"name" doc:"The pattern's name, used in the redaction marker. It is added to the built-in patterns; with the name of a built-in one, both run."`
	Regex       string `yaml:"regex" doc:"Regular expression a secret matches."`
	Description string `yaml:"description" doc:"What this pattern matches, for people reading findings and the pattern list."`
}

// SecretsEntropyConfig overrides the entropy-detector defaults.
// Disabled=true skips the entropy pass entirely — operators with
// high false-positive rates fall back to regex-only detection.
type SecretsEntropyConfig struct {
	Disabled bool    `yaml:"disabled" doc:"Turns off the entropy check for random-looking secrets, leaving the named patterns only; for installs with many false positives. Default false."`
	MinLen   int     `yaml:"min_len" doc:"Shortest string, in characters, the entropy check considers. 0 means 40."`
	MinBits  float64 `yaml:"min_bits" doc:"Entropy, in bits per character, a string needs to count as a secret. 0 means 4.5."`
}

// EffectiveCostConfig mirrors budget.EffectiveCostConfig at the
// daemon-config layer: empty fields fall to compiled defaults
// inside the budget package (1h tick, 24h/7d windows, 2× ratio,
// 12h cooldown). Operators tune the threshold up for noisy
// projects or down for tighter spend governance.
type EffectiveCostConfig struct {
	Enabled            bool    `yaml:"enabled" doc:"Turn the drift monitor on."`
	Interval           string  `yaml:"interval" doc:"Evaluation cadence."`                                                                                                                                                                // "1h"
	CurrentWindow      string  `yaml:"current_window" doc:"Recent window, as a duration, whose cost per successful task is compared with the baseline. Empty means 24h."`                                                                 // "24h"
	BaselineWindow     string  `yaml:"baseline_window" doc:"Window, as a duration, whose cost per successful task is the baseline the current window is compared with; make it a multiple of current_window. Empty means 168h (7 days)."` // "168h" (7d)
	RatioThreshold     float64 `yaml:"ratio_threshold" doc:"Current/baseline cost ratio that triggers an alert."`                                                                                                                         // 2.0
	MinCurrentSpendUSD float64 `yaml:"min_current_spend_usd" doc:"Spend, in US dollars, a role-and-model pair must reach in the current window before it can alert, so a single small task is not a signal. 0 means 0.10."`               // 0.10
	MinBaselineOks     int64   `yaml:"min_baseline_oks" doc:"Fewest successful tasks the baseline window needs before an alert can fire; with fewer, the ratio is too thin to trust. 0 means 5."`                                         // 5
	Cooldown           string  `yaml:"cooldown" doc:"How long, as a duration, a role-and-model pair stays quiet after an alert before it can alert again. Empty means 12h."`                                                              // "12h"
}

// WatchdogConfig holds the stuck-execution watchdog tunables.
// Zero-valued fields fall back to compiled defaults inside the
// watchdog package (60s interval, 30m stuck threshold, warn action).
type WatchdogConfig struct {
	// Enabled gates the periodic scan. Default true. Switching to
	// false ships the watchdog dark.
	//
	// Pointer-bool so a config.yaml that omits the entire `watchdog:`
	// block — or omits just the `enabled:` key — preserves the
	// compiled DefaultConfig() value (true) rather than letting Go's
	// zero value (false) silently disable the safety net. An operator
	// who *explicitly* writes `enabled: false` still wins; only the
	// absent case is rescued. See the 2026-05-18 stuck-execution
	// incident where a YAML without a watchdog block ran with the
	// detector off for two hours.
	Enabled *bool `yaml:"enabled,omitempty" doc:"Periodic scan for stuck executions."`
	// Interval is the gap between scans, as a Go duration string
	// (e.g. "60s", "2m"). Empty falls to default.
	Interval string `yaml:"interval" doc:"Gap between scans."`
	// StuckThreshold is how long an execution can have its
	// updated_at idle before the watchdog flags it. Empty falls to
	// default.
	StuckThreshold string `yaml:"stuck_threshold" doc:"Idle time before an execution is flagged."`
	// Action is "warn" or "fail". "warn" only logs + counter;
	// "fail" additionally marks both the execution and task rows
	// terminal with class STUCK_EXECUTION. Default "fail" since
	// 2026-05-13 — the prior warn-only default left ghost RUNNING
	// rows in place after the scheduler had moved to a retry,
	// confusing operators (cancelled live tasks thinking two were
	// running in parallel). Operators with legitimately long steps
	// can revert to "warn" in the project YAML.
	Action string `yaml:"action" doc:"warn (log only) or fail (mark the task terminal)."`
}

// AutonomyConfig holds the daemon-wide defaults for the autonomous task manager.
type AutonomyConfig struct {
	// DefaultEvaluateTimeout bounds a single evaluation tick's LLM + DB work
	// when the project doesn't specify its own autonomy.evaluate_timeout.
	// Go duration string (e.g. "5m", "15m"). Default "5m".
	DefaultEvaluateTimeout string `yaml:"default_evaluate_timeout" doc:"Bound on one evaluation tick when a project does not set its own."`

	// CircuitBreaker auto-pauses autonomy on a project when the
	// project starts failing consistently. Catches stuck loops
	// before they burn the daily budget — a project autonomously
	// scheduling tasks every hour can rack up dozens of dollars
	// before an operator notices the failure pattern.
	CircuitBreaker CircuitBreakerConfig `yaml:"circuit_breaker"`

	// ApprovalTimeoutHours cancels tasks parked in AWAITING_APPROVAL longer
	// than this many hours, so the operator-action inbox can't accumulate
	// stale approvals forever. The watchdog runs the sweep on its scan loop.
	// 0 disables (approvals never expire). Default 96 (4 days).
	ApprovalTimeoutHours int `yaml:"approval_timeout_hours" doc:"Cancel tasks awaiting approval before they run after this many hours (0 = never; default 96). An approval step inside a workflow has no limit."`
}

// CircuitBreakerConfig governs the per-project failure-rate breaker
// applied in the executor's terminal-failure path. When a project
// accumulates `Threshold` task failures of a class in `Window`
// rolling time, autonomy.enabled flips to false on that project and
// the operator gets a Telegram alert.
type CircuitBreakerConfig struct {
	// Enabled switches the breaker on. Default false so existing
	// deployments don't get a behavior change on upgrade.
	Enabled bool `yaml:"enabled" doc:"Auto-pause autonomy on a project that fails repeatedly."`
	// Threshold is the failure count that trips the breaker. Default
	// 5 — chosen so a transient outage burst doesn't pause a
	// project but a sustained problem does within a tick or two.
	Threshold int `yaml:"threshold" doc:"Failure count that trips the breaker."`
	// Window is the rolling time window the count is measured over.
	// Go duration string. Default "2h".
	Window string `yaml:"window" doc:"Rolling window the count is measured over."`
	// SkipClasses lists failure classes that don't count toward the
	// breaker. Empty uses CANCELLED, BUDGET_BLOCKED, RATE_LIMITED and
	// PROMPT_TOKEN_BUDGET (defaultCircuitBreakerSkipClasses in
	// internal/service): CANCELLED is operator-initiated, BUDGET_BLOCKED
	// is operator policy fired correctly, RATE_LIMITED is
	// upstream-transient and already retried, and PROMPT_TOKEN_BUDGET
	// was a BUDGET_BLOCKED case before it had its own class. Tripping
	// the breaker on these would punish operators for healthy
	// enforcement.
	SkipClasses []string `yaml:"skip_classes" doc:"Task failure classes that do not count towards the circuit breaker. Empty uses CANCELLED, BUDGET_BLOCKED, RATE_LIMITED and PROMPT_TOKEN_BUDGET: failures that say nothing about a project's health."`
}

// RetentionConfig holds the daemon-wide defaults for the retention sweeper.
// Per-project values (on each project YAML) override these when non-zero.
// Zero here means "use the compiled-in default" — see internal/retention.
type RetentionConfig struct {
	// Enabled switches on the background sweeper. Off by default so
	// existing deployments don't delete anything on upgrade; an operator
	// has to opt in explicitly.
	Enabled bool `yaml:"enabled" doc:"Turn the background sweeper on."`
	// Interval is how often the sweeper runs (e.g. "1h", "6h"). Default "6h".
	Interval string `yaml:"interval" doc:"How often the sweeper runs."`
	// Default retention windows in days. Zero → compiled default.
	TaskLLMUsageDays int `yaml:"task_llm_usage_days" doc:"Days to keep per-task LLM usage rows."`
	ToolAuditDays    int `yaml:"tool_audit_days" doc:"Days to keep tool-call audit rows, safety checks of tool calls, memory recall audit rows and autonomy evaluation rows; clamped up to tool_audit_floor_days."`
	// ToolAuditFloorDays is the minimum tool_audit_log window, overriding any
	// lower daemon or project tool_audit_days. 0 → 180 (six months, EU AI Act
	// Art 26(6)). A larger value raises the floor; a smaller one is ignored
	// unless ToolAuditFloorOverride is set. Daemon-level only: a project cannot
	// lower the deployer's floor. See retention.ResolveToolAuditFloor and
	// https://docs.vornik.io
	ToolAuditFloorDays int `yaml:"tool_audit_floor_days" doc:"Minimum days to keep tool-call audit rows (0 = 180, six months)." since:"2026.10.6"`
	// ToolAuditFloorOverride lets ToolAuditFloorDays go below six months — for a
	// deployer whom other Union or national law (Art 26(6) "unless provided
	// otherwise") requires to keep these logs for less. Logged as a warning at
	// every sweeper start.
	ToolAuditFloorOverride bool `yaml:"tool_audit_floor_override" doc:"Allow tool_audit_floor_days below six months (logs a warning)." since:"2026.10.6"`
	// ToolAuditFloorOverrideBasis says why six months does not apply: a Union or
	// national law requiring a shorter period, or that this is not a high-risk
	// (Annex III) deployment. Required: an override with an empty basis is
	// refused and the six-month floor kept, so the config itself records WHY.
	ToolAuditFloorOverrideBasis string `yaml:"tool_audit_floor_override_basis" doc:"Why six months does not apply (a law requiring less, or not a high-risk deployment); required for the override." since:"2026.10.6"`
	// ChatAuditDays bounds chat_audit_log (and, by reference, the
	// chat_system_prompts bodies it points at). Always-on; 0 → the
	// compiled default of 90, which is deliberately longer than the tasks
	// window so a task's origin row outlives the task. Rows a live task
	// still references are never pruned.
	ChatAuditDays  int `yaml:"chat_audit_days" doc:"Days the chat audit log, and the prompt bodies it points to, are kept. 0 means 90. Rows a running task still uses are never pruned."`
	TasksDays      int `yaml:"tasks_days" doc:"Days to keep task rows."`
	ExecutionsDays int `yaml:"executions_days" doc:"Days to keep execution rows."`
	ArtifactsDays  int `yaml:"artifacts_days" doc:"Days to keep artifacts."`
	// TaskMessagesDays prunes rows from task_messages by created_at.
	// Tasks cascade-delete their messages via FK, so this field only
	// has an effect when operators want messages pruned *earlier*
	// than their parent task. Default 0 → cascade-only (no
	// independent prune).
	TaskMessagesDays int `yaml:"task_messages_days" doc:"Days task messages are kept, by creation date. 0 (the default): kept until their task is deleted."`
	// MemoryChunksDays is the operator-level escape hatch for the
	// project_memory_chunks table. The class taxonomy's per-class
	// TTL handles ordinary retention; this field caps every chunk
	// regardless of class. Default 0 → forever; class TTL only.
	// SaaS-readiness design § 3.13.
	MemoryChunksDays int `yaml:"memory_chunks_days" doc:"Upper limit, in days, on every memory's age, whatever its class's own limit. 0 (the default): only each class's limit applies."`
	// GraphQuarantineDays bounds how long knowledge-graph rows PARKED by
	// retention survive before they are hard-deleted. Always-on; zero → the
	// compiled default of 30 days.
	//
	// Retention parks the entities and edges built from a chunk whose TTL
	// deleted it, rather than deleting them outright — that is reversible and
	// auditable, and a TTL expiring is not a subject's erasure request. But
	// parking bounds VISIBILITY, not RETENTION: the row still holds a
	// canonical name, aliases, a description and an embedding derived from
	// content whose retention policy has already expired. Art 5(1)(e) storage
	// limitation is independent of Art 17, so this horizon is what keeps the
	// parked population bounded. The window is a grace period for operator
	// error, not for the data.
	GraphQuarantineDays int `yaml:"graph_quarantine_days" doc:"Days knowledge-graph rows set aside by retention are kept before they are deleted. 0 means 30."`
	// MemoryIngestAuditDays bounds the memory_ingest_audit table (both
	// companion + agent deposit trails). Always-on; zero → compiled
	// default of 90 days. Without a sweep the table grows unbounded.
	// Mitigation plan §7.3.
	MemoryIngestAuditDays int `yaml:"memory_ingest_audit_days" doc:"Days the memory ingest audit (companion and agent deposits) is kept. 0 means 90."`
	// MemoryPolicyEvalAllowDays / MemoryPolicyEvalBlockDays bound the
	// memory_policy_evaluations table (Policy-Aware Memory Firewall
	// audit trail). Always-on; zero → compiled defaults (allow 30d,
	// block 365d). Allow rows are dense (one per chunk per recall) and
	// swept aggressively; block rows are the compliance trail and live
	// a year. Without a sweep the table grows unbounded
	// (drift-mitigation §8.3 / firewall LLD § Retention).
	MemoryPolicyEvalAllowDays int `yaml:"memory_policy_eval_allow_days" doc:"Days the memory-policy audit keeps its \"allowed\" rows. 0 means 30."`
	MemoryPolicyEvalBlockDays int `yaml:"memory_policy_eval_block_days" doc:"Days the memory-policy audit keeps its \"blocked\" rows. 0 means 365."`
	// MemoryEvictionAuditDays bounds memory_eviction_audit and
	// memory_eviction_runs — the hard-eviction tombstones and their
	// headers. Always-on; zero → compiled default of 365 days.
	//
	// Both tables are registered erasure-EXEMPT under Art 17(3)(b),
	// correctly: erasing them would destroy the evidence that an
	// erasure happened. Exempt from erasure is not exempt from
	// retention, though, and until 2026-09-03 neither was swept by
	// anything. The two expire together on this one window, tombstones
	// before their headers (run_id is ON DELETE RESTRICT).
	MemoryEvictionAuditDays int `yaml:"memory_eviction_audit_days" doc:"Days the records of hard-deleted memories are kept. 0 means 365."`
	// ResponseCacheDays evicts rows from llm_response_cache (LLM
	// caching Phase E) whose last_hit_at is older than the window.
	// Global table — not scoped by project — so this sweep runs
	// once per cycle, before the per-project loop. Default 0 →
	// keep forever (which grows unbounded on busy deployments —
	// 30d is the recommended setting).
	ResponseCacheDays int `yaml:"response_cache_days" doc:"Days to keep cached LLM responses (30d recommended on busy deployments)."`
	// ExecutionRatingsDays bounds execution_ratings — the human up/down
	// verdicts on execution output. Global table (keyed execution_id +
	// rater_id, no project_id), so it is swept once per cycle beside the
	// caches rather than per project.
	//
	// ALWAYS-ON; zero → the compiled default of 400 days, NOT "keep forever" —
	// the opposite of the two cache knobs above. A rating is a few bytes and
	// the scarcest signal in the system, so the horizon is long; it is a number
	// rather than "forever" because an unbounded table is a decision nobody
	// made (2026-09-04-execution-ratings-design §6).
	ExecutionRatingsDays int `yaml:"execution_ratings_days" doc:"Days to keep execution ratings. 0 means the 400-day default, not forever."`
	// EmbeddingCacheDays evicts rows from embedding_cache (LLM caching
	// Phase D) whose last_hit_at is older than the window. Global table
	// — not scoped by project — swept once per cycle alongside
	// llm_response_cache. Default 0 → keep forever. Embeddings are
	// deterministic per (content, model), so a dropped cold entry only
	// re-embeds on next use.
	//
	// The window is a storage-limitation control (Art 5(1)(e)), not only a
	// size knob (GitHub #479). Recall QUERIES are cached under the hash of
	// their own text, which often names a person, and no erasure path can
	// find them: erasure and project deletion evict only the vectors of the
	// memory records they delete. This window is the only bound on the rest.
	// configs/retention-recommended.yaml sets 30; the doctor warns when it is
	// unset while memory.embedding_cache_enabled is on. Postgres only: SQLite
	// has no embedding_cache table. GDPR design §4.20.3 item 5.
	EmbeddingCacheDays int `yaml:"embedding_cache_days" doc:"Days to keep a cached embedding after its last use (0 = keep forever). Set it wherever personal data is processed: cached recall queries often name a person and no erasure reaches them (30 in the recommended profile). Postgres only."`
	// BlackboxTraceCacheDays bounds blackbox_trace_cache, the assembled
	// traces of the black box (each a copy of a task's messages and audit
	// rows). Always on; zero → 1 day, the cache's own TTL — a row past it is
	// never served. GitHub #394; retention design §8.2.1.
	BlackboxTraceCacheDays int `yaml:"blackbox_trace_cache_days" doc:"Days to keep assembled black-box traces (0 = 1 day, the cache TTL)."`
	// ProjectGistsDays bounds project_gists: a gist the consolidation loop has
	// not refreshed for this long is deleted, and a narrative not rewritten for
	// this long is cleared. Always on; zero → 7 days. GitHub #394; retention
	// design §8.2.2.
	ProjectGistsDays int `yaml:"project_gists_days" doc:"Days a project gist or its narrative may go unrefreshed before it is removed (0 = 7)."`
	// UpgradeDumpKeep is how many vornik-update.sh database dumps are kept at
	// most (newest first). Zero → 2. UpgradeDumpGraceDays removes a dump this
	// many days after the upgrade that wrote it succeeded (or after a newer
	// upgrade ran, for a run that did not). Zero → 14. UpgradeDumpDir is the
	// directory holding the vornik-upgrade-backup-* directories; empty → the
	// daemon user's home. GitHub #394; retention design §8.2.3.
	UpgradeDumpKeep      int    `yaml:"upgrade_dump_keep" doc:"Upgrade database dumps kept at most, newest first (0 = 2)."`
	UpgradeDumpGraceDays int    `yaml:"upgrade_dump_grace_days" doc:"Days an upgrade database dump is kept after its upgrade succeeded (0 = 14)."`
	UpgradeDumpDir       string `yaml:"upgrade_dump_dir" doc:"Directory holding the vornik-upgrade-backup-* directories (empty = the daemon user's home)."`
	// BackupDir and BackupKeep govern `vornikctl backup --scheduled`, which
	// the installer's daily timer runs: archives named
	// vornik-scheduled-<UTC>.tgz go into BackupDir (empty → ~/vornik-backups)
	// and the oldest beyond BackupKeep (0 → 7, at least 2) are deleted. The
	// doctor's backups check reads the same two keys. GitHub #1203; scheduled
	// backups design §4.
	BackupDir  string `yaml:"backup_dir" since:"2026.12.7" doc:"Directory for scheduled backups (empty = ~/vornik-backups). Only vornik-scheduled-*.tgz archives in it are ever pruned."`
	BackupKeep int    `yaml:"backup_keep" since:"2026.12.7" doc:"Scheduled backups kept, newest first (0 = 7; at least 2)."`
}

// ServerConfig holds HTTP server configuration.
type ServerConfig struct {
	Address      string `yaml:"address" doc:"TCP listen address for the HTTP API."`
	ReadTimeout  string `yaml:"read_timeout" doc:"Max time to read a request."`
	WriteTimeout string `yaml:"write_timeout" doc:"Max time to write a response."`
	// UnixSocket, when set, makes the daemon ALSO serve the HTTP API on
	// this unix socket path (alongside the TCP Address). Required for
	// NetworkDaemonOnly agent roles: the daemon socket is bind-mounted
	// into those containers (which run --network=none) so they reach the
	// daemon for MCP + LLM with zero internet egress. Empty = TCP only.
	UnixSocket string `yaml:"unix_socket" doc:"Optional Unix socket path the API is also served on, alongside the TCP address. Required for zero-egress agents."`

	// RealIP configures trusted-proxy client-IP resolution. Required when
	// the daemon sits behind a Cloudflare Zero Trust tunnel (cloudflared on
	// a separate host): without it every caller collapses to the
	// cloudflared IP, and the leftmost-X-Forwarded-For hop a client can
	// append is attacker-controlled (forge/rotate to trip or evade the
	// per-IP lockout). Fail-safe: disabled / empty trust list ⇒ all
	// consumers key on RemoteAddr, so enabling the tunnel REQUIRES
	// configuring this block.
	// see LLD § https://docs.vornik.io
	RealIP RealIPConfig `yaml:"real_ip" json:"real_ip"`
	// PublicBaseURL is the externally-reachable origin (scheme://host[:port])
	// used to render git clone/push HTTPS URLs on the project page.
	// The clone URL is derived at runtime — it is never stored in the DB.
	// Example: https://vornik.example.com
	// Required only when any project enables git.enabled. Empty = no clone URL shown.
	PublicBaseURL string `yaml:"public_base_url" doc:"Public origin (scheme://host[:port]) for git clone/push HTTPS URLs; used only to render the clone URL on the project page."`
	// AcceptedHosts lists the extra Host names the daemon's unauthenticated
	// surfaces answer: the DNS-rebinding guard (GitHub #465). Every route
	// when api.auth_enabled is false; since GitHub #494 also the metrics
	// endpoints whenever they need no credential, in every auth mode.
	// see LLD § https://docs.vornik.io "Amendment 2026-10-21 (#465)"
	// see LLD § https://docs.vornik.io "Amendment 2026-10-21 (#494, #448)"
	AcceptedHosts []string `yaml:"accepted_hosts" json:"accepted_hosts" doc:"Extra Host names the daemon answers on its unauthenticated surfaces: every route when api.auth_enabled is false, and the metrics endpoints whenever they need no credential (DNS-rebinding guard). IP literals, localhost and the public base URL's host are always accepted."`
}

// RealIPConfig is the trusted-proxy real-client-IP policy consumed by the
// internal/httpx/realip middleware that wraps both the API and UI handler
// chains. The middleware reads Header (only) from sources whose IP is in
// TrustedProxies and stores the result in the request context; all six
// historical client-IP derivations now read that one vetted value.
type RealIPConfig struct {
	// Enabled gates header honouring. When false the resolver always keys
	// on RemoteAddr — the fail-safe default.
	Enabled bool `yaml:"enabled" json:"enabled" doc:"Honour the trusted client-IP header from trusted_proxies. Off ⇒ always key on RemoteAddr."`
	// TrustedProxies lists the CIDR blocks / explicit IPs allowed to set
	// the trusted header. For a Cloudflare tunnel this is ONLY the
	// cloudflared host (e.g. ["10.0.0.5/32"]); never a broad range.
	TrustedProxies []string `yaml:"trusted_proxies" json:"trusted_proxies" doc:"CIDRs/IPs trusted to set the real-IP header. List ONLY the cloudflared host."`
	// Header is the trusted client-IP header name. Defaults to
	// CF-Connecting-IP — Cloudflare-set, single-value, NOT client-appendable
	// (unlike X-Forwarded-For).
	Header string `yaml:"header" json:"header" doc:"Trusted client-IP header. Default CF-Connecting-IP."`
}

// DatabaseConfig holds database connection configuration. Driver
// selects the backend; the remaining fields are interpreted per-driver
// (the postgres driver uses Host/Port/User/Password/SSLMode; the
// upcoming sqlite driver will read Path instead).
type DatabaseConfig struct {
	Driver   string `yaml:"driver" doc:"Database backend: \"postgres\" (the default) or \"sqlite\"."`           // Backend driver: "postgres" (default) or "sqlite"
	Host     string `yaml:"host" doc:"PostgreSQL host."`                                                        // PostgreSQL host
	Port     int    `yaml:"port" doc:"PostgreSQL port."`                                                        // PostgreSQL port
	Name     string `yaml:"name" doc:"Database name."`                                                          // PostgreSQL database name
	User     string `yaml:"user" doc:"Database user."`                                                          // PostgreSQL user
	Password string `yaml:"password" doc:"Password. Prefer the VORNIK_DATABASE_PASSWORD environment variable."` // PostgreSQL password
	SSLMode  string `yaml:"sslmode" doc:"One of disable, require, verify-ca, verify-full."`                     // PostgreSQL SSL mode (disable, require, verify-ca, verify-full)
	Path     string `yaml:"path" doc:"SQLite database file. Read only when driver is \"sqlite\"."`              // SQLite database file path (driver="sqlite")

	// MaxOpenConns and MaxIdleConns size the PostgreSQL pool (GitHub #1042).
	// Zero means the built-in default (PoolLimits), not "unlimited".
	MaxOpenConns int `yaml:"max_open_conns" doc:"Most PostgreSQL connections this daemon opens. 0 means the default, 25 (not unlimited). Several daemons on one server must fit together within its max_connections; vornikctl doctor (db_pool_headroom) checks it." since:"2026.12.3"`
	MaxIdleConns int `yaml:"max_idle_conns" doc:"Idle PostgreSQL connections kept open. 0 means the default, 5 (or max_open_conns if smaller). Must not exceed max_open_conns. Both settings apply at the next start." since:"2026.12.3"`
}

// Default PostgreSQL pool limits, used when the settings are zero.
const (
	DefaultDBMaxOpenConns = 25
	DefaultDBMaxIdleConns = 5
)

// PoolLimits returns the effective PostgreSQL pool limits: each setting, or
// its default when zero. The idle default never exceeds the open limit, so a
// small pool (max_open_conns 1 to 4) is valid without also setting
// max_idle_conns (code review 52d8 F1). The one place the defaults apply (#1042).
func (d DatabaseConfig) PoolLimits() (maxOpen, maxIdle int) {
	maxOpen, maxIdle = d.MaxOpenConns, d.MaxIdleConns
	if maxOpen == 0 {
		maxOpen = DefaultDBMaxOpenConns
	}
	if maxIdle == 0 {
		maxIdle = min(DefaultDBMaxIdleConns, maxOpen)
	}
	return maxOpen, maxIdle
}

// applyDefaults resolves an empty Driver to "postgres", the backend
// storage.Open connects for it. Feature gates compare Driver with the literal
// "postgres", so an unresolved `driver: ""` ran on Postgres with those
// features off (2026-09-25).
func (d *DatabaseConfig) applyDefaults() {
	if d.Driver == "" {
		d.Driver = "postgres"
	}
}

// StorageConfig holds artifact storage configuration.
//
// Backend selects the artifact backend:
//   - "" / "filesystem" / "local" — write blobs under ArtifactsPath
//     on the local filesystem (default; behaviour unchanged from
//     pre-phase-4 releases)
//   - "s3" — write blobs to an S3-compatible object store, configured
//     under S3. MinIO and Ceph RGW both work; only the standard
//     S3 v2/v4 protocol is required.
//
// The S3 block is ignored when Backend is not "s3"; this lets operators
// pre-populate credentials and flip the switch without re-editing the
// rest of the config.
type StorageConfig struct {
	ArtifactsPath string          `yaml:"artifacts_path" json:"artifacts_path" doc:"Local directory for artifacts when using the filesystem backend."`
	Backend       string          `yaml:"backend" json:"backend" doc:"filesystem (local disk) or s3 (S3-compatible object store, including MinIO)."`
	S3            S3StorageConfig `yaml:"s3" json:"s3"`
}

// S3StorageConfig holds S3 / S3-compatible (MinIO, Ceph RGW) settings
// for the artifact backend. AccessKeyID / SecretAccessKey may be left
// empty in YAML and supplied via VORNIK_STORAGE_S3_ACCESS_KEY_ID /
// VORNIK_STORAGE_S3_SECRET_ACCESS_KEY env vars (preferred for production
// — same pattern as VORNIK_DATABASE_PASSWORD).
//
// UsePathStyle defaults to false (virtual-host addressing); flip to
// true for MinIO localhost or older S3 deployments. ForceSSL defaults
// to true and should only be disabled for MinIO localhost development.
type S3StorageConfig struct {
	// Endpoint is the S3 endpoint URL. Leave empty for AWS S3 with the
	// SDK's default resolver. Set explicitly for MinIO (e.g.
	// "http://localhost:9000") or non-AWS S3.
	Endpoint string `yaml:"endpoint" json:"endpoint" doc:"S3 endpoint URL. Leave empty for AWS S3; set for MinIO/non-AWS."`
	// Region is the AWS region (e.g. "us-east-1"). Required even for
	// MinIO — the SDK refuses to sign without one. MinIO accepts any
	// non-empty value.
	Region string `yaml:"region" json:"region" doc:"AWS region. Required when backend is s3."`
	// Bucket is the S3 bucket that holds all vornik artifacts. Must
	// exist before the daemon starts; vornik does not auto-create
	// buckets (operator concern: lifecycle policies, versioning,
	// object-lock retention).
	Bucket string `yaml:"bucket" json:"bucket" doc:"Bucket holding artifacts. Required when backend is s3; must already exist."`
	// Prefix optionally namespaces keys (e.g. "vornik/prod") so one
	// bucket can host multiple deployments. Leading/trailing slashes
	// are normalised by the backend; empty means keys live at the
	// bucket root.
	Prefix string `yaml:"prefix" json:"prefix" doc:"Optional key prefix to namespace one bucket across deployments."`
	// AccessKeyID overrides the SDK's default credential chain. Leave
	// empty to let the SDK discover credentials (IAM role, ~/.aws,
	// AWS_ACCESS_KEY_ID). For MinIO you usually set both explicitly.
	AccessKeyID string `yaml:"access_key_id" json:"access_key_id" doc:"Access key. Prefer VORNIK_STORAGE_S3_ACCESS_KEY_ID."`
	// SecretAccessKey pairs with AccessKeyID.
	SecretAccessKey string `yaml:"secret_access_key" json:"-" doc:"Secret key. Prefer VORNIK_STORAGE_S3_SECRET_ACCESS_KEY."` // never serialise back
	// UsePathStyle forces path-style addressing (http://host/bucket/key
	// instead of http://bucket.host/key). Required for MinIO; harmless
	// for AWS S3 in regions that support it. Default false.
	UsePathStyle bool `yaml:"use_path_style" json:"use_path_style" doc:"Force path-style addressing. Set true for MinIO."`
	// ForceSSL requires the endpoint to use HTTPS. Default true.
	// Set false only for MinIO localhost dev (the operator-docs stub
	// explains the trade-off).
	ForceSSL *bool `yaml:"force_ssl" json:"force_ssl" doc:"Require HTTPS. Set false only for local MinIO development."`
}

// UnmarshalYAML accepts both the current snake_case key and the guide's
// camelCase key for backward compatibility.
func (s *StorageConfig) UnmarshalYAML(value *yaml.Node) error {
	type storageAlias struct {
		ArtifactsPath  string          `yaml:"artifacts_path" json:"artifacts_path"`
		StoragePath    string          `yaml:"storage_path"`
		StoragePathAlt string          `yaml:"storagePath"`
		Backend        string          `yaml:"backend" json:"backend"`
		S3             S3StorageConfig `yaml:"s3" json:"s3"`
	}

	var raw storageAlias
	if err := value.Decode(&raw); err != nil {
		return err
	}

	switch {
	case raw.ArtifactsPath != "":
		s.ArtifactsPath = raw.ArtifactsPath
	case raw.StoragePath != "":
		s.ArtifactsPath = raw.StoragePath
	default:
		s.ArtifactsPath = raw.StoragePathAlt
	}

	s.Backend = raw.Backend
	s.S3 = raw.S3

	return nil
}

// ResolveForceSSL returns the effective ForceSSL setting, defaulting
// to true when unset.
func (s S3StorageConfig) ResolveForceSSL() bool {
	if s.ForceSSL == nil {
		return true
	}
	return *s.ForceSSL
}

// NormalizedBackend returns the canonical backend name ("filesystem"
// or "s3"). Empty / "local" / "filesystem" all normalize to
// "filesystem"; "s3" stays "s3". Anything else stays as-given so the
// factory can reject it loudly.
func (s StorageConfig) NormalizedBackend() string {
	switch s.Backend {
	case "", "local", "filesystem":
		return "filesystem"
	default:
		return s.Backend
	}
}

// Validate checks the storage block. Filesystem backend has no extra
// requirements; S3 backend requires Region + Bucket. Credentials are
// optional in YAML — the SDK's default chain (env, ~/.aws, IAM role)
// fills the gap, with env-var overrides honored in the loader.
func (s StorageConfig) Validate() error {
	switch s.NormalizedBackend() {
	case "filesystem":
		return nil
	case "s3":
		if s.S3.Bucket == "" {
			return fmt.Errorf("storage.s3.bucket is required when backend=s3")
		}
		if s.S3.Region == "" {
			return fmt.Errorf("storage.s3.region is required when backend=s3")
		}
		return nil
	default:
		return fmt.Errorf("storage.backend %q is not supported (want \"filesystem\" or \"s3\")", s.Backend)
	}
}

// SchedulerConfig holds scheduler configuration.
type SchedulerConfig struct {
	MaxConcurrentTasks int    `yaml:"max_concurrent_tasks" doc:"Maximum tasks running at once across all projects."`
	LeaseTimeout       string `yaml:"lease_timeout" doc:"How long a task lease is held before it is considered stale."`
	// SpeedAwareTimeouts stretches time budgets on hardware slower than the one
	// the defaults were calibrated on. OFF by default: enabled:false is
	// byte-identical to not having the feature.
	//
	// One declared factor scales the lease and every step timeout (after the
	// tier factor; time only). The lease was scaled first, on a replay
	// (2026-08-15) predicting it would bind; a live slow arm (2026-09-25/26)
	// showed the scheduler renews it while a step runs, and that step budgets
	// are what bind, so they now take the same factor (dynamic-tool-budget
	// design §6.2.1a/§6.2.1b).
	SpeedAwareTimeouts SpeedAwareTimeoutsConfig `yaml:"speed_aware_timeouts"`
	// DefaultStepTimeout is the ceiling for a step whose workflow declares
	// none. It was a 30m constant in executor.DefaultConfig with no way to
	// reach it, which on slow hardware is the difference between a step that
	// finishes and one killed mid-work. Empty keeps the 30m default.
	DefaultStepTimeout string `yaml:"default_step_timeout" doc:"Ceiling for a step whose workflow declares no timeout. Empty = 30m."`
	// ExecutionTimeout caps a whole execution whose workflow declares no
	// maxWallClock; a workflow's own maxWallClock always wins. It was a 30m
	// scheduler field nothing read (05-scheduler §4.12 C1, GitHub #142).
	// Empty keeps the built-in behaviour: no cap.
	ExecutionTimeout string `yaml:"execution_timeout" doc:"Ceiling for a whole execution whose workflow declares no maxWallClock (a workflow's own value always wins). Empty = no ceiling."`
}

// AgentImageUpdateOff is the runtime.agent_image_update value that only reports.
const AgentImageUpdateOff = "off"

// RuntimeConfig holds container runtime configuration.
type RuntimeConfig struct {
	// UserNSMode controls the Podman user namespace mode for agent containers.
	// Empty uses the Podman default.
	UserNSMode string `yaml:"userns_mode" doc:"Podman user-namespace mode for agent containers, used as given with no fallback. Empty tries the default mode, then keep-id, then host (only when allow_host_userns is on)."`

	// AllowHostUserns controls whether vornik is allowed to fall back to --userns=host
	// if rootless podman namespace setup fails. Allowing this reduces isolation.
	AllowHostUserns bool `yaml:"allow_host_userns" doc:"Lets an agent container fall back to the host's user namespace (--userns=host) when the more isolated modes fail. This weakens isolation. Default false."`

	// RunAsUser overrides the container's USER directive, passed to podman as
	// --user. Accepts "uid", "uid:gid" or "user:group" forms. Leave empty to
	// trust the image's own USER. Set to something like "1000:1000" to force
	// non-root execution on images that still default to root.
	RunAsUser string `yaml:"run_as_user" doc:"Override the container user (uid, uid:gid, or user:group). Use to force non-root on root-default images."`

	// DefaultNetwork is the network policy applied to agent roles that
	// don't set runtime.network explicitly. Empty = historical permissive
	// default (rootless slirp4netns egress). "daemon-only" makes
	// zero-egress the default for all roles (the daemon socket is
	// bind-mounted in; requires server.unix_socket), with network:egress as
	// the per-role opt-out for roles that need real egress (e.g. build
	// roles that fetch dependencies). New installations ship "daemon-only".
	// Values: "" | daemon-only | egress | none | host.
	DefaultNetwork string `yaml:"default_network" doc:"Network for agent roles that set none of their own: daemon-only (no internet; requires server.unix_socket), egress (internet access from the container's own network), none, or host (shares the host's network with the agents; avoid it). Empty means the same as egress."`

	// ImageTimeout bounds a podman run or pull of the agent image, which may
	// transfer the image (outcome-quality LLD §S7 #8, GitHub #142). Empty =
	// 15m. Raise it on a slow registry link; every other podman verb but
	// wait is bounded at 60s.
	ImageTimeout string `yaml:"image_timeout" doc:"Bound on a podman run or pull of the agent image, which may download it (a Go duration). Empty = 15m. Raise it on a slow registry link."`

	// AgentImageUpdate says whether the daemon replaces an agent image that is
	// not its release's (GitHub #1291). Empty = auto.
	AgentImageUpdate string `yaml:"agent_image_update" since:"2027.1.0" doc:"What the daemon does at start when the agent image is not the one of its release: auto (default) downloads the release's image, checks its signature and switches to it; off only reports it. Applies to packaged installs"`

	// AgentMemoryLimit caps each agent container's memory ("2GiB", "512MiB").
	//
	// ABSENT (the shipped case) DERIVES a limit from the host: half of total
	// memory shared across max_concurrent_tasks, floored at 512MiB. A fixed
	// default cannot work, because the safety property is a PRODUCT —
	// concurrency x limit <= headroom — and both inputs are properties of the
	// host. An earlier draft shipped a fixed 2GiB beside the default
	// max_concurrent_tasks of 4, which put the over-commit line at 8GiB and
	// would have refused to boot on any smaller host, on a configuration the
	// operator never chose.
	//
	// "none" or "unbounded" runs containers with no limit: the historical
	// behaviour, and the fastest way back to a booting daemon. It needs its
	// own spelling because an absent key and an empty string decode
	// identically in YAML, and those two must mean different things.
	//
	// A value that cannot be parsed is FATAL at load. Falling back to
	// unbounded would reproduce the defect the limit exists to remove: before
	// this existed, ContainerConfig.MemoryLimit was declared, plumbed to
	// podman, and never set by anything — so every agent container ran with
	// the whole host available, and one agent taking 2.99 GB took the box
	// down on 2026-09-20.
	AgentMemoryLimit string `yaml:"agent_memory_limit" doc:"Per-agent-container memory cap (e.g. 2GiB); a bounded container gets no swap. Absent derives from host memory and concurrency; \"none\" disables the limit."`

	// AgentReadOnlyRoot runs agent containers with a read-only root and
	// disk-backed anonymous volumes for /tmp, /var/tmp and the agent's home
	// (GitHub #569; 08-runtime-manager-podman.md, "Change 2026-10-28"). A
	// pointer so managed hosting can refuse an explicit false; absent is off
	// self-hosted and on in managed hosting.
	AgentReadOnlyRoot *bool `yaml:"agent_read_only_root" doc:"Run agent containers with a read-only root filesystem (writable /tmp, /var/tmp and home on disk-backed volumes). Default off; always on in managed hosting."`

	// AgentPidsLimit is the agent container's --pids-limit. 0 emits no flag,
	// so the host podman's containers.conf pids_limit applies, which is no
	// Vornik limit at all. Managed hosting uses ManagedAgentPidsLimit.
	AgentPidsLimit int `yaml:"agent_pids_limit" doc:"Agent container PID limit. 0 (default) leaves podman's own default; managed hosting uses 2048."`

	// AgentLLM configures the LLM endpoint injected into agent containers
	// as environment variables. When empty, values fall back to the chat.*
	// section so that agents use the same LLM as the Telegram bot.
	AgentLLM AgentLLMConfig `yaml:"agent_llm"`

	// WarmPool has no effect since 2027.1.0; see WarmPoolConfig.
	WarmPool WarmPoolConfig `yaml:"warm_pool"`

	// ProjectWorkspacePath is the base dir for per-project persistent workspaces.
	// Each project gets {path}/{projectID}/ mounted at /app/workspace/project/ in containers.
	// Default: derived from VORNIK_DATA_DIR or /var/lib/vornik/workspaces.
	ProjectWorkspacePath string `yaml:"project_workspace_path" doc:"Base directory for per-project persistent workspaces."`

	// ProjectWorkspaceShared is the operator's word that every worker of a
	// cluster sees one folder at ProjectWorkspacePath. It only quiets the
	// doctor's project_folders_shared (GitHub #1543).
	ProjectWorkspaceShared bool `yaml:"project_workspace_shared" doc:"Say true when every worker node of a cluster mounts the same project_workspace_path. It changes nothing but the doctor's warning about project folders that are not shared." since:"2027.1.0"`

	// DependencyCachePath is where `vornikctl deps install` materialises
	// project dependency trees and the daemon mounts them from (project
	// dependency provisioning design §8.2). Empty derives
	// <parent of project_workspace_path>/deps; resolve it with
	// DependencyCacheDir, never by reading this field.
	DependencyCachePath string `yaml:"dependency_cache_path" doc:"Directory for installed project dependency trees (empty: a deps/ sibling of project_workspace_path)."`

	// DelegationDepthLimit caps how many levels deep a delegation chain may
	// run before the engine refuses further delegation. 0 uses the executor
	// default (5). See https://docs.vornik.io §3.
	DelegationDepthLimit int `yaml:"delegation_depth_limit" doc:"Max nesting depth for delegation chains (0 = default)."`

	// DelegationFanOutLimit caps how many child tasks a single parent may
	// create in one delegation batch. 0 uses the executor default (20).
	// See https://docs.vornik.io §3.
	DelegationFanOutLimit int `yaml:"delegation_fanout_limit" doc:"Max child tasks one parent may spawn in a batch (0 = default)."`
}

// AgentLLMConfig holds the LLM connection details passed to agent containers.
type AgentLLMConfig struct {
	Endpoint    string `yaml:"endpoint" doc:"OpenAI-compatible base URL for the LLM agents call. Falls back to the chat section when empty."` // OpenAI-compatible base URL
	APIKey      string `yaml:"api_key" doc:"API key for the agent LLM endpoint."`
	Model       string `yaml:"model" doc:"Default model for agents."`
	ContextSize int    `yaml:"context_size" doc:"Context-window tokens."`    // context window tokens (Ollama num_ctx); 0 = provider default
	MaxTokens   int    `yaml:"max_tokens" doc:"Max output tokens per call."` // max output tokens per call; 0 = omit (use provider default)
	// Timeout bounds a single LLM HTTP call from inside an agent container.
	// Go duration string (e.g. "300s", "5m"). Empty inherits chat.timeout.
	// Prevents a stalled gateway connection from pinning a task for the
	// default 30-minute curl timeout.
	Timeout string `yaml:"timeout" doc:"Bound on a single LLM call from inside an agent."`
	// ToolResultMaxBytes caps how many bytes of a single tool result the
	// agent feeds back to the model (the entrypoint's `head -c`). Large-
	// context models can absorb much more than the historical 50 KB; raise
	// this for 1M-context roles. 0 = use the entrypoint default (256 KiB).
	// Injected as VORNIK_TOOL_RESULT_MAX_BYTES.
	ToolResultMaxBytes int `yaml:"tool_result_max_bytes" doc:"Max bytes of a tool result fed back to the model (0 = agent default 256 KiB)."`
	// ModelLimits sets per-model max_tokens and context_size overrides.
	// Keyed by model name; applied automatically when a role uses that model.
	// Example: {"claude-haiku-4-5": {MaxTokens: 4096}, "claude-opus-4-6": {MaxTokens: 32768}}
	ModelLimits map[string]ModelLimitConfig `yaml:"model_limits"`
	// Tiers maps a role's modelTier (trivial, standard, complex, coding,
	// vision) to this instance's model and fallback (GitHub #880, project and
	// swarm registry design §11). A tier with no entry uses Model.
	Tiers map[string]ModelChoice `yaml:"tiers" doc:"modelTier -> model and fallback for roles that name a tier."`
	// Roles maps "<swarm>/<role>" to a model and fallback, for a choice
	// narrower than a tier. It wins over Tiers; a role's own model wins over
	// both.
	Roles map[string]ModelChoice `yaml:"roles" doc:"\"<swarm>/<role>\" -> model and fallback, ahead of the tier map."`
	// Health configures the per-model agent-LLM circuit breaker (LLD
	// 2026-07-12-agent-llm-health-breaker). Absent/nil Enabled → ON with
	// agent defaults (MinSamples=3 — containers are expensive); explicit
	// enabled:false → off (passthrough). Tunes how fast a sick model trips
	// and fast-fails-over to the role's modelFallback.
	Health ChatHealthConfig `yaml:"health"`
}

// ModelLimitConfig holds output and context limits for a specific model.
// Both fields are optional; zero means inherit the global AgentLLMConfig value.
// ModelChoice is a model and an optional fallback, the value of the
// runtime.agent_llm tiers and roles maps and of a model profile (#880).
type ModelChoice struct {
	Model    string `yaml:"model" json:"model" doc:"Model id."`
	Fallback string `yaml:"fallback,omitempty" json:"fallback,omitempty" doc:"Fallback model id; empty for none."`
}

type ModelLimitConfig struct {
	MaxTokens   int `yaml:"max_tokens" doc:"Output-token cap per call for this model. 0 sends no cap, so the provider's default applies."`
	ContextSize int `yaml:"context_size" doc:"This model's context window, in tokens. 0 uses the provider's default."`
	// Reasoning is the model's default reasoning level, one of
	// ReasoningLevels (GitHub #869). Agent roles get it through their
	// environment, and since GitHub #1017 the daemon's own chat calls get it
	// from the router when they carry no level. A role's or caller's own level
	// wins; empty sends nothing, as before.
	Reasoning string `yaml:"reasoning" doc:"Default reasoning level on this model, for agent roles and the daemon's own chat calls: off, low, medium, high, xhigh or max (empty = the model's own default). A model may treat neighbouring levels as the same. none means off; any other value is ignored, with a warning at start."`
	// ReasoningBudgetTokens is the model's default cap on thinking, in tokens
	// (GitHub #1259). It travels as Reasoning does.
	ReasoningBudgetTokens int `yaml:"reasoning_budget_tokens" doc:"Default cap on this model's thinking, in tokens, for agent roles and the daemon's own chat calls. Set reasoning with it, and keep it below the reply limit (max_tokens). Sent to OpenAI-compatible servers (llama.cpp reads it) and applied to Claude subscription models that take a thinking budget; other providers have no such setting. 0 sends no cap." since:"2027.1.0"`
	// ReasoningTemplateVariable names the chat-template variable that
	// switches this model's reasoning on a llama.cpp-style server, for a
	// template that ignores reasoning_effort (enable_thinking for Gemma 4
	// and Nemotron, reasoning for Cohere's North). Off sends it false, a
	// level true, in chat_template_kwargs (GitHub #869). Unset, a template
	// that refuses a level without its variable is learned from the refusal
	// until restart (GitHub #1015).
	ReasoningTemplateVariable string `yaml:"reasoning_template_variable" doc:"Chat-template variable that switches this model's reasoning on a llama.cpp-style server (e.g. enable_thinking); empty = reasoning_effort only, until a refusal names one (learned until restart)."`
	// Sampling is sent on every OpenAI-compatible request to this model,
	// field by field, unless the request sets the field (GitHub #1041).
	Sampling SamplingConfig `yaml:"sampling" doc:"Sampling settings sent on every OpenAI-compatible request to this model unless the request sets the field: temperature, top_p, top_k, min_p, presence_penalty, frequency_penalty, repetition_penalty. Other providers ignore them." since:"2026.12.3"`
}

// WarmPoolConfig configured the warm container pool. The pool was removed in
// 2027.1.0 (GitHub #1362, LLD 09 §11); the keys stay so that a configuration
// that has them still loads, and the daemon warns when Enabled is set.
type WarmPoolConfig struct {
	Enabled     bool   `yaml:"enabled" doc:"No effect since 2027.1.0: every step gets its own container."`
	IdleTimeout string `yaml:"idle_timeout" doc:"No effect since 2027.1.0."`
	MaxPerRole  int    `yaml:"max_per_role" doc:"No effect since 2027.1.0."`
}

// MetricsConfig holds Prometheus metrics server configuration.
type MetricsConfig struct {
	Enabled bool   `yaml:"enabled" doc:"Expose a Prometheus metrics endpoint."`
	Addr    string `yaml:"addr" doc:"Listen address for the dedicated metrics server."`
	// RequireAdmin gates the MAIN API port's /metrics endpoint behind
	// the admin key when api.auth_enabled is true (audit A5). The
	// Prometheus labels carry project / api-key IDs, so an open
	// /metrics on the LAN-reachable API port lets an unauthenticated
	// scraper enumerate tenant structure. With this set, point the
	// scraper at the dedicated loopback metrics listener (addr) — or
	// give it the scrape token / admin bearer. Default false preserves
	// the open scrape for single-tenant / trusted-network deployments.
	RequireAdmin bool `yaml:"require_admin" doc:"Require the admin key on the main port metrics endpoint."`
	// ScrapeToken is a dedicated READ-ONLY credential the gated
	// /metrics accepts in addition to the admin key (audit A5). Lets a
	// (possibly containerized) Prometheus authenticate WITHOUT being
	// handed the full admin key — a compromised scraper then can't act
	// as admin. Empty disables the token path (admin key only).
	ScrapeToken string `yaml:"scrape_token" doc:"A read-only token the protected /metrics endpoint accepts besides the admin key, so a Prometheus scraper never needs the admin key. Empty: only the admin key works."`
	// PreviousScrapeToken is the scrape token being rotated out, accepted
	// beside ScrapeToken during the overlap (GitHub #582 §6.3 F3). Written and
	// cleared by the rotation operation.
	PreviousScrapeToken string `yaml:"previous_scrape_token" doc:"During a scrape token rotation, the previous token, accepted by /metrics beside scrape_token. Written and cleared by the rotation operation; empty otherwise."`
}

// TracingConfig holds OpenTelemetry tracing configuration.
type TracingConfig struct {
	Enabled  bool   `yaml:"enabled" doc:"Enable OpenTelemetry tracing."`
	Endpoint string `yaml:"endpoint" doc:"OTLP gRPC endpoint for trace export."`
}

// LoggingConfig holds logging configuration.
type LoggingConfig struct {
	Level  string `yaml:"level" doc:"Log level (e.g. info, debug)."`
	Format string `yaml:"format" doc:"Has no effect today: the daemon always writes JSON lines."`
	// Forward configures centralised log forwarding (log shipping) to
	// remote sinks. Disabled by default — when off the daemon's logging
	// is local-only with zero overhead. See
	// https://docs.vornik.io
	Forward LogForwardConfig `yaml:"forward"`
}

// LogForwardConfig is the per-instance log-forwarding block (LLD §4). A
// scope-filtered fan-out of application + audit logs to an HTTP webhook
// and/or syslog sink. Best-effort async; never blocks or crashes the
// daemon.
type LogForwardConfig struct {
	// Enabled turns forwarding on. When false every other field is
	// ignored and the root logger is left untouched.
	Enabled bool `yaml:"enabled" doc:"Enable centralised log forwarding to remote sinks."`
	// Scopes is the allowlist of log categories to ship (e.g. http, llm,
	// memory, executor, audit.admin, audit.tool). Empty while enabled =
	// ship all scopes.
	Scopes []string `yaml:"scopes" doc:"Allowlist of log categories to forward. Empty ships all scopes."`
	// QueueSize bounds the in-memory event queue; overflow is dropped +
	// counted (best-effort). 0 uses the built-in default (10000).
	QueueSize int `yaml:"queue_size" doc:"Bounded forward queue size; overflow is dropped + counted."`
	// BatchSize is the max events shipped per batch. 0 defaults to 100.
	BatchSize int `yaml:"batch_size" doc:"Max events per shipped batch."`
	// FlushInterval forces a partial batch to ship after this long.
	// Empty defaults to 5s.
	FlushInterval string `yaml:"flush_interval" doc:"Max time a partial batch waits before shipping (e.g. 5s)."`
	// HTTP is the bearer-token NDJSON webhook sink.
	HTTP LogForwardHTTPConfig `yaml:"http"`
	// Syslog is the RFC 5424 syslog sink.
	Syslog LogForwardSyslogConfig `yaml:"syslog"`
}

// LogForwardHTTPConfig configures the HTTP webhook sink. The bearer token
// is referenced by env-var NAME (bearer_token_env), resolved at boot — never
// inline in YAML (matches the email/slack *_env secret pattern).
type LogForwardHTTPConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable the HTTP webhook log sink."`
	// URL is the collector ingest endpoint (POST NDJSON).
	URL string `yaml:"url" doc:"Collector ingest URL the HTTP sink POSTs NDJSON to."`
	// BearerTokenEnv names the environment variable holding the bearer
	// token. Required (and must resolve) when the HTTP sink is enabled.
	BearerTokenEnv string `yaml:"bearer_token_env" doc:"Env-var NAME holding the HTTP sink bearer token (never the token itself)."`
	// Timeout is the per-request HTTP timeout. Empty defaults to 5s.
	Timeout string `yaml:"timeout" doc:"Per-request HTTP sink timeout (e.g. 5s)."`
	// MaxRetries bounds the retry count on 5xx / transport error.
	MaxRetries int `yaml:"max_retries" doc:"Max HTTP sink retries on 5xx/transport error."`
}

// LogForwardSyslogConfig configures the syslog sink (RFC 5424).
type LogForwardSyslogConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable the syslog log sink."`
	// Address is host:port of the syslog collector.
	Address string `yaml:"address" doc:"host:port of the syslog collector."`
	// Protocol selects the transport: udp | tcp | tls.
	Protocol string `yaml:"protocol" doc:"Syslog transport: udp | tcp | tls."`
	// CAFile is an optional PEM CA bundle for the tls protocol (system
	// roots otherwise).
	CAFile string `yaml:"ca_file" doc:"Optional PEM CA bundle for syslog tls (system roots otherwise)."`
}

// APIConfig holds API configuration.
type APIConfig struct {
	AuthEnabled bool `yaml:"auth_enabled" json:"auth_enabled" doc:"Require a valid API key on every request. Turn this on for any network-reachable deployment."`
	// AuthDryRun makes AuthMiddleware EVALUATE the would-be auth
	// verdict (log + metric per would-be denial) while admitting
	// every request exactly as auth_enabled=false does today.
	// Evaluation mode only: setting it together with
	// auth_enabled: true is a config error. Used to soak-test the
	// auth flip (2026-05-28 rollback context) before enforcing.
	AuthDryRun bool     `yaml:"auth_dry_run" json:"auth_dry_run" doc:"Evaluate and log auth verdicts without enforcing. Cannot be set together with auth_enabled: true."`
	APIKeys    []string `yaml:"api_keys" json:"api_keys" doc:"Static bearer keys. An entry that is a JSON list (from one environment variable, say) stands for the keys in it. Prefer per-project DB-backed keys via vornikctl key."`
	// ExternalAPIBillingProjectID, when set, attributes every cost
	// row from the third-party OpenAI- + Ollama-compatible proxy
	// surfaces (/v1/chat/completions, /api/chat, /api/generate) to
	// this project unless the caller supplies a
	// X-Vornik-Project-ID header. Empty means rows land under the
	// literal "_external" — visible on the spend dashboard but not
	// rolled into any real project's panel. SaaS deployments
	// typically pin this to a dedicated billing project.
	ExternalAPIBillingProjectID string `yaml:"external_api_billing_project_id" json:"external_api_billing_project_id" doc:"Project that cost rows from the OpenAI- and Ollama-compatible proxy endpoints are charged to when the caller sends no project header and is not limited to one project. Empty: they are recorded under \"_external\", visible on the spend dashboard but in no project's totals."`

	// SingleTenantOperatorID is the operator identity stamped on
	// auth-off requests that need a non-empty operator (wizard
	// sessions, UI drafts banner). Empty falls back to the
	// daemon-wide default `local:dev`. Auth-enabled deployments
	// ignore this — the verified API-key principal wins.
	SingleTenantOperatorID string `yaml:"single_tenant_operator_id" json:"single_tenant_operator_id" doc:"Operator identity recorded on requests when API authentication is off. Empty means \"local:dev\". Ignored when authentication is on: the API key's own principal is used."`

	// RateLimit holds the data-plane rate-limit primitives. Each
	// nested block is optional; a zero block keeps the daemon's
	// pre-2026.6.0 behaviour (no enforcement of that dimension).
	// See internal/ratelimit for the token-bucket primitives.
	RateLimit APIRateLimitConfig `yaml:"rate_limit" json:"rate_limit"`
}

// APIRateLimitConfig holds the data-plane rate-limit configuration
// blocks the AuthMiddleware consumes. Each nested struct is one
// layer in the defence-in-depth stack: PerIP is the unauthenticated
// backstop; per-API-key limits live on the api_keys table rows.
type APIRateLimitConfig struct {
	// PerIP is the unauthenticated backstop applied BEFORE auth.
	// Disabled when RPS or Burst is zero (the legacy default).
	// Honours X-Forwarded-For when the caller's RemoteAddr appears
	// in TrustedProxies; otherwise falls back to RemoteAddr's IP.
	PerIP PerIPRateLimit `yaml:"per_ip" json:"per_ip"`

	// CompanionKey is the default per-key limit for companion keys whose
	// row has no limit of its own (GitHub #847, design 26 §4).
	CompanionKey CompanionKeyRateLimit `yaml:"companion_key" json:"companion_key" since:"2026.11.8"`

	// Backend selects the per-project rate-limiter storage —
	// "memory" (default, legacy single-daemon) or "postgres"
	// (multi-daemon SaaS; counters live in the ratelimit_counters
	// table created by migration 42). Unknown values fall back to
	// "memory" with a startup warning. Per-API-key + per-IP +
	// per-route limiters remain in-process — those primitives are
	// SaaS-acceptable at single-daemon scale and the storage
	// abstraction adds latency to the auth-hot path.
	Backend string `yaml:"backend" json:"backend" doc:"Where per-project rate-limit counters live: \"memory\" (the default, one daemon) or \"postgres\" (shared by several daemons). An unknown value falls back to \"memory\" with a startup warning. Per-key, per-IP and per-route limiters stay in memory either way."`

	// CounterRetention is the lookback the per-table sweeper keeps
	// in ratelimit_counters. Empty / 0 defaults to 24h — covers
	// the trailing-hour cap by a comfortable margin and keeps the
	// table size bounded under sustained traffic. Only consulted
	// when Backend == "postgres".
	CounterRetention string `yaml:"counter_retention" json:"counter_retention" doc:"How long the \"postgres\" backend keeps rate-limit counters before sweeping them, as a duration (for example 24h). Empty or invalid means 24h. Only read when backend is \"postgres\"."`
}

// CompanionKeyRateLimit is the default per-key limit every companion key
// gets when its row sets none (GitHub #847, design 26 §4). Zero RPS or Burst
// takes the default (5 per second, burst 50); Off removes the default only,
// so a key whose row has its own limit is still limited by it.
type CompanionKeyRateLimit struct {
	RPS   int  `yaml:"rps" json:"rps" doc:"Default per-key request rate for companion keys with no limit of their own (0 = 5 per second)."`
	Burst int  `yaml:"burst" json:"burst" doc:"Default per-key burst for companion keys with no limit of their own (0 = 50)."`
	Off   bool `yaml:"off" json:"off" doc:"Turn the default companion-key limit off (the memory benchmark's daemon); a key's own row limit still applies."`
}

// Default companion-key limit (design 26 §4.2).
const (
	DefaultCompanionKeyRPS   = 5
	DefaultCompanionKeyBurst = 50
)

// Validate refuses a negative rate or burst.
func (c CompanionKeyRateLimit) Validate() error {
	if c.RPS < 0 || c.Burst < 0 {
		return fmt.Errorf("api.rate_limit.companion_key: rps (%d) and burst (%d) must not be negative", c.RPS, c.Burst)
	}
	return nil
}

// Effective returns the limit to apply and whether one applies at all.
func (c CompanionKeyRateLimit) Effective() (rps, burst int, on bool) {
	if c.Off {
		return 0, 0, false
	}
	rps, burst = c.RPS, c.Burst
	if rps <= 0 {
		rps = DefaultCompanionKeyRPS
	}
	if burst <= 0 {
		burst = DefaultCompanionKeyBurst
	}
	return rps, burst, true
}

// PerIPRateLimit is the per-client-IP backstop token-bucket. Sits
// in front of AuthMiddleware so an unauthenticated flood can't
// even reach the auth path. RPS == 0 OR Burst == 0 disables.
type PerIPRateLimit struct {
	// RPS is the sustained per-IP refill rate. Sensible defaults
	// (when both fields are non-zero in the daemon config) are 20
	// rps + 40 burst — high enough that one operator with a
	// reload-script doesn't trip it, low enough that a runaway
	// loop stops after ~2 s.
	RPS int `yaml:"rps" json:"rps" doc:"Per-IP sustained request rate (unauthenticated backstop)."`
	// Burst is the bucket capacity (max instantaneous concurrent
	// requests). When zero, the limiter never allocates a bucket
	// — the layer is effectively off.
	Burst int `yaml:"burst" json:"burst" doc:"Per-IP burst capacity."`
	// TrustedProxies lists the CIDR blocks / explicit IPs the
	// daemon trusts to set X-Forwarded-For.
	//
	// Deprecated: superseded by server.real_ip.trusted_proxies, which
	// drives ALL client-IP consumers (not just the per-IP limiter) and
	// honours the spoof-safe CF-Connecting-IP header instead of
	// leftmost-X-Forwarded-For. When server.real_ip.trusted_proxies is
	// empty but this field is set, the daemon falls back to this list and
	// logs a one-time startup WARNING. Migrate to server.real_ip.
	TrustedProxies []string `yaml:"trusted_proxies" json:"trusted_proxies" doc:"Deprecated: use server.real_ip.trusted_proxies. CIDRs/IPs trusted to set X-Forwarded-For."`
}

// TradingConfig holds the daemon-side trading-channel configuration.
type TradingConfig struct {
	// Auth gates HMAC request-authentication on the
	// /api/v1/internal/trading-* endpoints.
	Auth TradingAuthConfig `yaml:"auth" json:"auth"`
	// CrossCheck configures the periodic broker-vs-vornik equity
	// cross-checker (the source-of-truth-agreement half of the trading
	// time-series validation — the DB-only checks ship as the
	// trading-series feature-doctor check).
	CrossCheck TradingCrossCheckConfig `yaml:"cross_check" json:"cross_check"`
}

// TradingCrossCheckConfig configures the periodic equity cross-checker:
// a leader-gated ticker that fetches each trading project's LIVE broker
// equity (/caps) and compares it to vornik's most recent persisted
// snapshot, emitting vornik_trading_equity_drift_usd +
// vornik_trading_equity_crosscheck_anomalies. Observational only — it
// places no orders and changes no trading behaviour. Opt-in (default off)
// because it adds a live broker fetch to the daemon's background load.
// See trading-report-perf-first-and-series-validation-design.md.
type TradingCrossCheckConfig struct {
	// Enabled turns the cross-checker on. Default false.
	Enabled bool `yaml:"enabled" json:"enabled" doc:"Run the periodic broker-vs-vornik equity cross-checker."`
	// Interval is the tick cadence (e.g. "15m"). Empty / 0 defaults to
	// 15m — coarser than the 5m sampler since this is a health check,
	// not a data collector.
	Interval string `yaml:"interval" json:"interval" doc:"Equity cross-check cadence (default 15m)."`
	// TolerancePct flags drift when |live-recorded|/live*100 exceeds it.
	// Empty / 0 defaults to 1.0.
	TolerancePct float64 `yaml:"tolerance_pct" json:"tolerance_pct" doc:"Equity drift tolerance in percent (default 1.0)."`
	// MaxSnapshotAge flags a stalled sampler when the newest snapshot is
	// older than this (e.g. "15m"). Empty / 0 defaults to 15m.
	MaxSnapshotAge string `yaml:"max_snapshot_age" json:"max_snapshot_age" doc:"Snapshot staleness bound (default 15m)."`
}

// TradingAuthConfig configures HMAC request authentication for the
// broker→daemon trading channel. The same shared secret is configured
// on the daemon (verify) and the broker (sign,
// VORNIK_BROKER_TRADING_HMAC_SECRET). See
// https://docs.vornik.io
//
// Rollout is two-phase to avoid a flag-day: deploy the secret to BOTH
// sides with Enabled=false first (the daemon ignores any signature,
// the broker stamps one anyway), confirm signed traffic in logs, then
// flip Enabled=true to start rejecting unsigned/invalid requests.
type TradingAuthConfig struct {
	// Enabled turns on fail-closed HMAC verification. When false the
	// endpoints behave exactly as before (bearer auth only) —
	// backward-compatible. Default false.
	Enabled bool `yaml:"enabled" json:"enabled" doc:"Require a valid HMAC signature on the broker-to-daemon trading-channel endpoints."`
	// Secret is the shared HMAC key. Prefer SecretFile (keeps the
	// plaintext out of YAML); ${VAR} expansion also works. Required
	// when Enabled is true.
	Secret string `yaml:"secret" json:"secret" doc:"Shared HMAC secret for trading-channel auth (prefer secret_file)."`
	// SecretFile is a path read at load time into Secret (whitespace
	// trimmed), then cleared — mirrors auth.providers.github
	// .client_secret_file. Preferred over inline Secret.
	SecretFile string `yaml:"secret_file" json:"secret_file" doc:"Path to the trading HMAC secret (preferred over inline secret)."`
	// ClockSkew is the timestamp freshness window (e.g. "5m"). A
	// request whose signing timestamp is more than this far from the
	// daemon's clock, in either direction, is rejected. Empty / 0
	// defaults to 5m.
	ClockSkew string `yaml:"clock_skew" json:"clock_skew" doc:"Trading-auth timestamp freshness window (default 5m)."`
}

// ChatConfig holds chat client configuration. Supported providers:
//   - "http" (default): OpenAI-compatible HTTP endpoint. Requires
//     endpoint, api_key, and model.
//   - "claude-cli": shells out to the `claude` CLI (Claude Code),
//     reusing whatever auth it's already configured with. endpoint and
//     api_key are ignored for this provider; model is passed through
//     to `--model` and may be left empty to let Claude Code pick.
//   - "codex-cli": shells out to the `codex exec` CLI (OpenAI Codex),
//     reusing its existing auth. Under ChatGPT-account auth, leave
//     model empty — the CLI rejects per-request model selection in
//     that mode. Under OpenAI API-key auth, model is honored.
//   - "codex-subscription": available only as a router sub-provider;
//     talks directly to the ChatGPT-subscription Codex Responses API
//     using auth from `codex login`.
//   - "router": composes multiple providers and dispatches each
//     request to the one whose prefix matches the requested model.
//     See ChatRouterConfig below.

// ChatCompactionConfig governs read-path conversation compaction. When
// Enabled, AddMessage stops token-trimming (the message-count cap still
// bounds storage) and the send path emits a deterministic topic gist of the
// overflow turns instead of dropping them. Absent block → disabled → legacy
// truncation, byte-for-byte.
type ChatCompactionConfig struct {
	Enabled      bool `yaml:"enabled" doc:"Summarize overflow turns into a topic gist instead of dropping them."`
	MaxGistTerms int  `yaml:"max_gist_terms" doc:"Topics retained in the compaction gist (0 = default 24)."`
}

type ChatConfig struct {
	Enabled bool `yaml:"enabled" doc:"Turn the chat client on."`
	// Provider selects the backend. Unknown values fall back to HTTP
	// with a warning at startup (see service container initChat).
	Provider string `yaml:"provider" doc:"http (OpenAI-compatible) or router (multi-provider)."`
	// CLIBinary overrides the CLI binary path when
	// Provider is a *-cli backend. Empty resolves via PATH.
	// (For Provider=="router", each sub-provider in router.* has its
	// own binary/endpoint fields; this field is ignored.)
	CLIBinary string `yaml:"cli_binary" doc:"Path of the CLI binary when the chat provider is a CLI backend. Empty finds it on PATH. Ignored by the router provider, whose sub-providers each set their own."`
	// Router holds multi-provider config used when Provider=="router".
	Router   ChatRouterConfig `yaml:"router"`
	Endpoint string           `yaml:"endpoint" doc:"OpenAI-compatible base URL (single-provider mode)."`
	APIKey   string           `yaml:"api_key" doc:"API key for the endpoint. Prefer an environment variable."`
	// Model is the default model identifier used when the caller doesn't
	// pin one per request. Semantics depend on Provider:
	//
	//   - "http" / "claude-cli" / "codex-cli": Model is the only model
	//     the configured client will run; per-request overrides via the
	//     proxy's chat.ModelOverridable path swap it out per call.
	//   - "router": Model is promoted to the router's fallback
	//     sub-provider as its effective default — used for callers that
	//     hit Router.Complete (autonomy lead, telegram free-form chat,
	//     dispatcher) without a per-request model. Per-route requests
	//     still pin via WithModel(req.Model) and ignore this. Set
	//     router.<sub>.model when you need a different per-sub-provider
	//     default; leave it unset to inherit Model.
	Model string `yaml:"model" doc:"Default model identifier when a request does not pin one."`
	// ModelCapabilities declares which modalities each model can
	// perceive, keyed by model id, with values drawn from text,
	// vision, and audio. An undeclared model falls back to
	// mediakind's built-in id patterns and then to text-only —
	// fail-closed, so an unrecognised model is assumed blind and
	// media work hands over to a specialist instead of being sent
	// to a model that would ignore the pixels and answer anyway.
	//
	// Declare a model text-only to override a pattern match, which
	// is how an operator records "this provider's path for this
	// model does not actually accept images" (e.g. glm-5.2 over the
	// Ollama Cloud OpenAI-compat surface).
	//
	// see LLD § https://docs.vornik.io §4.7
	ModelCapabilities map[string][]string `yaml:"model_capabilities" doc:"Per-model modality declarations (text, vision, audio). Undeclared models fall back to built-in id patterns, then text-only."`
	// WizardModel pins the model the conversational project-setup
	// wizard (internal/projectwizard) uses, independent of the
	// dispatcher/autonomy default in Model. Empty inherits Model (the
	// historical behaviour). Set this when the default chat model is a
	// poor fit for the wizard's per-turn load — it sends the full
	// transcript + template-gallery priors + the envelope JSON-schema
	// every turn, so a small-context model (or one that's rate-limited
	// / quota-capped on this deployment, e.g. a Vertex preview) hits
	// token/limit errors partway through and the wizard can't finish.
	// Resolved through the same router prefix-routing as any pinned
	// model, so a "google/" or "anthropic." prefix routes correctly.
	WizardModel string `yaml:"wizard_model" doc:"Model for the project-setup wizard."`
	// FixItModel pins the model the Fix-It Doctor repair chat
	// (internal/fixitdoctor) uses, independent of the dispatcher/
	// autonomy default in Model. Empty inherits Model, same fallback
	// convention as WizardModel above.
	FixItModel string `yaml:"fixit_model" doc:"Model for the Fix-It Doctor repair chat."`
	// OptionalWork switches off optional LLM work (every call marked
	// chat.WithBestEffort: narration lines, memory titles, classification,
	// consolidation narratives, reranking) per model, for a backend too slow
	// to serve it beside the task traffic. Refused calls make no request and
	// each caller degrades as it would without an answer. Unset = today.
	//
	// see LLD § https://docs.vornik.io §5.3d
	OptionalWork ChatOptionalWorkConfig `yaml:"optional_work"`
	Timeout      string                 `yaml:"timeout" doc:"Bound on a single LLM round-trip."`
	// DispatchTimeout caps one complete interactive turn (multi-LLM-call,
	// multi-tool-call) for the dispatcher. Semantically different from
	// Timeout, which limits a single LLM round-trip. A turn that calls
	// the LLM N times with tool calls in between needs at least N ×
	// Timeout plus tool-execution overhead, so binding the two 1:1
	// would cause every multi-step request to time out on call #2.
	// Empty / 0 defaults to max(Timeout × 3, 15m) so project-scanning
	// or multi-file-edit turns have room to run.
	DispatchTimeout  string `yaml:"dispatch_timeout" doc:"Bound on one complete interactive (multi-call) turn."`
	MaxHistory       int    `yaml:"max_history" doc:"Max conversation messages kept."`
	MaxHistoryTokens int    `yaml:"max_history_tokens" doc:"Soft token budget for history trimming."` // soft token budget for conversation trim; 0 = derive from context_size
	// Compaction replaces blind history truncation with a read-path gist:
	// when enabled, older turns that don't fit the per-payload token budget
	// are condensed into one deterministic topic-summary message instead of
	// being dropped silently. Default off → legacy truncation.
	Compaction        ChatCompactionConfig `yaml:"compaction"`
	MaxToolIterations int                  `yaml:"max_tool_iterations" doc:"Tool-call loop cap per dispatcher turn."` // dispatcher tool-call loop cap; 0 = default (10)
	// DeferredToolThreshold tunes F12 deferred tool loading: when a
	// project's MCP tool catalog exceeds this count, chat sessions see
	// tool_search instead of the full catalog (tools the system prompt
	// names explicitly stay pinned visible). 0 = default (20); negative
	// = never defer. Added after the 2026-07-15 incident where
	// the assistant catalog crossed the fixed threshold and the
	// dispatcher declared it had "no access" to a documented tool.
	DeferredToolThreshold int `yaml:"deferred_tool_threshold" doc:"MCP catalog size above which chat sessions defer MCP tools behind tool_search. 0 = default (20); negative = never defer."`
	MaxConcurrentRequests int `yaml:"max_concurrent_requests" doc:"Max in-flight chat backend calls; excess queues."` // max in-flight chat backend calls; less-urgent requests queue
	ContextSize           int `yaml:"context_size" doc:"Context-window tokens."`                                      // context window tokens; 0 = provider default
	MaxTokens             int `yaml:"max_tokens" doc:"Max output tokens per call."`                                   // max output tokens per call; 0 = provider default
	// Thinking/reasoning is configured PER SUBPROVIDER under the router
	// (claude_subscription.thinking_budget, codex_subscription.effort_level,
	// claude_cli.effort_level), not as a top-level chat knob — a top-level
	// flag was removed 2026-06-23 because initChatRouter never read it (it
	// only worked on the legacy single-`http` provider path).

	// PromptCacheMode turns on provider-native prompt-prefix
	// caching. Default empty / "off". Recognised values:
	//
	//   - "off"    — no annotations (default).
	//   - "auto"   — when a request doesn't carry an explicit
	//                CacheStrategy, the chat proxy stamps one with
	//                mode=auto so Bedrock + Anthropic converters
	//                auto-mark the system block. Recommended.
	//   - "prefix" — an old name for auto (GitHub #1330).
	//
	// OpenRouter gets a session id, and marks for Claude and Qwen. The
	// other sub-providers (OpenAI-compat, Vertex, Ollama, the CLIs) take
	// no mark, and most cache by themselves whatever this says. See
	// https://docs.vornik.io, Phase J.
	PromptCacheMode string `yaml:"prompt_cache_mode" doc:"Provider-native prompt caching: off or auto (recommended). The old value prefix means auto."`
}

// ProviderConfigured reports whether the chat provider is specified
// for its provider family. The single-provider HTTP path ("", "http",
// "openai" — empty defaults to http) needs endpoint + model; it does
// NOT require an api key, since local endpoints (Ollama) need none and
// keyed providers commonly supply the key via a ${ENV} placeholder
// resolved at runtime. The "router" provider configures its
// sub-providers under router.* (validated by the daemon at startup)
// and the CLI providers ("claude-cli", "codex-cli") shell out to a
// local binary — neither carries a top-level endpoint/model/key.
// Centralised here because the setup page (ui.setupStepState) and the
// onboarding detector (onboarding.Detect) both need the same
// family-aware check: a working router deployment was wrongly reported
// "chat backend not configured" / "onboarded: no" (2026-07-04).
// Families mirror the switch in service/container_chat.go's initChat.
// Does NOT check Enabled — callers gate on that separately.
func (c ChatConfig) ProviderConfigured() bool {
	switch strings.TrimSpace(c.Provider) {
	case "router", "claude-cli", "codex-cli":
		return true
	default: // "", "http", "openai" — the single-provider HTTP path
		return strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.Model) != ""
	}
}

// ChatOptionalWorkConfig selects the models whose optional LLM work is refused.
type ChatOptionalWorkConfig struct {
	Disabled       bool     `yaml:"disabled" doc:"Refuse all optional LLM work (narration, memory titles/classes/narratives, reranking) on every model."`
	DisabledModels []string `yaml:"disabled_models" doc:"Refuse optional LLM work on these model ids (exact match). For a backend too slow to serve it beside task traffic."`
}

// ChatRouterConfig composes multiple providers behind a single
// chat.Provider. Each sub-provider is optional — an absent/disabled
// block means that kind isn't available, so no routes can point at it.
// The "default" kind picks which one handles requests that don't match
// any explicit route (and serves as the dispatcher's fallback too).
type ChatRouterConfig struct {
	// Default names the sub-provider used when no route prefix
	// matches. Must be one of "claude-cli", "codex-cli",
	// "codex-subscription", or "http".
	// Required when Provider=="router".
	Default string `yaml:"default" doc:"Sub-provider used when no route matches. Required for router."`

	// ClientListProviders narrows the model lists clients read, Ollama's
	// /api/tags and the OpenAI-compatible /v1/models, to these sub-providers
	// (GitHub #1228). The console's /api/v1/models stays complete, and a model
	// from another provider is still served by name.
	ClientListProviders []string `yaml:"client_list_providers" since:"2026.12.7" doc:"Sub-providers whose models the client model lists show (Ollama /api/tags and OpenAI /v1/models), for example [ollama_cloud, http]. Empty lists every provider. The console's /api/v1/models stays complete, and a model from another provider is still served by name. Each name must be an enabled sub-provider."`

	// ModelFallbacks maps a primary model to a fallback ("twin") model for the
	// NON-swarm chat paths (dispatcher/autonomy/wizard + pinned workers). When a
	// primary's circuit is open, the router-level FallbackProvider retries once
	// on the mapped model. Both keys and values route by prefix like any pinned
	// model. Empty = no non-swarm fallback (swarm agents use their role
	// modelFallback regardless). See
	// https://docs.vornik.io
	ModelFallbacks map[string]string `yaml:"model_fallbacks" doc:"Non-swarm per-model fallback map (primary model -> fallback model), used when the primary's circuit is open or it returns a 429, 5xx or timeout. Give chat.model an entry on another provider. Empty disables non-swarm fallback."`

	// ClaudeCLI configures the subprocess-backed Claude Code sub-provider.
	// Deprecated: prefer ClaudeSubscription — the CLI adds ~200ms
	// subprocess startup and uses a tool-call prompt-engineering shim
	// instead of native tool_use blocks.
	ClaudeCLI ChatCLISubConfig `yaml:"claude_cli"`
	// ClaudeSubscription configures the direct-API claude-subscription
	// sub-provider. Reads ~/.claude/.credentials.json (Claude Code
	// login) and POSTs to https://api.anthropic.com/v1/messages with
	// the OAuth beta unlock header. No subprocess, native tool_use
	// blocks, real per-delta streaming.
	ClaudeSubscription ChatClaudeSubscriptionSubConfig `yaml:"claude_subscription"`
	// Anthropic configures Anthropic's native Messages API with an API key
	// (GitHub #1237). Use it rather than HTTP for a Claude key: prompt caching
	// works on the native API only.
	Anthropic ChatAnthropicSubConfig `yaml:"anthropic"`
	// CodexCLI configures the Codex CLI subprocess sub-provider.
	// Deprecated: prefer CodexSubscription — the CLI forces built-in
	// tools we can't disable.
	CodexCLI ChatCLISubConfig `yaml:"codex_cli"`
	// CodexSubscription configures the direct-API codex-subscription
	// sub-provider. Reads ~/.codex/auth.json (Codex CLI login) and
	// posts to https://chatgpt.com/backend-api/codex/responses. No
	// subprocess, so no forced built-in tools; our shim is the only
	// way the model can call anything.
	CodexSubscription ChatCodexSubscriptionSubConfig `yaml:"codex_subscription"`
	// HTTP configures the OpenAI-compatible HTTP sub-provider.
	HTTP ChatHTTPSubConfig `yaml:"http"`
	// Endpoints are further OpenAI-compatible servers, by name (GitHub #819).
	// Each is a sub-provider of kind "http:<name>". See chat_endpoints_819.go.
	Endpoints map[string]ChatEndpointConfig `yaml:"endpoints"`
	// Vertex configures Google Vertex AI (Gemini) accessed via API key
	// against Vertex's OpenAI-compat endpoint. Separate from HTTP because
	// the auth header is different (`X-Goog-Api-Key` rather than
	// `Authorization: Bearer`) and the endpoint URL is built from
	// project_id + location rather than supplied whole.
	Vertex ChatVertexSubConfig `yaml:"vertex"`
	// OpenRouter configures the OpenRouter sub-provider — an
	// OpenAI-compatible gateway aimed primarily at OpenRouter's free-tier
	// models (model IDs ending in ":free", billed at $0). Separate from
	// HTTP because it carries app-attribution headers (HTTP-Referer /
	// X-Title), bakes in the openrouter.ai endpoint, and can hard-guard
	// against accidental paid spend via free_only. Route ":free" models
	// here with a suffix route — see ChatRouteConfig.Suffix.
	OpenRouter ChatOpenRouterSubConfig `yaml:"openrouter"`
	// OllamaCloud configures the Ollama Cloud sub-provider — Ollama's
	// hosted large open-weight models (gpt-oss, qwen3-coder, glm-*,
	// kimi-k2*, etc.) accessed via Ollama's OpenAI-compat endpoint.
	// Deliberately has no auto-added default route — see
	// ChatOllamaCloudSubConfig and the design doc for why.
	OllamaCloud ChatOllamaCloudSubConfig `yaml:"ollama_cloud"`
	// Bedrock configures the AWS Bedrock Converse API as a native
	// sub-provider. Separate from HTTP because Bedrock isn't
	// OpenAI-compat: the wire shape is Converse (system + messages
	// split, different content-block schema, SigV4 auth via the AWS
	// SDK credential chain). Use this instead of routing
	// `<provider>.<model>` IDs (zai.*, qwen.*, anthropic.*, etc.)
	// through an OpenAI-compat proxy. See the migration plan in
	// commit history if you're moving roles off the proxy.
	Bedrock ChatBedrockSubConfig `yaml:"bedrock"`

	// Routes lists model-prefix → sub-provider mappings. First-match
	// wins, so order matters; more specific prefixes go first. When
	// empty, a sensible default table is applied at init time:
	//   claude-  → claude_cli
	//   gpt-     → codex_subscription
	//   o3-      → codex_subscription
	//   o4-      → codex_subscription
	//   codex    → codex_subscription
	//   gemini-  → vertex
	//   google/  → vertex
	Routes []ChatRouteConfig `yaml:"routes"`

	// Health tunes the per-(route, model) circuit breaker that stops routing
	// to a model that is failing hard, so a provider outage fails over
	// immediately instead of burning the retry ladder (LLD
	// 2026-07-11-model-health-circuit-breaker). Default on with conservative
	// thresholds; set enabled:false to disable.
	Health ChatHealthConfig `yaml:"health"`
}

// ChatHealthConfig tunes the model-health circuit breaker (LLD
// 2026-07-11-model-health-circuit-breaker §9). Zero/absent values fall back
// to the design defaults at resolution time.
type ChatHealthConfig struct {
	// Enabled activates the breaker. A pointer so an ABSENT block defaults to
	// ON (nil → on) while an explicit `enabled: false` disables it.
	Enabled *bool `yaml:"enabled" doc:"Activate the model-health circuit breaker (default on; false disables)."`
	// Window is the rolling failure window (Go duration; empty → 60s).
	Window string `yaml:"window" doc:"Rolling failure window, e.g. 60s (default 60s)."`
	// MinSamples is the in-window failure floor before tripping (0 → 5 for
	// chat.health, 3 for runtime.agent_llm.health).
	MinSamples int `yaml:"min_samples" doc:"Minimum in-window failures before the breaker can trip (default 5 for chat.health, 3 for runtime.agent_llm.health)."`
	// FailureRate is the trip threshold as a fraction (0 → 0.5).
	FailureRate float64 `yaml:"failure_rate" doc:"Failure fraction at/above which the breaker trips (default 0.5)."`
	// OpenCooldown is how long OPEN waits before a HALF_OPEN probe (empty → 30s).
	// A provider usage limit holds longer (chat.openHold, GitHub #1252).
	OpenCooldown string `yaml:"open_cooldown" doc:"How long the circuit stays open before a half-open probe, e.g. 30s (default 30s). After a provider usage limit it stays open longer: until the reset time the provider gave, at most 1h, or 5m when it gave none."`
}

// ChatCLISubConfig describes one CLI-backed sub-provider.
type ChatCLISubConfig struct {
	// Enabled gates the sub-provider. When false, routes pointing at
	// this kind are dropped at init time with a warning.
	Enabled bool `yaml:"enabled" doc:"Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false."`
	// Binary is the CLI binary's absolute path. Empty resolves via
	// PATH — usually fine interactively but systemd user services
	// inherit a minimal PATH, so setting an absolute path is safer.
	Binary string `yaml:"binary" doc:"Absolute path of the CLI binary. Empty finds it on PATH; a systemd user service has a minimal PATH, so an absolute path is safer."`
	// Model is the default --model argument. Leave empty to let the
	// CLI pick (required for Codex under ChatGPT-account auth).
	Model string `yaml:"model" doc:"Model passed to the CLI as --model. Empty lets the CLI choose its default; codex-cli signed in with an account needs it empty."`
	// EffortLevel controls CLAUDE_CODE_EFFORT_LEVEL for the claude
	// CLI subprocess (Sonnet 4.6 / Opus 4.6 / Opus 4.7 adaptive
	// reasoning). Values: "low", "medium", "high", "xhigh", "max".
	// Empty = use the CLI's default. Ignored for codex-cli.
	// Defaults to "low" when unset — the proxy's tool-calling use
	// case rarely benefits from deep reasoning and higher levels
	// can produce multi-minute turns that exceed agent timeouts.
	EffortLevel string `yaml:"effort_level" doc:"CLI reasoning effort: low|medium|high|xhigh|max (default low); honored by claude-cli, ignored by codex-cli."`
}

// ChatHTTPSubConfig describes the HTTP sub-provider used by the router.
type ChatHTTPSubConfig struct {
	Enabled  bool   `yaml:"enabled" doc:"Enable the OpenAI-compatible sub-provider."`
	Endpoint string `yaml:"endpoint" doc:"Endpoint URL for the HTTP sub-provider."`
	APIKey   string `yaml:"api_key" doc:"API key for the HTTP sub-provider."`
	Model    string `yaml:"model" doc:"Default model for the HTTP sub-provider."`
	// MaxTokens caps the per-call output tokens for this
	// subprovider. 0 inherits chat.max_tokens; if both are unset
	// the upstream gateway picks a default (Bedrock applies the
	// model's hard max output, often 128k+, which collapses the
	// usable input budget on long-context models like glm-5).
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap for each call to this sub-provider. 0 inherits chat.max_tokens; if both are 0 the upstream picks its own default, which may leave little room for input on long-context models."`
}

// ChatVertexSubConfig describes the Google Vertex AI (Gemini) sub-provider.
// Auth is API-key only — service-account OAuth is intentionally out of scope,
// since the deployment model for vornik is long-lived daemons where a
// rotated API key is simpler to operate than short-lived access tokens.
// Requests land on Vertex's OpenAI-compatibility endpoint, so the wire shape
// matches the HTTP sub-provider exactly; only the auth header name and the
// endpoint URL differ.
type ChatVertexSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable Google Vertex AI (Gemini)."`
	// APIKey is the raw Vertex API key; carried in `X-Goog-Api-Key`.
	// Required.
	APIKey string `yaml:"api_key" doc:"Vertex API key."`
	// ProjectID is the GCP project that owns the Vertex endpoint. Required.
	ProjectID string `yaml:"project_id" doc:"GCP project that owns the Vertex endpoint."`
	// Location is the Vertex region, e.g. "us-central1" or "global".
	// Empty defaults to "global", whose hostname is
	// `aiplatform.googleapis.com`; non-global locations use
	// `<location>-aiplatform.googleapis.com`.
	Location string `yaml:"location" doc:"Vertex region; defaults to global."`
	// Model is the default Gemini model identifier in Vertex's
	// OpenAI-compat form (e.g. "google/gemini-2.5-pro",
	// "google/gemini-2.5-flash"). Per-role `model:` values routed here
	// should use the same naming.
	Model string `yaml:"model" doc:"Default Vertex model."`
	// Endpoint overrides the constructed URL. Leave empty in normal
	// deployments — set only when talking to a proxy or a preview
	// endpoint that doesn't follow the standard hostname pattern.
	Endpoint string `yaml:"endpoint" doc:"Overrides the provider URL the daemon builds. Leave empty unless you call through a proxy or a preview endpoint."`
	// MaxTokens caps the response output length. 0 = use the provider
	// default.
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap per call. 0 uses the provider's default."`
}

// ChatOpenRouterSubConfig describes the OpenRouter sub-provider. Requests
// land on OpenRouter's OpenAI-compatibility endpoint
// (https://openrouter.ai/api/v1), so the wire shape matches the HTTP
// sub-provider exactly; what differs is the baked-in endpoint, the
// app-attribution headers, the optional free-only guard, and free-tier
// model discovery. See https://docs.vornik.io
type ChatOpenRouterSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable the OpenRouter sub-provider."`
	// APIKey is the OpenRouter API key; carried as `Authorization:
	// Bearer <key>`. Required when Enabled.
	APIKey string `yaml:"api_key" doc:"OpenRouter API key."`
	// Endpoint overrides the OpenAI-compat base URL. Empty defaults to
	// https://openrouter.ai/api/v1. Set only for a proxy/preview.
	Endpoint string `yaml:"endpoint" doc:"Base URL of the OpenAI-compatible API. Empty uses the provider's public endpoint; set it only for a proxy."`
	// Model is the default model ID used when no per-request override is
	// supplied — typically a ":free" variant
	// (e.g. "deepseek/deepseek-r1:free"). Per-role `model:` values routed
	// here should use OpenRouter's "<vendor>/<model>[:free]" naming.
	Model string `yaml:"model" doc:"OpenRouter default model."`
	// FreeOnly, when true, makes the sub-provider reject any request for
	// a non-":free" model with a typed error before any network call —
	// a hard guard against accidental spend. Default false (free tier is
	// the common case, but paid models stay reachable).
	FreeOnly bool `yaml:"free_only" doc:"Reject any non-:free model — a hard guard against accidental spend."`
	// Referer sets the HTTP-Referer header OpenRouter uses for app
	// attribution. Empty defaults to "vornik/<version>" (no website URL).
	Referer string `yaml:"referer" doc:"HTTP-Referer header the provider uses to attribute calls to an app. Empty means \"vornik/<version>\"."`
	// Title sets the X-Title header (app display name). Empty defaults to
	// "vornik".
	Title string `yaml:"title" doc:"X-Title header: the app name the provider shows. Empty means \"vornik\"."`
	// MaxTokens caps per-call output tokens. 0 inherits chat.max_tokens.
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap per call. 0 inherits chat.max_tokens."`
}

// ChatOllamaCloudSubConfig describes the Ollama Cloud sub-provider.
// Requests land on Ollama Cloud's OpenAI-compatibility endpoint
// (https://ollama.com/v1), so the wire shape matches the HTTP
// sub-provider exactly — what differs is the baked-in endpoint and,
// per the design doc, the deliberate ABSENCE of any auto-added
// default route. Ollama Cloud's catalogue re-hosts other vendors'
// models under their own bare names (e.g. "gpt-oss" collides with the
// OpenAI "gpt-" default prefix; "gemini-3-flash-preview" collides
// with the Vertex "gemini-" default prefix), so a hardcoded prefix
// table would risk silently stealing traffic from real GPT/Gemini
// requests the next time Ollama Cloud adds a rehosted family. Reach
// this sub-provider via `router.default: ollama_cloud` or explicit
// `router.routes` entries — both already fully supported by the
// existing routing config, no new primitive needed. See
// https://docs.vornik.io
type ChatOllamaCloudSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable the Ollama Cloud sub-provider."`
	// APIKey is the Ollama Cloud API key (from
	// https://ollama.com/settings/keys), carried as `Authorization:
	// Bearer <key>`. Required when Enabled.
	APIKey string `yaml:"api_key" doc:"Ollama Cloud API key."`
	// Endpoint overrides the OpenAI-compat base URL. Empty defaults to
	// https://ollama.com/v1. Set only for a proxy/preview.
	Endpoint string `yaml:"endpoint" doc:"Base URL of the OpenAI-compatible API. Empty uses the provider's cloud endpoint; set it only for a proxy."`
	// Model is the default model ID used when no per-request override
	// is supplied, e.g. "gpt-oss:120b" or "glm-5.2:cloud". This is the
	// REAL Ollama Cloud model ID as published in the catalogue — no
	// vornik-specific prefix or rewriting happens anywhere in this
	// sub-provider.
	Model string `yaml:"model" doc:"Ollama Cloud default model, e.g. gpt-oss:120b."`
	// MaxTokens caps per-call output tokens. 0 inherits chat.max_tokens.
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap per call. 0 inherits chat.max_tokens."`
}

// ChatBedrockSubConfig describes the AWS Bedrock native sub-provider.
// Auth is delegated to the AWS SDK v2 default credential chain (env
// vars / shared credentials / IAM role / instance profile) — this
// struct deliberately doesn't carry an APIKey so operators don't
// accidentally embed credentials in the daemon config. Use
// ~/.config/vornik/secrets/aws.env (loaded by the systemd unit's
// EnvironmentFile) or ~/.aws/credentials per the SDK's standard
// search order.
//
// Different from the http sub-provider in three ways:
//
//   - The Bedrock Converse API is NOT OpenAI-compat. The wire shape
//     differs (system / messages split, content-block schema, tool
//     format, streaming event types). The provider handles the
//     translation; callers pass OpenAI-shaped messages and get
//     OpenAI-shaped responses back.
//   - Auth is SigV4-signed by the SDK; no bearer token slot.
//   - Region is the routing primitive, not endpoint URL. Marketplace
//     model availability varies per region; pin one region per
//     deployment to keep behaviour predictable.
type ChatBedrockSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable AWS Bedrock (credentials via the AWS SDK chain)."`
	// Region is the AWS region the Bedrock Converse API is called
	// against, e.g. "us-east-1", "us-west-2", "ap-southeast-2".
	// Required when Enabled. Marketplace models (zai.*, qwen.*,
	// nvidia.*, etc.) have region-specific availability — pick the
	// region that publishes the IDs your role configs use.
	Region string `yaml:"region" doc:"Bedrock region."`
	// Model is the default model identifier passed to Converse when
	// no per-request WithModel override is set. Bedrock model IDs
	// follow `<provider>.<model>` for marketplace models or longer
	// `<region>.<provider>.<model>-<date>-<version>` for
	// inference profiles. Empty allowed if every caller routes via
	// per-request model selection.
	Model string `yaml:"model" doc:"Bedrock default model."`
	// AllowGlobalInferenceProfiles lets a model Bedrock serves only through
	// an inference profile use a global one when no regional profile holds
	// it (GitHub #1037). Off by default: a global profile sends the prompt
	// to any AWS region.
	AllowGlobalInferenceProfiles bool `yaml:"allow_global_inference_profiles" doc:"Use a global inference profile for a model no regional profile holds. A global profile sends prompts to any AWS region, outside this region's data residency. Default off." since:"2026.12.3"`
	// MaxTokens caps inferenceConfig.maxTokens for every Converse
	// call. 0 inherits chat.max_tokens; if both are unset Bedrock
	// applies the model's hard max output (often 128k+, which
	// collapses the input budget on long-context models).
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap for each call to this sub-provider. 0 inherits chat.max_tokens; if both are 0 the model's own maximum applies, which can leave little room for input on long-context models."`
}

// ChatCodexSubscriptionSubConfig configures the direct ChatGPT-
// subscription Responses API provider. No subprocess is launched;
// we read the OAuth tokens the Codex CLI already wrote to disk
// and talk to https://chatgpt.com/backend-api/codex/responses
// ourselves, which (a) bills against the subscription like the
// CLI does, and (b) lets us keep control of the tool catalog —
// only tools we declare are visible to the model.
type ChatCodexSubscriptionSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false."`
	// AuthPath overrides ~/.codex/auth.json. Empty = default. A separate
	// copy keeps the daemon and the interactive CLI from spending each
	// other's single-use refresh tokens, but `codex login` then no longer
	// reaches the daemon (subscription-auth.md, amendment 2026-11-14).
	AuthPath string `yaml:"auth_path" doc:"The daemon's own copy of the Codex login; empty = ~/.codex/auth.json. With a separate copy, codex login does not reach the daemon: after logging in, copy ~/.codex/auth.json to this path (mode 0600); the daemon picks it up within a minute."`
	// Model is the default model id passed in the request body.
	// Empty = "gpt-6-luna" (#772; the subscription refuses gpt-5.4).
	Model string `yaml:"model" doc:"Model ID sent with each call. Empty means gpt-6-luna."`
	// EffortLevel is the `reasoning.effort` field. Accepts
	// "low" | "medium" | "high" | "xhigh" | "max", as far as the model
	// does; a refused level is sent one lower (GitHub #1259). Empty = don't
	// send the field.
	EffortLevel string `yaml:"effort_level" doc:"Codex reasoning effort: low|medium|high|xhigh|max (empty = omit). A level the model refuses is sent one lower."`
}

// ChatClaudeSubscriptionSubConfig configures the direct Messages API
// provider for Claude Code subscription users. Reads the OAuth tokens
// the `claude` CLI wrote to ~/.claude/.credentials.json (or to
// CLAUDE_CONFIG_DIR/.credentials.json), then POSTs to
// https://api.anthropic.com/v1/messages with the OAuth beta unlock
// header that lets bearer tokens hit the Messages surface. macOS
// operators whose CLI stores tokens in Keychain can instead export
// CLAUDE_CODE_OAUTH_TOKEN and leave AuthPath empty.
type ChatClaudeSubscriptionSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false."`
	// AuthPath overrides ~/.claude/.credentials.json. Empty = default.
	AuthPath string `yaml:"auth_path" doc:"The daemon's own copy of the login credentials. Empty uses ~/.claude/.credentials.json. With a separate copy the daemon and an interactive login do not spend each other's single-use refresh tokens, but a new interactive login no longer reaches the daemon."`
	// Model is the default model id (e.g. claude-sonnet-4-6,
	// claude-opus-4-6). Typically overridden per-request via the
	// router when agent roles pin their own model.
	Model string `yaml:"model" doc:"Default model ID for this sub-provider. A role that names its own model overrides it per call."`
	// MaxTokens caps the response output length. 0 = use the
	// package default (8192). Required field on the wire; the
	// provider synthesizes one so callers don't have to.
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap per call. 0 means 8192."`
	// ThinkingBudget is sent to the models that take a budget: up to 4.6,
	// and Haiku 4.5 (chat.claudeTakesBudget). Later ones answer 400 to one,
	// so they are sent none; Opus 4.7 and 4.8, which think only when asked,
	// are asked without a size (GitHub #1488).
	ThinkingBudget int `yaml:"thinking_budget" doc:"Anthropic extended-thinking budget_tokens, sent on calls that carry no reasoning level; 0 sends none. A budget that is not below max_tokens is lowered to half of max_tokens, or not sent when that is under 1024. Claude 4.7 and later take no budget and are sent none: set a reasoning level on the role or in runtime.agent_llm.model_limits instead."`
	// UserAgent overrides the User-Agent header. Empty = default
	// "claude-cli/1.0.0 (external, <os>)" — posing as the CLI keeps
	// us in the same rate-limit bucket the shipped binary uses.
	UserAgent string `yaml:"user_agent" doc:"User-Agent header sent with each call. Empty uses the built-in value."`
}

// ChatAnthropicSubConfig describes the Anthropic API-key sub-provider
// (llm-caching-design.md, Phase I).
type ChatAnthropicSubConfig struct {
	Enabled bool `yaml:"enabled" doc:"Enable Claude with an Anthropic API key, on Anthropic's native API, where prompt caching works." since:"2027.1.0"`
	// APIKey is sent as x-api-key. Required when Enabled.
	APIKey string `yaml:"api_key" doc:"Anthropic API key. Required when this sub-provider is enabled; write it as ${ANTHROPIC_API_KEY} and keep the value in the secrets directory." since:"2027.1.0"`
	// Endpoint overrides the API's base URL, for a proxy.
	Endpoint string `yaml:"endpoint" doc:"Base URL of the Messages API. Empty uses https://api.anthropic.com; set it only for a proxy." since:"2027.1.0"`
	// Model is used when a call names no model.
	Model string `yaml:"model" doc:"Default Claude model, e.g. claude-opus-5-6. A role that names its own model overrides it per call." since:"2027.1.0"`
	// MaxTokens caps per-call output tokens. 0 inherits chat.max_tokens.
	MaxTokens int `yaml:"max_tokens" doc:"Output-token cap per call. 0 inherits chat.max_tokens; if both are 0, 16000. The model's thinking counts toward it." since:"2027.1.0"`
}

// ChatRouteConfig is one model-prefix → sub-provider mapping.
type ChatRouteConfig struct {
	// Prefix is the case-sensitive model-name prefix that selects
	// this route. Empty prefix matches everything; only use it as the
	// last entry.
	Prefix string `yaml:"prefix" doc:"Model-name prefix that selects this route. The first matching prefix in the list wins, not the longest, so put longer prefixes first. A route with a matching suffix wins over every prefix."`
	// Suffix is the case-sensitive model-name suffix that selects this
	// route. Suffix matches take PRECEDENCE over prefix matches in the
	// router, regardless of list order — the canonical use is routing
	// OpenRouter's ":free" variants to the openrouter sub-provider even
	// when a vendor-prefix route (e.g. "google/") would also match.
	// Empty (the default) means "no suffix match"; a route may set
	// prefix, suffix, or both. See ChatVertexSubConfig vs
	// ChatOpenRouterSubConfig and chat-openrouter-design.md.
	Suffix string `yaml:"suffix" doc:"Model-name suffix that selects this route. It wins over every prefix, whatever the order. With the openrouter provider enabled, a built-in route sends every model ending in :free there, so <prefix>/model:free does not reach the prefix's server."`
	// Kind names the sub-provider: "claude-cli", "claude-subscription", "anthropic",
	// "codex-cli", "codex-subscription", "http", "vertex", "openrouter",
	// "ollama_cloud", "bedrock", or "http:<name>" of an Endpoints entry. An
	// unknown kind is refused at load (validateChatEndpoints, GitHub #819).
	Kind string `yaml:"kind" doc:"Target sub-provider for matching models: http, vertex, openrouter, ollama_cloud, bedrock, claude-subscription, anthropic, codex-subscription, claude-cli, codex-cli, or http:<name> of chat.router.endpoints. An unknown kind is refused. A known one that is not enabled is dropped at start with a warning, and its models go to router.default."`
	// StripPrefix sends the model name without Prefix to a named endpoint.
	StripPrefix bool `yaml:"strip_prefix" doc:"Send the model name without this route's prefix. Only for a route to a named endpoint (kind http:<name>). Settings and fallbacks keep the full name." since:"2027.1.0"`
	// QueueDepth is the per-route bounded in-process queue depth
	// (hardening sub-item 4). When > 0, the router serialises this
	// route's calls behind a depth-N semaphore so autonomy bursts
	// don't slam the upstream provider. Zero (the legacy default)
	// keeps the previous "fire all calls in parallel" behaviour.
	QueueDepth int `yaml:"queue_depth" doc:"Maximum calls this route runs at once; further calls wait in a queue. 0: no limit, every call runs at once."`
	// QueueTimeoutMs is the max wall time a queued call may wait
	// before the router gives up and returns a 503-equivalent
	// RouteOverflowError. Zero means "wait forever" — only safe
	// when caller timeouts dominate. Recommended: small multiple
	// of the upstream call's own timeout (e.g. 30000 = 30s).
	QueueTimeoutMs int `yaml:"queue_timeout_ms" doc:"How long, in milliseconds, a queued call may wait before the router gives up with a route-overflow error. 0 waits indefinitely; a small multiple of the upstream call's own timeout is a sensible value."`
}

// ResolvedAgentLLM returns the effective LLM config for agent containers.
// It prefers AgentLLM values and falls back to ChatConfig for any empty/zero field.
// This means a single chat: section is sufficient when agents share the same endpoint.
func (c *Config) ResolvedAgentLLM() AgentLLMConfig {
	resolved := c.Runtime.AgentLLM
	if resolved.Endpoint == "" {
		resolved.Endpoint = c.Chat.Endpoint
	}
	if resolved.APIKey == "" {
		resolved.APIKey = c.Chat.APIKey
	}
	if resolved.Model == "" {
		resolved.Model = c.Chat.Model
	}
	if resolved.ContextSize == 0 {
		resolved.ContextSize = c.Chat.ContextSize
	}
	if resolved.MaxTokens == 0 {
		resolved.MaxTokens = c.Chat.MaxTokens
	}
	if resolved.Timeout == "" {
		resolved.Timeout = c.Chat.Timeout
	}
	return resolved
}

// TelegramConfig holds Telegram bot configuration.
type TelegramConfig struct {
	Enabled      bool                  `yaml:"enabled" doc:"Turn the Telegram bot on."`
	BotToken     string                `yaml:"bot_token" doc:"Bot token. Prefer an environment variable."`
	AllowedUsers map[string]UserAccess `yaml:"allowed_users" doc:"Map of Telegram user ID to access. true = full access; a list of project IDs scopes the user. Absent users are denied."` // user IDs as strings for YAML parsing

	// AllowUnlistedUsers restores the pre-2026-08-05 fail-OPEN behaviour of
	// an EMPTY allowed_users admitting every Telegram user. A Telegram bot is
	// addressable by anyone who knows its username, so an unconfigured
	// allowlist was not a private default — it was an open one that looked
	// like an unset one. Opting back in has to be deliberate and visible in
	// the config.
	AllowUnlistedUsers bool   `yaml:"allow_unlisted_users" doc:"When allowed_users is empty, admit every Telegram user (dev only). Default false = deny."`
	RateLimit          int    `yaml:"rate_limit" doc:"Requests per minute per user."`                       // requests per minute per user
	SessionPath        string `yaml:"session_path" doc:"Path for conversation persistence (empty = none)."` // path for conversation persistence (empty = no persistence)
	SessionTTL         string `yaml:"session_ttl" doc:"Auto-expire idle sessions (e.g. 24h)."`              // auto-expire idle sessions (e.g. "24h"); empty = disabled
	// DispatcherProjectID pins the project_id written on every
	// dispatcher LLM usage row to a single project (typically a
	// dedicated "assistant"). Without this, every chat round-
	// trip's cost lands on whichever project the conversation is
	// pinned to as its active project, mixing chat overhead with
	// per-project task cost on the dashboards. Empty = legacy
	// behaviour (active project wins).
	DispatcherProjectID string `yaml:"dispatcher_project_id" doc:"Project the dispatcher's own model calls are charged to, so chat overhead stays out of other projects' costs. Empty: the conversation's active project."`
	// DispatcherMaxIterations caps the dispatcher's tool-calling
	// loop per chat turn. Default 10 (down from the historical 30
	// — runaway tool loops were a recurring cost driver). Operators
	// running heavy tool-use chats can bump this; lighter chats
	// can drop it further.
	DispatcherMaxIterations int `yaml:"dispatcher_max_iterations" doc:"Tool-call loop cap per chat turn."`
	// ForumChatID is the Telegram supergroup with is_forum=true
	// that receives one Forum Topic per task. When 0 (default),
	// forum routing is disabled and the bot uses the existing
	// flat-chat reply-id routing only. The chat must have Topics
	// enabled in Telegram (Group → Edit → Topics).
	ForumChatID int64 `yaml:"forum_chat_id" doc:"Supergroup ID for one forum topic per task (0 = off)."`
	// ForumTopicIconColor is the integer colour for new forum
	// topic icons. Telegram only accepts six palette values:
	// 7322096 (blue), 16766590 (yellow), 13338331 (purple),
	// 9367192 (green), 16749490 (red), 16478047 (orange). Any
	// other value (including 0) causes the bot to omit the
	// field and let Telegram pick a default colour.
	ForumTopicIconColor int `yaml:"forum_topic_icon_color" doc:"Colour of new forum-topic icons, as one of Telegram's six palette integers. Any other value, 0 included, lets Telegram choose."`
	// WebUIBaseURL (optional) is the externally-reachable base URL
	// of the daemon's web UI — e.g. "https://vornik.example.com".
	// The 2026.6.0 /start onboarding wizard renders a clickable
	// link to /ui/projects/new for new users without projects yet.
	// Empty falls back to a relative-path hint that operators can
	// follow on a self-hosted deployment.
	WebUIBaseURL string `yaml:"web_ui_base_url" doc:"Public base URL of the web UI, used in onboarding links."`
}

// UserAccess describes what a Telegram user may do. Parsed from a
// polymorphic YAML shape to keep the config terse for the common case
// (one user, all access) while supporting per-project scoping.
//
// Accepted YAML values:
//
//	"<id>": true             → Allowed, wildcard (equivalent to ["*"])
//	"<id>": false            → explicit deny
//	"<id>": []               → Allowed to chat, zero project access
//	"<id>": ["*"]            → Allowed, wildcard over all projects
//	"<id>": ["a","b"]        → Allowed, scoped to listed projects
//
// A user absent from the map is unauthorized (same as the legacy bool
// semantics with false).
type UserAccess struct {
	// Allowed is true when the user may interact with the bot at all.
	// When false, every message from this user is rejected before any
	// dispatcher or project logic runs.
	Allowed bool
	// Projects lists the project IDs the user may /project into and see
	// in list_projects output. Empty slice means "dispatcher only" —
	// the user can chat, but any /project command is denied and the
	// registry-backed project tools see no projects.
	Projects []string
}

// Wildcard reports whether the user has unrestricted project access.
// Implemented as a method (rather than exposing the sentinel) so
// callers don't encode the "*" magic string in their own logic.
func (u UserAccess) Wildcard() bool {
	for _, p := range u.Projects {
		if p == "*" {
			return true
		}
	}
	return false
}

// CanAccessProject returns true when the user may interact with the
// named project. Wildcard users return true for any projectID; scoped
// users return true only for exact matches in their Projects list.
func (u UserAccess) CanAccessProject(projectID string) bool {
	if !u.Allowed {
		return false
	}
	if u.Wildcard() {
		return true
	}
	for _, p := range u.Projects {
		if p == projectID {
			return true
		}
	}
	return false
}

// UnmarshalYAML decodes the three accepted shapes — bool, list, or the
// default struct-ish mapping — into a UserAccess. Defaults to the
// legacy semantics (true → wildcard, false → deny) so existing configs
// load unchanged.
func (u *UserAccess) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Try bool first (legacy shape).
	var b bool
	if err := unmarshal(&b); err == nil {
		u.Allowed = b
		if b {
			u.Projects = []string{"*"}
		}
		return nil
	}

	// Then list of strings.
	var list []string
	if err := unmarshal(&list); err == nil {
		u.Allowed = true
		u.Projects = list
		return nil
	}

	// Not a shape we understand — report a useful error.
	return fmt.Errorf("allowed_users entry must be bool (true/false) " +
		"or a list of project IDs (use [\"*\"] for wildcard, [] for " +
		"dispatcher-only access)")
}

// MemoryConfig holds configuration for the project-scoped hybrid RAG memory system.
// MemorySufficiencyConfig governs scored-sufficiency iterative retrieval: when
// a single recall returns too few high-relevance hits, widen the candidate
// pool and retry (bounded), returning the first sufficient round. Doubly inert
// by default — Enabled defaults false AND it only activates when the LLM
// reranker is wired (so the floor is an absolute calibrated score). Absent
// block / disabled / no reranker → single-shot recall, unchanged.
type MemorySufficiencyConfig struct {
	Enabled    bool    `yaml:"enabled" doc:"Widen-and-retry recall when too few high-relevance hits (requires the reranker)."`
	MinHighRel int     `yaml:"min_high_rel" doc:"Hits at/above score_floor that count as 'enough' (0 = default 3)."`
	ScoreFloor float64 `yaml:"score_floor" doc:"Absolute reranker relevance floor in [0,1] (0 = default 0.6)."`
	MaxRounds  int     `yaml:"max_rounds" doc:"Hard cap on retrieval rounds (<=1 = single shot; 0 = default 3)."`
}

// MemoryRerankerConfig configures the LLM reranker that re-orders recall
// results by relevance. Off by default. When enabled it adds one LLM call per
// recall (bounded by timeout, degrading to the underlying RRF order on
// failure) AND activates scored-sufficiency retrieval (whose absolute score
// floor is only meaningful against calibrated reranker scores). Use a small,
// fast open-weight model — scoring a handful of snippets is a light task.
type MemoryRerankerConfig struct {
	Enabled         bool   `yaml:"enabled" doc:"Let a model re-order recalled notes by relevance: for the hint shown before a delegation, which a search by meaning gives only with this on or with memory.recall_hint_without_reranker, and for a companion recall that asks with sufficient: true. Adds one model call, seconds, to those two; every other search is unchanged."`
	Model           string `yaml:"model" doc:"Reranker model id; small OSS recommended. Empty = chat router default (often overkill)."`
	MaxCandidates   int    `yaml:"max_candidates" doc:"Top-K results scored per recall (0 = default 20)."`
	TimeoutSeconds  int    `yaml:"timeout_seconds" doc:"Per-recall rerank timeout in seconds (0 = default 15)."`
	MaxSnippetBytes int    `yaml:"max_snippet_bytes" doc:"Per-candidate snippet sent to the reranker (0 = default 600)."`
}

// MemoryRetrievalRoutingConfig tunes confidence-based retrieval routing
// (P3): the daemon computes a retrieval_trust_verdict from stored trust
// fields and, when the verdict is low, runs a bounded verdict-predicated
// DB widen. All knobs are inert unless a caller opts a search into routing;
// zero-valued knobs fall back to the shipped defaults in the searcher. The
// one hard invariant (min_results <= k) is enforced at config load. See
// https://docs.vornik.io §3.2.
type MemoryRetrievalRoutingConfig struct {
	K                      int     `yaml:"k" doc:"Top-K window the trust mean is computed over (0 = default 5)."`
	MinResults             int     `yaml:"min_results" doc:"Floor result count for a non-low verdict; must be <= k (0 = default 1)."`
	HighThreshold          float64 `yaml:"high_threshold" doc:"Trust-mean at/above which the verdict is high (0 = default 0.70)."`
	LowThreshold           float64 `yaml:"low_threshold" doc:"Trust-mean below which the verdict is low and the widen fires (0 = default 0.40)."`
	WStatus                float64 `yaml:"w_status" doc:"Weight of the validation-status leg (0 = default 0.6)."`
	WConf                  float64 `yaml:"w_conf" doc:"Weight of the confidence leg (0 = default 0.2)."`
	WFresh                 float64 `yaml:"w_fresh" doc:"Weight of the freshness leg (0 = default 0.2)."`
	UnverifiedConfDiscount float64 `yaml:"unverified_conf_discount" doc:"Discount applied to unverified chunks' confidence term (0 = default 0.5)."`
	NoTTLAgeCapDays        int     `yaml:"no_ttl_age_cap_days" doc:"Age in days past which a no-TTL chunk is stale and, as top hit, caps the verdict at medium (0 = default 180)."`
	NoTTLStaleFreshness    float64 `yaml:"no_ttl_stale_freshness" doc:"Freshness floor for an aged no-TTL chunk (0 = default 0.3)."`
	MaxRounds              int     `yaml:"max_rounds" doc:"Hard cap on verdict-predicated widen rounds (0 = default 3)."`
	// WidenEnabled toggles the widen loop; default true (widening ships with
	// Routing). A *bool so an explicit false is distinguishable from unset.
	WidenEnabled *bool `yaml:"widen_enabled" doc:"Enable the verdict-predicated DB widen (default true; set false for verdict-only)."`
	// Enabled is the master routing kill-switch; default true. Set false to
	// revert the rollout config-only (no verdict/guidance/trust fields, no
	// widen) without a code change. A *bool so an explicit false is honored.
	Enabled *bool `yaml:"enabled" doc:"Master switch for confidence-based retrieval routing (default true; set false to disable the feature entirely)."`
}

// Validate enforces the min_results <= k invariant against the effective
// (defaulted) values so an operator who sets only one of them still gets a
// meaningful config-load error.
func (c MemoryRetrievalRoutingConfig) Validate() error {
	k := c.K
	if k <= 0 {
		k = 5
	}
	minResults := c.MinResults
	if minResults <= 0 {
		minResults = 1
	}
	if minResults > k {
		return fmt.Errorf("memory.retrieval_routing.min_results (%d) must be <= memory.retrieval_routing.k (%d)", minResults, k)
	}
	return nil
}

// MemoryBedrockConfig configures the native AWS Bedrock embedding path,
// used when memory.embedding_provider is "bedrock".
type MemoryBedrockConfig struct {
	// Region is the AWS region used for native Bedrock embeddings.
	Region string `yaml:"region" doc:"AWS region for native Bedrock embeddings when memory.embedding_provider=bedrock."`
}

type MemoryConfig struct {
	// Enabled activates the memory subsystem. Default: false.
	Enabled bool `yaml:"enabled" doc:"Activate the memory subsystem."`

	// EmbeddingProvider selects the embedding transport. Empty / "openai"
	// uses an OpenAI-compatible /v1/embeddings endpoint; "bedrock"
	// uses AWS Bedrock's native InvokeModel API.
	EmbeddingProvider string `yaml:"embedding_provider" doc:"Embedding transport: empty or openai for an OpenAI-compatible /v1/embeddings endpoint, or bedrock for native AWS Bedrock InvokeModel embeddings."`

	// PublicSourcePrefixes derive public for a role capped by
	// memorySearch.maxSensitivity (#618; firewall design, "Amendment
	// 2026-11-06 (#618)"): a chunk with no tier set, under one of these, that
	// is repo-scoped and provenance-verified counts as public. Unset means
	// [docs/public/]; an empty list derives nothing.
	PublicSourcePrefixes []string `yaml:"public_source_prefixes" doc:"Source-path prefixes whose provenance-verified chunks count as public for a role capped by memorySearch.maxSensitivity. Each is path segments ending in /. Unset means [docs/public/]; [] derives nothing, so only operator-set public chunks reach a public cap."`

	// SearchCandidatesPerArm raises the candidates of a hybrid search
	// (GitHub #1318). Opt-in: a deeper pool changes which chunks come back.
	SearchCandidatesPerArm int `yaml:"search_candidates_per_arm" since:"2027.1.0" doc:"How many notes each of the two searches behind a recall (by meaning, by words) may contribute, 20 to 200 (0 = default 20). At 20 a search returns at most 40 notes; 50 or more lets a limit of 50 return 50, when the project has that many matches. Above 20 a widened round of memory.sufficiency or memory.retrieval_routing also sends the reranker a longer list. It can change which notes are returned and their order, and a search reads more rows."`
	// RecallHintWithoutReranker lets a fused, unreranked score give the hint
	// before a delegation (GitHub #1318; design 22). Off keeps the 0.7 rule.
	RecallHintWithoutReranker bool `yaml:"recall_hint_without_reranker" since:"2027.1.0" doc:"Let a delegation return a memory hint from a search by meaning and words that no reranker scored: the note must rank high in both and share the words of the prompt. Off (the default), such a search gives no hint. In a test with 16 unrelated prompts it gave a false hint for 3, with each of two embedding models. Recall results do not change."`

	// Sufficiency governs scored-sufficiency iterative retrieval.
	Sufficiency MemorySufficiencyConfig `yaml:"sufficiency"`

	// Reranker configures the LLM relevance reranker (and, by activating
	// it, scored-sufficiency).
	Reranker MemoryRerankerConfig `yaml:"reranker"`

	// RetrievalRouting tunes confidence-based retrieval routing (P3): the
	// daemon-side retrieval_trust_verdict + verdict-predicated DB widen.
	RetrievalRouting MemoryRetrievalRoutingConfig `yaml:"retrieval_routing"`

	// MinRefuteScore is the minimum hybrid-search (RRF) score a chunk
	// must reach before the memory_correct tool's fuzzy claim search
	// will down-weight (refute) it. Guards against a "wrong claim"
	// that matches nothing well refuting an unrelated top hit
	// (incident 2026-07-31). 0 = the built-in default (0.05). Raise
	// to refute more conservatively; lower if genuine corrections are
	// being missed. Does NOT affect the deterministic memory_forget
	// by-id path, which never scores.
	//
	// SCOPE: applies to every corrector that can actually fuzzy-refute —
	// the chat dispatcher, the Telegram bot, and the companion
	// memory_correct MCP tool. The CLI evict / HTTP-evict correctors are
	// constructed with a nil searcher and so cannot call the claim-search
	// path at all; this knob is a no-op for them. Every searcher-backed
	// site inherits at least the built-in default even when this is unset,
	// so the incident guard holds regardless of configuration.
	MinRefuteScore float64 `yaml:"min_refute_score" doc:"Minimum hybrid-search (RRF) score a chunk must reach before memory_correct's claim search will refute it (0 = default 0.05). Guards against refuting an unrelated chunk on a weak claim match."`

	// EmbeddingModel is the model name to request from the embedding endpoint,
	// e.g. "text-embedding-3-small". Required when Enabled=true.
	EmbeddingModel string `yaml:"embedding_model" doc:"Embedding model name. Required when enabled."`

	// EmbeddingDimension is the vector dimension produced by EmbeddingModel. It
	// must equal the database column's (GitHub #1191); unset takes that one.
	EmbeddingDimension int `yaml:"embedding_dimension" doc:"Vector dimension produced by the model. It must equal the one the database stores (1024 as shipped); unset uses that. With another value memory searches by keyword only."`

	// EmbeddingShorten asks the model for EmbeddingDimension numbers, for a
	// model whose own vectors are wider (GitHub #1191). Setup writes it.
	EmbeddingShorten bool `yaml:"embedding_shorten" since:"2027.1.0" doc:"Ask the embedding model for vectors of memory.embedding_dimension, for a model whose own vectors are wider and that is documented to shorten them (qwen3-embedding, text-embedding-3). An option for a database that stores fewer numbers than the model returns; false (the default) uses the model's full vectors, which must then fit. Setup sets it. Search can be less exact than with full vectors. Not used with embedding_provider bedrock."`

	// EmbeddingEndpoint overrides the chat endpoint for embedding requests.
	// Falls back to the resolved agent LLM endpoint when empty.
	EmbeddingEndpoint string `yaml:"embedding_endpoint" doc:"Override endpoint for embedding requests: the provider's OpenAI-compatible base ending in /v1, the form chat.endpoint takes (Vornik appends /embeddings). A base without /v1 still works (Vornik appends /v1/embeddings)."`

	// EmbeddingAPIKey overrides the chat api_key for embedding requests.
	// Falls back to the resolved agent LLM API key when empty.
	EmbeddingAPIKey string `yaml:"embedding_api_key" doc:"Override API key for embedding requests."`

	// Bedrock configures the native AWS Bedrock embedding path when
	// embedding_provider is set to "bedrock".
	Bedrock MemoryBedrockConfig `yaml:"bedrock"`

	// IngestRequireProducerSuccess gates RAG ingest on the producing task's
	// success (LLD 2026-07-12-rag-ingest-producer-success-gate). *bool default-
	// ON (nil → on): a task's OUTPUT artifacts are ingested only when the task
	// reached COMPLETED; FAILED/CANCELLED/AWAITING_INPUT/AWAITING_EXTERNAL are
	// skipped (the parked-task case — a dossier that couldn't resolve and
	// parked — is the incident this fixes). Explicit false → passthrough
	// (byte-identical to pre-gate behaviour, emits a startup WARN). The gate is
	// task-level (the in-memory execution.Status is never set to COMPLETED in
	// the executor — see design §12).
	IngestRequireProducerSuccess *bool `yaml:"ingest_require_producer_success" doc:"Gate RAG ingest on the producing task reaching COMPLETED (default on)."`

	// EmbeddingCacheEnabled turns on the postgres-backed embedding
	// cache (LLM caching design Phase D). Needs migration 41
	// (`create_embedding_cache`) applied. Default false; operators
	// who run the migration opt in here once they've confirmed the
	// table exists. Identical (content, model) pairs then serve
	// from cache instead of round-tripping to the embedding API.
	EmbeddingCacheEnabled bool `yaml:"embedding_cache_enabled" doc:"Cache embeddings to skip repeat API calls."`

	// ResponseCacheEnabled turns on the postgres-backed response
	// cache (LLM caching design Phase E). Needs migration 47
	// (`create_llm_response_cache`) applied. Default false; operators
	// opt in once the schema is current. When true, the memory
	// background trio (Titler, Classifier, KG Extractor) memoise
	// raw responses keyed on (model, purpose, prompt) so re-runs
	// (e.g. `vornikctl memory reclassify` after restart) skip the
	// upstream LLM call entirely.
	ResponseCacheEnabled bool `yaml:"response_cache_enabled" doc:"Cache memory-pipeline LLM responses."`

	// ChunkTokens is the approximate token count per chunk (1 token ≈ 4 chars).
	// Default: 512.
	ChunkTokens int `yaml:"chunk_tokens" doc:"Approximate tokens per chunk."`

	// ChunkOverlap is the overlap in approximate tokens between adjacent chunks.
	// Default: 64.
	ChunkOverlap int `yaml:"chunk_overlap" doc:"Token overlap between adjacent chunks."`

	// WorkerConcurrency is the number of embed queue worker goroutines.
	// Default: 2.
	WorkerConcurrency int `yaml:"worker_concurrency" doc:"Embed-queue worker goroutines."`

	// Graph configures the knowledge-graph extraction pipeline. When
	// disabled (the default), chunks are still flagged with
	// needs_graph_extraction = TRUE on ingest but no worker drains
	// them. When enabled, the worker pulls flagged chunks and runs
	// the four-stage pipeline (extractor → resolver → relationship →
	// validator) using the chat router with per-stage model pins.
	Graph MemoryGraphConfig `yaml:"graph"`

	// Titler configures LLM-based generation of a short topic label
	// (content_title) for each chunk. The label drives the node
	// names in the operator vector-cloud UI; when disabled the UI
	// falls back to markdown headings then filenames. Costs one LLM
	// call per chunk at ingest time.
	Titler MemoryTitlerConfig `yaml:"titler"`

	// Classifier configures the LLM-driven content-class backfill
	// invoked by `vornikctl memory reclassify --use-llm`. Disabled
	// by default; when enabled, the daemon exposes
	// POST /api/v1/memory/reclassify-llm. Costs one LLM call per
	// unclassified chunk per backfill run.
	Classifier MemoryClassifierConfig `yaml:"classifier"`

	// ConsolidateIntervalSeconds drives the periodic per-project
	// gist-extraction loop (LLM-free, internal/memory/
	// consolidate_worker.go). 0 means the default, 600 (10 min);
	// a negative value turns the loop off, and operators trigger
	// gist generation on demand only. The library is sub-ms per
	// kilobyte, so leaving it on is cheap.
	ConsolidateIntervalSeconds int `yaml:"consolidate_interval_seconds" doc:"Seconds between runs of the per-project term-summary loop, which makes no model calls. 0 means 600; a negative value turns the loop off."`

	// ConsolidateMinTokenLength filters out single-character
	// tokens before frequency ranking. Default 3 — keeps "NVDA" /
	// "SPY" but drops "a" / "is" / "of".
	ConsolidateMinTokenLength int `yaml:"consolidate_min_token_length" doc:"Shortest word, in characters, the term summary counts. 0 means 3."`

	// ConsolidateTopN bounds the ranked-list size persisted into
	// project_gists.terms_json. Default 25 — matches the UI panel's
	// "top terms" display budget.
	ConsolidateTopN int `yaml:"consolidate_top_n" doc:"Number of top terms kept per project. 0 means 25."`

	// ConsolidateScanLimit caps the chunks per project the
	// consolidator inspects each tick. Default 1000 — well above
	// the 99th-percentile project size; raise for projects with
	// long-tail corpora.
	ConsolidateScanLimit int `yaml:"consolidate_scan_limit" doc:"Most memories per project the term summary reads each run. 0 means 1000; raise it for large projects."`

	// LLMConsolidateEnabled turns on the LLM-tier narrative pass
	// — a short natural-language summary written into
	// project_gists.narrative on top of the term-frequency cloud.
	// Off by default since it incurs per-tick LLM cost; opt in
	// alongside `consolidate_llm_model` when you want the
	// operator UI to surface a sentence-form project description.
	LLMConsolidateEnabled bool `yaml:"llm_consolidate_enabled" doc:"Writes a short project summary with a model on top of the term summary. Default false, since each run costs a model call."`

	// LLMConsolidateIntervalSeconds drives the LLM-tier
	// narrative-generation loop. 0 → 3600 (1h). Slower than the
	// LLM-free term loop because (a) narratives shift much more
	// slowly than the term cloud and (b) per-tick cost matters.
	LLMConsolidateIntervalSeconds int `yaml:"llm_consolidate_interval_seconds" doc:"Seconds between runs of the model-written project summary. 0 means 3600."`

	// LLMConsolidateModel identifies the model used to generate
	// project narratives. Empty leaves the chat router's default
	// in place. Recommended a small OSS / managed model — the
	// summary fits in one short paragraph so big-context models
	// don't help.
	LLMConsolidateModel string `yaml:"llm_consolidate_model" doc:"Model for the project summary. Empty uses the chat router's default; a small model is enough for one paragraph."`

	// LLMConsolidateSampleSize is how many chunk excerpts feed
	// the narrative prompt. 0 → 8. Higher drives token cost up
	// linearly; the summary doesn't improve materially past
	// ~10 chunks.
	LLMConsolidateSampleSize int `yaml:"llm_consolidate_sample_size" doc:"Memory excerpts included in each project-summary prompt. 0 means 8; cost grows with the count, and quality levels off past about 10."`

	// PromptInjectionScan controls the ingest prompt-injection gate,
	// which scans chunk content for context-manipulation payloads (a
	// stored-injection vector — a poisoned chunk is replayed into every
	// agent that recalls it). One of "off" (default), "detect"
	// (allow + record the signal), or "quarantine" (route flagged
	// content to the quarantine queue for operator review).
	PromptInjectionScan string `yaml:"prompt_injection_scan" doc:"Ingest prompt-injection gate: off (default), detect, or quarantine."`

	// ClaimAuditDisabledProjects lists project IDs for which the
	// claim-audit (hallucination Phase-1) overlap gate is skipped on
	// ingest — a per-project escape hatch for projects where the gate
	// produces too many false-positive shadow signals.
	ClaimAuditDisabledProjects []string `yaml:"claim_audit_disabled_projects" doc:"Project IDs that skip the claim-audit/hallucination ingest gate."`

	// DenyPatterns is the operator-declared substring deny-list the ingest
	// policy_match gate enforces: any chunk whose content contains one of
	// these substrings is routed to quarantine for operator review. Matching
	// is plain substring (NOT regex), so the deny-list is ReDoS-immune by
	// construction. Empty (default) disables the gate. Hot-reloadable: a
	// config.yaml reload swaps the live list without a daemon restart (same
	// path as prompt_injection_scan / claim_audit_disabled_projects).
	DenyPatterns []string `yaml:"deny_patterns" doc:"Substring deny-list (NOT regex) that quarantines matching content at memory ingest."`

	// Provenance configures where companion documents may be verified from
	// beyond the public forges (GitHub #508, design 22 #508 F1). Read at
	// daemon start.
	Provenance MemoryProvenanceConfig `yaml:"provenance" json:"provenance"`
}

// InstinctConfig configures the continuous-learning instinct layer.
// Opt-in and advisory-only even when enabled: the extraction worker
// only writes confidence-scored learned patterns; the consumer flags
// below gate whether (in later slices) those patterns are surfaced to
// behaviour-affecting surfaces, all of which keep their existing
// operator/architect approval gates.
//
// Slice 1 wires only the schema, repo, and deterministic-only worker.
// The Model / DeadDays / Consumers fields are accepted now for
// forward-compat (so an operator's config doesn't need editing when
// later slices land) but are inert in slice 1.
//
// Durations are expressed in operator-friendly units (seconds, days)
// rather than Go duration strings, matching the rest of this file
// (e.g. MemoryConfig.ConsolidateIntervalSeconds). The wiring layer
// converts them to an instinct.Thresholds value; 0 means "use the
// design default" at that layer.
type InstinctConfig struct {
	// Enabled is the master switch. Default false → the worker is
	// never constructed and the subsystem is fully dark.
	Enabled bool `yaml:"enabled" doc:"Master switch for the instinct layer."`

	// CadenceSeconds is the extraction worker tick interval.
	// 0 → 1800 (30m).
	CadenceSeconds int `yaml:"cadence_seconds" doc:"Extraction-worker tick interval."`

	// LookbackSeconds is how far back each tick scans. 0 → 2×cadence.
	// Should exceed the cadence so consecutive ticks overlap; the
	// idempotent upsert makes the overlap free.
	LookbackSeconds int `yaml:"lookback_seconds" doc:"How far back each tick scans."`

	// MaxOutcomesPerTick caps the step-outcome rows pulled per tick.
	// 0 → 2000.
	MaxOutcomesPerTick int `yaml:"max_outcomes_per_tick" doc:"Most step outcomes the instinct worker reads per tick. 0 means 2000."`

	// MinSupport is the corroborating-outcome floor for the
	// candidate→active transition. 0 → 3.
	MinSupport int `yaml:"min_support" doc:"Corroborating outcomes before a pattern goes active."`

	// ActiveConfidence / PromoteConfidence / PromoteProjects /
	// RetireFloor are the confidence-model thresholds. 0 → design
	// defaults (0.6 / 0.8 / 2 / 0.2).
	ActiveConfidence  float64 `yaml:"active_confidence" doc:"Confidence floor for an active instinct."`
	PromoteConfidence float64 `yaml:"promote_confidence" doc:"Confidence an active instinct needs, together with promote_projects, to be promoted to a global instinct shared across projects. 0 means 0.8."`
	PromoteProjects   int     `yaml:"promote_projects" doc:"Projects that must corroborate an active instinct, together with promote_confidence, before it is promoted to a global instinct. 0 means 2."`
	RetireFloor       float64 `yaml:"retire_floor" doc:"Confidence below which an instinct is retired. 0 means 0.2."`

	// DecayHalflifeDays is the recency half-life for confidence decay.
	// 0 → 30 (the design's 720h).
	DecayHalflifeDays int `yaml:"decay_halflife_days" doc:"Recency half-life for confidence decay."`

	// Model is the cheap distill model for the (later-slice) LLM
	// generalisation pass. Empty → fall back to chat.model. Inert in
	// slice 1.
	Model string `yaml:"model" doc:"Model for the low-cost distillation pass that generalises instincts. Empty uses chat.model."`

	// DeadDays is the retrieval prune-candidate threshold for the
	// memory-hygiene consumer. 0 → 60. Inert in slice 1.
	DeadDays int `yaml:"dead_days" doc:"Days without retrieval after which the memory-hygiene consumer marks a memory as a prune candidate (advisory; nothing is deleted). Read only when instinct.consumers.memory_hygiene is on. 0 means 60."`

	// MaxEvidenceAgeDays is the W1 evidence-freshness gate: when > 0, an
	// instinct may not hold active/promoted while its newest corroboration
	// is older than this many days (a freshly history-mined instinct gets a
	// creation grace). 0 → gate OFF (no freshness gating).
	MaxEvidenceAgeDays int `yaml:"max_evidence_age_days" doc:"When above 0, an instinct cannot stay active or promoted once its newest corroboration is older than this many days; a newly mined instinct gets a grace period. 0 turns the check off."`

	// FloorMinCleanSupport / FloorConfidence are the W5 confidence floor:
	// an instinct with >= FloorMinCleanSupport corroborations and ZERO
	// contradictions has its raw confidence raised to at least
	// FloorConfidence (applied before decay; mixed evidence never floored).
	// Both must be > 0 to activate; either at 0 → floor OFF. Choose
	// FloorConfidence < active_confidence so the floor never auto-activates.
	FloorMinCleanSupport int     `yaml:"floor_min_clean_support" doc:"Corroborations, with no contradiction, an instinct needs before its confidence is raised to floor_confidence. 0 in either floor setting turns the floor off."`
	FloorConfidence      float64 `yaml:"floor_confidence" doc:"Confidence an instinct with floor_min_clean_support corroborations and no contradiction is raised to at least, before decay; mixed evidence is never raised. Both floor settings must be above 0 to take effect; keep this below active_confidence so the floor never activates an instinct by itself."`

	// Consumers gates each behaviour-affecting consumer independently.
	// All default false; all inert in slice 1.
	Consumers InstinctConsumersConfig `yaml:"consumers"`

	// Lift tunes the lift_eval pass (gated by Consumers.LiftEval). All
	// zero → design defaults; inert while Consumers.LiftEval is false.
	Lift InstinctLiftConfig `yaml:"lift"`

	// Admission gates replay-verified lessons (#1069). Default off.
	Admission InstinctAdmissionConfig `yaml:"admission"`
}

// InstinctLiftConfig tunes the lift_eval pass (all zero → design defaults).
type InstinctLiftConfig struct {
	MinTreatment        int     `yaml:"min_treatment" doc:"Minimum applied outcomes before lift is measured (0 = 8)."`
	MinBaseline         int     `yaml:"min_baseline" doc:"Minimum baseline outcomes before lift is measured (0 = 8)."`
	Margin              float64 `yaml:"margin" doc:"Propose retirement only when lift <= -margin (0 = 0.05)."`
	ReevalCooldownHours int     `yaml:"reeval_cooldown_hours" doc:"Suppress re-proposing a rejected instinct for this many hours (0 = 168)."`
	WindowHours         int     `yaml:"window_hours" doc:"Measurement window in hours (0 = the confidence model's evidence-freshness horizon, else the decay half-life)."`
}

// InstinctConsumersConfig gates the instinct layer's behaviour-
// affecting consumers (slices 3–5). All default false; surfacing a
// learned pattern still goes through the existing operator/architect
// approval gates even when a consumer is enabled.
type InstinctConsumersConfig struct {
	// FailurePlaybooks surfaces recovery instincts on the failed-task
	// UI and in the lead's recovery context (slice 3).
	FailurePlaybooks bool `yaml:"failure_playbooks" doc:"Surface recovery instincts on failed-task views."`
	// ArchitectPriors was to feed workflow instincts to the architect as
	// priors and to write rejected proposals back as contradictions
	// (slice 4). Nothing reads it (#1472).
	ArchitectPriors bool `yaml:"architect_priors" doc:"Has no effect today: nothing feeds workflow instincts to the architect."`
	// MemoryHygiene feeds retrieval instincts to the consolidation /
	// firewall sweepers as boost/prune candidates (slice 5).
	MemoryHygiene bool `yaml:"memory_hygiene" doc:"Feed retrieval instincts to memory sweepers."`
	// ApplicationFeedback folds instinct_applications results back into
	// the confidence model (slice 7): a "lift" multiplier that erodes
	// confidence when surfacing didn't help, and the application-success
	// gate that lets a distilled instinct graduate out of the candidate
	// cap. Default false → application rows are recorded but never affect
	// scoring (byte-for-byte pre-slice-7 confidence).
	ApplicationFeedback bool `yaml:"application_feedback" doc:"Lets the results of applying instincts feed back into their confidence: an instinct that did not help loses confidence, and a distilled instinct needs successful applications before it graduates. Default false: applications are recorded but do not change scores."`

	// ToolBudget supplies a learned complexity tier to toolbudget.Resolve on
	// the ABSENT-VERDICT path only (the planner emitted no tier). Never
	// overrides an explicit verdict; Resolve's max_factor/autonomy_max_factor
	// caps still bound the result. Default false → budget instincts are mined
	// and surfaced advisory but never change a budget.
	ToolBudget bool `yaml:"tool_budget" doc:"Let learned budget instincts fill an absent complexity tier (default off)."`

	// LiftEval runs the true-lift measurement pass in the extraction worker
	// tick: applied-success-rate vs the matched not-applied baseline, an
	// advisory lift column, and operator-approved instinct_retire proposals
	// for non-positive-lift instincts. Default false → the pass is a no-op
	// (no queries, no snapshots, no proposals).
	LiftEval bool `yaml:"lift_eval" doc:"Measure true instinct lift and propose retiring instincts that do not help (default off)."`

	// RetryExploration shows an unproven recovery lesson with fix text on
	// half of the matching step retries (shape retries and a task's re-run
	// of a failed step) and withholds it on the other half, recording both,
	// so the lesson earns evidence against its own holdout (GitHub #1062 A).
	// Default false → no step retry reads or writes anything.
	RetryExploration bool `yaml:"retry_exploration" doc:"Show unproven recovery lessons on half of the matching step retries, against a holdout (default off)."`

	// AutoApply (v2) promotes high-confidence recovery instincts from an
	// ADVISORY overlay to a prompt-level DIRECTIVE in the lead's recovery
	// context, and records the application as "auto_applied" (vs "ignored")
	// so the feedback loop grades whether the auto-application helped. The
	// executor still approval-gates the recovery plan — auto-apply changes
	// how strongly the remediation is surfaced, it does NOT bypass the gate.
	// Default disabled: no behaviour change unless an operator opts in.
	AutoApply InstinctAutoApplyConfig `yaml:"auto_apply"`
}

// InstinctAutoApplyConfig gates the v2 prompt-level auto-apply consumer.
// All-zero (the default) keeps auto-apply OFF — learned remediations stay
// advisory exactly as before.
type InstinctAutoApplyConfig struct {
	// Enabled turns prompt-level auto-apply on. Default false.
	Enabled bool `yaml:"enabled" doc:"Promote high-confidence recovery instincts to a prompt-level directive (default off)."`
	// MinConfidence is the floor a remediation's materialised confidence
	// must meet to be auto-applied. Remediations below it stay advisory.
	// 0 with Enabled is treated as the 0.85 default by the consumer.
	MinConfidence float64 `yaml:"min_confidence" doc:"Confidence floor for auto-apply (default 0.85)."`
	// MinCleanSupport, when > 0, requires a remediation to have at least this
	// many corroborations AND zero contradictions to be auto-applied — the
	// clean-evidence gate that keeps a lowered MinConfidence safe. 0 (default)
	// leaves the gate off: confidence + allowlist only, as before.
	MinCleanSupport int `yaml:"min_clean_support" doc:"Min clean (zero-contradiction) supports for auto-apply; 0 = off."`
	// AllowedErrorClasses, when non-empty, restricts auto-apply to these
	// failure classes (a safety allowlist — e.g. only transient classes).
	// Empty means every class meeting MinConfidence is eligible.
	AllowedErrorClasses []string `yaml:"allowed_error_classes" doc:"Failure classes eligible for auto-apply; empty = all."`
}

// MemoryClassifierConfig configures the LLM classifier — see
// internal/memory/classifier.go. Routed through the same chat
// router as the titler.
type MemoryClassifierConfig struct {
	// Enabled turns the classifier on. When false (default), the
	// reclassify-llm endpoint returns 503 and the CLI's --use-llm
	// flag fails fast with a clear "not enabled" message.
	Enabled bool `yaml:"enabled" doc:"LLM content-class backfill."`

	// Model identifier passed via ModelOverridable. Empty leaves
	// the chat router's default in place. Recommended a small OSS
	// model (gpt-oss-20b range) because classification is a
	// closed-vocabulary task that doesn't need the bigger models.
	Model string `yaml:"model" doc:"Model for classification calls. Empty uses the chat router's default; a small model is enough for a fixed set of labels."`

	// TimeoutSeconds caps a single LLM call. Default 30.
	TimeoutSeconds int `yaml:"timeout_seconds" doc:"Time limit, in seconds, for one classification call. 0 means 30."`

	// MaxPreviewBytes caps the chunk body sent to the LLM. Default
	// 2048 — same rationale as the titler.
	MaxPreviewBytes int `yaml:"max_preview_bytes" doc:"Bytes of a memory's text sent with each classification call. 0 means 2048."`

	// AutoBackfillIntervalSeconds drives the background loop that
	// classifies chunks the deterministic role-map left unclassified.
	// Mirrors the titler's auto-backfill knob; without it the daemon
	// only classifies via the operator-triggered CLI / API. 0
	// disables the loop (previous behaviour, kept as the default so
	// existing deployments don't suddenly start billing LLM calls).
	// Recommended ≥ 300 (5 min) to keep cache-warm semantics for the
	// chat router.
	AutoBackfillIntervalSeconds int `yaml:"auto_backfill_interval_seconds" doc:"Seconds between runs of the background classifier for memories the built-in rules left unclassified. 0 turns it off (the default); 300 or more is a sensible value."`

	// AutoBackfillBatchSize caps how many chunks the loop processes
	// per tick. Each chunk costs one LLM round-trip, so this is the
	// per-tick spend ceiling. Default 25 (matches the titler).
	AutoBackfillBatchSize int `yaml:"auto_backfill_batch_size" doc:"Most memories the background classifier handles per run; each costs one model call. 0 means 25."`

	// InlineFallbackEnabled adds an inline LLM classification pass
	// to the ingest pipeline for chunks the deterministic role-map
	// can't resolve (producer_role empty or not in roleClassMap).
	// Default false — the auto-backfill loop above is the
	// recommended catch path; enabling inline fallback trades
	// ingest latency for fresher class labels. See Pipeline.IngestArtifact
	// for the call site.
	InlineFallbackEnabled bool `yaml:"inline_fallback_enabled" doc:"Classifies, during ingest, memories the built-in rules cannot place, with a model call. Default false: the background classifier handles them later; turning this on adds ingest latency for fresher labels."`
}

// MemoryTitlerConfig configures the per-chunk topic labeller. The
// labeller routes through the same chat router as the KG extractor
// (ModelOverridable), so the Model field accepts any router-known ID
// — including local Ollama models like "gpt-oss:120b".
type MemoryTitlerConfig struct {
	// Enabled turns the titler on. When false (default), no titles
	// are generated at ingest; the backfill CLI is the only writer.
	Enabled bool `yaml:"enabled" doc:"Generate a short topic label per chunk (one LLM call each)."`

	// Model is the chat model identifier. Empty leaves the
	// chat router's default in place. Recommended: "gpt-oss:120b"
	// for quality, smaller OSS models for cost.
	Model string `yaml:"model" doc:"Model for title generation. Empty uses the chat router's default; a small model keeps the cost low."`

	// TimeoutSeconds caps a single LLM call. Default 30.
	TimeoutSeconds int `yaml:"timeout_seconds" doc:"Time limit, in seconds, for one titling call. 0 means 30."`

	// MaxPreviewBytes caps the chunk body sent to the LLM. Default
	// 2048 — chunks are typically 2k tokens (~8 KiB), so this
	// targets the head of each chunk where the topic is densest.
	MaxPreviewBytes int `yaml:"max_preview_bytes" doc:"Bytes from the start of a memory sent with each titling call. 0 means 2048."`

	// AutoBackfillIntervalSeconds is the cadence of the background
	// retry loop that fills in titles missed by the inline titler
	// (LLM timeout, empty response, model momentarily unavailable).
	// Without this loop a chunk that fails to title once stays NULL
	// forever — display falls back to H1/source name, which is
	// strictly worse than the LLM label. 0 means the default, 300
	// (5 minutes); a negative value turns the loop off (the
	// operator runs the backfill CLI on demand).
	AutoBackfillIntervalSeconds int `yaml:"auto_backfill_interval_seconds" doc:"Seconds between runs of the background titler, which fills in titles the inline titler missed (a timeout, an empty answer). 0 means 300; a negative value turns it off."`

	// AutoBackfillBatchSize caps how many NULL-title chunks one
	// background tick processes. Each chunk costs one LLM round-
	// trip, so the cap throttles spend when a large ingest leaves
	// many chunks to backfill. Default 25.
	AutoBackfillBatchSize int `yaml:"auto_backfill_batch_size" doc:"Most untitled memories the background titler handles per run; each costs one model call. 0 means 25."`
}

// MemoryGraphConfig configures the knowledge-graph extraction
// worker + per-stage model selection. Per LLD §4.4a, the cheap
// stages (extractor / resolver / validator) run on a small OSS
// model while the relationship stage uses a larger reasoning
// model. Defaults route everything to cost-efficient Bedrock IDs:
//
//	openai.gpt-oss-20b-1:0   for extractor / resolver / validator
//	openai.gpt-oss-120b-1:0  for relationship
//
// All four model fields go through the chat router by string
// prefix; operators on different deployments can pin to whatever
// the router knows about (anthropic.*, qwen.*, nvidia.*, etc.).
//
// Tuning note — READ THIS BEFORE CHANGING ExtractorModel.
//
// An earlier version of this comment advised that a high
// `empty_response` rate meant the model was too small, and
// recommended bumping the extractor to a 30b+ open-weight such as
// gpt-oss-120b. That advice was wrong and it cost this project two
// months of silent data loss. Following it on 2026-06-13 put a
// REASONING model on the extractor, which then spent its entire
// token allowance thinking and returned empty content on 83.3% of
// calls (1332 finish_reason=length against 978 stop over 24h) —
// and every one of those was recorded as `empty_response`, marked
// extracted, and lost permanently. A metric that means "the model
// found nothing" and a metric that means "the model never answered"
// had been collapsed into one label, so the fix looked like it was
// working while it was making things worse.
//
// Since 2026-08-05 the two are distinct outcomes:
//
//   - `truncated`      — the model never answered. This is an
//     INFRASTRUCTURE fault, not a capability one. A bigger model
//     makes it more likely, and a bigger token cap only makes each
//     failure more expensive (measured: raising 8192→16384 led to a
//     call consuming all 16384 and still returning nothing). The
//     remedy is reasoning effort, which the graph stages now request
//     as "low" unconditionally — entity extraction is recall over a
//     closed vocabulary and does not reward deliberation.
//   - `empty_response` — the model answered and genuinely found no
//     entities. THIS is the signal the advice below applies to.
//
// So: only consider a larger ExtractorModel when `empty_response`
// is elevated while `truncated` is near zero. Prefer a non-reasoning
// instruct model at any size; if you do pin a reasoning model, watch
// `truncated` for a week afterwards.
type MemoryGraphConfig struct {
	Enabled bool `yaml:"enabled" doc:"Knowledge-graph extraction pipeline."`

	// Per-stage model IDs. Empty means "fall back to default" —
	// extractor/resolver/validator default to gpt-oss-20b,
	// relationship defaults to gpt-oss-120b.
	//
	// ExtractorModel: candidate bump for low-recall deployments —
	// see the audit note on this struct's doc above. The
	// extractor_outcomes_total{outcome="empty_response"} metric
	// is the decision-driver. No code default change because
	// upgrading the model raises per-chunk cost; operators with
	// the audit symptom should set this explicitly.
	ExtractorModel    string `yaml:"extractor_model" doc:"Model for the knowledge graph's extraction stage. Empty uses the built-in default; a stronger model finds more at a higher cost per memory."`
	ResolverModel     string `yaml:"resolver_model" doc:"Model for the knowledge graph's entity-resolution stage. Empty uses the built-in default."`
	RelationshipModel string `yaml:"relationship_model" doc:"Model for the knowledge graph's relationship stage. Empty uses the built-in default."`
	ValidatorModel    string `yaml:"validator_model" doc:"Model for the knowledge graph's validation stage. Empty uses the built-in default."`

	// PollIntervalSeconds between drain ticks. Default 30.
	PollIntervalSeconds int `yaml:"poll_interval_seconds" doc:"Seconds between knowledge-graph runs. 0 means 30."`

	// BatchSize caps how many chunks one tick processes. Default 10.
	BatchSize int `yaml:"batch_size" doc:"Most memories one knowledge-graph run processes. 0 means 10."`

	// MaxParallel — concurrent pipeline runs per tick. Default 1.
	MaxParallel int `yaml:"max_parallel" doc:"Knowledge-graph runs allowed at once. 0 means 1."`

	// GaugeRefreshSeconds is the cadence for refreshing the
	// catalog Prometheus gauges (chunks_pending / chunks_done /
	// entities / edges / mentions / entities_by_type). Decoupled
	// from PollIntervalSeconds because a single tick can take
	// many minutes (the relationship stage on gpt-oss-120b runs
	// serially) — operators want dashboards updating much faster
	// than that. Default 30.
	GaugeRefreshSeconds int `yaml:"gauge_refresh_seconds" doc:"Seconds between refreshes of the knowledge graph's metrics (pending and done memories, entities, edges, mentions). 0 means 30."`
}

// VoiceConfig wires the daemon-level speech-to-text + text-to-
// speech providers. The channel adapters (Telegram, Slack) pick
// them up at boot; with both sub-blocks empty voice is disabled
// across the daemon. Either sub-block may be filled
// independently — STT-only deployments accept voice inbound and
// reply in text, TTS-only deployments speak back replies without
// transcribing inbound. See
// https://docs.vornik.io
type VoiceConfig struct {
	STT VoiceSTTConfig `yaml:"stt"`
	TTS VoiceTTSConfig `yaml:"tts"`

	// SyntheticReplies lets a channel answer a voice message with
	// synthesised speech (GitHub #543, AI Act Art 50(2)). Off by default:
	// with it off, replies are text and inbound speech-to-text is
	// unaffected. It takes effect only with SyntheticRepliesAck and a
	// non-empty SyntheticRepliesAckBasis (voice.ResolveSyntheticReplies).
	SyntheticReplies bool `yaml:"synthetic_replies" doc:"Answer voice messages with synthesised speech (Art 50(2)). Off by default; needs synthetic_replies_ack and synthetic_replies_ack_basis."`
	// SyntheticRepliesAck accepts that synthetic audio carries metadata and
	// the ledger only, until an audio watermark ships.
	SyntheticRepliesAck bool `yaml:"synthetic_replies_ack" doc:"Accept that synthetic voice replies carry metadata and the ledger only (no audio watermark yet)."`
	// SyntheticRepliesAckBasis says who accepted that, and why. It is
	// written to the admin audit at startup and shown by the doctor.
	SyntheticRepliesAckBasis string `yaml:"synthetic_replies_ack_basis" doc:"Who accepted single-layer marking for synthetic voice replies, and why (recorded in the admin audit)."`
}

// VoiceSTTConfig configures the speech-to-text provider. The MVP
// ships one implementation: provider=="whisper-local" runs whisper.cpp's
// whisper-cli, and ffmpeg to normalise the inbound audio, in the pinned
// agent image through the sandbox runner (process-spawn law S5b). Other
// provider names parse but produce a startup warning and a nil provider
// (voice inbound falls back to the attachment path).
type VoiceSTTConfig struct {
	// Provider selects the implementation. "whisper-local" is the
	// only supported value today; empty disables STT.
	Provider string `yaml:"provider" doc:"Speech-to-text provider (whisper-local)."`

	// Model is the absolute path to the ggml model file
	// (whisper-local). Its directory is mounted read-only into the
	// sandbox. Audio extraction falls back to it when
	// extractors.audio.model_path is unset.
	Model string `yaml:"model" doc:"Absolute path to the STT ggml model file; its directory is mounted read-only into the sandbox."`

	// BinaryPath is ignored since 2026.9.7: whisper-cli runs from the
	// agent image, never from the host. Parsed so an existing config
	// still loads; startup warns when it is set.
	BinaryPath string `yaml:"binary_path" doc:"Ignored since 2026.9.7 (whisper-cli runs in the agent image); startup warns when set."`

	// FFmpegPath is ignored since 2026.9.7, like BinaryPath: ffmpeg
	// runs from the agent image.
	FFmpegPath string `yaml:"ffmpeg_path" doc:"Ignored since 2026.9.7 (ffmpeg runs in the agent image); startup warns when set."`

	// LanguageHint is an optional BCP-47 nudge for the recogniser
	// (e.g. "en"). Empty passes no language, and whisper-cli then takes
	// English; there is no detection (read 2026-12-26).
	LanguageHint string `yaml:"language_hint" doc:"Language hint for speech recognition, as a BCP-47 tag such as \"en\". Empty: English. The language is not detected."`

	// Threads pins the OMP thread count. Zero defers to
	// whisper.cpp's default.
	Threads int `yaml:"threads" doc:"Threads used for speech recognition. 0 uses the library's default."`
}

// VoiceTTSConfig configures the text-to-speech provider. The MVP
// ships one implementation: provider=="piper" runs the Piper CLI, and
// ffmpeg for the reply transcode, in the pinned agent image through the
// sandbox runner (process-spawn law S5b). Other provider names parse but
// produce a startup warning and a nil provider (outbound replies stay text).
type VoiceTTSConfig struct {
	// Provider selects the implementation. "piper" is the only
	// supported value today; empty disables TTS.
	Provider string `yaml:"provider" doc:"Text-to-speech provider (piper)."`

	// Voice is the absolute path to the Piper voice model (.onnx). Its
	// directory is mounted read-only into the sandbox, so the
	// .onnx.json piper reads beside it comes with it.
	Voice string `yaml:"voice" doc:"Absolute path to the TTS voice model (.onnx, with its .onnx.json beside it); the directory is mounted read-only into the sandbox."`

	// BinaryPath is ignored since 2026.9.7: piper runs from the agent
	// image. Parsed so an existing config still loads; startup warns.
	BinaryPath string `yaml:"binary_path" doc:"Ignored since 2026.9.7 (piper runs in the agent image); startup warns when set."`

	// FFmpegPath is ignored since 2026.9.7, like BinaryPath.
	FFmpegPath string `yaml:"ffmpeg_path" doc:"Ignored since 2026.9.7 (ffmpeg runs in the agent image); startup warns when set."`

	// Speed is the synthesis playback speed (1.0 = natural). Zero
	// falls back to 1.0.
	Speed float64 `yaml:"speed" doc:"Speech speed, where 1.0 is natural. 0 means 1.0."`

	// MaxTextRunes caps one synthesis call so a wide LLM reply
	// can't overflow the platform's voice envelope. Zero falls
	// back to the provider default (1500 runes ~ 90s).
	MaxTextRunes int `yaml:"max_text_runes" doc:"Most characters spoken in one synthesis call. 0 uses the provider's limit, about 1500."`
}

// NodeConfig declares which responsibilities this node carries. A named
// `profile` selects a preset (see ResolveNodeProfile); any explicitly-set
// flag overrides the preset. Absent block → profile "all" → everything on.
type NodeConfig struct {
	Profile string `yaml:"profile" doc:"Role preset: all|ui|worker|webhook. Default all."`

	// Capability overrides. Pointers so "unset" (nil) is distinguishable
	// from "explicitly false" — nil takes the preset value, non-nil overrides.
	ServeUI       *bool `yaml:"serve_ui" doc:"Mount /ui routes."`
	ServeAPI      *bool `yaml:"serve_api" doc:"Mount data-plane / control endpoints."`
	ServeWebhooks *bool `yaml:"serve_webhooks" doc:"Mount public webhook ingress."`
	RunWorkers    *bool `yaml:"run_workers" doc:"Run scheduler+executor and leader-elected singletons."`

	// Relay configures the DMZ webhook → job-tier hand-off. Required when
	// ServeWebhooks && !RunWorkers; forbidden otherwise. Wired in Slice B.
	Relay RelayConfig `yaml:"relay"`

	// RelayIngress configures the job-tier mTLS listener that receives
	// relayed webhooks from DMZ nodes. Only meaningful on RunWorkers nodes.
	RelayIngress RelayIngressConfig `yaml:"relay_ingress"`
}

// RelayConfig is the DMZ webhook node's mTLS hand-off to the job tier.
// Fields are consumed in Slice B; declared here so Slice A validation can
// enforce presence/absence rules.
type RelayConfig struct {
	Upstream   string `yaml:"upstream" doc:"Job-tier internal ingress base URL (https://host:8443)."`
	ClientCert string `yaml:"client_cert" doc:"PEM client cert for mTLS to the job tier."`
	ClientKey  string `yaml:"client_key" doc:"PEM client key for mTLS to the job tier."`
	CA         string `yaml:"ca" doc:"PEM CA bundle that signed the job-tier server cert."`
	MaxRetries int    `yaml:"max_retries" doc:"Bounded relay retries before 5xx to provider. 0 → 3."`
	Timeout    string `yaml:"timeout" doc:"Per-relay-attempt timeout. Empty → 5s."`
}

// RelayIngressConfig is the job-tier server side of the webhook relay: a
// dedicated mTLS listener that only accepts client certs signed by ClientCA.
type RelayIngressConfig struct {
	Addr       string `yaml:"addr" doc:"Listen address for the mTLS relay ingress, e.g. :8443."`
	ServerCert string `yaml:"server_cert" doc:"PEM server cert presented to relaying webhook nodes."`
	ServerKey  string `yaml:"server_key" doc:"PEM server key for the relay ingress."`
	ClientCA   string `yaml:"client_ca" doc:"PEM CA bundle; only client certs it signed are accepted."`
}

// NodeCapabilities is the resolved, override-applied capability set the
// container gates on. RelayMode is derived (ServeWebhooks && !RunWorkers).
type NodeCapabilities struct {
	ServeUI       bool
	ServeAPI      bool
	ServeWebhooks bool
	RunWorkers    bool
	RelayMode     bool
}

// DeclaredModalities resolves ModelCapabilities into the shape
// mediakind.Capabilities consumes, validating every modality name.
//
// Returns nil (not an empty map) when nothing is declared, so callers can
// pass the result straight through to mediakind.Capabilities, which
// accepts a nil declaration map and falls back to its id patterns.
//
// see LLD § https://docs.vornik.io §4.7
func (c ChatConfig) DeclaredModalities() (map[string][]mediakind.Modality, error) {
	if len(c.ModelCapabilities) == 0 {
		return nil, nil
	}
	out := make(map[string][]mediakind.Modality, len(c.ModelCapabilities))
	for model, names := range c.ModelCapabilities {
		ms, err := mediakind.ParseModalities(names)
		if err != nil {
			return nil, fmt.Errorf("model %q: %w", model, err)
		}
		out[model] = ms
	}
	return out, nil
}

// MediaConfig bounds how media attachments travel through the system.
//
// Media is the one attachment class whose extraction cannot substitute for
// the original — an image's OCR text is not the picture — so the raw bytes
// have to reach whatever is going to perceive them. These caps are what
// keep "the bytes travel" from meaning "any number of bytes travel".
//
// see LLD § https://docs.vornik.io §4.7
type MediaConfig struct {
	// StageMaxBytes caps a single raw media file staged into an agent
	// container next to its extraction. Over the cap the extraction
	// stands alone. Zero (the default) means unbounded, which preserves
	// the behaviour of a deployment that never sets the key.
	StageMaxBytes int64 `yaml:"stage_max_bytes" doc:"Largest raw media file staged into an agent container alongside its extraction. 0 = unbounded."`
	// InlineMaxBytes caps ONE image attached to a dispatcher chat turn.
	// InlineMaxBytesTotal caps all images on a single turn combined — the
	// per-image cap alone permits several under-cap files that together
	// exceed what should ride on one provider request, and the local token
	// estimate would not notice because image blocks are charged a flat
	// figure regardless of payload size. InlineMaxImages caps the count.
	//
	// Unlike StageMaxBytes, zero here means "use the built-in default"
	// rather than unbounded: an unbounded amount of base64 on a chat turn
	// is never the behaviour an operator wants by omission.
	InlineMaxBytes      int64 `yaml:"inline_max_bytes" doc:"Largest single image attached to a dispatcher chat turn. 0 = built-in default (5 MB)."`
	InlineMaxBytesTotal int64 `yaml:"inline_max_bytes_total" doc:"Combined image bytes allowed on one dispatcher chat turn. 0 = built-in default (10 MB)."`
	InlineMaxImages     int   `yaml:"inline_max_images" doc:"Most images attached to one dispatcher chat turn. 0 = built-in default (4)."`
	// Video bounds keyframe sampling. Zero values fall back to the
	// extractor's own defaults (8 frames, 5-second floor).
	Video MediaVideoConfig `yaml:"video"`
}

// SandboxToolsConfig bounds the sandbox one-shot runs (process-spawn law S5a).
// Every key is optional: an absent one takes the feature's built-in default,
// and only keys an operator SET count toward the startup memory refusal.
//
// Feature names: render, pdf, image_ocr, video, audio, voice_stt, voice_tts.
// An unknown feature name refuses startup rather than being ignored.
//
// see LLD § https://docs.vornik.io §7
type SandboxToolsConfig struct {
	MaxConcurrent int               `yaml:"max_concurrent" doc:"Most sandbox tool runs at once; with 2 or more, one slot is reserved for voice. 0 = default (2)."`
	Limits        map[string]string `yaml:"limits" doc:"Per-feature memory limit (e.g. render: 1GiB). Features: render, pdf, image_ocr, video, audio, voice_stt, voice_tts. Absent = the feature's default."`
	CPUs          map[string]string `yaml:"cpus" doc:"Per-feature CPU share as podman --cpus takes it (e.g. video: \"1.5\"). Absent = the feature's default (2 for video, audio and voice_stt; 1 otherwise)."`
	Timeouts      map[string]int    `yaml:"timeouts" doc:"Per-feature timeout in seconds (e.g. render: 120). Absent = the feature's default."`
	MaxInputBytes int64             `yaml:"max_input_bytes" doc:"Largest total input of one run for EVERY feature, refused before any container starts. 0 = each feature's default (render 16 MiB, pdf 256 MiB, image_ocr 32 MiB, video 2 GiB, audio 512 MiB, voice_stt 64 MiB, voice_tts 16 MiB)."`
}

// ExtractorsConfig configures the document extractors.
type ExtractorsConfig struct {
	Audio ExtractorsAudioConfig `yaml:"audio"`
}

// ExtractorsAudioConfig configures audio extraction, which runs whisper.cpp
// (whisper-cli) in the agent image.
type ExtractorsAudioConfig struct {
	ModelPath string `yaml:"model_path" doc:"Absolute path to the ggml whisper model (.bin) audio extraction uses; its directory is mounted read-only into the sandbox. Empty = voice.stt.model; neither set = audio extraction not available."`
}

// AudioExtractionModel is the whisper model audio extraction uses:
// extractors.audio.model_path, falling back to voice.stt.model (design §7.1
// decision 3). Empty means audio extraction is not available.
func (c *Config) AudioExtractionModel() string {
	if c == nil {
		return ""
	}
	if p := strings.TrimSpace(c.Extractors.Audio.ModelPath); p != "" {
		return p
	}
	return strings.TrimSpace(c.Voice.STT.Model)
}

// IsSet reports whether the operator set anything that sizes the sandbox's
// memory commitment: only then may it count toward the startup refusal.
func (s SandboxToolsConfig) IsSet() bool {
	return s.MaxConcurrent > 0 || len(s.Limits) > 0
}

// MediaVideoConfig bounds video keyframe sampling.
//
// Sampling is uniform-interval, so these two numbers decide what the system
// can honestly say about a video: anything shorter than the interval may
// appear in no frame at all. The frame manifest states that limitation
// explicitly rather than leaving a reader to assume the frames are
// exhaustive.
type MediaVideoConfig struct {
	MaxFrames          int `yaml:"max_frames" doc:"Most keyframes sampled from one video. 0 = extractor default (8)."`
	MinIntervalSeconds int `yaml:"min_interval_seconds" doc:"Shortest gap between sampled keyframes. 0 = extractor default (5)."`
}

// Built-in inline-media defaults, applied when the operator leaves the key
// unset. Sized so a phone photo rides inline while a burst of high-res
// scans hands over to the vision role instead of inflating one request.
const (
	DefaultMediaInlineMaxBytes      int64 = 5 << 20  // 5 MB
	DefaultMediaInlineMaxBytesTotal int64 = 10 << 20 // 10 MB
	DefaultMediaInlineMaxImages     int   = 4
)

// InlineLimits returns the effective per-turn inline caps, substituting the
// built-in defaults for unset keys.
func (m MediaConfig) InlineLimits() (perImage, total int64, count int) {
	perImage, total, count = m.InlineMaxBytes, m.InlineMaxBytesTotal, m.InlineMaxImages
	if perImage <= 0 {
		perImage = DefaultMediaInlineMaxBytes
	}
	if total <= 0 {
		total = DefaultMediaInlineMaxBytesTotal
	}
	if count <= 0 {
		count = DefaultMediaInlineMaxImages
	}
	return perImage, total, count
}

// SpeedAwareTimeoutsConfig scales absolute time budgets by measured inference
// speed. See https://docs.vornik.io 6.2.
type SpeedAwareTimeoutsConfig struct {
	Enabled bool `yaml:"enabled" doc:"Scale time budgets by measured decode speed. Off by default; off is byte-identical to not having the feature."`
	// ReferenceTokensPerSec is DECLARED, never inferred. Inferring it from the
	// local deployment would make every host its own reference and collapse the
	// factor to 1.0 everywhere — a profile that can never fire.
	ReferenceTokensPerSec float64 `yaml:"reference_tokens_per_sec" doc:"Decode rate the shipped base timeouts were calibrated against. Must be declared; a local measurement cannot serve as its own reference."`
	MinFactor             float64 `yaml:"min_factor" doc:"Floor, so fast hardware cannot starve a step of startup time."`
	MaxFactor             float64 `yaml:"max_factor" doc:"Ceiling. Deliberately below what the slowest hardware demands: hitting it is reported, because the honest answer there is that the hardware cannot run the workload at this shape."`
	// ObservedTokensPerSec is THIS host's measured decode rate, as reported by
	// `vornikctl profile`. Declared rather than read live because the lease is
	// fixed once at scheduler construction: a value drifting with a rolling fit
	// would leave running tasks holding leases computed under a different number.
	ObservedTokensPerSec float64 `yaml:"observed_tokens_per_sec" doc:"This host's measured decode rate (see: vornikctl profile). Zero disables scaling."`
	MinSamples           int     `yaml:"min_samples" doc:"Has no effect today: observed_tokens_per_sec is declared, not fitted."`
	Window               string  `yaml:"window" doc:"Has no effect today: observed_tokens_per_sec is declared, not fitted."`
}

// DependencyCacheDir resolves the dependency cache directory, the ONE
// resolution the daemon and `vornikctl deps` share (project dependency
// provisioning design §8.2): the configured path, else a deps/ sibling of the
// project workspace path, else "" (the feature is off: no mounts, the doctor
// check SKIPPED).
func (r RuntimeConfig) DependencyCacheDir() string {
	if r.DependencyCachePath != "" {
		return r.DependencyCachePath
	}
	ws := r.ProjectWorkspaceDir()
	if ws == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Clean(ws)), "deps")
}

// applyWorkspaceDefault fills runtime.project_workspace_path with the one
// resolution, ProjectWorkspaceDir, when the config leaves it empty (GitHub
// #1206). The executor resolved this path itself; about twenty other readers
// (the Artifacts page, git over HTTP, backups, doctor) read the raw key. On a
// system install the unit sets VORNIK_DATA_DIR and the generated config omits
// the key, so tasks ran while those readers reported no workspace. Filled at
// load, every reader sees the executor's path, and provenance records it as
// derived.
func (r *RuntimeConfig) applyWorkspaceDefault() {
	if r.ProjectWorkspacePath == "" {
		r.ProjectWorkspacePath = r.ProjectWorkspaceDir()
	}
}

// ProjectWorkspaceDir is the effective base directory for per-project
// workspaces: runtime.project_workspace_path when set, otherwise
// $VORNIK_DATA_DIR/workspaces, otherwise "". The executor's staging guard,
// the dispatcher's create_task confinement and `vornikctl deps` MUST resolve
// it identically (incident-telegram-upload-input-roots-20260712), so it has
// one owner.
func (r RuntimeConfig) ProjectWorkspaceDir() string {
	if r.ProjectWorkspacePath != "" {
		return r.ProjectWorkspacePath
	}
	if dataDir := os.Getenv("VORNIK_DATA_DIR"); dataDir != "" {
		return filepath.Join(dataDir, "workspaces")
	}
	return ""
}

// Hosting modes (hosting.mode).
const (
	HostingModeSelf    = "self"
	HostingModeManaged = "managed"
	// HostingModeMarketplace is the self-hosted AWS Marketplace image
	// (GitHub #1099): self hosting plus a loopback-only operations listener
	// for the instance's own managed-upgrade.
	HostingModeMarketplace = "marketplace"
)

// HostingConfig is hosting.*: whether this daemon is a self-hosted install
// or a managed (hosted) instance (GitHub #560).
type HostingConfig struct {
	Mode              string `yaml:"mode" json:"mode" doc:"self (default), managed or marketplace. Managed hosting adds an operations listener and refuses admin-class credentials on the public listener. Marketplace (the self-hosted Marketplace image) is self hosting plus an operations listener on a loopback address only."`
	OperationsAddress string `yaml:"operations_address" json:"operations_address" doc:"Managed and marketplace hosting only: host:port of the operations listener. Managed: a loopback or private IP literal reachable by the control plane. Marketplace: a loopback IP literal."`
	// ModelHosts are the model-endpoint host names the provisioner vouches
	// for (the EaseIT model gateway): in managed hosting they may resolve to a
	// private address; every other model endpoint must be public (M1c D4).
	ModelHosts []string `yaml:"model_hosts" json:"model_hosts" doc:"Managed hosting only: bare host names of vouched model endpoints (the model gateway) that may resolve to a private address."`
	// ImageServers are the image's declared loopback MCP servers, as exact
	// ip:port pairs (GitHub #566, M7 E1): the one loopback exemption of a
	// managed instance, for URLs taken from this file only.
	ImageServers []string `yaml:"image_servers" json:"image_servers" doc:"Managed hosting only: the image's loopback MCP servers as exact 127.0.0.1:<port> or [::1]:<port> pairs; only daemon-level mcp.servers URLs may reach them."`
	// InstanceID is the managed instance's id, written by the provisioner
	// (GitHub #566, §16 R1).
	InstanceID string `yaml:"instance_id" json:"instance_id" doc:"Managed hosting only: the instance's id (lowercase letters, digits, inner hyphens), named in a routed OAuth state."`
	// PreviousAdminAPIKey names which of the instance_admin keys in
	// admin.allowed_keys is the previous one during a rotation's overlap
	// (GitHub #582, operations-api-contract-design.md §6.3 F3). It still
	// authenticates, but never a credential operation. Written and cleared by
	// the rotation operation only.
	PreviousAdminAPIKey string `yaml:"previous_admin_api_key" json:"previous_admin_api_key" doc:"Managed hosting only: during an instance_admin key rotation, the previous key (still listed in api.api_keys and admin.allowed_keys, still accepted, never for a credential operation). Written and cleared by the rotation operation; empty otherwise."`
	// OAuthRedirectURI is the EaseIT OAuth router's redirect URI (§16 R1).
	OAuthRedirectURI string `yaml:"oauth_redirect_uri" json:"oauth_redirect_uri" doc:"Managed hosting only: the OAuth router's https redirect URI, under the parent domain of server.public_base_url; requires hosting.instance_id."`
	// BackupBucket and BackupRegion locate the backup bucket the owner
	// export is read from (GitHub #581 D5): instances/<instance_id>/exports/
	// under the instance's own role.
	BackupBucket string `yaml:"backup_bucket" json:"backup_bucket" doc:"Managed hosting only: the backup bucket the owner export is read from, at instances/<hosting.instance_id>/exports/, with the instance's own role. Empty: exports are not configured."`
	BackupRegion string `yaml:"backup_region" json:"backup_region" doc:"Managed hosting only: the backup bucket's region; empty means storage.s3.region."`
}

// Managed reports whether hosting.mode is managed.
func (h HostingConfig) Managed() bool { return h.Mode == HostingModeManaged }

// Marketplace reports whether hosting.mode is marketplace (GitHub #1099).
// Every Managed() site keeps its managed-only meaning; marketplace differs
// from self only by OperationsListener.
func (h HostingConfig) Marketplace() bool { return h.Mode == HostingModeMarketplace }

// OperationsListener reports whether the daemon serves the operations
// listener: managed and marketplace hosting (GitHub #1099, design 18 M2).
// Its one caller outside tests creates the listener.
func (h HostingConfig) OperationsListener() bool { return h.Managed() || h.Marketplace() }
