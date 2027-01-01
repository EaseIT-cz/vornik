<!-- Generated from source — do not edit by hand. -->

# Environment variable reference

vornik reads the environment variables below. An override wins over the key it names in `config.yaml`; `vornikctl config show --provenance` shows which one supplied each value on the running daemon. This list is checked against the daemon's source on every build. It covers names the code spells out in full; a name built at run time is refused by that check, and the agent image's own scripts are outside it.

## Overrides of configuration keys

| Variable | Overrides |
|---|---|
| `VORNIK_ARTIFACTS_PATH` | `storage.artifacts_path` |
| `VORNIK_DATABASE_HOST` | `database.host` |
| `VORNIK_DATABASE_NAME` | `database.name` |
| `VORNIK_DATABASE_PASSWORD` | `database.password` |
| `VORNIK_DATABASE_PORT` | `database.port` |
| `VORNIK_DATABASE_SSLMODE` | `database.sslmode` |
| `VORNIK_DATABASE_USER` | `database.user` |
| `VORNIK_DATA_DIR` | `storage.artifacts_path` |
| `VORNIK_GATEWAY_ADDRESS` | `gateway.address` |
| `VORNIK_GATEWAY_AGENT_WRITES` | `gateway.agent_writes` |
| `VORNIK_GATEWAY_ENABLED` | `gateway.enabled` |
| `VORNIK_GATEWAY_TOKEN` | `gateway.token` |
| `VORNIK_LOG_LEVEL` | `logging.level` |
| `VORNIK_METRICS_ADDR` | `metrics.addr` |
| `VORNIK_METRICS_ENABLED` | `metrics.enabled` |
| `VORNIK_RUNTIME_RUN_AS_USER` | `runtime.run_as_user` |
| `VORNIK_RUNTIME_USERNS_MODE` | `runtime.userns_mode` |
| `VORNIK_SERVER_ADDRESS` | `server.address` |
| `VORNIK_SERVER_UNIX_SOCKET` | `server.unix_socket` |
| `VORNIK_STORAGE_BACKEND` | `storage.backend` |
| `VORNIK_STORAGE_S3_ACCESS_KEY_ID` | `storage.s3.access_key_id` |
| `VORNIK_STORAGE_S3_BUCKET` | `storage.s3.bucket` |
| `VORNIK_STORAGE_S3_ENDPOINT` | `storage.s3.endpoint` |
| `VORNIK_STORAGE_S3_FORCE_SSL` | `storage.s3.force_ssl` |
| `VORNIK_STORAGE_S3_PREFIX` | `storage.s3.prefix` |
| `VORNIK_STORAGE_S3_REGION` | `storage.s3.region` |
| `VORNIK_STORAGE_S3_SECRET_ACCESS_KEY` | `storage.s3.secret_access_key` |
| `VORNIK_STORAGE_S3_USE_PATH_STYLE` | `storage.s3.use_path_style` |
| `VORNIK_TAINT_LINEAGE_MODE` | `taint_lineage.enforcement_mode` |
| `VORNIK_TRACING_ENABLED` | `tracing.enabled` |
| `VORNIK_TRACING_ENDPOINT` | `tracing.endpoint` |
| `VORNIK_WEB_SUBMIT_SECRET` | `web.submit_secret` |

## Other variables

