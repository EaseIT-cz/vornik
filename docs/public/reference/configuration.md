<!-- Generated from source — do not edit by hand. -->

# Configuration reference

vornik reads its configuration from `config.yaml`. The keys below are the customer-facing settings, by dotted YAML path; `[]` marks a field of each entry of a list or map. Default is the value the daemon uses when the file does not set the key; "—" means none (an empty string, a zero or an empty list), and "per entry" marks a field each entry sets for itself. Where an environment variable overrides a key it is listed; an override wins over the file, and `vornikctl config show --provenance` shows which one supplied each value on the running daemon.

## steering_notifications_enabled

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `steering_notifications_enabled` | bool | `true` | Push a chat/DM prompt when a task needs operator steering (input/approval). Default true. | — |

## steering_operator_alert

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `steering_operator_alert` | struct | — | Fallback chat recipient alerted when an ownerless autonomy task needs steering (channel/session[/address]). | — |
| `steering_operator_alert.channel` | string | — | Channel the alert is sent on: "telegram", "slack" or "email". | — |
| `steering_operator_alert.session` | string | — | The channel's own conversation ID the alert is sent to, for example a chat ID. | — |
| `steering_operator_alert.address` | string | — | Email recipient for the alert. Required only when channel is "email". | — |

## cluster

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `cluster` | struct | — | Cluster-diagnostics: expected endpoints + monitor interval. | — |
| `cluster.expected_endpoints` | list | — | Endpoints the cluster should expose, validated by the cluster monitor and cluster check. | — |
| `cluster.expected_endpoints[].name` | string | per entry | A name for this endpoint, used in the cluster monitor's and the cluster check's reports. | — |
| `cluster.expected_endpoints[].url` | string | per entry | The endpoint's URL, which the cluster monitor and the cluster check probe. | — |
| `cluster.expected_endpoints[].kind` | string | per entry | https \| readyz \| mtls-relay \| db | — |
| `cluster.monitor_interval_seconds` | int | — | Cluster endpoint monitor probe interval in seconds. 0 means 30. | — |

## control_plane

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `control_plane` | struct | — | Control-plane worker knobs (self-healing incident detection). | — |
| `control_plane.self_heal_enabled` | bool | `false` | Auto-run the diagnoser on a sustained per-project failed-rate breach and file a review-only diagnosis proposal. Opt-in; default false. | — |
| `control_plane.system_project_id` | string | — | Project id the self-healer must never diagnose (loop-safety). Usually empty. | — |
| `control_plane.max_incidents_per_hour` | int | — | Global cap on self-heal incidents opened per rolling hour. 0 means 3. | — |
| `control_plane.cost_tuning_enabled` | bool | `false` | Enable the propose-only cost/quality prompt-token-budget detector (files review-only DRAFT proposals). Opt-in; default false. | — |
| `control_plane.cost_tuning_canary` | struct | — | Cost/quality canary + regression auto-rollback guard: after an applied cost-tuning proposal, watch quality and auto-roll-back a regression. Opt-in; default off. | — |
| `control_plane.cost_tuning_canary.enabled` | bool | `false` | Enable the cost/quality canary + regression auto-rollback guard. Opt-in; default false. Live-reloadable and re-checked at trip time. | — |
| `control_plane.cost_tuning_canary.swarms` | list | — | Per-swarm allow-list for the canary guard; empty means every swarm the canary covers by default. Consulted at discover and trip time. | — |
| `control_plane.cost_tuning_canary.scan_interval` | string | — | Canary guard scan/tick interval (Go duration). Empty means 15m. | — |
| `control_plane.cost_tuning_canary.window` | string | — | Canary baseline look-back and post-apply watch window W (Go duration). Empty means 168h. | — |
| `control_plane.cost_tuning_canary.min_samples` | int | — | Per-window A1 (step-tier) min-sample floor. 0 means 20. | — |
| `control_plane.cost_tuning_canary.a2_min_samples` | int | — | Per-series A2 (task-tier) min-sample floor. 0 means 10. | — |
| `control_plane.cost_tuning_canary.a2_subwindows` | int | — | Number of equal sub-windows the A2 backstop must find regression sustained across. 0 means 4. | — |
| `control_plane.cost_tuning_canary.margin_a1` | float | — | A1 quality-rate drop margin that trips a regression. 0 means 0.05. Must be < margin_a2. | — |
| `control_plane.cost_tuning_canary.margin_a2` | float | — | A2 (task-tier) quality-rate drop margin (larger than margin_a1). 0 means 0.10. | — |
| `control_plane.cost_tuning_canary.margin_cost` | float | — | EffectiveCost increase margin that trips a cost regression. 0 means 0.15. | — |
| `control_plane.cost_tuning_canary.cooldown` | string | — | Per-(swarm,role,knob) detector cooldown after a regressed rollback (Go duration). Empty means 336h. | — |
| `control_plane.cost_tuning_canary.max_canary_age` | string | — | Failsafe: an open canary older than this force-closes to insufficient_data (Go duration). Empty means 336h. | — |
| `control_plane.cost_tuning_auto_apply` | struct | — | Cost/quality Phase-4 auto-apply: auto-apply a proven-safe (>=K passed canaries, M=1) cost-tuning proposal without a human. Opt-in; default off; empty swarms allow-list means NONE; requires cost_tuning_canary.enabled. | — |
| `control_plane.cost_tuning_auto_apply.enabled` | bool | `false` | Enable cost/quality Phase-4 auto-apply. Opt-in; default false. Live-reloadable, re-checked at apply time. Also requires cost_tuning_canary.enabled. | — |
| `control_plane.cost_tuning_auto_apply.swarms` | list | — | Per-swarm allow-list for auto-apply. EMPTY MEANS NONE (safety inversion) — auto-apply is opt-in per swarm. | — |
| `control_plane.cost_tuning_auto_apply.min_passed_canaries` | int | — | K: prior canary-PASSED applies a knob needs before auto-apply. 0 means 2; must be >= 1. | — |
| `control_plane.cost_tuning_auto_apply.scan_interval` | string | — | Auto-apply worker scan interval (Go duration). Empty means 15m. | — |

## registry

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `registry` | struct | — | Config-tree loading policy (what a rejected project file does at boot). | — |
| `registry.refuse_start_on_rejected_project` | bool | `false` | Refuse to START when a deployed config file cannot be loaded, instead of starting with that project dark. Default false. | — |

## instance_role

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `instance_role` | string | — | What this instance is: production, test or dev. Empty (the default) means unspecified. Reported by the companion whoami tool, which tells models to trust it over the database, project or host name and, when it is unspecified, not to infer a role from those names. Restart to apply. | — |

## named_secrets

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `named_secrets` | list | — | Per-secret allowlist of env credentials injected into agent containers, scoped by project. | — |
| `named_secrets[].name` | string | per entry | Environment variable name the agent sees for this secret. | — |
| `named_secrets[].value` | string | per entry | The secret's value. Write ${VAR} to take it from the daemon's environment instead of storing it in the file. | — |
| `named_secrets[].allowed_projects` | list | per entry | Projects whose agents receive this secret. Empty: every project. | — |

## doctor

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `doctor.thresholds.unclassified_share` | float | — | Share of classified step failures that may be unclassified before unclassified_step_failures warns (0-1). Default 0.05. | — |
| `doctor.thresholds.unclassified_share_window_days` | int | — | How many days of failures unclassified_step_failures divides over. Default 30. | — |
| `doctor.thresholds.model_failure_rate` | float | — | Failed fraction at or above which model_health and model_calls_live flag a model (0-1). Default 0.5. | — |
| `doctor.thresholds.model_min_samples` | int | — | Smallest call count model_health and model_calls_live will judge a model on. Default 5. | — |
| `doctor.thresholds.cost_attribution_fraction` | float | — | Share of recent cost rows that must carry a DB-backed key before cost_attribution is satisfied (0-1). Default 0.9. | — |
| `doctor.thresholds.cost_attribution_min_total` | int | — | Sample floor below which cost_attribution stays OK regardless of distribution. Default 10. | — |
| `doctor.thresholds.fallback_rung_min_attempts` | int | — | Attempts a fallback rung needs before a zero-success record is reported. Default 2. | — |

## telemetry

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `telemetry` | struct | — | Anonymous install and project-creation telemetry. Enabled by default; set enabled=false to opt out. | — |
| `telemetry.enabled` | bool | `true` | Sends the anonymous install and project-creation telemetry. Default true; false opts out. What is sent is described under Telemetry and privacy. | — |

