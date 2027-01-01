package config

import (
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/secrethygiene"
)

// Restart-only config fields: values the running process reads ONCE and cannot pick up
// on a reload.
//
// INCIDENT 2026-07-30, customer deployment. Their memory classifier was hammering a
// shared LLM gateway every 30 seconds with calls that each took longer than that, causing
// congestion collapse — ~500 timeouts an hour and a stalled ingestion pipeline. The fix
// was to raise memory.classifier.auto_backfill_interval_seconds. `vornikctl config reload`
// logged "config reloaded successfully" TWICE and the worker kept its old 30-second
// ticker, because the backfill loop does `time.NewTicker(interval)` once at loop start and
// never re-reads the value. It took a restart, and nothing in the product said so.
//
// A reload that reports success on a value it cannot apply is worse than one that fails:
// the operator believes the change is live and goes looking elsewhere for the problem.
// That is the same shape as the systemd EnvironmentFile trap the troubleshooting guide
// already warns about, except that trap at least has documentation.
//
// THE LIST BELOW IS NOT EXHAUSTIVE, and saying so is the point. It holds the fields
// verified by reading the code that consumes them. Anything else that turns out to be
// read-once belongs here too — the correct reaction to finding one is to add it, not to
// assume this list was complete. A missing entry degrades to today's behaviour (silence),
// never to a false warning.

// restartOnlyPath is one field this daemon cannot re-read at runtime, with the reason.
type restartOnlyPath struct {
	path   string
	reason string
	value  func(*Config) string
}

// memoryModelReason: internal/service builds every memory step once, from the
// start-up config (container_scheduler.go, container_autonomy.go; GitHub #1192).
const memoryModelReason = "each memory step is built with its model once at start"