| Variable | Description |
|---|---|
| `VORNIK_AGENT_LLM_API_KEY` | API key for the agents' model endpoint, by convention: the shipped Helm and compose templates pass it to the daemon, and their config refers to it as ${VORNIK_AGENT_LLM_API_KEY}. |
| `VORNIK_ALLOW_NETWORK_HOST` | Set to 1, true, yes or on to allow a role's network: host setting. Host networking shares the host's network with the agent and defeats the sandbox, so it is refused unless this is set. |
| `VORNIK_ALLOW_UNSCANNED_MEMORY` | Set to 1, true, yes or on to let the memory checkpoint's secret scan run in detect mode. Without it a detect setting for memory is raised to redact, so no plaintext secret is stored in memory. |
| `VORNIK_API_KEY` | Operator API key vornikctl sends to the daemon. Also kept out of agent containers. |
| `VORNIK_API_TIMEOUT` | Timeout for each vornikctl request to the daemon, as a duration (for example 2m); 0 or none waits indefinitely. Unset means 30s. |
| `VORNIK_API_URL` | Daemon URL vornikctl talks to, for example http://localhost:8080. |
| `VORNIK_CHAT_API_KEY` | API key for the chat provider, by convention: setup writes it to secrets/chat.env, and the shipped config refers to it as ${VORNIK_CHAT_API_KEY}. |
| `VORNIK_COMPANION_TOKEN` | Companion key (sk-vornik-…) that vornikctl companion commands and companion clients send to the daemon. |
| `VORNIK_CONFIG` | Path of the daemon's config.yaml; also read by vornikctl commands that look at the config. |
| `VORNIK_CONFIGS_DIR` | Directory of project, swarm and workflow files, overriding the one found next to config.yaml. |
| `VORNIK_CONFIGS_SOURCE_DIR` | A source checkout of the configs directory. When set, config changes the daemon applies are copied into it as well, for the operator to commit. |
| `VORNIK_DB_ADMIN_PASSWORD` | Password of the database administrator account vornik db-bootstrap uses to create the daemon's role and database. |
| `VORNIK_DRAIN_GRACE_SECONDS` | Seconds the daemon waits for in-flight work when it stops. Unset means 5; capped at 30. |
| `VORNIK_EMBEDDING_API_KEY` | API key for the embedding endpoint, by convention: the shipped example config and deployment templates refer to it as ${VORNIK_EMBEDDING_API_KEY}. |
| `VORNIK_EULA_ACCEPTED_HASH` | Accepts the licence non-interactively when set to the full SHA-256 of the current licence text; a version number is not accepted. |
| `VORNIK_GITHUB_APP_WEBHOOK_SECRET` | Name of the stored credential holding the GitHub App's webhook secret. |
| `VORNIK_INTER_PROJECT_ENABLED` | Set to true to allow call_project workflow steps, which run a step in another project. Unset: every such step fails with CROSS_PROJECT_DISABLED. |
| `VORNIK_KEY_SECRET` | The key secret vornikctl claim-key reads, so it never appears on the command line or in shell history. |
| `VORNIK_LIVE_RING_SIZE` | Live events kept per running task for clients that reconnect, such as the Now Running view. Unset means 200. |
| `VORNIK_MAX_TOOL_ITERATIONS` | In a role's runtime.envVars: the most tool calls the agent makes in one step. |
| `VORNIK_MEMORY_EMBEDDING_API_KEY` | API key for the memory embedding endpoint, by convention: setup writes it to secrets/memory.env and the config refers to it as ${VORNIK_MEMORY_EMBEDDING_API_KEY}. |
| `VORNIK_MEMORY_FIREWALL_MODE` | Memory firewall mode of every project that sets no firewall.mode of its own: enforce, advisory (the default) or off. No configuration key sets it for the whole daemon. Any other value means advisory. |
| `VORNIK_PRICING_PATH` | Path of the model price list (pricing.yaml), overriding the one found next to the configs directory. |
| `VORNIK_PROJECT_WORKSPACE_PATH` | Root of the project workspaces vornikctl workspace commands use, when the config does not say. |
| `VORNIK_REMINDERS_FIRING_GRACE` | How long, as a duration, a reminder may stay in its firing state before it is reclaimed after a crash, and how long after its task ends it waits for the result before it is released. Unset or invalid means 15m. |
| `VORNIK_REMINDERS_MAX_TASK_PER_OPERATOR` | Most task reminders one operator may have active. Unset or invalid means 20. |
| `VORNIK_REMINDERS_TASK_TYPE` | Task type a task reminder creates, when the reminder sets none. Unset means research. |
| `VORNIK_RESTART_ON_EXIT` | Set to 1 by the shipped systemd unit, which restarts the daemon after it exits, so the setup can restart the daemon to apply changes. |
| `VORNIK_RETRY_SUPPRESS_PRESSURE_RATIO` | Share of the model's input window, between 0 and 1. When a refused answer came from a prompt that filled this share or more, the same model is not asked again. Unset means 0.85. A step that failed by itself, such as a timeout, is retried whatever its prompt size. |
| `VORNIK_SCHEMAS_DIR` | Directory of output schemas, overriding the schemas folder in the configs directory. |
| `VORNIK_SKILL_LEDGER_PATH` | Where vornikctl records installed skills, overriding the default in the user's config directory. |
| `VORNIK_SKILL_REGISTRY_REPO` | Repository vornikctl skill discovery searches. Unset means the public skill registry. |
| `VORNIK_SKILL_REGISTRY_URL` | Skill index URL vornikctl uses, overriding the default. |
| `VORNIK_SKILL_TELEMETRY` | Set to 1, true, yes or on to report skill installs to the skill registry, with an instance ID that changes monthly. Off by default. |
| `VORNIK_STEP_PROMPT_TOKEN_BUDGET` | In a role's runtime.envVars: the token budget for one step's prompt; the cost-tuning canary may adjust it. |
| `VORNIK_TELEGRAM_BOT_TOKEN` | Telegram bot token, by convention: the shipped deployment templates pass it to the daemon, and their config refers to it as ${VORNIK_TELEGRAM_BOT_TOKEN}. |
| `VORNIK_TELEMETRY` | Overrides telemetry.enabled for vornikctl's telemetry status and for projects it creates: true or false. |
| `VORNIK_TEMPLATES_DIR` | Directory of project templates, overriding the project-templates folder in the configs directory. |
| `VORNIK_TOOL_TRIM_START_BYTES` | In a role's runtime.envVars: the size of an agent's conversation, in bytes, below which no earlier tool result is dropped. Unset means 160000, or less for a model with a small context window. 0 drops at any size, as before 2027.1.0. A step with a token budget drops earlier anyway. |
| `VORNIK_URL` | Daemon URL companion clients and vornikctl companion commands use. |