## server

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `server.address` | string | `:8080` | TCP listen address for the HTTP API. | `VORNIK_SERVER_ADDRESS` |
| `server.read_timeout` | string | `30s` | Max time to read a request. | — |
| `server.write_timeout` | string | `360s` | Max time to write a response. | — |
| `server.unix_socket` | string | — | Optional Unix socket path the API is also served on, alongside the TCP address. Required for zero-egress agents. | `VORNIK_SERVER_UNIX_SOCKET` |
| `server.real_ip.enabled` | bool | `false` | Honour the trusted client-IP header from trusted_proxies. Off ⇒ always key on RemoteAddr. | — |
| `server.real_ip.trusted_proxies` | list | — | CIDRs/IPs trusted to set the real-IP header. List ONLY the cloudflared host. | — |
| `server.real_ip.header` | string | — | Trusted client-IP header. Default CF-Connecting-IP. | — |
| `server.public_base_url` | string | — | Public origin (scheme://host[:port]) for git clone/push HTTPS URLs; used only to render the clone URL on the project page. | — |
| `server.accepted_hosts` | list | — | Extra Host names the daemon answers on its unauthenticated surfaces: every route when api.auth_enabled is false, and the metrics endpoints whenever they need no credential (DNS-rebinding guard). IP literals, localhost and the public base URL's host are always accepted. | — |

## database

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `database.driver` | string | `postgres` | Database backend: "postgres" (the default) or "sqlite". | — |
| `database.host` | string | `localhost` | PostgreSQL host. | `VORNIK_DATABASE_HOST` |
| `database.port` | int | `5432` | PostgreSQL port. | `VORNIK_DATABASE_PORT` |
| `database.name` | string | `vornik` | Database name. | `VORNIK_DATABASE_NAME` |
| `database.user` | string | `vornik` | Database user. | `VORNIK_DATABASE_USER` |
| `database.password` | string | `vornik` | Password. Prefer the VORNIK_DATABASE_PASSWORD environment variable. | `VORNIK_DATABASE_PASSWORD` |
| `database.sslmode` | string | `disable` | One of disable, require, verify-ca, verify-full. | `VORNIK_DATABASE_SSLMODE` |
| `database.path` | string | — | SQLite database file. Read only when driver is "sqlite". | — |
| `database.max_open_conns` | int | — | Most PostgreSQL connections this daemon opens. 0 means the default, 25 (not unlimited). Several daemons on one server must fit together within its max_connections; vornikctl doctor (db_pool_headroom) checks it. | — |
| `database.max_idle_conns` | int | — | Idle PostgreSQL connections kept open. 0 means the default, 5 (or max_open_conns if smaller). Must not exceed max_open_conns. Both settings apply at the next start. | — |

## storage

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `storage.artifacts_path` | string | `/var/lib/vornik/artifacts` | Local directory for artifacts when using the filesystem backend. | `VORNIK_ARTIFACTS_PATH` |
| `storage.backend` | string | — | filesystem (local disk) or s3 (S3-compatible object store, including MinIO). | `VORNIK_STORAGE_BACKEND` |
| `storage.s3.endpoint` | string | — | S3 endpoint URL. Leave empty for AWS S3; set for MinIO/non-AWS. | `VORNIK_STORAGE_S3_ENDPOINT` |
| `storage.s3.region` | string | — | AWS region. Required when backend is s3. | `VORNIK_STORAGE_S3_REGION` |
| `storage.s3.bucket` | string | — | Bucket holding artifacts. Required when backend is s3; must already exist. | `VORNIK_STORAGE_S3_BUCKET` |
| `storage.s3.prefix` | string | — | Optional key prefix to namespace one bucket across deployments. | `VORNIK_STORAGE_S3_PREFIX` |
| `storage.s3.access_key_id` | string | — | Access key. Prefer VORNIK_STORAGE_S3_ACCESS_KEY_ID. | `VORNIK_STORAGE_S3_ACCESS_KEY_ID` |
| `storage.s3.secret_access_key` | string | — | Secret key. Prefer VORNIK_STORAGE_S3_SECRET_ACCESS_KEY. | `VORNIK_STORAGE_S3_SECRET_ACCESS_KEY` |
| `storage.s3.use_path_style` | bool | `false` | Force path-style addressing. Set true for MinIO. | `VORNIK_STORAGE_S3_USE_PATH_STYLE` |
| `storage.s3.force_ssl` | bool | — | Require HTTPS. Set false only for local MinIO development. | `VORNIK_STORAGE_S3_FORCE_SSL` |

## artifacts

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `artifacts.artifacts_path` | string | — | Local directory for artifacts when using the filesystem backend. | `VORNIK_ARTIFACTS_PATH` |
| `artifacts.backend` | string | — | filesystem (local disk) or s3 (S3-compatible object store, including MinIO). | `VORNIK_STORAGE_BACKEND` |
| `artifacts.s3.endpoint` | string | — | S3 endpoint URL. Leave empty for AWS S3; set for MinIO/non-AWS. | `VORNIK_STORAGE_S3_ENDPOINT` |
| `artifacts.s3.region` | string | — | AWS region. Required when backend is s3. | `VORNIK_STORAGE_S3_REGION` |
| `artifacts.s3.bucket` | string | — | Bucket holding artifacts. Required when backend is s3; must already exist. | `VORNIK_STORAGE_S3_BUCKET` |
| `artifacts.s3.prefix` | string | — | Optional key prefix to namespace one bucket across deployments. | `VORNIK_STORAGE_S3_PREFIX` |
| `artifacts.s3.access_key_id` | string | — | Access key. Prefer VORNIK_STORAGE_S3_ACCESS_KEY_ID. | `VORNIK_STORAGE_S3_ACCESS_KEY_ID` |
| `artifacts.s3.secret_access_key` | string | — | Secret key. Prefer VORNIK_STORAGE_S3_SECRET_ACCESS_KEY. | `VORNIK_STORAGE_S3_SECRET_ACCESS_KEY` |
| `artifacts.s3.use_path_style` | bool | `false` | Force path-style addressing. Set true for MinIO. | `VORNIK_STORAGE_S3_USE_PATH_STYLE` |
| `artifacts.s3.force_ssl` | bool | — | Require HTTPS. Set false only for local MinIO development. | `VORNIK_STORAGE_S3_FORCE_SSL` |

## runtime

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `runtime.userns_mode` | string | — | Podman user-namespace mode for agent containers, used as given with no fallback. Empty tries the default mode, then keep-id, then host (only when allow_host_userns is on). | `VORNIK_RUNTIME_USERNS_MODE` |
| `runtime.allow_host_userns` | bool | `false` | Lets an agent container fall back to the host's user namespace (--userns=host) when the more isolated modes fail. This weakens isolation. Default false. | — |
| `runtime.run_as_user` | string | — | Override the container user (uid, uid:gid, or user:group). Use to force non-root on root-default images. | `VORNIK_RUNTIME_RUN_AS_USER` |
| `runtime.default_network` | string | — | Network for agent roles that set none of their own: daemon-only (no internet; requires server.unix_socket), egress (internet access from the container's own network), none, or host (shares the host's network with the agents; avoid it). Empty means the same as egress. | — |
| `runtime.image_timeout` | string | — | Bound on a podman run or pull of the agent image, which may download it (a Go duration). Empty = 15m. Raise it on a slow registry link. | — |
| `runtime.agent_image_update` | string | — | What the daemon does at start when the agent image is not the one of its release: auto (default) downloads the release's image, checks its signature and switches to it; off only reports it. Applies to packaged installs | — |
| `runtime.agent_memory_limit` | string | — | Per-agent-container memory cap (e.g. 2GiB); a bounded container gets no swap. Absent derives from host memory and concurrency; "none" disables the limit. | — |
| `runtime.agent_read_only_root` | bool | — | Run agent containers with a read-only root filesystem (writable /tmp, /var/tmp and home on disk-backed volumes). Default off; always on in managed hosting. | — |
| `runtime.agent_pids_limit` | int | — | Agent container PID limit. 0 (default) leaves podman's own default; managed hosting uses 2048. | — |
| `runtime.agent_llm.endpoint` | string | — | OpenAI-compatible base URL for the LLM agents call. Falls back to the chat section when empty. | — |
| `runtime.agent_llm.api_key` | string | — | API key for the agent LLM endpoint. | — |
| `runtime.agent_llm.model` | string | — | Default model for agents. | — |
| `runtime.agent_llm.context_size` | int | — | Context-window tokens. | — |
| `runtime.agent_llm.max_tokens` | int | — | Max output tokens per call. | — |
| `runtime.agent_llm.timeout` | string | — | Bound on a single LLM call from inside an agent. | — |
| `runtime.agent_llm.tool_result_max_bytes` | int | — | Max bytes of a tool result fed back to the model (0 = agent default 256 KiB). | — |
| `runtime.agent_llm.model_limits[].max_tokens` | int | per entry | Output-token cap per call for this model. 0 sends no cap, so the provider's default applies. | — |
| `runtime.agent_llm.model_limits[].context_size` | int | per entry | This model's context window, in tokens. 0 uses the provider's default. | — |
| `runtime.agent_llm.model_limits[].reasoning` | string | per entry | Default reasoning level on this model, for agent roles and the daemon's own chat calls: off, low, medium, high, xhigh or max (empty = the model's own default). A model may treat neighbouring levels as the same. none means off; any other value is ignored, with a warning at start. | — |
| `runtime.agent_llm.model_limits[].reasoning_budget_tokens` | int | per entry | Default cap on this model's thinking, in tokens, for agent roles and the daemon's own chat calls. Set reasoning with it, and keep it below the reply limit (max_tokens). Sent to OpenAI-compatible servers (llama.cpp reads it) and applied to Claude subscription models that take a thinking budget; other providers have no such setting. 0 sends no cap. | — |
| `runtime.agent_llm.model_limits[].reasoning_template_variable` | string | per entry | Chat-template variable that switches this model's reasoning on a llama.cpp-style server (e.g. enable_thinking); empty = reasoning_effort only, until a refusal names one (learned until restart). | — |
| `runtime.agent_llm.model_limits[].sampling` | struct | — | Sampling settings sent on every OpenAI-compatible request to this model unless the request sets the field: temperature, top_p, top_k, min_p, presence_penalty, frequency_penalty, repetition_penalty. Other providers ignore them. | — |
| `runtime.agent_llm.model_limits[].sampling.temperature` | float | per entry | 0 to 2. | — |
| `runtime.agent_llm.model_limits[].sampling.top_p` | float | per entry | 0 to 1. | — |
| `runtime.agent_llm.model_limits[].sampling.top_k` | int | per entry | At least 1. Not an OpenAI field: for engines that read it (llama.cpp, vLLM). | — |
| `runtime.agent_llm.model_limits[].sampling.min_p` | float | per entry | 0 to 1. Not an OpenAI field. | — |
| `runtime.agent_llm.model_limits[].sampling.presence_penalty` | float | per entry | -2 to 2. | — |
| `runtime.agent_llm.model_limits[].sampling.frequency_penalty` | float | per entry | -2 to 2. | — |
| `runtime.agent_llm.model_limits[].sampling.repetition_penalty` | float | per entry | Above 0, at most 2; 1.0 is neutral. Not an OpenAI field. | — |
| `runtime.agent_llm.tiers` | map | — | modelTier -> model and fallback for roles that name a tier. | — |
| `runtime.agent_llm.tiers[].model` | string | per entry | Model id. | — |
| `runtime.agent_llm.tiers[].fallback` | string | per entry | Fallback model id; empty for none. | — |
| `runtime.agent_llm.roles` | map | — | "<swarm>/<role>" -> model and fallback, ahead of the tier map. | — |
| `runtime.agent_llm.roles[].model` | string | per entry | Model id. | — |
| `runtime.agent_llm.roles[].fallback` | string | per entry | Fallback model id; empty for none. | — |
| `runtime.agent_llm.health.enabled` | bool | — | Activate the model-health circuit breaker (default on; false disables). | — |
| `runtime.agent_llm.health.window` | string | — | Rolling failure window, e.g. 60s (default 60s). | — |
| `runtime.agent_llm.health.min_samples` | int | — | Minimum in-window failures before the breaker can trip (default 5 for chat.health, 3 for runtime.agent_llm.health). | — |
| `runtime.agent_llm.health.failure_rate` | float | — | Failure fraction at/above which the breaker trips (default 0.5). | — |
| `runtime.agent_llm.health.open_cooldown` | string | — | How long the circuit stays open before a half-open probe, e.g. 30s (default 30s). After a provider usage limit it stays open longer: until the reset time the provider gave, at most 1h, or 5m when it gave none. | — |
| `runtime.warm_pool.enabled` | bool | `false` | No effect since 2027.1.0: every step gets its own container. | — |
| `runtime.warm_pool.idle_timeout` | string | — | No effect since 2027.1.0. | — |
| `runtime.warm_pool.max_per_role` | int | — | No effect since 2027.1.0. | — |
| `runtime.project_workspace_path` | string | — | Base directory for per-project persistent workspaces. | — |
| `runtime.project_workspace_shared` | bool | `false` | Say true when every worker node of a cluster mounts the same project_workspace_path. It changes nothing but the doctor's warning about project folders that are not shared. | — |
| `runtime.dependency_cache_path` | string | — | Directory for installed project dependency trees (empty: a deps/ sibling of project_workspace_path). | — |
| `runtime.delegation_depth_limit` | int | — | Max nesting depth for delegation chains (0 = default). | — |
| `runtime.delegation_fanout_limit` | int | — | Max child tasks one parent may spawn in a batch (0 = default). | — |