// restartOnlyPaths enumerates the verified read-once fields.
var restartOnlyPaths = []restartOnlyPath{
	// GitHub #1217 (onboarding-hardening design D7): the agent runtime manager
	// takes these once, when internal/service/container_scheduler.go builds it
	// at start (runtime.WithRunAsUser, WithUserNSMode, WithAllowHostUserns,
	// WithDefaultNetwork); a reload never rebuilds it.
	{
		path:   "runtime.run_as_user",
		reason: "the agent runtime manager takes it once at start; containers keep the old --user until a restart",
		value:  func(c *Config) string { return c.Runtime.RunAsUser },
	},
	{
		path:   "runtime.userns_mode",
		reason: "the agent runtime manager takes it once at start; containers keep the old --userns until a restart",
		value:  func(c *Config) string { return c.Runtime.UserNSMode },
	},
	{
		path:   "runtime.allow_host_userns",
		reason: "the agent runtime manager takes it once at start",
		value:  func(c *Config) string { return fmt.Sprint(c.Runtime.AllowHostUserns) },
	},
	{
		path:   "runtime.default_network",
		reason: "the agent runtime manager takes it once at start; containers keep the old network until a restart",
		value:  func(c *Config) string { return fmt.Sprint(c.Runtime.DefaultNetwork) },
	},
	{
		path:   "runtime.agent_image_update",
		reason: "the agent image is checked against the release from start on (GitHub #1291)",
		value:  func(c *Config) string { return c.Runtime.AgentImageUpdate },
	},
	// Both are read from the start-up config on every write; a project's own
	// values are in its file and follow a reload.
	{
		path:   "taint_lineage.enforcement_mode",
		reason: "the daemon's mode is the one it started with; writes are held or let through as before until a restart",
		value:  func(c *Config) string { m, _ := c.TaintLineage.TaintLineageMode(); return m },
	},
	{
		path:   "taint_lineage.judge_model",
		reason: "the daemon's judge model is the one it started with",
		value:  func(c *Config) string { return c.TaintLineage.JudgeModel },
	},
	{
		path:   "taint_lineage.include_subtasks",
		reason: "every run of a task reads the daemon's value from the start-up config",
		value:  func(c *Config) string { return fmt.Sprint(c.TaintLineage.IncludeSubtasks) },
	},
	{
		path: "bench.instance",
		reason: "the learning study's guard is checked once at start (GitHub #809, " +
			"bench_809.go); the bench workers keep the values they started with",
		value: func(c *Config) string { return fmt.Sprint(c.Bench.Instance) },
	},
	{
		path: "bench.learning",
		reason: "the bench trigger and auto mode are wired once at start, after the " +
			"guard (GitHub #809); a reload cannot switch them on, off or retune them",
		value: func(c *Config) string { return fmt.Sprintf("%+v", c.Bench.Learning) },
	},
	{
		path: "memory.classifier.auto_backfill_interval_seconds",
		reason: "the classify-backfill loop creates its ticker once at start " +
			"(internal/memory/classify_backfill.go: time.NewTicker(interval))",
		value: func(c *Config) string { return itoa(c.Memory.Classifier.AutoBackfillIntervalSeconds) },
	},
	{
		path:   "memory.classifier.auto_backfill_batch_size",
		reason: "passed to the classify-backfill loop as a parameter at start",
		value:  func(c *Config) string { return itoa(c.Memory.Classifier.AutoBackfillBatchSize) },
	},
	{
		path: "memory.titler.auto_backfill_interval_seconds",
		reason: "the title-backfill loop creates its ticker once at start " +
			"(internal/service/subsystem_memory_ingest.go passes s.titleInterval)",
		value: func(c *Config) string { return itoa(c.Memory.Titler.AutoBackfillIntervalSeconds) },
	},
	{
		path:   "memory.titler.auto_backfill_batch_size",
		reason: "passed to the title-backfill loop as a parameter at start",
		value:  func(c *Config) string { return itoa(c.Memory.Titler.AutoBackfillBatchSize) },
	},
	{
		path:   "memory.embedding_model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.EmbeddingModel },
	},
	{
		path:   "memory.embedding_dimension",
		reason: memoryModelReason,
		value:  func(c *Config) string { return itoa(c.Memory.EmbeddingDimension) },
	},
	{
		path:   "memory.embedding_shorten",
		reason: "the embedder takes it once at start (GitHub #1191)",
		value:  func(c *Config) string { return fmt.Sprint(c.Memory.EmbeddingShorten) },
	},
	{
		path:   "memory.search_candidates_per_arm",
		reason: "the memory store takes it once at start (GitHub #1318)",
		value:  func(c *Config) string { return itoa(c.Memory.SearchCandidatesPerArm) },
	},
	{
		path:   "memory.recall_hint_without_reranker",
		reason: "the API server takes it once at start (GitHub #1318)",
		value:  func(c *Config) string { return fmt.Sprint(c.Memory.RecallHintWithoutReranker) },
	},
	{
		path:   "memory.reranker.model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Reranker.Model },
	},
	{
		path:   "memory.classifier.model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Classifier.Model },
	},
	{
		path:   "memory.titler.model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Titler.Model },
	},
	{
		path:   "memory.llm_consolidate_model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.LLMConsolidateModel },
	},
	{
		path:   "memory.graph.extractor_model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Graph.ExtractorModel },
	},
	{
		path:   "memory.graph.relationship_model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Graph.RelationshipModel },
	},
	{
		path:   "memory.graph.resolver_model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Graph.ResolverModel },
	},
	{
		path:   "memory.graph.validator_model",
		reason: memoryModelReason,
		value:  func(c *Config) string { return c.Memory.Graph.ValidatorModel },
	},
	{
		path: "memory.provenance.forges",
		reason: "the automatic provenance clone manager is built once at start " +
			"(internal/service/memory_provenance.go provenanceAutoClones; GitHub #508)",
		value: provenanceForgesSummary,
	},
	{
		path:   "memory.provenance.replace_default_hosts",
		reason: "read with memory.provenance.forges when the clone manager is built at start",
		value:  func(c *Config) string { return strconv.FormatBool(c.Memory.Provenance.ReplaceDefaultHosts) },
	},
	// The Telegram bot is constructed once at start (internal/service/
	// container_subsystems.go initTelegram) and a reload never rebuilds it —
	// the same boot-time shape as the Slack channels of GitHub #738. Every
	// field of the block is listed so an edit to ANY of them is named; the
	// token itself is reported only as set/unset (a rotated token needs a
	// restart too, and its value must not land in a warning).
	{
		path:   "telegram.enabled",
		reason: "the Telegram bot is built once at start (initTelegram); a reload never rebuilds it",
		value:  func(c *Config) string { return strconv.FormatBool(c.Telegram.Enabled) },
	},
	// GitHub #794 (security design 18, amendment 2026-11-16, P7): the chat
	// router is built once from the start-up config (c.Config is never swapped,
	// #738), so a chat edit is live only after a restart. chat.api_key is left
	// out on purpose: the warning prints values, and the owner's model-provider
	// save marks its own restart reason for a key-only change.
	{
		path:   "chat.enabled",
		reason: "the chat router is built once at start",
		value:  func(c *Config) string { return strconv.FormatBool(c.Chat.Enabled) },
	},
	{
		path:   "chat.provider",
		reason: "the chat router is built once at start",
		value:  func(c *Config) string { return c.Chat.Provider },
	},
	{
		path:   "chat.endpoint",
		reason: "the chat router is built once at start",
		value:  func(c *Config) string { return withoutUserInfo(c.Chat.Endpoint) },
	},
	{
		path:   "chat.model",
		reason: "the chat router is built once at start",
		value:  func(c *Config) string { return c.Chat.Model },
	},
	{
		path:   "chat.router.endpoints",
		reason: "the chat router is built once at start",
		value:  func(c *Config) string { return c.Chat.Router.endpointHosts() },
	},
	{
		path:   "telegram.bot_token",
		reason: "passed to the bot constructor at start; a rotated token needs a restart",
		value:  func(c *Config) string { return secretSetOrUnset(c.Telegram.BotToken) },
	},
	{
		path:   "telegram.allowed_users",
		reason: "copied into the bot's admission map at start",
		value:  func(c *Config) string { return OneLineYAML(c.Telegram.AllowedUsers) },
	},
	{
		path:   "telegram.allow_unlisted_users",
		reason: "copied into the bot's admission rules at start",
		value:  func(c *Config) string { return strconv.FormatBool(c.Telegram.AllowUnlistedUsers) },
	},
	{
		path:   "telegram.rate_limit",
		reason: "the per-user limiter is created at start",
		value:  func(c *Config) string { return itoa(c.Telegram.RateLimit) },
	},
	{
		path:   "telegram.session_path",
		reason: "the session store is opened at start",
		value:  func(c *Config) string { return c.Telegram.SessionPath },
	},
	{
		path:   "telegram.session_ttl",
		reason: "parsed once at start",
		value:  func(c *Config) string { return c.Telegram.SessionTTL },
	},
	{
		path:   "telegram.dispatcher_project_id",
		reason: "pinned onto the dispatcher wiring at start",
		value:  func(c *Config) string { return c.Telegram.DispatcherProjectID },
	},
	{
		path:   "telegram.dispatcher_max_iterations",
		reason: "passed to the dispatcher loop construction at start",
		value:  func(c *Config) string { return itoa(c.Telegram.DispatcherMaxIterations) },
	},
	{
		path:   "telegram.forum_chat_id",
		reason: "forum routing is wired at start",
		value:  func(c *Config) string { return strconv.FormatInt(c.Telegram.ForumChatID, 10) },
	},
	{
		path:   "telegram.forum_topic_icon_color",
		reason: "read when forum topics are created from the start-time config",
		value:  func(c *Config) string { return itoa(c.Telegram.ForumTopicIconColor) },
	},
	{
		path:   "telegram.web_ui_base_url",
		reason: "rendered into onboarding links from the start-time config",
		value:  func(c *Config) string { return c.Telegram.WebUIBaseURL },
	},
	{
		path: "instance_role",
		reason: "the companion whoami reads it from the start-time config, which a " +
			"reload never swaps (GitHub #1045)",
		value: func(c *Config) string { return c.InstanceRole },
	},
	{
		path:   "missions.enabled",
		reason: "the missions loop is built once at start (GitHub #1230)",
		value:  func(c *Config) string { return strconv.FormatBool(c.Missions.Enabled) },
	},
}

