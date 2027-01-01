package config

// The environment variables the daemon reads that are not overrides of a
// config key (docs-publishing-design.md, Amendment 2026-12-14, #1118, "The
// change" §6). A name the code reads lives in exactly one place: envOverrides
// (decided by its config key's tag), publicEnv (published with its
// description on the environment reference) or internalEnv (kept off it,
// with a reason). docs-gen coverage refuses a name in none or in two.

// EnvDoc is a variable with its description (publicEnv) or the reason it is
// not published (internalEnv).
type EnvDoc struct {
	Name string
	Text string
}

var publicEnv = []EnvDoc{
	{Name: "VORNIK_AGENT_LLM_API_KEY", Text: "API key for the agents' model endpoint, by convention: the shipped Helm and compose templates pass it to the daemon, and their config refers to it as ${VORNIK_AGENT_LLM_API_KEY}."},
	{Name: "VORNIK_ALLOW_NETWORK_HOST", Text: "Set to 1, true, yes or on to allow a role's network: host setting. Host networking shares the host's network with the agent and defeats the sandbox, so it is refused unless this is set."},
	{Name: "VORNIK_ALLOW_UNSCANNED_MEMORY", Text: "Set to 1, true, yes or on to let the memory checkpoint's secret scan run in detect mode. Without it a detect setting for memory is raised to redact, so no plaintext secret is stored in memory."},
	{Name: "VORNIK_API_KEY", Text: "Operator API key vornikctl sends to the daemon. Also kept out of agent containers."},
	{Name: "VORNIK_API_TIMEOUT", Text: "Timeout for each vornikctl request to the daemon, as a duration (for example 2m); 0 or none waits indefinitely. Unset means 30s."},
	{Name: "VORNIK_API_URL", Text: "Daemon URL vornikctl talks to, for example http://localhost:8080."},
	{Name: "VORNIK_CHAT_API_KEY", Text: "API key for the chat provider, by convention: setup writes it to secrets/chat.env, and the shipped config refers to it as ${VORNIK_CHAT_API_KEY}."},
	{Name: "VORNIK_COMPANION_TOKEN", Text: "Companion key (sk-vornik-…) that vornikctl companion commands and companion clients send to the daemon."},
	{Name: "VORNIK_CONFIG", Text: "Path of the daemon's config.yaml; also read by vornikctl commands that look at the config."},
	{Name: "VORNIK_CONFIGS_DIR", Text: "Directory of project, swarm and workflow files, overriding the one found next to config.yaml."},
	{Name: "VORNIK_CONFIGS_SOURCE_DIR", Text: "A source checkout of the configs directory. When set, config changes the daemon applies are copied into it as well, for the operator to commit."},
	{Name: "VORNIK_DB_ADMIN_PASSWORD", Text: "Password of the database administrator account vornik db-bootstrap uses to create the daemon's role and database."},
	{Name: "VORNIK_DRAIN_GRACE_SECONDS", Text: "Seconds the daemon waits for in-flight work when it stops. Unset means 5; capped at 30."},
	{Name: "VORNIK_EMBEDDING_API_KEY", Text: "API key for the embedding endpoint, by convention: the shipped example config and deployment templates refer to it as ${VORNIK_EMBEDDING_API_KEY}."},
	{Name: "VORNIK_EULA_ACCEPTED_HASH", Text: "Accepts the licence non-interactively when set to the full SHA-256 of the current licence text; a version number is not accepted."},
	{Name: "VORNIK_GITHUB_APP_WEBHOOK_SECRET", Text: "Name of the stored credential holding the GitHub App's webhook secret."},
	{Name: "VORNIK_INTER_PROJECT_ENABLED", Text: "Set to true to allow call_project workflow steps, which run a step in another project. Unset: every such step fails with CROSS_PROJECT_DISABLED."},
	{Name: "VORNIK_KEY_SECRET", Text: "The key secret vornikctl claim-key reads, so it never appears on the command line or in shell history."},
	{Name: "VORNIK_LIVE_RING_SIZE", Text: "Live events kept per running task for clients that reconnect, such as the Now Running view. Unset means 200."},
	{Name: "VORNIK_MAX_TOOL_ITERATIONS", Text: "In a role's runtime.envVars: the most tool calls the agent makes in one step."},
	{Name: "VORNIK_MEMORY_EMBEDDING_API_KEY", Text: "API key for the memory embedding endpoint, by convention: setup writes it to secrets/memory.env and the config refers to it as ${VORNIK_MEMORY_EMBEDDING_API_KEY}."},
	{Name: "VORNIK_MEMORY_FIREWALL_MODE", Text: "Memory firewall mode of every project that sets no firewall.mode of its own: enforce, advisory (the default) or off. No configuration key sets it for the whole daemon. Any other value means advisory."},
	{Name: "VORNIK_PRICING_PATH", Text: "Path of the model price list (pricing.yaml), overriding the one found next to the configs directory."},
	{Name: "VORNIK_PROJECT_WORKSPACE_PATH", Text: "Root of the project workspaces vornikctl workspace commands use, when the config does not say."},
	{Name: "VORNIK_REMINDERS_FIRING_GRACE", Text: "How long, as a duration, a reminder may stay in its firing state before it is reclaimed after a crash, and how long after its task ends it waits for the result before it is released. Unset or invalid means 15m."},
	{Name: "VORNIK_REMINDERS_MAX_TASK_PER_OPERATOR", Text: "Most task reminders one operator may have active. Unset or invalid means 20."},
	{Name: "VORNIK_REMINDERS_TASK_TYPE", Text: "Task type a task reminder creates, when the reminder sets none. Unset means research."},
	{Name: "VORNIK_RESTART_ON_EXIT", Text: "Set to 1 by the shipped systemd unit, which restarts the daemon after it exits, so the setup can restart the daemon to apply changes."},
	{Name: "VORNIK_RETRY_SUPPRESS_PRESSURE_RATIO", Text: "Share of the model's input window, between 0 and 1. When a refused answer came from a prompt that filled this share or more, the same model is not asked again. Unset means 0.85. A step that failed by itself, such as a timeout, is retried whatever its prompt size."},
	{Name: "VORNIK_SCHEMAS_DIR", Text: "Directory of output schemas, overriding the schemas folder in the configs directory."},
	{Name: "VORNIK_SKILL_LEDGER_PATH", Text: "Where vornikctl records installed skills, overriding the default in the user's config directory."},
	{Name: "VORNIK_SKILL_REGISTRY_REPO", Text: "Repository vornikctl skill discovery searches. Unset means the public skill registry."},
	{Name: "VORNIK_SKILL_REGISTRY_URL", Text: "Skill index URL vornikctl uses, overriding the default."},
	{Name: "VORNIK_SKILL_TELEMETRY", Text: "Set to 1, true, yes or on to report skill installs to the skill registry, with an instance ID that changes monthly. Off by default."},
	{Name: "VORNIK_STEP_PROMPT_TOKEN_BUDGET", Text: "In a role's runtime.envVars: the token budget for one step's prompt; the cost-tuning canary may adjust it."},
	{Name: "VORNIK_TELEGRAM_BOT_TOKEN", Text: "Telegram bot token, by convention: the shipped deployment templates pass it to the daemon, and their config refers to it as ${VORNIK_TELEGRAM_BOT_TOKEN}."},
	{Name: "VORNIK_TELEMETRY", Text: "Overrides telemetry.enabled for vornikctl's telemetry status and for projects it creates: true or false."},
	{Name: "VORNIK_TEMPLATES_DIR", Text: "Directory of project templates, overriding the project-templates folder in the configs directory."},
	{Name: "VORNIK_TOOL_TRIM_START_BYTES", Text: "In a role's runtime.envVars: the size of an agent's conversation, in bytes, below which no earlier tool result is dropped. Unset means 160000, or less for a model with a small context window. 0 drops at any size, as before 2027.1.0. A step with a token budget drops earlier anyway."},
	{Name: "VORNIK_URL", Text: "Daemon URL companion clients and vornikctl companion commands use."},
}