## scheduler

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `scheduler.max_concurrent_tasks` | int | `4` | Maximum tasks running at once across all projects. | — |
| `scheduler.lease_timeout` | string | `5m` | How long a task lease is held before it is considered stale. | — |
| `scheduler.speed_aware_timeouts.enabled` | bool | `false` | Scale time budgets by measured decode speed. Off by default; off is byte-identical to not having the feature. | — |
| `scheduler.speed_aware_timeouts.reference_tokens_per_sec` | float | — | Decode rate the shipped base timeouts were calibrated against. Must be declared; a local measurement cannot serve as its own reference. | — |
| `scheduler.speed_aware_timeouts.min_factor` | float | `0.5` | Floor, so fast hardware cannot starve a step of startup time. | — |
| `scheduler.speed_aware_timeouts.max_factor` | float | `8` | Ceiling. Deliberately below what the slowest hardware demands: hitting it is reported, because the honest answer there is that the hardware cannot run the workload at this shape. | — |
| `scheduler.speed_aware_timeouts.observed_tokens_per_sec` | float | — | This host's measured decode rate (see: vornikctl profile). Zero disables scaling. | — |
| `scheduler.speed_aware_timeouts.min_samples` | int | `30` | Has no effect today: observed_tokens_per_sec is declared, not fitted. | — |
| `scheduler.speed_aware_timeouts.window` | string | `24h` | Has no effect today: observed_tokens_per_sec is declared, not fitted. | — |
| `scheduler.default_step_timeout` | string | — | Ceiling for a step whose workflow declares no timeout. Empty = 30m. | — |
| `scheduler.execution_timeout` | string | — | Ceiling for a whole execution whose workflow declares no maxWallClock (a workflow's own value always wins). Empty = no ceiling. | — |

## watchdog

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `watchdog.enabled` | bool | `true` | Periodic scan for stuck executions. | — |
| `watchdog.interval` | string | `60s` | Gap between scans. | — |
| `watchdog.stuck_threshold` | string | `30m` | Idle time before an execution is flagged. | — |
| `watchdog.action` | string | `fail` | warn (log only) or fail (mark the task terminal). | — |

## effective_cost

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `effective_cost.enabled` | bool | `true` | Turn the drift monitor on. | — |
| `effective_cost.interval` | string | `1h` | Evaluation cadence. | — |
| `effective_cost.current_window` | string | `24h` | Recent window, as a duration, whose cost per successful task is compared with the baseline. Empty means 24h. | — |
| `effective_cost.baseline_window` | string | `168h` | Window, as a duration, whose cost per successful task is the baseline the current window is compared with; make it a multiple of current_window. Empty means 168h (7 days). | — |
| `effective_cost.ratio_threshold` | float | `2` | Current/baseline cost ratio that triggers an alert. | — |
| `effective_cost.min_current_spend_usd` | float | `0.1` | Spend, in US dollars, a role-and-model pair must reach in the current window before it can alert, so a single small task is not a signal. 0 means 0.10. | — |
| `effective_cost.min_baseline_oks` | int | `5` | Fewest successful tasks the baseline window needs before an alert can fire; with fewer, the ratio is too thin to trust. 0 means 5. | — |
| `effective_cost.cooldown` | string | `12h` | How long, as a duration, a role-and-model pair stays quiet after an alert before it can alert again. Empty means 12h. | — |

## secrets

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `secrets.enabled` | bool | `true` | Turn detection on. | — |
| `secrets.patterns.custom[].name` | string | per entry | The pattern's name, used in the redaction marker. It is added to the built-in patterns; with the name of a built-in one, both run. | — |
| `secrets.patterns.custom[].regex` | string | per entry | Regular expression a secret matches. | — |
| `secrets.patterns.custom[].description` | string | per entry | What this pattern matches, for people reading findings and the pattern list. | — |
| `secrets.patterns.disable` | list | — | Names of built-in patterns to turn off. | — |
| `secrets.allowlist` | list | — | Extra regexes appended to the default allowlist. | — |
| `secrets.entropy.disabled` | bool | `false` | Turns off the entropy check for random-looking secrets, leaving the named patterns only; for installs with many false positives. Default false. | — |
| `secrets.entropy.min_len` | int | — | Shortest string, in characters, the entropy check considers. 0 means 40. | — |
| `secrets.entropy.min_bits` | float | — | Entropy, in bits per character, a string needs to count as a secret. 0 means 4.5. | — |
| `secrets.checkpoints` | map | — | Map a channel to an action: detect, redact, or block. | — |
| `secrets.trusted_output_tools` | list | — | Tool-name prefixes whose tool-audit OUTPUT is exempt from generic_kv/entropy redaction (strong credential patterns still redact; input always scanned). | — |
| `secrets.tool_credentials` | list | — | Map a trusted tool to a credential field in its output to capture and surface code-formatted + copyable (strong-pattern values are never captured). | — |
| `secrets.tool_credentials[].tool` | string | per entry | Tool-name prefix whose output carries the credential. | — |
| `secrets.tool_credentials[].credential_field` | string | per entry | Dotted path, in the tool's JSON result, to the credential. No array indexes; a missing key means nothing is captured. | — |
| `secrets.tool_credentials[].artifact_field` | string | per entry | Dotted path, in the tool's JSON result, to the URL the credential unlocks, so the two are shown together. | — |
| `secrets.tool_credentials[].credential_pattern` | string | per entry | Regular expression with one capture group that extracts the credential from the tool's text output; used instead of credential_field when both are set. An entry needs this or credential_field. | — |
| `secrets.tool_credentials[].artifact_pattern` | string | per entry | Regular expression with one capture group that extracts, from the tool's text output, the URL the credential unlocks. | — |
| `secrets.tool_credentials[].label` | string | per entry | What to call the credential when it is shown, for example "viewing password". Empty means "credential". | — |

## retention

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `retention.enabled` | bool | `false` | Turn the background sweeper on. | — |
| `retention.interval` | string | — | How often the sweeper runs. | — |
| `retention.task_llm_usage_days` | int | — | Days to keep per-task LLM usage rows. | — |
| `retention.tool_audit_days` | int | — | Days to keep tool-call audit rows, safety checks of tool calls, memory recall audit rows and autonomy evaluation rows; clamped up to tool_audit_floor_days. | — |
| `retention.tool_audit_floor_days` | int | — | Minimum days to keep tool-call audit rows (0 = 180, six months). | — |
| `retention.tool_audit_floor_override` | bool | `false` | Allow tool_audit_floor_days below six months (logs a warning). | — |
| `retention.tool_audit_floor_override_basis` | string | — | Why six months does not apply (a law requiring less, or not a high-risk deployment); required for the override. | — |
| `retention.chat_audit_days` | int | — | Days the chat audit log, and the prompt bodies it points to, are kept. 0 means 90. Rows a running task still uses are never pruned. | — |
| `retention.tasks_days` | int | — | Days to keep task rows. | — |
| `retention.executions_days` | int | — | Days to keep execution rows. | — |
| `retention.artifacts_days` | int | — | Days to keep artifacts. | — |
| `retention.task_messages_days` | int | — | Days task messages are kept, by creation date. 0 (the default): kept until their task is deleted. | — |
| `retention.memory_chunks_days` | int | — | Upper limit, in days, on every memory's age, whatever its class's own limit. 0 (the default): only each class's limit applies. | — |
| `retention.graph_quarantine_days` | int | — | Days knowledge-graph rows set aside by retention are kept before they are deleted. 0 means 30. | — |
| `retention.memory_ingest_audit_days` | int | — | Days the memory ingest audit (companion and agent deposits) is kept. 0 means 90. | — |
| `retention.memory_policy_eval_allow_days` | int | — | Days the memory-policy audit keeps its "allowed" rows. 0 means 30. | — |
| `retention.memory_policy_eval_block_days` | int | — | Days the memory-policy audit keeps its "blocked" rows. 0 means 365. | — |
| `retention.memory_eviction_audit_days` | int | — | Days the records of hard-deleted memories are kept. 0 means 365. | — |
| `retention.response_cache_days` | int | — | Days to keep cached LLM responses (30d recommended on busy deployments). | — |
| `retention.execution_ratings_days` | int | — | Days to keep execution ratings. 0 means the 400-day default, not forever. | — |
| `retention.embedding_cache_days` | int | — | Days to keep a cached embedding after its last use (0 = keep forever). Set it wherever personal data is processed: cached recall queries often name a person and no erasure reaches them (30 in the recommended profile). Postgres only. | — |
| `retention.blackbox_trace_cache_days` | int | — | Days to keep assembled black-box traces (0 = 1 day, the cache TTL). | — |
| `retention.project_gists_days` | int | — | Days a project gist or its narrative may go unrefreshed before it is removed (0 = 7). | — |
| `retention.upgrade_dump_keep` | int | — | Upgrade database dumps kept at most, newest first (0 = 2). | — |
| `retention.upgrade_dump_grace_days` | int | — | Days an upgrade database dump is kept after its upgrade succeeded (0 = 14). | — |
| `retention.upgrade_dump_dir` | string | — | Directory holding the vornik-upgrade-backup-* directories (empty = the daemon user's home). | — |
| `retention.backup_dir` | string | — | Directory for scheduled backups (empty = ~/vornik-backups). Only vornik-scheduled-*.tgz archives in it are ever pruned. | — |
| `retention.backup_keep` | int | — | Scheduled backups kept, newest first (0 = 7; at least 2). | — |

## ai_disclosure

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `ai_disclosure.text` | string | — | Replaces the built-in AI-interaction notice shown in conversations (EU AI Act Art 50(1)). Put %s where the notice URL goes, or the URL is appended. Empty uses the built-in text; a blank text is refused, since the notice cannot be switched off. | — |
| `ai_disclosure.publication_text` | string | — | Replaces the built-in AI notice on content the system publishes rather than converses on, such as a pull-request comment. Put %s where the notice URL goes, or the URL is appended. Empty uses the built-in text; a blank text is refused, since the notice cannot be switched off. | — |
| `ai_disclosure.url` | string | — | The page the AI notice links to. Empty uses https://docs.vornik.io/ai-transparency. | — |

## workspace_ingest

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `workspace_ingest.enabled` | bool | `false` | Not built yet: these rules are checked when the configuration loads, and nothing reads them. It will turn on automatic ingestion of Workspace documents. Ingesting a document you name works without it. | — |
| `workspace_ingest.sources` | list | — | Explicit source rules. No rules means nothing is ingested automatically. | — |
| `workspace_ingest.sources[].kind` | string | per entry | Source type: folder, shared_drive, or label. A free-text query is deliberately not permitted. | — |
| `workspace_ingest.sources[].id` | string | per entry | The folder ID, shared-drive ID, or label ID this rule covers. | — |
| `workspace_ingest.sources[].recursive` | bool | per entry | For folder rules, also ingest sub-folders. | — |
| `workspace_ingest.sources[].mime_types` | list | per entry | Drive MIME types this rule accepts. Required: without it the rule ingests anything dropped into the source. | — |

## metrics

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `metrics.enabled` | bool | `false` | Expose a Prometheus metrics endpoint. | `VORNIK_METRICS_ENABLED` |
| `metrics.addr` | string | `:9090` | Listen address for the dedicated metrics server. | `VORNIK_METRICS_ADDR` |
| `metrics.require_admin` | bool | `false` | Require the admin key on the main port metrics endpoint. | — |
| `metrics.scrape_token` | string | — | A read-only token the protected /metrics endpoint accepts besides the admin key, so a Prometheus scraper never needs the admin key. Empty: only the admin key works. | — |
| `metrics.previous_scrape_token` | string | — | During a scrape token rotation, the previous token, accepted by /metrics beside scrape_token. Written and cleared by the rotation operation; empty otherwise. | — |

## tracing

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `tracing.enabled` | bool | `false` | Enable OpenTelemetry tracing. | `VORNIK_TRACING_ENABLED` |
| `tracing.endpoint` | string | `localhost:4317` | OTLP gRPC endpoint for trace export. | `VORNIK_TRACING_ENDPOINT` |

## logging

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `logging.level` | string | `info` | Log level (e.g. info, debug). | `VORNIK_LOG_LEVEL` |
| `logging.format` | string | `json` | Has no effect today: the daemon always writes JSON lines. | — |
| `logging.forward.enabled` | bool | `false` | Enable centralised log forwarding to remote sinks. | — |
| `logging.forward.scopes` | list | — | Allowlist of log categories to forward. Empty ships all scopes. | — |
| `logging.forward.queue_size` | int | — | Bounded forward queue size; overflow is dropped + counted. | — |
| `logging.forward.batch_size` | int | — | Max events per shipped batch. | — |
| `logging.forward.flush_interval` | string | — | Max time a partial batch waits before shipping (e.g. 5s). | — |
| `logging.forward.http.enabled` | bool | `false` | Enable the HTTP webhook log sink. | — |
| `logging.forward.http.url` | string | — | Collector ingest URL the HTTP sink POSTs NDJSON to. | — |
| `logging.forward.http.bearer_token_env` | string | — | Env-var NAME holding the HTTP sink bearer token (never the token itself). | — |
| `logging.forward.http.timeout` | string | — | Per-request HTTP sink timeout (e.g. 5s). | — |
| `logging.forward.http.max_retries` | int | — | Max HTTP sink retries on 5xx/transport error. | — |
| `logging.forward.syslog.enabled` | bool | `false` | Enable the syslog log sink. | — |
| `logging.forward.syslog.address` | string | — | host:port of the syslog collector. | — |
| `logging.forward.syslog.protocol` | string | — | Syslog transport: udp \| tcp \| tls. | — |
| `logging.forward.syslog.ca_file` | string | — | Optional PEM CA bundle for syslog tls (system roots otherwise). | — |

## api

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `api.auth_enabled` | bool | `true` | Require a valid API key on every request. Turn this on for any network-reachable deployment. | — |
| `api.auth_dry_run` | bool | `false` | Evaluate and log auth verdicts without enforcing. Cannot be set together with auth_enabled: true. | — |
| `api.api_keys` | list | — | Static bearer keys. An entry that is a JSON list (from one environment variable, say) stands for the keys in it. Prefer per-project DB-backed keys via vornikctl key. | — |
| `api.external_api_billing_project_id` | string | — | Project that cost rows from the OpenAI- and Ollama-compatible proxy endpoints are charged to when the caller sends no project header and is not limited to one project. Empty: they are recorded under "_external", visible on the spend dashboard but in no project's totals. | — |
| `api.single_tenant_operator_id` | string | — | Operator identity recorded on requests when API authentication is off. Empty means "local:dev". Ignored when authentication is on: the API key's own principal is used. | — |
| `api.rate_limit.per_ip.rps` | int | — | Per-IP sustained request rate (unauthenticated backstop). | — |
| `api.rate_limit.per_ip.burst` | int | — | Per-IP burst capacity. | — |
| `api.rate_limit.per_ip.trusted_proxies` | list | — | Deprecated: use server.real_ip.trusted_proxies. CIDRs/IPs trusted to set X-Forwarded-For. | — |
| `api.rate_limit.companion_key.rps` | int | — | Default per-key request rate for companion keys with no limit of their own (0 = 5 per second). | — |
| `api.rate_limit.companion_key.burst` | int | — | Default per-key burst for companion keys with no limit of their own (0 = 50). | — |
| `api.rate_limit.companion_key.off` | bool | `false` | Turn the default companion-key limit off (the memory benchmark's daemon); a key's own row limit still applies. | — |
| `api.rate_limit.backend` | string | — | Where per-project rate-limit counters live: "memory" (the default, one daemon) or "postgres" (shared by several daemons). An unknown value falls back to "memory" with a startup warning. Per-key, per-IP and per-route limiters stay in memory either way. | — |
| `api.rate_limit.counter_retention` | string | — | How long the "postgres" backend keeps rate-limit counters before sweeping them, as a duration (for example 24h). Empty or invalid means 24h. Only read when backend is "postgres". | — |

## a2a

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `a2a` | struct | — | Outbound A2A federation: consultable peer instances + consult guardrails. | — |
| `a2a.peers` | map | — | Consultable A2A peers keyed by tool name (consult_<key>). | — |
| `a2a.peers[].url` | string | per entry | Remote A2A agent URL (…/a2a/v1/agents/<project>/<workflow>). | — |
| `a2a.peers[].api_key` | string | per entry | X-API-Key for the peer; use ${VAR} so the secret is env-sourced. | — |
| `a2a.peers[].insecure_http` | bool | per entry | Allow http:// for this peer (LAN, no TLS). Default false. | — |
| `a2a.peers[].description` | string | per entry | Fallback tool description when the peer's agent card is unreachable. | — |
| `a2a.consult` | struct | — | Consult guardrails: timeout, per-task cap, hop limit. | — |
| `a2a.consult.timeout` | string | — | Per-consult wall-clock timeout as a duration string (e.g. 3m). Default 3m — a consult drives a full agentic expert run, not a quick lookup. | — |
| `a2a.consult.max_calls_per_task` | int | — | Max consults one task may make. Default 8. | — |
| `a2a.consult.max_hops` | int | — | Max consult-chain depth (loop guard). Default 2. | — |

## chat

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `chat.enabled` | bool | `false` | Turn the chat client on. | — |
| `chat.provider` | string | — | http (OpenAI-compatible) or router (multi-provider). | — |
| `chat.cli_binary` | string | — | Path of the CLI binary when the chat provider is a CLI backend. Empty finds it on PATH. Ignored by the router provider, whose sub-providers each set their own. | — |
| `chat.router.default` | string | — | Sub-provider used when no route matches. Required for router. | — |
| `chat.router.client_list_providers` | list | — | Sub-providers whose models the client model lists show (Ollama /api/tags and OpenAI /v1/models), for example [ollama_cloud, http]. Empty lists every provider. The console's /api/v1/models stays complete, and a model from another provider is still served by name. Each name must be an enabled sub-provider. | — |
| `chat.router.model_fallbacks` | map | — | Non-swarm per-model fallback map (primary model -> fallback model), used when the primary's circuit is open or it returns a 429, 5xx or timeout. Give chat.model an entry on another provider. Empty disables non-swarm fallback. | — |
| `chat.router.claude_cli.enabled` | bool | `false` | Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false. | — |
| `chat.router.claude_cli.binary` | string | — | Absolute path of the CLI binary. Empty finds it on PATH; a systemd user service has a minimal PATH, so an absolute path is safer. | — |
| `chat.router.claude_cli.model` | string | — | Model passed to the CLI as --model. Empty lets the CLI choose its default; codex-cli signed in with an account needs it empty. | — |
| `chat.router.claude_cli.effort_level` | string | — | CLI reasoning effort: low\|medium\|high\|xhigh\|max (default low); honored by claude-cli, ignored by codex-cli. | — |
| `chat.router.claude_subscription.enabled` | bool | `false` | Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false. | — |
| `chat.router.claude_subscription.auth_path` | string | — | The daemon's own copy of the login credentials. Empty uses ~/.claude/.credentials.json. With a separate copy the daemon and an interactive login do not spend each other's single-use refresh tokens, but a new interactive login no longer reaches the daemon. | — |
| `chat.router.claude_subscription.model` | string | — | Default model ID for this sub-provider. A role that names its own model overrides it per call. | — |
| `chat.router.claude_subscription.max_tokens` | int | — | Output-token cap per call. 0 means 8192. | — |
| `chat.router.claude_subscription.thinking_budget` | int | — | Anthropic extended-thinking budget_tokens, sent on calls that carry no reasoning level; 0 sends none. A budget that is not below max_tokens is lowered to half of max_tokens, or not sent when that is under 1024. Claude 4.7 and later take no budget and are sent none: set a reasoning level on the role or in runtime.agent_llm.model_limits instead. | — |
| `chat.router.claude_subscription.user_agent` | string | — | User-Agent header sent with each call. Empty uses the built-in value. | — |
| `chat.router.anthropic.enabled` | bool | `false` | Enable Claude with an Anthropic API key, on Anthropic's native API, where prompt caching works. | — |
| `chat.router.anthropic.api_key` | string | — | Anthropic API key. Required when this sub-provider is enabled; write it as ${ANTHROPIC_API_KEY} and keep the value in the secrets directory. | — |
| `chat.router.anthropic.endpoint` | string | — | Base URL of the Messages API. Empty uses https://api.anthropic.com; set it only for a proxy. | — |
| `chat.router.anthropic.model` | string | — | Default Claude model, e.g. claude-opus-5-6. A role that names its own model overrides it per call. | — |
| `chat.router.anthropic.max_tokens` | int | — | Output-token cap per call. 0 inherits chat.max_tokens; if both are 0, 16000. The model's thinking counts toward it. | — |
| `chat.router.codex_cli.enabled` | bool | `false` | Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false. | — |
| `chat.router.codex_cli.binary` | string | — | Absolute path of the CLI binary. Empty finds it on PATH; a systemd user service has a minimal PATH, so an absolute path is safer. | — |
| `chat.router.codex_cli.model` | string | — | Model passed to the CLI as --model. Empty lets the CLI choose its default; codex-cli signed in with an account needs it empty. | — |
| `chat.router.codex_cli.effort_level` | string | — | CLI reasoning effort: low\|medium\|high\|xhigh\|max (default low); honored by claude-cli, ignored by codex-cli. | — |
| `chat.router.codex_subscription.enabled` | bool | `false` | Turns this sub-provider on. When false, routes that point at it are dropped at start with a warning. Default false. | — |
| `chat.router.codex_subscription.auth_path` | string | — | The daemon's own copy of the Codex login; empty = ~/.codex/auth.json. With a separate copy, codex login does not reach the daemon: after logging in, copy ~/.codex/auth.json to this path (mode 0600); the daemon picks it up within a minute. | — |
| `chat.router.codex_subscription.model` | string | — | Model ID sent with each call. Empty means gpt-6-luna. | — |
| `chat.router.codex_subscription.effort_level` | string | — | Codex reasoning effort: low\|medium\|high\|xhigh\|max (empty = omit). A level the model refuses is sent one lower. | — |
| `chat.router.http.enabled` | bool | `false` | Enable the OpenAI-compatible sub-provider. | — |
| `chat.router.http.endpoint` | string | — | Endpoint URL for the HTTP sub-provider. | — |
| `chat.router.http.api_key` | string | — | API key for the HTTP sub-provider. | — |
| `chat.router.http.model` | string | — | Default model for the HTTP sub-provider. | — |
| `chat.router.http.max_tokens` | int | — | Output-token cap for each call to this sub-provider. 0 inherits chat.max_tokens; if both are 0 the upstream picks its own default, which may leave little room for input on long-context models. | — |
| `chat.router.endpoints[].endpoint` | string | per entry | Base URL of an OpenAI-compatible server, for example http://gpu-box:8080/v1. Required. A listed endpoint is on; route models to it with kind http:<name>. Read at start. | — |
| `chat.router.endpoints[].api_key` | string | per entry | This server's own API key. Empty sends no Authorization header; no other provider's key is ever used. | — |
| `chat.router.endpoints[].model` | string | per entry | Model for a call that names none, when this endpoint is chat.router.default and chat.model is empty. | — |
| `chat.router.endpoints[].max_tokens` | int | per entry | Output-token cap for each call to this endpoint. 0 inherits chat.max_tokens. | — |
| `chat.router.endpoints[].queue_depth` | int | per entry | Maximum calls this endpoint runs at once, over all its routes; further calls wait. Set it to the server's slot count. 0: no limit. | — |
| `chat.router.endpoints[].queue_timeout_ms` | int | per entry | How long, in milliseconds, a call may wait for this endpoint's queue before it fails with a route-overflow error. 0 waits as long as the caller does. | — |
| `chat.router.vertex.enabled` | bool | `false` | Enable Google Vertex AI (Gemini). | — |
| `chat.router.vertex.api_key` | string | — | Vertex API key. | — |
| `chat.router.vertex.project_id` | string | — | GCP project that owns the Vertex endpoint. | — |
| `chat.router.vertex.location` | string | — | Vertex region; defaults to global. | — |
| `chat.router.vertex.model` | string | — | Default Vertex model. | — |
| `chat.router.vertex.endpoint` | string | — | Overrides the provider URL the daemon builds. Leave empty unless you call through a proxy or a preview endpoint. | — |
| `chat.router.vertex.max_tokens` | int | — | Output-token cap per call. 0 uses the provider's default. | — |
| `chat.router.openrouter.enabled` | bool | `false` | Enable the OpenRouter sub-provider. | — |
| `chat.router.openrouter.api_key` | string | — | OpenRouter API key. | — |
| `chat.router.openrouter.endpoint` | string | — | Base URL of the OpenAI-compatible API. Empty uses the provider's public endpoint; set it only for a proxy. | — |
| `chat.router.openrouter.model` | string | — | OpenRouter default model. | — |
| `chat.router.openrouter.free_only` | bool | `false` | Reject any non-:free model — a hard guard against accidental spend. | — |
| `chat.router.openrouter.referer` | string | — | HTTP-Referer header the provider uses to attribute calls to an app. Empty means "vornik/<version>". | — |
| `chat.router.openrouter.title` | string | — | X-Title header: the app name the provider shows. Empty means "vornik". | — |
| `chat.router.openrouter.max_tokens` | int | — | Output-token cap per call. 0 inherits chat.max_tokens. | — |
| `chat.router.ollama_cloud.enabled` | bool | `false` | Enable the Ollama Cloud sub-provider. | — |
| `chat.router.ollama_cloud.api_key` | string | — | Ollama Cloud API key. | — |
| `chat.router.ollama_cloud.endpoint` | string | — | Base URL of the OpenAI-compatible API. Empty uses the provider's cloud endpoint; set it only for a proxy. | — |
| `chat.router.ollama_cloud.model` | string | — | Ollama Cloud default model, e.g. gpt-oss:120b. | — |
| `chat.router.ollama_cloud.max_tokens` | int | — | Output-token cap per call. 0 inherits chat.max_tokens. | — |
| `chat.router.bedrock.enabled` | bool | `false` | Enable AWS Bedrock (credentials via the AWS SDK chain). | — |
| `chat.router.bedrock.region` | string | — | Bedrock region. | — |
| `chat.router.bedrock.model` | string | — | Bedrock default model. | — |
| `chat.router.bedrock.allow_global_inference_profiles` | bool | `false` | Use a global inference profile for a model no regional profile holds. A global profile sends prompts to any AWS region, outside this region's data residency. Default off. | — |
| `chat.router.bedrock.max_tokens` | int | — | Output-token cap for each call to this sub-provider. 0 inherits chat.max_tokens; if both are 0 the model's own maximum applies, which can leave little room for input on long-context models. | — |
| `chat.router.routes[].prefix` | string | per entry | Model-name prefix that selects this route. The first matching prefix in the list wins, not the longest, so put longer prefixes first. A route with a matching suffix wins over every prefix. | — |
| `chat.router.routes[].suffix` | string | per entry | Model-name suffix that selects this route. It wins over every prefix, whatever the order. With the openrouter provider enabled, a built-in route sends every model ending in :free there, so <prefix>/model:free does not reach the prefix's server. | — |
| `chat.router.routes[].kind` | string | per entry | Target sub-provider for matching models: http, vertex, openrouter, ollama_cloud, bedrock, claude-subscription, anthropic, codex-subscription, claude-cli, codex-cli, or http:<name> of chat.router.endpoints. An unknown kind is refused. A known one that is not enabled is dropped at start with a warning, and its models go to router.default. | — |
| `chat.router.routes[].strip_prefix` | bool | per entry | Send the model name without this route's prefix. Only for a route to a named endpoint (kind http:<name>). Settings and fallbacks keep the full name. | — |
| `chat.router.routes[].queue_depth` | int | per entry | Maximum calls this route runs at once; further calls wait in a queue. 0: no limit, every call runs at once. | — |
| `chat.router.routes[].queue_timeout_ms` | int | per entry | How long, in milliseconds, a queued call may wait before the router gives up with a route-overflow error. 0 waits indefinitely; a small multiple of the upstream call's own timeout is a sensible value. | — |
| `chat.router.health.enabled` | bool | — | Activate the model-health circuit breaker (default on; false disables). | — |
| `chat.router.health.window` | string | — | Rolling failure window, e.g. 60s (default 60s). | — |
| `chat.router.health.min_samples` | int | — | Minimum in-window failures before the breaker can trip (default 5 for chat.health, 3 for runtime.agent_llm.health). | — |
| `chat.router.health.failure_rate` | float | — | Failure fraction at/above which the breaker trips (default 0.5). | — |
| `chat.router.health.open_cooldown` | string | — | How long the circuit stays open before a half-open probe, e.g. 30s (default 30s). After a provider usage limit it stays open longer: until the reset time the provider gave, at most 1h, or 5m when it gave none. | — |
| `chat.endpoint` | string | — | OpenAI-compatible base URL (single-provider mode). | — |
| `chat.api_key` | string | — | API key for the endpoint. Prefer an environment variable. | — |
| `chat.model` | string | — | Default model identifier when a request does not pin one. | — |
| `chat.model_capabilities` | map | — | Per-model modality declarations (text, vision, audio). Undeclared models fall back to built-in id patterns, then text-only. | — |
| `chat.wizard_model` | string | — | Model for the project-setup wizard. | — |
| `chat.fixit_model` | string | — | Model for the Fix-It Doctor repair chat. | — |
| `chat.optional_work.disabled` | bool | `false` | Refuse all optional LLM work (narration, memory titles/classes/narratives, reranking) on every model. | — |
| `chat.optional_work.disabled_models` | list | — | Refuse optional LLM work on these model ids (exact match). For a backend too slow to serve it beside task traffic. | — |
| `chat.timeout` | string | — | Bound on a single LLM round-trip. | — |
| `chat.dispatch_timeout` | string | — | Bound on one complete interactive (multi-call) turn. | — |
| `chat.max_history` | int | — | Max conversation messages kept. | — |
| `chat.max_history_tokens` | int | — | Soft token budget for history trimming. | — |
| `chat.compaction.enabled` | bool | `false` | Summarize overflow turns into a topic gist instead of dropping them. | — |
| `chat.compaction.max_gist_terms` | int | — | Topics retained in the compaction gist (0 = default 24). | — |
| `chat.max_tool_iterations` | int | — | Tool-call loop cap per dispatcher turn. | — |
| `chat.deferred_tool_threshold` | int | — | MCP catalog size above which chat sessions defer MCP tools behind tool_search. 0 = default (20); negative = never defer. | — |
| `chat.max_concurrent_requests` | int | `1` | Max in-flight chat backend calls; excess queues. | — |
| `chat.context_size` | int | — | Context-window tokens. | — |
| `chat.max_tokens` | int | — | Max output tokens per call. | — |
| `chat.prompt_cache_mode` | string | — | Provider-native prompt caching: off or auto (recommended). The old value prefix means auto. | — |

## autonomy

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `autonomy.default_evaluate_timeout` | string | — | Bound on one evaluation tick when a project does not set its own. | — |
| `autonomy.circuit_breaker.enabled` | bool | `false` | Auto-pause autonomy on a project that fails repeatedly. | — |
| `autonomy.circuit_breaker.threshold` | int | — | Failure count that trips the breaker. | — |
| `autonomy.circuit_breaker.window` | string | — | Rolling window the count is measured over. | — |
| `autonomy.circuit_breaker.skip_classes` | list | — | Task failure classes that do not count towards the circuit breaker. Empty uses CANCELLED, BUDGET_BLOCKED, RATE_LIMITED and PROMPT_TOKEN_BUDGET: failures that say nothing about a project's health. | — |
| `autonomy.approval_timeout_hours` | int | `96` | Cancel tasks awaiting approval before they run after this many hours (0 = never; default 96). An approval step inside a workflow has no limit. | — |

## telegram

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `telegram.enabled` | bool | `false` | Turn the Telegram bot on. | — |
| `telegram.bot_token` | string | — | Bot token. Prefer an environment variable. | — |
| `telegram.allowed_users` | map | — | Map of Telegram user ID to access. true = full access; a list of project IDs scopes the user. Absent users are denied. | — |
| `telegram.allow_unlisted_users` | bool | `false` | When allowed_users is empty, admit every Telegram user (dev only). Default false = deny. | — |
| `telegram.rate_limit` | int | — | Requests per minute per user. | — |
| `telegram.session_path` | string | — | Path for conversation persistence (empty = none). | — |
| `telegram.session_ttl` | string | — | Auto-expire idle sessions (e.g. 24h). | — |
| `telegram.dispatcher_project_id` | string | — | Project the dispatcher's own model calls are charged to, so chat overhead stays out of other projects' costs. Empty: the conversation's active project. | — |
| `telegram.dispatcher_max_iterations` | int | — | Tool-call loop cap per chat turn. | — |
| `telegram.forum_chat_id` | int | — | Supergroup ID for one forum topic per task (0 = off). | — |
| `telegram.forum_topic_icon_color` | int | — | Colour of new forum-topic icons, as one of Telegram's six palette integers. Any other value, 0 included, lets Telegram choose. | — |
| `telegram.web_ui_base_url` | string | — | Public base URL of the web UI, used in onboarding links. | — |

## memory

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `memory.enabled` | bool | `false` | Activate the memory subsystem. | — |
| `memory.embedding_provider` | string | — | Embedding transport: empty or openai for an OpenAI-compatible /v1/embeddings endpoint, or bedrock for native AWS Bedrock InvokeModel embeddings. | — |
| `memory.public_source_prefixes` | list | `[docs/public/]` | Source-path prefixes whose provenance-verified chunks count as public for a role capped by memorySearch.maxSensitivity. Each is path segments ending in /. Unset means [docs/public/]; [] derives nothing, so only operator-set public chunks reach a public cap. | — |
| `memory.search_candidates_per_arm` | int | — | How many notes each of the two searches behind a recall (by meaning, by words) may contribute, 20 to 200 (0 = default 20). At 20 a search returns at most 40 notes; 50 or more lets a limit of 50 return 50, when the project has that many matches. Above 20 a widened round of memory.sufficiency or memory.retrieval_routing also sends the reranker a longer list. It can change which notes are returned and their order, and a search reads more rows. | — |
| `memory.recall_hint_without_reranker` | bool | `false` | Let a delegation return a memory hint from a search by meaning and words that no reranker scored: the note must rank high in both and share the words of the prompt. Off (the default), such a search gives no hint. In a test with 16 unrelated prompts it gave a false hint for 3, with each of two embedding models. Recall results do not change. | — |
| `memory.sufficiency.enabled` | bool | `false` | Widen-and-retry recall when too few high-relevance hits (requires the reranker). | — |
| `memory.sufficiency.min_high_rel` | int | — | Hits at/above score_floor that count as 'enough' (0 = default 3). | — |
| `memory.sufficiency.score_floor` | float | — | Absolute reranker relevance floor in [0,1] (0 = default 0.6). | — |
| `memory.sufficiency.max_rounds` | int | — | Hard cap on retrieval rounds (<=1 = single shot; 0 = default 3). | — |
| `memory.reranker.enabled` | bool | `false` | Let a model re-order recalled notes by relevance: for the hint shown before a delegation, which a search by meaning gives only with this on or with memory.recall_hint_without_reranker, and for a companion recall that asks with sufficient: true. Adds one model call, seconds, to those two; every other search is unchanged. | — |
| `memory.reranker.model` | string | — | Reranker model id; small OSS recommended. Empty = chat router default (often overkill). | — |
| `memory.reranker.max_candidates` | int | — | Top-K results scored per recall (0 = default 20). | — |
| `memory.reranker.timeout_seconds` | int | — | Per-recall rerank timeout in seconds (0 = default 15). | — |
| `memory.reranker.max_snippet_bytes` | int | — | Per-candidate snippet sent to the reranker (0 = default 600). | — |
| `memory.retrieval_routing.k` | int | — | Top-K window the trust mean is computed over (0 = default 5). | — |
| `memory.retrieval_routing.min_results` | int | — | Floor result count for a non-low verdict; must be <= k (0 = default 1). | — |
| `memory.retrieval_routing.high_threshold` | float | — | Trust-mean at/above which the verdict is high (0 = default 0.70). | — |
| `memory.retrieval_routing.low_threshold` | float | — | Trust-mean below which the verdict is low and the widen fires (0 = default 0.40). | — |
| `memory.retrieval_routing.w_status` | float | — | Weight of the validation-status leg (0 = default 0.6). | — |
| `memory.retrieval_routing.w_conf` | float | — | Weight of the confidence leg (0 = default 0.2). | — |
| `memory.retrieval_routing.w_fresh` | float | — | Weight of the freshness leg (0 = default 0.2). | — |
| `memory.retrieval_routing.unverified_conf_discount` | float | — | Discount applied to unverified chunks' confidence term (0 = default 0.5). | — |
| `memory.retrieval_routing.no_ttl_age_cap_days` | int | — | Age in days past which a no-TTL chunk is stale and, as top hit, caps the verdict at medium (0 = default 180). | — |
| `memory.retrieval_routing.no_ttl_stale_freshness` | float | — | Freshness floor for an aged no-TTL chunk (0 = default 0.3). | — |
| `memory.retrieval_routing.max_rounds` | int | — | Hard cap on verdict-predicated widen rounds (0 = default 3). | — |
| `memory.retrieval_routing.widen_enabled` | bool | — | Enable the verdict-predicated DB widen (default true; set false for verdict-only). | — |
| `memory.retrieval_routing.enabled` | bool | — | Master switch for confidence-based retrieval routing (default true; set false to disable the feature entirely). | — |
| `memory.min_refute_score` | float | — | Minimum hybrid-search (RRF) score a chunk must reach before memory_correct's claim search will refute it (0 = default 0.05). Guards against refuting an unrelated chunk on a weak claim match. | — |
| `memory.embedding_model` | string | — | Embedding model name. Required when enabled. | — |
| `memory.embedding_dimension` | int | — | Vector dimension produced by the model. It must equal the one the database stores (1024 as shipped); unset uses that. With another value memory searches by keyword only. | — |
| `memory.embedding_shorten` | bool | `false` | Ask the embedding model for vectors of memory.embedding_dimension, for a model whose own vectors are wider and that is documented to shorten them (qwen3-embedding, text-embedding-3). An option for a database that stores fewer numbers than the model returns; false (the default) uses the model's full vectors, which must then fit. Setup sets it. Search can be less exact than with full vectors. Not used with embedding_provider bedrock. | — |
| `memory.embedding_endpoint` | string | — | Override endpoint for embedding requests: the provider's OpenAI-compatible base ending in /v1, the form chat.endpoint takes (Vornik appends /embeddings). A base without /v1 still works (Vornik appends /v1/embeddings). | — |
| `memory.embedding_api_key` | string | — | Override API key for embedding requests. | — |
| `memory.bedrock.region` | string | — | AWS region for native Bedrock embeddings when memory.embedding_provider=bedrock. | — |
| `memory.ingest_require_producer_success` | bool | — | Gate RAG ingest on the producing task reaching COMPLETED (default on). | — |
| `memory.embedding_cache_enabled` | bool | `false` | Cache embeddings to skip repeat API calls. | — |
| `memory.response_cache_enabled` | bool | `false` | Cache memory-pipeline LLM responses. | — |
| `memory.chunk_tokens` | int | — | Approximate tokens per chunk. | — |
| `memory.chunk_overlap` | int | — | Token overlap between adjacent chunks. | — |
| `memory.worker_concurrency` | int | — | Embed-queue worker goroutines. | — |
| `memory.graph.enabled` | bool | `false` | Knowledge-graph extraction pipeline. | — |
| `memory.graph.extractor_model` | string | — | Model for the knowledge graph's extraction stage. Empty uses the built-in default; a stronger model finds more at a higher cost per memory. | — |
| `memory.graph.resolver_model` | string | — | Model for the knowledge graph's entity-resolution stage. Empty uses the built-in default. | — |
| `memory.graph.relationship_model` | string | — | Model for the knowledge graph's relationship stage. Empty uses the built-in default. | — |
| `memory.graph.validator_model` | string | — | Model for the knowledge graph's validation stage. Empty uses the built-in default. | — |
| `memory.graph.poll_interval_seconds` | int | — | Seconds between knowledge-graph runs. 0 means 30. | — |
| `memory.graph.batch_size` | int | — | Most memories one knowledge-graph run processes. 0 means 10. | — |
| `memory.graph.max_parallel` | int | — | Knowledge-graph runs allowed at once. 0 means 1. | — |
| `memory.graph.gauge_refresh_seconds` | int | — | Seconds between refreshes of the knowledge graph's metrics (pending and done memories, entities, edges, mentions). 0 means 30. | — |
| `memory.titler.enabled` | bool | `false` | Generate a short topic label per chunk (one LLM call each). | — |
| `memory.titler.model` | string | — | Model for title generation. Empty uses the chat router's default; a small model keeps the cost low. | — |
| `memory.titler.timeout_seconds` | int | — | Time limit, in seconds, for one titling call. 0 means 30. | — |
| `memory.titler.max_preview_bytes` | int | — | Bytes from the start of a memory sent with each titling call. 0 means 2048. | — |
| `memory.titler.auto_backfill_interval_seconds` | int | — | Seconds between runs of the background titler, which fills in titles the inline titler missed (a timeout, an empty answer). 0 means 300; a negative value turns it off. | — |
| `memory.titler.auto_backfill_batch_size` | int | — | Most untitled memories the background titler handles per run; each costs one model call. 0 means 25. | — |
| `memory.classifier.enabled` | bool | `false` | LLM content-class backfill. | — |
| `memory.classifier.model` | string | — | Model for classification calls. Empty uses the chat router's default; a small model is enough for a fixed set of labels. | — |
| `memory.classifier.timeout_seconds` | int | — | Time limit, in seconds, for one classification call. 0 means 30. | — |
| `memory.classifier.max_preview_bytes` | int | — | Bytes of a memory's text sent with each classification call. 0 means 2048. | — |
| `memory.classifier.auto_backfill_interval_seconds` | int | — | Seconds between runs of the background classifier for memories the built-in rules left unclassified. 0 turns it off (the default); 300 or more is a sensible value. | — |
| `memory.classifier.auto_backfill_batch_size` | int | — | Most memories the background classifier handles per run; each costs one model call. 0 means 25. | — |
| `memory.classifier.inline_fallback_enabled` | bool | `false` | Classifies, during ingest, memories the built-in rules cannot place, with a model call. Default false: the background classifier handles them later; turning this on adds ingest latency for fresher labels. | — |
| `memory.consolidate_interval_seconds` | int | — | Seconds between runs of the per-project term-summary loop, which makes no model calls. 0 means 600; a negative value turns the loop off. | — |
| `memory.consolidate_min_token_length` | int | — | Shortest word, in characters, the term summary counts. 0 means 3. | — |
| `memory.consolidate_top_n` | int | — | Number of top terms kept per project. 0 means 25. | — |
| `memory.consolidate_scan_limit` | int | — | Most memories per project the term summary reads each run. 0 means 1000; raise it for large projects. | — |
| `memory.llm_consolidate_enabled` | bool | `false` | Writes a short project summary with a model on top of the term summary. Default false, since each run costs a model call. | — |
| `memory.llm_consolidate_interval_seconds` | int | — | Seconds between runs of the model-written project summary. 0 means 3600. | — |
| `memory.llm_consolidate_model` | string | — | Model for the project summary. Empty uses the chat router's default; a small model is enough for one paragraph. | — |
| `memory.llm_consolidate_sample_size` | int | — | Memory excerpts included in each project-summary prompt. 0 means 8; cost grows with the count, and quality levels off past about 10. | — |
| `memory.prompt_injection_scan` | string | — | Ingest prompt-injection gate: off (default), detect, or quarantine. | — |
| `memory.claim_audit_disabled_projects` | list | — | Project IDs that skip the claim-audit/hallucination ingest gate. | — |
| `memory.deny_patterns` | list | — | Substring deny-list (NOT regex) that quarantines matching content at memory ingest. | — |
| `memory.provenance.replace_default_hosts` | bool | `false` | Drop the public default forges (github.com, gitlab.com, bitbucket.org, codeberg.org); only memory.provenance.forges are cloned. | — |
| `memory.provenance.forges` | list | — | Self-hosted forges for provenance clones: name, kind (github, gitlab, gitea, forgejo, git), scope_prefix, base_url, token or token_file, allowed_projects, max_repo_depth. | — |
| `memory.provenance.forges[].name` | string | per entry | A name for this forge entry, used in logs and errors. | — |
| `memory.provenance.forges[].kind` | string | per entry | The forge's software: github, gitlab, gitea, forgejo or git. An API kind is also checked through its API; git only clones. | — |
| `memory.provenance.forges[].scope_prefix` | string | per entry | Leading segments of the repository scopes this forge serves, in the normalised remote form (a port becomes its own segment, as in gitlab.corp/8443). | — |
| `memory.provenance.forges[].base_url` | string | per entry | HTTPS URL under which repositories on this forge are cloned. | — |
| `memory.provenance.forges[].token` | string | per entry | Read-only forge token; ${VAR} is expanded at load. Never written to config output. | — |
| `memory.provenance.forges[].token_file` | string | per entry | Absolute path of a file holding the token, read at daemon start, instead of token. | — |
| `memory.provenance.forges[].allowed_projects` | list | per entry | Projects that may use this forge's token. Empty: every project. | — |
| `memory.provenance.forges[].max_repo_depth` | int | per entry | Most scope segments after the prefix, from 2 to 8. 0 means 2 (owner/repo); GitLab subgroups need more. | — |

## instinct

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `instinct.enabled` | bool | `false` | Master switch for the instinct layer. | — |
| `instinct.cadence_seconds` | int | — | Extraction-worker tick interval. | — |
| `instinct.lookback_seconds` | int | — | How far back each tick scans. | — |
| `instinct.max_outcomes_per_tick` | int | — | Most step outcomes the instinct worker reads per tick. 0 means 2000. | — |
| `instinct.min_support` | int | — | Corroborating outcomes before a pattern goes active. | — |
| `instinct.active_confidence` | float | — | Confidence floor for an active instinct. | — |
| `instinct.promote_confidence` | float | — | Confidence an active instinct needs, together with promote_projects, to be promoted to a global instinct shared across projects. 0 means 0.8. | — |
| `instinct.promote_projects` | int | — | Projects that must corroborate an active instinct, together with promote_confidence, before it is promoted to a global instinct. 0 means 2. | — |
| `instinct.retire_floor` | float | — | Confidence below which an instinct is retired. 0 means 0.2. | — |
| `instinct.decay_halflife_days` | int | — | Recency half-life for confidence decay. | — |
| `instinct.model` | string | — | Model for the low-cost distillation pass that generalises instincts. Empty uses chat.model. | — |
| `instinct.dead_days` | int | — | Days without retrieval after which the memory-hygiene consumer marks a memory as a prune candidate (advisory; nothing is deleted). Read only when instinct.consumers.memory_hygiene is on. 0 means 60. | — |
| `instinct.max_evidence_age_days` | int | — | When above 0, an instinct cannot stay active or promoted once its newest corroboration is older than this many days; a newly mined instinct gets a grace period. 0 turns the check off. | — |
| `instinct.floor_min_clean_support` | int | — | Corroborations, with no contradiction, an instinct needs before its confidence is raised to floor_confidence. 0 in either floor setting turns the floor off. | — |
| `instinct.floor_confidence` | float | — | Confidence an instinct with floor_min_clean_support corroborations and no contradiction is raised to at least, before decay; mixed evidence is never raised. Both floor settings must be above 0 to take effect; keep this below active_confidence so the floor never activates an instinct by itself. | — |
| `instinct.consumers.failure_playbooks` | bool | `false` | Surface recovery instincts on failed-task views. | — |
| `instinct.consumers.architect_priors` | bool | `false` | Has no effect today: nothing feeds workflow instincts to the architect. | — |
| `instinct.consumers.memory_hygiene` | bool | `false` | Feed retrieval instincts to memory sweepers. | — |
| `instinct.consumers.application_feedback` | bool | `false` | Lets the results of applying instincts feed back into their confidence: an instinct that did not help loses confidence, and a distilled instinct needs successful applications before it graduates. Default false: applications are recorded but do not change scores. | — |
| `instinct.consumers.tool_budget` | bool | `false` | Let learned budget instincts fill an absent complexity tier (default off). | — |
| `instinct.consumers.lift_eval` | bool | `false` | Measure true instinct lift and propose retiring instincts that do not help (default off). | — |
| `instinct.consumers.retry_exploration` | bool | `false` | Show unproven recovery lessons on half of the matching step retries, against a holdout (default off). | — |
| `instinct.consumers.auto_apply.enabled` | bool | `false` | Promote high-confidence recovery instincts to a prompt-level directive (default off). | — |
| `instinct.consumers.auto_apply.min_confidence` | float | — | Confidence floor for auto-apply (default 0.85). | — |
| `instinct.consumers.auto_apply.min_clean_support` | int | — | Min clean (zero-contradiction) supports for auto-apply; 0 = off. | — |
| `instinct.consumers.auto_apply.allowed_error_classes` | list | — | Failure classes eligible for auto-apply; empty = all. | — |
| `instinct.lift.min_treatment` | int | — | Minimum applied outcomes before lift is measured (0 = 8). | — |
| `instinct.lift.min_baseline` | int | — | Minimum baseline outcomes before lift is measured (0 = 8). | — |
| `instinct.lift.margin` | float | — | Propose retirement only when lift <= -margin (0 = 0.05). | — |
| `instinct.lift.reeval_cooldown_hours` | int | — | Suppress re-proposing a rejected instinct for this many hours (0 = 168). | — |
| `instinct.lift.window_hours` | int | — | Measurement window in hours (0 = the confidence model's evidence-freshness horizon, else the decay half-life). | — |
| `instinct.admission.replay_verified` | bool | `false` | Show only lessons that replays of their source failure proved (default off). | — |
| `instinct.admission.max_replays` | int | — | Most replay tasks one judging pass starts (0 = 40). | — |

## intentjudge

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `intentjudge.refiner_model` | string | — | Model the background refiner uses. Empty uses the chat router's default; a small classifier model is enough. | — |

## mcp

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `mcp.servers[].name` | string | per entry | Unique server name in the catalog. | — |
| `mcp.servers[].transport` | string | per entry | stdio, sse, or streamable-http. | — |
| `mcp.servers[].command` | string | per entry | Subprocess executable (stdio transport). | — |
| `mcp.servers[].args` | list | per entry | Subprocess arguments (stdio transport). | — |
| `mcp.servers[].env` | map | per entry | Subprocess environment variables (stdio transport). | — |
| `mcp.servers[].url` | string | per entry | Endpoint URL (sse transport). | — |
| `mcp.servers[].allowed_tools` | list | per entry | Restrict which advertised tools appear. | — |
| `mcp.servers[].require_declared_tools` | bool | per entry | Refuse to register this server if it advertises a mutating (write/delete) tool that allowed_tools does not name. Use for third-party servers whose tool set can change under you — a later release adding a destructive tool then fails loudly instead of silently widening what agents can reach. Default false: existing expose-all servers with legitimately mutating tools keep working. | — |
| `mcp.servers[].guarded_writes` | bool | per entry | States that this server approves or limits each write itself, such as a broker with order limits. With taint_lineage enforce, its writes are then not refused after the task read outside text. Vornik cannot check the statement. | — |
| `mcp.servers[].timeout_seconds` | int | per entry | Per-request HTTP timeout in seconds (0 = 30s default). | — |
| `mcp.servers[].auth` | struct | — | How Vornik authenticates to this server: mode none\|oauth\|static\|env, with secret:// references for every credential. | — |
| `mcp.servers[].auth.mode` | string | per entry | How the daemon authenticates to this server: none (default), oauth, static (a fixed header) or env (secrets in a stdio subprocess's environment). | — |
| `mcp.servers[].auth.scopes` | list | per entry | OAuth scopes to request. Empty requests the scopes the server advertises. Mode oauth. | — |
| `mcp.servers[].auth.client_id` | string | per entry | OAuth client ID registered with the server's authorization server. Empty tries dynamic client registration. Mode oauth. | — |
| `mcp.servers[].auth.client_secret_from` | string | per entry | Secret reference (secret://…) holding the OAuth client secret, required for a confidential client. Mode oauth. | — |
| `mcp.servers[].auth.authorization_endpoint` | string | per entry | OAuth authorization endpoint, for a server that publishes no discovery metadata; set it together with token_endpoint. Mode oauth. | — |
| `mcp.servers[].auth.token_endpoint` | string | per entry | OAuth token endpoint, for a server that publishes no discovery metadata; set it together with authorization_endpoint. Mode oauth. | — |
| `mcp.servers[].auth.issuer` | string | per entry | Issuer identifier of the authorization server, for a server with manual endpoints; checked against the response (RFC 9207). Mode oauth. | — |
| `mcp.servers[].auth.iss_parameter_supported` | bool | per entry | Whether the authorization server sends iss in its authorization response (RFC 9207), for a server with manual endpoints. Mode oauth. | — |
| `mcp.servers[].auth.header` | string | per entry | Header that carries the credential. Empty means Authorization. Mode static. | — |
| `mcp.servers[].auth.value_from` | string | per entry | Secret reference (secret://…) holding the credential. Mode static. | — |
| `mcp.servers[].auth.value_prefix` | string | per entry | Text put in front of the credential, for example "Bearer ". Mode static. | — |
| `mcp.servers[].auth.env_from` | map | per entry | Environment variables for the server's subprocess, each mapped to a secret reference (secret://…). Values are resolved just before the process starts and never written to config. Mode env, stdio servers only. | — |
| `mcp.media_handles.sources` | list | — | Fully qualified names of tools whose image results (data URIs) are stashed by the daemon, so the agent handles a short reference instead of the image. | — |
| `mcp.media_handles.sinks[].tool` | string | per entry | Fully qualified name of a tool that receives stashed images, for example an email or publishing tool. | — |
| `mcp.media_handles.sinks[].html_arg` | string | per entry | Argument of the sink tool holding HTML, which is scanned for cid: references to stashed images. | — |
| `mcp.media_handles.sinks[].images_arg` | string | per entry | Argument of the sink tool that receives the images the HTML references. | — |
| `mcp.media_handles.max_bytes_per_image` | int | — | Largest image, in bytes, that is stashed. 0 means 2,000,000. | — |
| `mcp.media_handles.max_images_per_task` | int | — | Most images stashed per task. 0 means 20. | — |
| `mcp.media_handles.idle_ttl` | string | — | How long, as a duration, a task's stashed images are kept after their last use. Empty or invalid means 30m. | — |
| `mcp.agent_read_relist_interval` | string | — | How often each connected agent-namespace MCP read server is listed again, so a tool its server now marks as changing things is suspended between reloads (Go duration, 1m to 24h). Empty means 15m. Read at daemon start: a change takes a restart. | — |

## auth

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `auth.bootstrap_admins` | list | — | Channel identities (channel:external_id) auto-granted admin on first login. | — |
| `auth.external_base_url` | string | — | Public origin of the daemon (scheme://host[:port]). Required when a login provider is configured. | — |
| `auth.session.lifetime` | string | — | Fixed session expiry. | — |
| `auth.session.idle_timeout` | string | — | Cut sessions idle longer than this. | — |
| `auth.session.credential_exchange` | bool | `false` | Open POST /api/v1/auth/session, exchanging an API key for a browser session cookie. | — |
| `auth.session.allow_insecure_exchange` | bool | `false` | Permit session cookies over plaintext HTTP. Development only; a cookie in the clear is the whole session. | — |
| `auth.providers.github.client_id` | string | — | GitHub OAuth App client ID. | — |
| `auth.providers.github.client_secret` | string | — | The GitHub OAuth app's client secret. Set this or the client-secret file, not both. Redacted from any config output. | — |
| `auth.providers.github.client_secret_file` | string | — | Path to the GitHub OAuth client secret (preferred over inline). | — |
| `auth.providers.github.org` | string | — | Restrict/soft-gate login to a GitHub org. | — |
| `auth.providers.github.org_member_role` | string | — | Auto-grant role for GitHub org members on login: empty (default, no auto-grant), 'user', or 'admin'. Requires 'org' set. | — |
| `auth.providers.github.org_member_projects` | list | — | Projects an auto-granted org member (user role) receives; '*' = all projects. | — |
| `auth.providers.oidc.issuer` | string | — | The OpenID issuer's https URL, exactly as its ID tokens state it in iss; discovery is read from <issuer>/.well-known/openid-configuration. | — |
| `auth.providers.oidc.client_id` | string | — | This instance's client id at the issuer; ID tokens must name it in aud. | — |
| `auth.providers.oidc.name` | string | — | The provider's name: the login path (/auth/<name>/start) and the channel of every identity it binds, so auth.bootstrap_admins entries read <name>:<subject>. Lowercase letters, digits and hyphens; default vornikcloud. Do not change it once an owner is bound. | — |

## admin

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `admin.enabled` | bool | `true` | Turns the admin surface on. Default true: every admin page still needs an admin key, an admin session or, on a managed instance, the owner's read. Set false to hide it: every admin page then answers 404 rather than 403, so its existence is not disclosed. | — |
| `admin.allowed_keys` | list | — | Operator API keys (sk-vornik-…) that carry admin scope. Only these keys see the admin pages and may perform admin actions. | — |
| `admin.operator_key_ids` | list | — | Hash ids (first 16 hex digits of SHA-256) of the admin keys that are the operator's own; tasks they start count as the operator's for memory verification. Leave the broker's and the A2A keys out. | — |

## voice

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `voice.stt.provider` | string | — | Speech-to-text provider (whisper-local). | — |
| `voice.stt.model` | string | — | Absolute path to the STT ggml model file; its directory is mounted read-only into the sandbox. | — |
| `voice.stt.binary_path` | string | — | Ignored since 2026.9.7 (whisper-cli runs in the agent image); startup warns when set. | — |
| `voice.stt.ffmpeg_path` | string | — | Ignored since 2026.9.7 (ffmpeg runs in the agent image); startup warns when set. | — |
| `voice.stt.language_hint` | string | — | Language hint for speech recognition, as a BCP-47 tag such as "en". Empty: English. The language is not detected. | — |
| `voice.stt.threads` | int | — | Threads used for speech recognition. 0 uses the library's default. | — |
| `voice.tts.provider` | string | — | Text-to-speech provider (piper). | — |
| `voice.tts.voice` | string | — | Absolute path to the TTS voice model (.onnx, with its .onnx.json beside it); the directory is mounted read-only into the sandbox. | — |
| `voice.tts.binary_path` | string | — | Ignored since 2026.9.7 (piper runs in the agent image); startup warns when set. | — |
| `voice.tts.ffmpeg_path` | string | — | Ignored since 2026.9.7 (ffmpeg runs in the agent image); startup warns when set. | — |
| `voice.tts.speed` | float | — | Speech speed, where 1.0 is natural. 0 means 1.0. | — |
| `voice.tts.max_text_runes` | int | — | Most characters spoken in one synthesis call. 0 uses the provider's limit, about 1500. | — |
| `voice.synthetic_replies` | bool | `false` | Answer voice messages with synthesised speech (Art 50(2)). Off by default; needs synthetic_replies_ack and synthetic_replies_ack_basis. | — |
| `voice.synthetic_replies_ack` | bool | `false` | Accept that synthetic voice replies carry metadata and the ledger only (no audio watermark yet). | — |
| `voice.synthetic_replies_ack_basis` | string | — | Who accepted single-layer marking for synthetic voice replies, and why (recorded in the admin audit). | — |

## media

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `media.stage_max_bytes` | int | — | Largest raw media file staged into an agent container alongside its extraction. 0 = unbounded. | — |
| `media.inline_max_bytes` | int | — | Largest single image attached to a dispatcher chat turn. 0 = built-in default (5 MB). | — |
| `media.inline_max_bytes_total` | int | — | Combined image bytes allowed on one dispatcher chat turn. 0 = built-in default (10 MB). | — |
| `media.inline_max_images` | int | — | Most images attached to one dispatcher chat turn. 0 = built-in default (4). | — |
| `media.video.max_frames` | int | — | Most keyframes sampled from one video. 0 = extractor default (8). | — |
| `media.video.min_interval_seconds` | int | — | Shortest gap between sampled keyframes. 0 = extractor default (5). | — |

## sandbox_tools

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `sandbox_tools.max_concurrent` | int | — | Most sandbox tool runs at once; with 2 or more, one slot is reserved for voice. 0 = default (2). | — |
| `sandbox_tools.limits` | map | — | Per-feature memory limit (e.g. render: 1GiB). Features: render, pdf, image_ocr, video, audio, voice_stt, voice_tts. Absent = the feature's default. | — |
| `sandbox_tools.cpus` | map | — | Per-feature CPU share as podman --cpus takes it (e.g. video: "1.5"). Absent = the feature's default (2 for video, audio and voice_stt; 1 otherwise). | — |
| `sandbox_tools.timeouts` | map | — | Per-feature timeout in seconds (e.g. render: 120). Absent = the feature's default. | — |
| `sandbox_tools.max_input_bytes` | int | — | Largest total input of one run for EVERY feature, refused before any container starts. 0 = each feature's default (render 16 MiB, pdf 256 MiB, image_ocr 32 MiB, video 2 GiB, audio 512 MiB, voice_stt 64 MiB, voice_tts 16 MiB). | — |

## extractors

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `extractors.audio.model_path` | string | — | Absolute path to the ggml whisper model (.bin) audio extraction uses; its directory is mounted read-only into the sandbox. Empty = voice.stt.model; neither set = audio extraction not available. | — |

## tool_budget

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `tool_budget.enabled` | bool | `false` | Scales each role's tool budget by the task's complexity tier. Default false: role budgets are fixed. | — |
| `tool_budget.factors` | map | — | Multiplier on a role's base tool budget for each complexity tier. A tier left out uses its built-in multiplier. | — |
| `tool_budget.max_factor` | float | — | Highest multiplier for any tier. 0 means 2.0. | — |
| `tool_budget.autonomy_max_factor` | float | — | Highest multiplier applied to an unattended task's tool budget. 0 means 1.5. | — |
| `tool_budget.min_step_timeout_seconds` | int | — | Shortest step timeout, in seconds, after scaling, so a scaled-down task still has time to start its container and work. 0 means 300; never raises a step above its own configured timeout. | — |

## node

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `node.profile` | string | — | Role preset: all\|ui\|worker\|webhook. Default all. | — |
| `node.serve_ui` | bool | — | Mount /ui routes. | — |
| `node.serve_api` | bool | — | Mount data-plane / control endpoints. | — |
| `node.serve_webhooks` | bool | — | Mount public webhook ingress. | — |
| `node.run_workers` | bool | — | Run scheduler+executor and leader-elected singletons. | — |
| `node.relay.upstream` | string | — | Job-tier internal ingress base URL (https://host:8443). | — |
| `node.relay.client_cert` | string | — | PEM client cert for mTLS to the job tier. | — |
| `node.relay.client_key` | string | — | PEM client key for mTLS to the job tier. | — |
| `node.relay.ca` | string | — | PEM CA bundle that signed the job-tier server cert. | — |
| `node.relay.max_retries` | int | — | Bounded relay retries before 5xx to provider. 0 → 3. | — |
| `node.relay.timeout` | string | — | Per-relay-attempt timeout. Empty → 5s. | — |
| `node.relay_ingress.addr` | string | — | Listen address for the mTLS relay ingress, e.g. :8443. | — |
| `node.relay_ingress.server_cert` | string | — | PEM server cert presented to relaying webhook nodes. | — |
| `node.relay_ingress.server_key` | string | — | PEM server key for the relay ingress. | — |
| `node.relay_ingress.client_ca` | string | — | PEM CA bundle; only client certs it signed are accepted. | — |

## hosting

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `hosting.mode` | string | — | self (default), managed or marketplace. Managed hosting adds an operations listener and refuses admin-class credentials on the public listener. Marketplace (the self-hosted Marketplace image) is self hosting plus an operations listener on a loopback address only. | — |
| `hosting.operations_address` | string | — | Managed and marketplace hosting only: host:port of the operations listener. Managed: a loopback or private IP literal reachable by the control plane. Marketplace: a loopback IP literal. | — |
| `hosting.model_hosts` | list | — | Managed hosting only: bare host names of vouched model endpoints (the model gateway) that may resolve to a private address. | — |
| `hosting.image_servers` | list | — | Managed hosting only: the image's loopback MCP servers as exact 127.0.0.1:<port> or [::1]:<port> pairs; only daemon-level mcp.servers URLs may reach them. | — |
| `hosting.instance_id` | string | — | Managed hosting only: the instance's id (lowercase letters, digits, inner hyphens), named in a routed OAuth state. | — |
| `hosting.previous_admin_api_key` | string | — | Managed hosting only: during an instance_admin key rotation, the previous key (still listed in api.api_keys and admin.allowed_keys, still accepted, never for a credential operation). Written and cleared by the rotation operation; empty otherwise. | — |
| `hosting.oauth_redirect_uri` | string | — | Managed hosting only: the OAuth router's https redirect URI, under the parent domain of server.public_base_url; requires hosting.instance_id. | — |
| `hosting.backup_bucket` | string | — | Managed hosting only: the backup bucket the owner export is read from, at instances/<hosting.instance_id>/exports/, with the instance's own role. Empty: exports are not configured. | — |
| `hosting.backup_region` | string | — | Managed hosting only: the backup bucket's region; empty means storage.s3.region. | — |

## blackbox

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `blackbox.replay_safe_tools` | list | — | MCP tools allowed to run for real during a counterfactual replay (Enterprise): read-only or idempotent ones. Every other MCP tool returns a "skipped" result. A list written here replaces the built-in one; unset uses the built-in list; an empty list stubs every tool. Names may be bare or fully qualified. A configuration reload applies it. | — |
| `blackbox.chronic_failure` | struct | — | The opt-in chronic_failure trigger: fires on a lasting absolute execution failure rate, which the spike rule cannot see. | — |
| `blackbox.chronic_failure.enabled` | bool | `false` | Evaluate the chronic_failure trigger. Default false. | — |
| `blackbox.chronic_failure.threshold` | float | — | Absolute execution failure rate, over the 7-day baseline plus the last 24 hours and over the last 24 hours alone, at or above which it fires (0 = 0.30). | — |
| `blackbox.chronic_failure.min_runs` | int | — | Executions a workflow needs in the 7-day baseline plus the last 24 hours, 8 days in all (0 = 20). | — |

## bench

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `bench` | struct | — | Benchmark-instance marker and the learning study's bench-only switches. | — |
| `bench.instance` | bool | `false` | This daemon is an isolated benchmark instance. Required, with an agentbench_ database, before any bench.learning key is accepted. | — |
| `bench.learning` | struct | — | The learning study's bench-only switches. Refused on any daemon that is not a bench instance; not reloadable. | — |
| `bench.learning.trigger` | struct | — | The bench trigger: an absolute failure-rate trigger evaluated during the warm-up pass, for the blackbox arms. | — |
| `bench.learning.trigger.enabled` | bool | `false` | Evaluate the bench trigger. | — |
| `bench.learning.trigger.every` | int | — | Has no effect today. | — |
| `bench.learning.trigger.min_samples` | int | — | Runs a workflow needs before it is evaluated (0 = 5). | — |
| `bench.learning.trigger.threshold` | float | — | Failure rate at or above which a trigger is written (0 = 0.3). | — |
| `bench.learning.instinct_every` | int | — | Drive the instinct worker every N completed warm-up tasks through the bench route, instead of every instinct.cadence_seconds (0 = the clock). | — |
| `bench.learning.auto` | bool | `false` | Run the operator's generate, replay-trial and promote steps on each bench trigger, within the shipped scorecard gate. | — |

## companion

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `companion` | struct | — | Companion-endpoint settings: the OAuth surface for an org-wide Claude connector. | — |
| `companion.oauth` | struct | — | The companion endpoint as an OAuth 2.1 resource, for an org-wide Claude connector (off by default). | — |
| `companion.oauth.enabled` | bool | `false` | Serve the companion OAuth surface (discovery, registration, authorization, tokens). Needs public_url. | — |
| `companion.oauth.public_url` | string | — | The https origin a connector reaches; the issuer and the resource derive from it. | — |
| `companion.oauth.member_default` | struct | — | Enterprise: the companion key a member gets on first connect. Sign-in refuses until it is set. | — |
| `companion.oauth.member_default.project` | string | — | The project the member's key is scoped to. | — |
| `companion.oauth.member_default.workflows` | list | — | The workflows the member's key may delegate. | — |
| `companion.oauth.member_default.budget_usd` | float | — | The member key's budget in USD. | — |
| `companion.oauth.member_default.memory_read` | bool | `false` | The member's key may recall. | — |
| `companion.oauth.member_default.memory_write` | bool | `false` | The member's key may remember. | — |
| `companion.oauth.member_default.skill_read` | bool | `false` | The member's key may read knowledge skills. | — |
| `companion.oauth.member_default.default_repo_scope` | string | — | The repo scope the member's key uses when a call names none. | — |
| `companion.oauth.member_default.tools` | list | — | Offer the member's key only these companion tools (for example recall and remember); each must be one its other rights allow. Unset: every tool its rights allow. | — |
| `companion.oauth.member_default.remember_default_ttl_days` | int | — | Days a note saved with remember lasts when the call passes no ttl_days (0: the class default, 30 days for a note; at most 3650). A call's own ttl_days still wins. | — |
| `companion.oauth.member_projects` | list | — | Enterprise: more projects a member may connect an app to, each with the rights of member_default's shape. The consent page offers member_default first, then each entry the member belongs to. member_default stays required. | — |
| `companion.oauth.member_projects[].project` | string | per entry | The project the member's key is scoped to. | — |
| `companion.oauth.member_projects[].workflows` | list | per entry | The workflows the member's key may delegate. | — |
| `companion.oauth.member_projects[].budget_usd` | float | per entry | The member key's budget in USD. | — |
| `companion.oauth.member_projects[].memory_read` | bool | per entry | The member's key may recall. | — |
| `companion.oauth.member_projects[].memory_write` | bool | per entry | The member's key may remember. | — |
| `companion.oauth.member_projects[].skill_read` | bool | per entry | The member's key may read knowledge skills. | — |
| `companion.oauth.member_projects[].default_repo_scope` | string | per entry | The repo scope the member's key uses when a call names none. | — |
| `companion.oauth.member_projects[].tools` | list | per entry | Offer the member's key only these companion tools (for example recall and remember); each must be one its other rights allow. Unset: every tool its rights allow. | — |
| `companion.oauth.member_projects[].remember_default_ttl_days` | int | per entry | Days a note saved with remember lasts when the call passes no ttl_days (0: the class default, 30 days for a note; at most 3650). A call's own ttl_days still wins. | — |
| `companion.oauth.allowed_redirect_uris` | list | — | The only redirect URIs a client may register (empty: Claude's callbacks on claude.ai and claude.com, and ChatGPT's). Setting it replaces that list. | — |
| `companion.oauth.access_token_ttl` | duration | — | Lifetime of an access token (0: 1h). | — |
| `companion.oauth.refresh_token_ttl` | duration | — | Lifetime of a refresh token (0: 720h, 30 days). | — |
| `companion.oauth.redirect_presets` | list | — | Named apps whose return addresses are allowed on top of allowed_redirect_uris (or its defaults), without replacing them. Known presets: cursor, which adds cursor://anysphere.cursor-mcp/oauth/callback (Cursor also needs allow_loopback_redirects: true); home-assistant, which adds https://my.home-assistant.io/redirect/oauth. | — |
| `companion.oauth.allow_loopback_redirects` | bool | `false` | Accept http://127.0.0.1, http://[::1] and http://localhost redirects on any port, for clients that run OAuth on the user's machine (Codex, Gemini CLI, Cursor, Claude Code). Off by default; PKCE stays mandatory. | — |
| `companion.oauth.client_metadata_documents` | bool | — | Accept clients that identify themselves by the https URL of a client metadata document (CIMD; unset: on). The redirect URIs still must be in allowed_redirect_uris. | — |
| `companion.author_attribution` | bool | — | Record the API key that deposits each memory chunk, so recall, recent_memory and memory_list show its current name and filter by key id (on by default). Off stops recording, hides authorship from every result on the next request, and refuses an author_id filter; recorded ids stay. | — |

## integrations

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `integrations.allowed_hosts` | list | — | Hostnames allowed to bypass the daemon's private-range SSRF guard for operator-initiated dials: Integrations Hub probes/saves, the control-plane MCP Test probe, an operator project's MCP OAuth flow and the GitHub App API base. Empty = block all private/loopback/link-local destinations (secure default). | — |

## narrator

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `narrator.enabled` | bool | `true` | Activate the narrator worker. | — |
| `narrator.model` | string | — | Model used for narration LLM calls (cheapest tier). | — |
| `narrator.debounce` | int | — | Seconds a step-start line waits before emitting, to collapse into a fast completion. | — |
| `narrator.long_tool_threshold` | int | — | Seconds before a still-running tool call gets a heartbeat line. | — |
| `narrator.min_line_interval` | int | — | Minimum seconds between narration lines for the same execution. | — |
| `narrator.max_lines` | int | — | Per-execution narration line cap. | — |
| `narrator.max_cost_usd` | float | — | Per-execution narrator LLM spend cap in USD; switches to template-only on breach. | — |
| `narrator.chat_milestone_kinds` | list | — | Narration trigger kinds eligible for the chat push (default: step_completed, completion). | — |

## composer

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `composer.enabled` | bool | `false` | Activate the NL automation composer (wizard tier-3). | — |
| `composer.max_tier` | int | `3` | Highest composer tier allowed (2 disables free-form synthesis; 3 = full). | — |
| `composer.default_budget.daily_soft_usd` | float | `1` | Daily soft spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it logs a warning. 0 means the shipped default, 1. | — |
| `composer.default_budget.daily_hard_usd` | float | `3` | Daily hard spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it blocks new work. 0 means the shipped default, 3. | — |
| `composer.default_budget.monthly_soft_usd` | float | `15` | Monthly soft spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it logs a warning. 0 means the shipped default, 15. | — |
| `composer.default_budget.monthly_hard_usd` | float | `40` | Monthly hard spending cap, in US dollars, the automation composer writes into a project it composes when the model leaves the budget out; crossing it blocks new work. 0 means the shipped default, 40. | — |
| `composer.max_tier3_turns` | int | `10` | Per-session cap on expensive tier-3 composer turns. | — |

## identity

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `identity` | struct | — | CE identity core: user accounts, channel→account linking, key→account ownership. | — |
| `identity.enabled` | bool | `false` | Has no effect today: accounts, link codes in chat and key ownership always work, whatever is set here. | — |
| `identity.channel_compat` | string | — | Chat senders on Telegram and Slack without a linked account, or whose account lacks access. legacy (the default when unset): the channel's own allowlist still admits them, for ordinary chat. strict: refused, also while the account store does not answer. Applied by a reload. | — |
| `identity.link_code_ttl` | string | `10m` | Lifetime of an account-link code: a duration from 1m to 1h (default 10m); a value outside is not refused, the nearest of the two is used and the daemon says so. Applied by a reload, to codes issued after it. | — |
| `identity.link_code_rate_per_hour` | int | `10` | Has no effect today. Redeeming a code is limited to 10 attempts in 10 minutes for each sender; issuing has no limit of its own. | — |

## config_assistant

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `config_assistant` | struct | — | Configuration assistant: natural-language config edits filed as reviewable proposals. | — |
| `config_assistant.enabled` | bool | `false` | Turn the configuration assistant on (operator doors). Off by default. | — |
| `config_assistant.model` | string | — | Assistant model id (the file-editing loop). Empty = chat.model. | — |
| `config_assistant.judge_model` | string | — | Judge model id. Must be a different provider family from model — a same-family pair is refused. | — |
| `config_assistant.paused` | bool | `false` | Global pause: refuse every assistant request before any model call (kill switch level 1). | — |
| `config_assistant.disabled_classes` | list | — | Blast-radius classes (A, B1, B2, C, D, E) refused outright (kill switch level 3). | — |
| `config_assistant.max_output_bytes` | int | `262144` | Cap on the bytes the assistant may write into its overlay per request; exceeding it refuses the request (default 262144). | — |
| `config_assistant.max_tool_turns` | int | `40` | Per-request cap on tool-call turns in the editing loop (default 40). | — |
| `config_assistant.reasoning` | string | — | Reasoning level asked of the assistant model on every call: off, low, medium, high, xhigh or max (empty = the model's default). Lower it when assistant replies are cut off at the output-token limit. | — |
| `config_assistant.request_timeout` | string | `5m` | Per-request deadline as a duration string (default 5m). A healing candidate generation may take this plus 2m. | — |
| `config_assistant.max_concurrent_per_project` | int | `1` | Concurrent assistant requests admitted per project (default 1). | — |
| `config_assistant.class_e_daily_cap` | int | `5` | Class-E (authority) proposals allowed per credential per UTC day; refused loudly past it (default 5). | — |
| `config_assistant.auto_apply` | map | — | Per-project opt-in for auto-applying judged class A/B proposals. C, D and E never auto-apply. | — |
| `config_assistant.auto_apply[].classes` | list | per entry | Classes that may auto-apply for this project: any of A, B1, B2. | — |
| `config_assistant.consult` | struct | — | Opt-in architect consultation over A2A. Use requires a subscription; enabling creates an auditable record. | — |
| `config_assistant.consult.enabled` | bool | `false` | Opt in to architect consultation over A2A. Use requires a subscription; enabling and every use are recorded in admin_audit. | — |
| `config_assistant.consult.peer` | string | — | The a2a.peers entry to consult (the architect). Required when enabled. | — |
| `config_assistant.consult.max_question_bytes` | int | `8192` | Cap on the sanitized question sent to the peer (default 8192). | — |
| `config_assistant.consult.max_answer_bytes` | int | `32768` | Cap on the accepted peer answer (default 32768). | — |
| `config_assistant.consult.timeout` | string | `2m` | Per-consult deadline as a duration string (default 2m). | — |
| `config_assistant.chat_entrypoint` | bool | `false` | Open the chat-channel entrypoint (classes A and B2 only). The sender needs a linked account. | — |
| `config_assistant.agent_entrypoint` | bool | `false` | Let agents PROPOSE config changes (classes A and B2 only, never auto-applied, always human-reviewed). The most exposed entrypoint: an agent prompt carries third-party text. Off by default. | — |

## scraper

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `scraper.block_notify.enabled` | bool | `false` | Sends a notification when the scraper is blocked on a listed portal. Default false. | — |
| `scraper.block_notify.cooldown` | string | — | Least time, as a duration, between two block notifications for the same project and portal. Empty or invalid means 6h. | — |
| `scraper.block_notify.portals` | list | — | Hosts a block notification is sent for; a subdomain counts. Empty: none is sent. | — |
| `scraper.screenshot.max_edge_px` | int | — | Ceiling on web_screenshot's longest image edge in pixels. 0 means 4096; at most 4096. | — |
| `scraper.screenshot.max_bytes` | int | — | Ceiling on one web_screenshot image's encoded size in bytes. 0 means 5 MiB; at most 5 MiB. | — |
| `scraper.screenshot.max_tiles` | int | — | Ceiling on web_screenshot full_page tiles per call. 0 means 8; at most 8. | — |
| `scraper.screenshot.max_total_bytes` | int | — | Ceiling on all of one web_screenshot call's images together, in bytes. 0 means 16 MiB; at most 16 MiB (the agent bridge's read limit). | — |

## web

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `web.writes` | string | — | Web write-action mode: off (default), on (per-project write_allowlist), or insecure (bypass the allowlist — dev only, requires insecure_ack). | — |
| `web.insecure_ack` | bool | `false` | Must be true to activate web.writes=insecure. A deliberate second flag so the allowlist bypass cannot be enabled by a single value. | — |
| `web.submit_secret` | string | — | Daemon↔scraper web_submit capability secret attached as daemon_auth (prefer submit_secret_file). Required when web.writes is on/insecure. | `VORNIK_WEB_SUBMIT_SECRET` |
| `web.submit_secret_file` | string | — | Path to a file holding the web_submit capability secret (preferred over inline submit_secret). | — |

## broker

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `broker.writes` | string | — | Broker write-action mode: off (default; delegating a workflow that proposes writes is refused and nothing approved executes) or on (writes execute after approval in /inbox, each also gated by its MCP server's broker_write declaration). | — |
| `broker.action_timeout` | string | — | Bound on one approved write's tool call (default 60s, at most 10m). A call that times out is recorded as unknown, never retried. | — |
| `broker.standing_grants.max_days` | int | — | Longest standing grant a person may set, in days (default and ceiling 7). | — |
| `broker.standing_grants.max_uses` | int | — | Most writes one standing grant may cover (default and ceiling 20). | — |
| `broker.standing_grants.max_live_per_project` | int | — | Most live standing grants per project (default and ceiling 10). | — |

## agent_admin

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `agent_admin.enabled` | bool | — | Offer the agent admin verbs to agent admin keys on the companion endpoint. On by default: nothing is reachable without an agent admin key, which only an operator mints (vornikctl agent connect) and only after an approver device is paired (vornikctl pair-device). Set false to turn the verbs off, and with them every schedule: the agents' own, and those a broker key proposed. | — |
| `agent_admin.default_project_budget_usd` | float | — | Monthly budget of a project an agent creates (default 2). Raising a project's budget needs approval on an approver device. | — |
| `agent_admin.namespace_budget_usd` | float | — | Ceiling on the sum of an agent's project budgets until a device approves more (default 10). | — |
| `agent_admin.agent_image` | string | — | Runtime image of the roles an agent defines (default the standard agent image). | — |
| `agent_admin.private_api_hosts` | list | — | Intranet hosts an agent project's approved API or MCP server may reach on a private (RFC 1918, ULA or CGNAT 100.64.0.0/10) address. Each item is a host name or an IP literal, either with :port; an IPv6 literal takes its port in brackets. Hosts are compared without case or a trailing dot. The URL must be https, and an item with a port covers that port only. An item may instead be a mapping. host is as above. addresses lists CIDRs or addresses: every dial of the host must resolve inside them, public or private. projects lists the agent project IDs the item serves; absent, it serves every agent project, so name projects when more than one agent project exists. A listed host never reaches loopback, link-local or a metadata address, which cannot be listed. Each API or server still needs its approval on an approver device, which records the grant. Read at daemon start. Empty (the default): agent APIs and MCP servers reach public addresses only. Refused under hosting.mode managed. | — |
| `agent_admin.private_api_hosts[].host` | string | per entry | Host name or IP literal, optionally with :port (an IPv6 literal takes its port in brackets); compared without case or a trailing dot. An item written as a plain string sets only this field. | — |
| `agent_admin.private_api_hosts[].addresses` | list | per entry | CIDRs or addresses that every dial of this host must resolve inside, public or private. Not allowed for an IP-literal host, whose address is already fixed. Empty: no address pin. | — |
| `agent_admin.private_api_hosts[].projects` | list | per entry | Agent project IDs (<namespace>--<project>) this host serves. Empty: every agent project, so name the projects when more than one agent project exists. | — |
| `agent_admin.models` | list | — | Models an agent's roles may choose (empty, the default: none; every agent role runs on the global agent model). Whether each is local or remote is computed from where the chat router sends it: local only for an HTTP endpoint on a loopback or private address. A role on a remote model needs approval on an approver device, once per destination (sub-provider and endpoint host). Entries served by a command-line provider, with no route, or remote without an exact pricing.yaml entry are not offered; vornikctl doctor names them (agent_model_catalogue). | — |
| `agent_admin.models[].id` | string | per entry | The model id as the chat router routes it (e.g. qwen3:35b, google/gemini-2.5-pro). | — |
| `agent_admin.models[].good_for` | string | per entry | One plain line saying what the model is good for; describe_installation shows it to the agent. | — |
| `agent_admin.max_concurrent_tasks` | int | — | Highest maxConcurrentTasks update_project may set on an agent project (default 2, below the scheduler's default cap of 4, so one project cannot take every slot). scheduler.max_concurrent_tasks still caps all projects together. Raising a project's value needs approval on an approver device. | — |
| `agent_admin.max_role_tokens` | int | — | Highest max_tokens define_swarm may set on an agent role (default 32768). A value above the role's current one needs approval on an approver device. | — |
| `agent_admin.max_role_tool_iterations` | int | — | Highest max_tool_iterations define_swarm may set on an agent role (default 120). It caps the role's base budget; with tool_budget.enabled the executor may scale that base by up to tool_budget.max_factor. A value above the role's current one (30 when unset) needs approval on an approver device. | — |
| `agent_admin.previews_enabled` | bool | — | Offer Preview on the phone page of a workflow that waits for approval: one run on the user's data that files and sends nothing, and of which only a record without content stays. On by default; only a person with an approver device can start one, and it needs api.auth_enabled. Set false to remove it. | — |
| `agent_admin.preview_usd` | float | — | Most a preview may spend on model calls, in USD (default 0.50, at most 5). Checked before each call, so one call can pass it. A model without a price counts as 0; a preview also stops after 10 minutes. | — |
| `agent_admin.previews_per_day` | int | — | Previews an agent's namespace may have in any 24 hours, counted when they start (default 5). | — |

## github_app_registration

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `github_app_registration.app_id` | int | — | The App's numeric id, written by the console's Create GitHub App. | — |
| `github_app_registration.slug` | string | — | The App's slug on GitHub (github.com/apps/<slug>). | — |
| `github_app_registration.owner` | string | — | The account or organisation that owns the App. | — |
| `github_app_registration.html_url` | string | — | The App's page on GitHub; installing starts at <html_url>/installations/new. | — |
| `github_app_registration.api_base_url` | string | — | GitHub's REST base for the App (empty: api.github.com; GitHub Enterprise: https://<host>/api/v3). | — |
| `github_app_registration.private_key_path` | string | — | The App's private key file, written 0600 by the console. | — |
| `github_app_registration.webhook_secret_credential` | string | — | The operator credential holding this App's webhook secret (default VORNIK_GITHUB_APP_WEBHOOK_SECRET for the single block, VORNIK_GITHUB_APP_WEBHOOK_SECRET_<app_id> for a list item). | — |
| `github_app_registration.allowed_accounts` | list | — | GitHub logins (users or organisations) whose installations of this App are onboarded; empty means the App's owner only. | — |

## github_app_registrations

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `github_app_registrations[].app_id` | int | per entry | The App's numeric id, written by the console's Create GitHub App. | — |
| `github_app_registrations[].slug` | string | per entry | The App's slug on GitHub (github.com/apps/<slug>). | — |
| `github_app_registrations[].owner` | string | per entry | The account or organisation that owns the App. | — |
| `github_app_registrations[].html_url` | string | per entry | The App's page on GitHub; installing starts at <html_url>/installations/new. | — |
| `github_app_registrations[].api_base_url` | string | per entry | GitHub's REST base for the App (empty: api.github.com; GitHub Enterprise: https://<host>/api/v3). | — |
| `github_app_registrations[].private_key_path` | string | per entry | The App's private key file, written 0600 by the console. | — |
| `github_app_registrations[].webhook_secret_credential` | string | per entry | The operator credential holding this App's webhook secret (default VORNIK_GITHUB_APP_WEBHOOK_SECRET for the single block, VORNIK_GITHUB_APP_WEBHOOK_SECRET_<app_id> for a list item). | — |
| `github_app_registrations[].allowed_accounts` | list | per entry | GitHub logins (users or organisations) whose installations of this App are onboarded; empty means the App's owner only. | — |

## gateway

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `gateway.enabled` | bool | `false` | Turn the query_api gateway integration on. | `VORNIK_GATEWAY_ENABLED` |
| `gateway.address` | string | — | Base URL the daemon uses to reach the local gateway, e.g. http://127.0.0.1:8010. | `VORNIK_GATEWAY_ADDRESS` |
| `gateway.token` | string | — | Internal daemon↔gateway key-auth secret (prefer token_file). | `VORNIK_GATEWAY_TOKEN` |
| `gateway.token_file` | string | — | Path to a file holding the gateway token (preferred over inline token). | — |
| `gateway.providers` | map | — | Registered API providers the agent may call by name. | — |
| `gateway.providers[].base_path` | string | per entry | Path prefix under the gateway for this provider's routes. | — |
| `gateway.providers[].allowed_methods` | list | per entry | HTTP methods permitted; GET/HEAD always allowed, writes require writes_enabled. | — |
| `gateway.providers[].writes_enabled` | bool | per entry | When false (default) only GET/HEAD are permitted regardless of allowed_methods. When true, writes are permitted for query_api calls the operator-chat dispatcher makes directly in its own turn; whether a call executed from WITHIN a task (the agent surface) may also write is governed by the separate daemon-wide gateway.agent_writes policy (off\|user\|all) — this per-provider flag and gateway.agent_writes are AND-gated, so a write needs BOTH. With gateway.agent_writes: off (the default) task-originated writes stay read-only regardless of this flag. | — |
| `gateway.providers[].description` | string | per entry | Human/LLM-facing description of what this provider offers. | — |
| `gateway.providers[].examples` | list | per entry | Optional endpoint hints surfaced by list_apis, e.g. "/geocode/json?address= — geocode an address". Omit for APIs the model already knows. | — |
| `gateway.providers[].disclosure` | struct | — | Marks this provider as a human-facing publication surface: writes are refused unless the request body carries the AI-disclosure notice. | — |
| `gateway.providers[].disclosure.required` | bool | per entry | When true, a write to this provider is refused unless the AI-disclosure notice appears in one of content_fields. | — |
| `gateway.providers[].disclosure.content_fields` | list | per entry | Top-level JSON body keys that must contain the disclosure, e.g. ["content"]. Required when required=true. | — |
| `gateway.providers[].disclosure.paths` | list | per entry | Path prefixes this gate applies to, e.g. ["/posts", "/comments"]. Empty gates EVERY write to the provider (fail-closed). Use it to exempt non-publishing writes such as votes or follows. | — |
| `gateway.agent_writes` | string | — | Tri-state policy for query_api writes from task-executing agents: off (default; task-originated writes refused — chat-direct writes unaffected), user (permit only when the task's request-root creation_source is USER, i.e. a human-initiated tree; autonomous/scheduled/route-rooted trees stay read-only), all (any task-originated write permitted). Always AND-gated by the provider's writes_enabled and the gateway route allowlist. 'all' is broad (a prompt-injected autonomous agent can write to every writes_enabled provider) and emits a load-time warning. | `VORNIK_GATEWAY_AGENT_WRITES` |

## taint_lineage

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `taint_lineage.enforcement_mode` | string | — | Daemon-default taint-lineage enforcement for autonomous writes: off (record only, never park/refuse), advisory (default; record + flag, never park/refuse), enforce (park the opening of a change request for operator review; refuse query_api writes and connected tools that may change something, except on a server declared guarded_writes; comments and reviews are not held), judge (hold what enforce holds, and let the model in judge_model decide first; what it cannot decide is held as in enforce). Per-project overridable. Audit is always recorded regardless. Never LLM-settable. | `VORNIK_TAINT_LINEAGE_MODE` |
| `taint_lineage.judge_model` | string | — | The model that decides held writes in mode judge. It must be of another model family than the models that do the work, else every held write waits as in enforce. It receives the goal, the action and the outside text the task has read, so a remote model sends them to its provider. No default: the daemon does not start in mode judge without one. Per-project overridable. Never LLM-settable. | — |
| `taint_lineage.include_subtasks` | bool | `false` | In mode enforce or judge, also hold a task's write when only a task below it read the outside text: a delegated or routed child, or a task it called in another project. advisory marks such a write and holds nothing. Default false: outside missions such a write goes ahead unheld. Recommended for new installations that use enforce or judge. A project can switch it on for itself, not off. Restart to apply. Never LLM-settable. | — |

## missions

| Key | Type | Default | Description | Environment override |
|---|---|---|---|---|
| `missions.enabled` | bool | `false` | Run missions: long work with a goal that continues over many turns and restarts, started and steered with vornikctl mission. Default false. Restart to apply. | — |