// secretSetOrUnset reports whether a credential-shaped value is present without
// echoing it: a restart warning names values, and a token in journald or in
// `vornikctl config reload-status` output would outlive the warning's purpose.
func secretSetOrUnset(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unset"
	}
	return "set"
}

// OneLineYAML renders a value as deterministic single-line YAML for embedding in
// a restart-warning line. yaml.v3 sorts map keys, so the rendering is stable
// across snapshots and a diff means a real change.
func OneLineYAML(v any) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("<unmarshalable: %v>", err)
	}
	s := strings.TrimSpace(string(b))
	s = strings.ReplaceAll(s, "\n", " ")
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return s
}

// provenanceForgesSummary names each forge's shape for the restart warning:
// never a token value, only whether one is set (a rotated token is not
// detected here; it too needs a restart).
func provenanceForgesSummary(c *Config) string {
	var parts []string
	for _, f := range c.Memory.Provenance.Forges {
		cred := "anonymous"
		if f.Token != "" || f.TokenFile != "" {
			cred = "token"
		}
		parts = append(parts, fmt.Sprintf("%s(%s %s %s %s depth=%d projects=%s)", f.Name, f.Kind,
			f.ScopePrefix, f.BaseURL, cred, f.MaxRepoDepth, strings.Join(f.AllowedProjects, ",")))
	}
	return strings.Join(parts, "; ")
}