var internalEnv = []EnvDoc{
	{Name: "VORNIK_BACKUP", Text: "Not an environment variable: the name of the marker file inside a vornikctl backup archive."},
	{Name: "VORNIK_BEDROCK_TIMING", Text: "Debug switch: logs the timing of each Bedrock call."},
	{Name: "VORNIK_BENCH_AGENT_IMAGE", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_DENY_DATABASES", Text: "Agent benchmark tooling only: databases the benchmark refuses to write to."},
	{Name: "VORNIK_BENCH_DSN", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_LLM_KEY", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_LLM_URL", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_MODEL", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_MODEL_API_KEY", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_MODEL_CONTEXT", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_MODEL_ENDPOINT", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BENCH_TASK_TIMEOUT", Text: "Agent benchmark tooling only."},
	{Name: "VORNIK_BROKER_AUDIT_JOURNAL_PATH", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_BASE_URL", Text: "Address of the trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_DAEMON_API_KEY", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_DAEMON_URL", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_DAILY_LOSS_PCT", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_DEFAULT_STOP_LOSS_PCT", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_DRAWDOWN_PCT", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_EXEC_RECONCILE", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_EXEC_RECONCILE_SHADOW", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_FRACTIONAL_SHARES_ENABLED", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_HYDRATE_PROJECTS", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_IDEMPOTENCY_WINDOW_SECONDS", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_INTERNAL_KEY", Text: "Shared key between the daemon and the trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_KILL_SWITCH", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_LISTEN", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_LIVE_ENABLED", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_DAILY_TURNOVER_USD", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_NOTIONAL_CASH_PCT", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_OPENS_PER_SYMBOL_PER_DAY", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_ORDERS_PER_HOUR", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_ORDERS_PER_MINUTE", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_POSITION_USD", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MAX_STOP_LOSS_PCT", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MIN_STOP_LOSS_PCT", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_MODE", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_REFUSE_DELAYED_QUOTES", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_REQUIRE_STOP_LOSS", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_SIDECAR_URL", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_STOP_OUT_COOLDOWN_HOURS", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_TOKEN", Text: "A variable name vornikctl companion writes into a client's setup for the client to read; the daemon does not read it."},
	{Name: "VORNIK_BROKER_TRADING_HMAC_SECRET", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_TRADING_HMAC_SECRET_FILE", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_TRAILING_STOP", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BROKER_WATCHLIST", Text: "Setting of the separate trading broker, withheld with the trading feature."},
	{Name: "VORNIK_BUDGET_DAILY_REMAINING_USD", Text: "Set by the daemon inside agent containers: the project's remaining daily budget."},
	{Name: "VORNIK_BUDGET_MONTHLY_REMAINING_USD", Text: "Set by the daemon inside agent containers: the project's remaining monthly budget."},
	{Name: "VORNIK_COMPANION_EXTENSION", Text: "Set by the Claude Desktop extension when it runs vornikctl, so errors point at the extension's settings."},
	{Name: "VORNIK_EXECUTION_ID", Text: "Set by the daemon inside agent containers: the current execution."},
	{Name: "VORNIK_INTEGRATION", Text: "Test suite switch: runs the integration tests."},
	{Name: "VORNIK_INTEGRATION_OPTIONAL", Text: "Test suite switch: lets the integration tests skip when no database is available."},
	{Name: "VORNIK_LLM_API_KEY", Text: "Set by the daemon inside agent containers: the key for the agents' model endpoint."},
	{Name: "VORNIK_LLM_CONTEXT_SIZE", Text: "Set by the daemon inside agent containers: the model's context window."},
	{Name: "VORNIK_LLM_COST_CACHE_READ_PER_M", Text: "Set by the daemon inside agent containers: the model's price for input served from the prompt cache."},
	{Name: "VORNIK_LLM_COST_CACHE_WRITE_PER_M", Text: "Set by the daemon inside agent containers: the model's price for input written to the prompt cache."},
	{Name: "VORNIK_LLM_COST_INPUT_PER_M", Text: "Set by the daemon inside agent containers: the model's input price."},
	{Name: "VORNIK_LLM_COST_OUTPUT_PER_M", Text: "Set by the daemon inside agent containers: the model's output price."},
	{Name: "VORNIK_LLM_ENDPOINT", Text: "Set by the daemon inside agent containers: the agents' model endpoint."},
	{Name: "VORNIK_LLM_LOG_CONTENT", Text: "Debug switch: logs the content of chat model calls. Never on in production."},
	{Name: "VORNIK_LLM_MAX_TOKENS", Text: "Set by the daemon inside agent containers: the output-token cap."},
	{Name: "VORNIK_LLM_MAX_TOKENS_SOURCE", Text: "Set by the daemon inside agent containers: which setting chose the output-token cap, so an output-cap failure can name it (#1074)."},
	{Name: "VORNIK_LLM_MODEL", Text: "A legacy per-role model override in runtime.envVars; use the role's model field."},
	{Name: "VORNIK_LLM_REASONING", Text: "Set by the daemon inside agent containers: the reasoning level."},
	{Name: "VORNIK_LLM_REASONING_BUDGET_TOKENS", Text: "Set by the daemon inside agent containers: the cap on thinking, in tokens (#1259)."},
	{Name: "VORNIK_LLM_ROLE_FALLBACK", Text: "Set by the daemon inside agent containers: 1 when the step runs on the role's fallback model (#1074)."},
	{Name: "VORNIK_LLM_TIMEOUT", Text: "Set by the daemon inside agent containers: the model-call timeout."},
	{Name: "VORNIK_MEMORY_TOKEN", Text: "A variable name vornikctl companion writes into a client's setup for the client to read; the daemon does not read it."},
	{Name: "VORNIK_MEM_AUTHORITY", Text: "Set by the daemon inside agent containers: the memory search settings."},
	{Name: "VORNIK_MEM_LIMIT", Text: "Set by the daemon inside agent containers: the memory search settings."},
	{Name: "VORNIK_MEM_SCOPE", Text: "Set by the daemon inside agent containers: the memory search settings."},
	{Name: "VORNIK_MEM_STRICT", Text: "Set by the daemon inside agent containers: the memory search settings."},
	{Name: "VORNIK_MEM_URL", Text: "Set by the daemon inside agent containers: the memory endpoint."},
	{Name: "VORNIK_NEWS_BASE_URL", Text: "Address of a news source for the trading engine, withheld with the trading feature."},
	{Name: "VORNIK_OBTAINED_RECORD", Text: "Image build tooling only: where the provenance record of downloaded files is written."},
	{Name: "VORNIK_PROBE_API_KEY", Text: "Profiling tooling only."},
	{Name: "VORNIK_PROFILE_DSN", Text: "Profiling tooling only."},
	{Name: "VORNIK_PROJECT_ID", Text: "Set by the daemon inside agent containers: the current project."},
	{Name: "VORNIK_SHELL_TIMEOUT", Text: "Set by the daemon inside agent containers: the shell-command timeout."},
	{Name: "VORNIK_STEP_MODE", Text: "Set by the daemon inside agent containers: the step's mode."},
	{Name: "VORNIK_TASK_BASE_COMMIT", Text: "Set by the daemon inside agent containers: the task's base commit."},
	{Name: "VORNIK_TASK_CREATION_SOURCE", Text: "Set by the daemon inside agent containers: how the task was created."},
	{Name: "VORNIK_TASK_ID", Text: "Set by the daemon inside agent containers: the current task."},
	{Name: "VORNIK_TOOL_RESULT_MAX_BYTES", Text: "Set by the daemon inside agent containers: the largest tool result passed to the model."},
	{Name: "VORNIK_USER_CONTEXT_PATH", Text: "Set by the daemon inside agent containers: where the user's context file is."},
	{Name: "VORNIK_WARM_MODE", Text: "Set by daemons before 2027.1.0 inside agent containers that ran several tasks."},
}

// PublicEnv returns the public variables that are not config overrides.
func PublicEnv() []EnvDoc { return append([]EnvDoc(nil), publicEnv...) }

// InternalEnv returns the variables kept off the public reference.
func InternalEnv() []EnvDoc { return append([]EnvDoc(nil), internalEnv...) }

// EnvOverrideNames maps each override variable to the first config key it
// overrides.
func EnvOverrideNames() map[string]string {
	m := make(map[string]string, len(envOverrides))
	for _, o := range envOverrides {
		if _, ok := m[o.Env]; !ok && len(o.Keys) > 0 {
			m[o.Env] = o.Keys[0]
		}
	}
	return m
}