func itoa(i int) string { return strconv.Itoa(i) }

// withoutUserInfo returns raw with any user:password@ removed, so a
// credential embedded in a URL never reaches the restart-only warning.
// A value that does not parse is reduced to "set" or "".
func withoutUserInfo(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "set"
	}
	u.User = nil
	return u.String()
}

// RestartOnlySnapshotOf reads the restart-only fields out of cfg. Nil cfg yields nil so
// the probe can be called from a partially-built daemon without crashing the reload.
func RestartOnlySnapshotOf(cfg *Config) map[string]string {
	if cfg == nil {
		return nil
	}
	out := make(map[string]string, len(restartOnlyPaths))
	for _, f := range restartOnlyPaths {
		out[f.path] = f.value(cfg)
	}
	addChatRouterLeaves(out, cfg)
	return out
}

const (
	chatRouterPrefix = "chat.router."
	chatRouterReason = "the chat router is built once at start"
)

// addChatRouterLeaves adds every setting of chat.router (GitHub #1272), read
// from its structure so a new one is included. Named endpoints have an entry
// of their own. A setting with a secret's name is only "set" or "unset", and an
// address is shown without its user and password.
func addChatRouterLeaves(out map[string]string, cfg *Config) {
	WalkKeys(reflect.ValueOf(cfg.Chat.Router), false, func(key string, _ reflect.StructField, v reflect.Value) {
		if key == "endpoints" {
			return
		}
		value := OneLineYAML(v.Interface())
		if v.Kind() == reflect.String {
			value = v.String()
		}
		switch {
		case secrethygiene.IsSecretBearingName(key[strings.LastIndex(key, ".")+1:]):
			value = secretSetOrUnset(value)
		case v.Kind() == reflect.String && strings.Contains(value, "://"):
			value = withoutUserInfo(value)
		}
		out[chatRouterPrefix+key] = value
	})
}

// RestartOnlyChange is one field whose on-disk value no longer matches what the running
// process is using.
type RestartOnlyChange struct {
	Path string
	Was  string
	Now  string
}

// DiffRestartOnly reports the restart-only fields that differ between the values the
// process started with and the values now on disk. A key present on only one side counts
// as a change: unset-to-set is just as unapplied as one number to another.
func DiffRestartOnly(was, now map[string]string) []RestartOnlyChange {
	seen := make(map[string]struct{}, len(was)+len(now))
	for k := range was {
		seen[k] = struct{}{}
	}
	for k := range now {
		seen[k] = struct{}{}
	}
	var out []RestartOnlyChange
	for k := range seen {
		if was[k] != now[k] {
			out = append(out, RestartOnlyChange{Path: k, Was: was[k], Now: now[k]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// PendingRestartOnlyPaths names the restart-only fields whose current value
// differs from the start-up baseline, sorted, computed now (operations-API
// design §6.12 R2, GitHub #794). Names only: never a value. Nil without a
// probe or a baseline.
func (r *ConfigReloader) PendingRestartOnlyPaths() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	probe, baseline, have := r.restartOnlyProbe, r.restartOnlyBaseline, r.restartOnlyBaselineSet
	r.mu.Unlock()
	if probe == nil || !have {
		return nil
	}
	current := probe()
	if current == nil {
		return nil
	}
	changed := DiffRestartOnly(baseline, current)
	out := make([]string, 0, len(changed))
	for _, c := range changed {
		out = append(out, c.Path)
	}
	return out
}

// RestartOnlyWarning renders the operator-facing message. Empty for no changes so the
// caller can skip recording anything.
//
// It names the field, both values, and the reason — because the failure it prevents is an
// operator concluding their edit is live. "Requires a restart" alone would leave them
// wondering which value is actually running.
func RestartOnlyWarning(changed []RestartOnlyChange) string {
	if len(changed) == 0 {
		return ""
	}
	reasons := make(map[string]string, len(restartOnlyPaths))
	for _, f := range restartOnlyPaths {
		reasons[f.path] = f.reason
	}

	var b strings.Builder
	b.WriteString("reload applied, but ")
	if len(changed) == 1 {
		b.WriteString("1 setting cannot take effect without a daemon RESTART")
	} else {
		fmt.Fprintf(&b, "%d settings cannot take effect without a daemon RESTART", len(changed))
	}
	b.WriteString(" — the value below is on disk, the one in parentheses is what is still running:")
	for _, c := range changed {
		fmt.Fprintf(&b, "\n  %s = %s (running: %s)", c.Path, c.Now, c.Was)
		r := reasons[c.Path]
		if r == "" && strings.HasPrefix(c.Path, chatRouterPrefix) {
			r = chatRouterReason
		}
		if r != "" {
			fmt.Fprintf(&b, " — %s", r)
		}
	}
	return b.String()
}

// SetRestartOnlyProbe wires a function returning the restart-only field values as they
// are on disk right now. Typically RestartOnlySnapshotOf over the live config.
//
// The baseline — the values the running workers were started with — is captured HERE,
// immediately, because this is called during container init while the config still is the
// one the workers are about to start with.
//
// Capturing it lazily on the first drift check instead would be silently wrong: the first
// check runs on the first RELOAD, by which time the file already holds the operator's
// edit, so the baseline would equal the new value and the very first change — the exact
// case this exists for — would produce no warning.
func (r *ConfigReloader) SetRestartOnlyProbe(f func() map[string]string) {
	if r == nil {
		return
	}
	var baseline map[string]string
	if f != nil {
		baseline = f()
	}
	r.mu.Lock()
	r.restartOnlyProbe = f
	if baseline != nil {
		r.restartOnlyBaseline = baseline
		r.restartOnlyBaselineSet = true
	}
	r.mu.Unlock()
}

// checkRestartOnlyDrift compares the on-disk restart-only values against the baseline and
// records a reload warning naming anything that cannot have taken effect.
//
// Reported through RecordReloadWarning, which already exists for exactly this class of
// outcome ("the reload succeeded but did not activate everything the operator dropped on
// disk") and is surfaced by `vornikctl config reload-status`. The success/failure contract
// is unchanged: the reload DID succeed, it just did not do everything the operator thinks.
//
// The baseline is NOT advanced when drift is found. The old value keeps running until a
// restart, so the warning has to persist across subsequent reloads rather than vanishing
// on the second one.
func (r *ConfigReloader) checkRestartOnlyDrift() {
	if r == nil {
		return
	}
	r.mu.Lock()
	probe := r.restartOnlyProbe
	baseline := r.restartOnlyBaseline
	haveBaseline := r.restartOnlyBaselineSet
	r.mu.Unlock()

	if probe == nil {
		return
	}
	current := probe()
	if current == nil {
		return
	}

	if !haveBaseline {
		r.mu.Lock()
		r.restartOnlyBaseline = current
		r.restartOnlyBaselineSet = true
		r.mu.Unlock()
		return
	}

	changed := DiffRestartOnly(baseline, current)
	if len(changed) == 0 {
		return
	}
	msg := RestartOnlyWarning(changed)
	r.RecordReloadWarning(msg)
	r.logger.Warn().
		Int("settings", len(changed)).
		Msg("config reload: some settings need a daemon restart to take effect")
}
