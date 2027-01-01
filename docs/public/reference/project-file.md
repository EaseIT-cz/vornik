<!-- Generated from source — do not edit by hand. -->

# Project file reference

A project file (`configs/projects/<id>.yaml`) declares one project: its swarm, workflows, memory, budget, channels and autonomy. The keys below are the documented ones, by dotted YAML path; `[]` marks a field of each entry of a list or map.

| Key | Type | Description |
|---|---|---|
| `projectId` | string | Unique identifier for the project; required. |
| `displayName` | string | Human-readable name for the project. |
| `description` | string | Operator-facing summary shown on the project's homepage; multi-line Markdown is welcome and rendered as plain text. Empty falls back to the display name or project ID. |
| `swarmId` | string | References the swarm definition this project uses; required. |
| `defaultWorkflowId` | string | Default workflow for tasks in this project; required. |
| `adaptiveCandidateWorkflows` | list | Menu of workflow IDs the lead may choose during the adaptive workflow's strict-router step. Empty keeps the legacy behaviour of honouring the lead's free-form plan; every listed ID must resolve to a known workflow or registry-load validation fails. |
| `defaultPriority` | int | Default priority for tasks, from 0 to 100; lower values are more urgent. |
| `maxConcurrentTasks` | int | Limits parallel execution within this project to this many tasks. |
| `autonomy.enabled` | bool | Allows the swarm to create tasks autonomously. |
| `autonomy.goal` | string | High-level objective the swarm lead works toward. The autonomous loop gives it to the LLM along with current project state so the lead can decide what to schedule next. |
| `autonomy.maxTasksPerHour` | int | Limits autonomous task creation to this many tasks per hour. |
| `autonomy.allowedTaskTypes` | list | Restricts the types of tasks that can be created autonomously. |
| `autonomy.requireApproval` | bool | Gates autonomous tasks for manual approval. |
| `autonomy.observe` | bool | Runs the autonomy loop without starting tasks: a tick that passes every gate records WOULD_START with the prompt it would have submitted and creates no task. Absent means false, so an existing project keeps acting. |
| `autonomy.pollInterval` | string | How often the lead evaluates the project, as a duration string. Defaults to 5m. |
| `autonomy.evaluate_timeout` | string | Bounds one autonomy evaluation tick's LLM and database work, as a Go duration string such as 5m or 15m. Defaults to 5m; allow enough time for the lead model to finish a plan, especially with slow local models. |
| `autonomy.preCheck` | string | Names a deterministic gate that runs before the autonomy LLM call and skips the tick with a reason when its conditions fail, without spending an LLM call. Empty disables the gate. |
| `autonomy.preCheckWorkflowMinDuration` | string | Wall-clock buffer the market-hours pre-check requires between now and market close; if less remains, the tick is skipped so the workflow does not run past the close. Go duration string; defaults to 12m. |
| `autonomy.preCheckAlertAfter` | int | How many consecutive ticks must find a service the pre-check needs unreachable before the operator is alerted. Absent or 0 means 2; at most 100. Ticks skipped for another reason, such as a closed market, do not count. Alerts go to steering_operator_alert. |
| `autonomy.contextFilePath` | string | Workspace-relative path the daemon reads when injecting project context into the autonomy lead's prompt. Empty keeps the default .autonomy/PROJECT_CONTEXT.md; set it to PROJECT_CONTEXT.md to use the legacy root-level path. |
| `autonomy.feeds[].slug` | string | Prompt prefix identifying this feed's tasks, written as the slug followed by a colon and a space. |
| `autonomy.feeds[].cadence` | string | Cadence for this autonomy feed, as a Go duration string such as 12h or 168h. It must be strictly positive and is validated at registry load. |
| `autonomy.userContextFilePath` | string | Workspace-relative path made available to agent containers for tasks created by a user. Empty falls back to contextFilePath; absolute paths and .. segments are rejected. |
| `autonomy.duplicateWindow` | string | Go duration controlling how long after a matching task completes before the same task type, workflow, and normalized prompt may be scheduled again. Defaults to 24h; set 0 or 0s to disable the completion-window block, while the active-task check still prevents concurrent runs. |
| `autonomy.mode` | string | Selects the autonomy tick's decision engine: llm (the default) has the lead model evaluate state and goal; cron fires goal verbatim as the task prompt each tick; backlog takes the top non-empty, uncompleted line from backlogFilePath. Unknown values are rejected at registry load; pre-checks, rate limits, budgets, and duplicateWindow still apply in every mode. |
| `autonomy.backlogFilePath` | string | Workspace-relative path of the backlog file read when mode is backlog. Empty defaults to BACKLOG.md; absolute paths and .. segments are rejected. |
| `autonomy.cronTaskType` | string | Task type assigned to tasks created by cron-mode ticks. Empty uses the first entry in allowedTaskTypes, or task when that list is empty. |
| `autonomy.workflow_id` | string | Workflow that a backlog-mode tick dispatches to. Empty falls back to the project's defaultWorkflowId; an unknown ID logs and produces a registry validation warning, and at tick time the manager skips the tick and leaves the item pending rather than using the default. |
| `missions.workflows` | list | The workflows a mission of this project may start; any other is refused. Empty allows every workflow the project can run. A workflow it starts may still hand work to others. |
| `missions.call_projects` | list | IDs of the projects that a mission's task running in this project may call with a call_project step. Empty allows none. canCallProjects here and acceptCallsFrom in the called project still apply. |
| `missions.max_open_tasks` | int | How many tasks one mission of this project may have open at a time, 1 to 5. 0 or unset means 5. |
| `missions.max_draft_rounds` | int | How many times one mission may work on the comments and failed checks of one draft it opened before each further round waits for your approval, 1 to 10. 0 or unset means 3. Needs forge.issues.open_change_requests. |
| `permissions.secrets` | list | Lists the names of secrets this project can access. |
| `permissions.allowedTools` | list | Restricts which tools the project's agents can use: a role can use a tool only when this list and its own roles[].permissions.allowedTools in the swarm file both allow it. It gives no role a tool. Entries are tool names, mcp__<server>__<tool>, mcp__<server>__* or mcp__*. Empty means no restriction by the project. memory_search, skill_fetch, current_time, tool_result_read and tool_search are never taken away. The chat assistant and missions are not roles and are not restricted by it. Before 2027.1.0 this list was not enforced. |
| `permissions.api_providers` | list | Providers (from the daemon's gateway.providers) the project may list and call with list_apis and query_api. Empty allows every provider, and the daemon logs a warning once per project. |
| `mcp.servers[].name` | string | Unique identifier for this server within the project. |
| `mcp.servers[].transport` | string | How the server is reached: stdio (a subprocess), sse or streamable-http. |
| `mcp.servers[].command` | string | The executable to run for this server, for the stdio transport only. |
| `mcp.servers[].args` | list | Command-line arguments passed to the server executable, for the stdio transport only. |
| `mcp.servers[].env` | map | Environment variables for the server subprocess, for the stdio transport only, as string key/value pairs. Values support ${VAR} expansion from the daemon's environment. |
| `mcp.servers[].url` | string | The server's endpoint URL, for the sse and streamable-http transports. |
| `mcp.servers[].allowed_tools` | list | Restricts which tools from this server are exposed to the dispatcher and agents. Empty exposes every tool the server advertises; a non-empty list exposes only the named tools, shrinking the model's tool catalogue and scoping a shared server per project. |
| `mcp.servers[].timeout_seconds` | int | Overrides the per-request HTTP timeout for this server's tool calls, in seconds, for SSE and streamable HTTP. Zero uses the 30-second default; raise it for servers with legitimately long-running tools. |
| `mcp.servers[].auth.mode` | string | How the daemon authenticates to this server: none (default), oauth, static (a fixed header) or env (secrets in a stdio subprocess's environment). |
| `mcp.servers[].auth.scopes` | list | OAuth scopes to request. Empty requests the scopes the server advertises. Mode oauth. |
| `mcp.servers[].auth.client_id` | string | OAuth client ID registered with the server's authorization server. Empty tries dynamic client registration. Mode oauth. |
| `mcp.servers[].auth.client_secret_from` | string | Secret reference (secret://…) holding the OAuth client secret, required for a confidential client. Mode oauth. |
| `mcp.servers[].auth.authorization_endpoint` | string | OAuth authorization endpoint, for a server that publishes no discovery metadata; set it together with token_endpoint. Mode oauth. |
| `mcp.servers[].auth.token_endpoint` | string | OAuth token endpoint, for a server that publishes no discovery metadata; set it together with authorization_endpoint. Mode oauth. |
| `mcp.servers[].auth.issuer` | string | Issuer identifier of the authorization server, for a server with manual endpoints; checked against the response (RFC 9207). Mode oauth. |
| `mcp.servers[].auth.iss_parameter_supported` | bool | Whether the authorization server sends iss in its authorization response (RFC 9207), for a server with manual endpoints. Mode oauth. |
| `mcp.servers[].auth.header` | string | Header that carries the credential. Empty means Authorization. Mode static. |
| `mcp.servers[].auth.value_from` | string | Secret reference (secret://…) holding the credential. Mode static. |
| `mcp.servers[].auth.value_prefix` | string | Text put in front of the credential, for example "Bearer ". Mode static. |
| `mcp.servers[].auth.env_from` | map | Environment variables for the server's subprocess, each mapped to a secret reference (secret://…). Values are resolved just before the process starts and never written to config. Mode env, stdio servers only. |
| `mcp.servers[].broker_read_only` | bool | Declares that every tool listed in allowed_tools only reads, allowing a broker workflow role to hold those listed tools and a mission of the project to call them with nobody watching. A mission may run on a remote model, whose provider then receives what the tools return. In a project an agent administers, missions ignore this key. The daemon cannot verify that an external server is read-only, so the declaration is explicit and per server; unset makes no such declaration. |
| `mcp.servers[].operator_authored` | bool | Declares that this server serves only content the operator wrote. A broker workflow may declare first_party egress only when every server in its project says so; absent means third party. |
| `mcp.servers[].broker_write` | bool | Declares that the tools in allowed_tools write and may be called by the daemon to execute a broker action approved by a human. No broker role may hold them and an agent never calls a write tool; this is mutually exclusive with broker_read_only. |
| `mcp.servers[].guarded_writes` | bool | States that this server approves or limits each write itself, such as a broker with order limits. With taint_lineage enforce, its writes are then not refused after the task read outside text. Vornik cannot check the statement. |
| `mcp.servers[].require_declared_tools` | bool | Refuses to register this server while it offers a tool that may change something and allowed_tools is empty. A subscription by name also takes the setting from the daemon's entry. |
| `mcp.servers[].account` | string | Labels the account this connection acts as, for an agent-namespace project only. Absent uses the default account; the agent load rule checks its form and refuses it in an operator project. |
| `mcp.toolRateLimits[].rps` | int | Sustained calls per second allowed to this tool. Must be above 0, together with burst, for the limit to apply. |
| `mcp.toolRateLimits[].burst` | int | Most calls to this tool the bucket can hold at once. Must be above 0, together with rps, for the limit to apply. |
| `broker` | bool | Marks this project as a broker project, which holds credentials that a front-end agent must never see. Every companion key on it is broker-only, with no memory or skills, and broker workflows run only on broker projects. |
| `apis[].name` | string | Name of this API connection, unique within the project. |
| `apis[].base_url` | string | Base URL of the API; calls are made to paths under it. |
| `apis[].auth.header` | string | Header that carries the credential from value_from. The default placement; cannot be combined with query_param. |
| `apis[].auth.query_param` | string | Query parameter that carries the credential, for older APIs that require key=. Cannot be combined with header or prefix. |
| `apis[].auth.value_from` | string | The credential, as a secret:// reference to a secret listed in permissions.secrets; injected at call time. Required when header, query_param or prefix is set. |
| `apis[].auth.prefix` | string | Text put before the credential in the header, such as "Bearer " (at most 32 characters). Header auth only. |
| `apis[].auth.oauth.authorization_endpoint` | string | URL of the provider's OAuth 2.0 authorization endpoint. |
| `apis[].auth.oauth.token_endpoint` | string | URL of the provider's OAuth 2.0 token endpoint, used for the code exchange and refresh. |
| `apis[].auth.oauth.scopes` | list | OAuth scopes to request. |
| `apis[].auth.oauth.client_id` | string | Public OAuth client ID for the app. |
| `apis[].auth.oauth.client_secret_from` | string | A secret:// reference to the OAuth client secret; empty for a public client. |
| `apis[].auth.oauth.send_resource` | bool | Whether to send the RFC 8707 resource parameter during OAuth; omitted means false. |
| `apis[].auth.oauth.authorize_params` | map | Additional string parameters sent with the OAuth authorization request. |
| `apis[].auth.oauth.token_params` | map | Additional string parameters sent with the OAuth authorization-code exchange and token refresh. |
| `apis[].auth.oauth.token_response_path` | string | Name of the object that wraps the OAuth token response. |
| `apis[].methods` | list | HTTP methods the API is approved for. |
| `apis[].writes` | bool | True exactly when methods includes anything other than GET or HEAD. Roles never call writes: a workflow proposes them and each one needs an approval. |
| `apis[].account` | string | Label of the account this API connection acts as. When absent, the default account is used. |
| `companion_push.allowed_cidrs` | list | Private address ranges, such as RFC 1918, fc00::/7, or 100.64.0.0/10, that pushes for this project's tasks may reach. Empty allows public addresses only; list the narrowest range that reaches the front agent. |
| `companion.hints` | string | The companion's just-in-time hints for this project: on (the default when empty) or off. |
| `companion.mute` | list | Catalogue ids withheld when the catalogue is served to this project's companion keys. |
| `budget.daily_soft_usd` | float | Daily warning level in USD; reaching it records a soft breach but does not block. 0 means none. |
| `budget.daily_hard_usd` | float | Daily spending cap in USD; once the day's spend reaches it, new work is blocked. 0 means no cap. |
| `budget.monthly_soft_usd` | float | Monthly warning level in USD; reaching it records a soft breach but does not block. 0 means none. |
| `budget.monthly_hard_usd` | float | Monthly spending cap in USD; once the month's spend reaches it, new work is blocked. 0 means no cap. |
| `budget.timezone` | string | IANA time zone that controls when daily and monthly budget windows reset, such as Europe/Prague. Empty defaults to UTC; an invalid zone falls back to UTC with a warning. |
| `budget.reservation_estimate_usd` | float | Per-task headroom in USD claimed against the hard cap at admission, before actual spend lands. Zero uses the package default, 1 dollar. An API key's spending cap counts each open task of the key with the same figure. For the project itself it is only meaningful when a hard cap is set, and the reservation is settled when the task ends so its real cost is what counts. |
| `budget.default_task_budget_usd` | float | Per-task lifetime cost ceiling in USD applied to every task without an explicit override. Zero disables the per-task governor; when positive, a task that reaches the ceiling is parked awaiting input, and pre-flight refuses a task whose predicted run cost alone exceeds it. |
| `budget.max_task_budget_usd` | float | Optional security ceiling in USD on per-task budget overrides. When positive, every per-task budget_usd override, including one set by an admin, is clamped to the lower of the request and this value; zero means no clamp. |
| `budget.task_soft_fraction` | float | Fraction of the effective per-task budget at which the governor emits a warn-only soft-breach signal through a notifier event, metric, and log. Zero defaults to 0.80; when set it must be greater than 0 and at most 1. |
| `chat.system_prefix` | string | Text prepended to the dispatcher's system prompt for any session whose active project is this one; newlines are preserved. Empty adds nothing. |
| `recording.llm_exchanges` | bool | When true, records every redacted request/response pair at the chat proxy, one row per model call carrying the whole conversation at that point, so a 30-iteration step stores roughly 30 times its final context. Export the recording with vornikctl execution exchanges. |
| `retention.memory_require_approval` | bool | When true, protects automatic RAG deletion for this project behind approval from a paired phone. |
| `retention.memory_idle_days` | int | Idle window in days for automatic memory deletion in approval mode; it defaults to 365 days in that mode, and a longer chunk TTL takes precedence. |
| `retention.task_llm_usage_days` | int | Days to retain per-task LLM cost history; default 90 days. |
| `retention.tool_audit_days` | int | Days to retain tool-call audit rows; default 180 days, and a shorter time is raised to the daemon's floor (180 days). |
| `retention.chat_audit_days` | int | Days to retain chat turns and their prompt bodies; default 90 days. |
| `retention.tasks_days` | int | Days to retain terminal tasks and their cascaded executions; default 60 days. |
| `retention.executions_days` | int | Days to retain terminal executions; default 60 days. |
| `retention.artifacts_days` | int | Days to retain artifact database records and files; default 60 days. |
| `retention.task_messages_days` | int | Days to retain task_messages rows independently of the parent task. Default 0 disables independent pruning, though cascade from task retention still applies; set it to trim chat history faster than terminal tasks. |
| `retention.memory_chunks_days` | int | Caps the retention of project memory chunks regardless of per-class TTL. Default 0 keeps them forever, subject only to class TTL. |
| `retention.memory_ingest_audit_days` | int | Days to retain this project's memory ingest audit. This retention is always on; zero uses the daemon default of 90 days. |
| `retention.memory_policy_eval_allow_days` | int | Days to retain allow entries in the firewall's memory policy evaluation audit trail for this project. This retention is always on; zero uses the daemon default of 30 days. |
| `retention.memory_policy_eval_block_days` | int | Days to retain block entries in the firewall's memory policy evaluation audit trail for this project. This retention is always on; zero uses the daemon default of 365 days. |
| `retention.memory_eviction_audit_days` | int | Days to retain memory eviction audit records and eviction runs for this project. This retention is always on; zero uses the daemon default of 365 days. |
| `repo_scope` | string | Default repository scope stamped on memory chunks this project produces when the task payload carries none, partitioning recall so multiple repositories do not cross-contaminate each other. Leave empty for a project that is not repository-bound, or set * to surface the corpus in every repository's recall; an explicit per-task scope always wins. |
| `dependencies[].ecosystem` | string | Package ecosystem: pip or go. npm is recognised and refused. |
| `dependencies[].lockfile` | string | Path of the lockfile within the project tree; the exact files it pins are what gets installed. For go: the module's go.sum, with go.mod beside it. |
| `dependencies[].install` | string | Refused with a validation error: dependencies are installed from the lockfile, never by an install command. |
| `rate_limit.tasks_per_minute` | int | Most tasks created for the project per minute, counted across autonomy, the dispatcher and the API. 0 means no limit. |
| `rate_limit.tasks_per_hour` | int | Most tasks created for the project per hour, counted across autonomy, the dispatcher and the API. 0 means no limit. |
| `webhooks.sources[].name` | string | Name of the source, unique within the project; deliveries are posted to /api/v1/webhooks/<project>/<name>. |
| `webhooks.sources[].secret` | string | HMAC secret the sender signs each delivery with (X-Vornik-Signature or X-Hub-Signature-256). Prefer secret_env, which keeps it out of the file. With neither, every delivery is rejected. |
| `webhooks.sources[].secret_env` | string | Name of the environment variable or stored credential holding the HMAC secret, used when secret is empty. |
| `webhooks.sources[].verify` | string | How deliveries are verified: hmac (the default) checks an HMAC-SHA256 of the body in X-Vornik-Signature or X-Hub-Signature-256; standard_webhooks checks the webhook-signature header of the Standard Webhooks scheme, which GitLab sends when the hook has a signing token (the secret is that whsec_ token), and refuses a delivery more than 5 minutes old; gitlab_token compares the X-Gitlab-Token header with the secret, for a GitLab instance that cannot sign. A token proves the sender knows the secret but, unlike a signature, not that the body is unaltered. |
| `webhooks.sources[].event_id_path` | string | Path in the event JSON to its unique id, used to drop repeated deliveries. When it resolves to nothing, the delivery header id is used, then a hash of the body. |
| `webhooks.sources[].task_type_template` | string | Task type of created tasks, with ${path} references filled from the event JSON (for example issue-${issue.number}). Empty gives "webhook event". |
| `webhooks.sources[].workflow_id` | string | Workflow for tasks the source creates. Empty uses the project's defaultWorkflowId. |
| `webhooks.sources[].priority` | int | Priority of tasks the source creates. 0 uses the project's defaultPriority. |
| `webhooks.sources[].forward_payload` | bool | When true, places the raw verified webhook body into the created task's context as {"prompt": <body>} so the agent can act on the specific event. Off by default, leaving tasks context-less and identified only by task type. |
| `webhooks.sources[].filter` | string | Gates task creation on the event JSON: ${path} matches when the path resolves to a non-empty value, and ${path}=a,b,c matches when its value is one of the listed values. A non-matching delivery is acknowledged and recorded as filtered with no task created; empty applies no filter. |
| `webhooks.sources[].allow_secrets` | bool | Opts this source out of the secret-leak Block-mode scan, for signed payloads that legitimately contain long high-entropy tokens. Off by default, so unconfigured sources keep the protection. |
| `webhooks.sources[].reply_workflow_id` | string | Workflow that answers a comment mentioning the bot without a command; its last step posts the answer in the comment's thread. Only authors with Developer standing get an answer. GitLab only: on GitHub the App channel answers mentions and this key does nothing. Empty filters such mentions, as before. |
| `webhooks.sources[].change_request_workflow_id` | string | Workflow that receives deliveries the forge classifier flags as a change request, such as an opened PR or MR, while issues use workflow_id. Empty sends every delivery to workflow_id. |
| `webhooks.sources[].ci_workflow_id` | string | Workflow that receives a completed CI run. Without it, a CI job falls through to workflow_id, the issue workflow. |
| `webhooks.sources[].require_forge_event` | bool | Drops a verified delivery that the forge classifier does not recognise as an actionable forge job, so it never creates a task without a forge_job. Use on a source that must act only on labeled issues and opened change requests. |
| `webhooks.sources[].repos` | list | Repository scope as owner/repo entries (or a GitLab group/subgroup/project path), compared case-insensitively with the delivery's repository.full_name, or for GitLab its project.path_with_namespace. Unset uses the project's forge repositories; ["*"] allows every repository, and deliveries outside the scope are filtered before classification. |
| `github_app.use_registration` | bool | Routes this project's repository through the instance's registered app and its signed binding, so the project needs no webhook secret, app fields, or repo_allowlist of its own. |
| `github_app.app_id` | int | Numeric identifier of the GitHub App. Required for outbound replies; can be 0 when only inbound handling is needed. |
| `github_app.private_key_path` | string | Filesystem path to the PEM-encoded private key downloaded from the GitHub App settings page. Required for outbound replies; empty disables outbound. |
| `github_app.installation_id` | int | GitHub App installation id for the target organization or user account. Required for outbound replies. |
| `github_app.api_base_url` | string | Overrides the GitHub REST API endpoint, for example for GitHub Enterprise. Empty defaults to https://api.github.com. |
| `github_app.auto_review_on_push` | bool | Controls whether a new commit pushed to a pull-request branch triggers a fresh review. Unset resolves to true; set false for the older quiet behaviour, with the per-PR pause command also available. |
| `github_app.review_draft_prs` | bool | Opts into automatically reviewing draft pull requests. False by default, leaving drafts unreviewed until the ready-for-review transition. |
| `github_app.webhook_secret_env` | string | Names the environment variable holding the HMAC secret used to sign every inbound webhook delivery. Required by the inbound webhook handler, which rejects every delivery when it is unset; the indirection keeps the secret out of YAML. |
| `github_app.repo_allowlist` | list | Set of owner/repo full names this channel accepts events from. Required; the defensive default denies every delivery when it is missing. |
| `github_app.task_labels` | list | Issue labels that fire the task-creation path when applied. Empty disables that path. |
| `github_app.pr_review_labels` | list | Labels that gate the pull-request-opened review-task path. Empty means every opened pull request triggers a review task; non-empty requires at least one listed label. |
| `github_app.sender_allowlist` | list | GitHub logins allowed to trigger the @-mention reply path. Empty allows EVERY login, on any installation: fill it in when others can comment on the repository. |
| `github_app.reply_workflow_id` | string | Workflow that GitHub-App-driven tasks run under, allowing GitHub interactions to use a workflow distinct from the project default. Empty falls back to the project's default workflow id. |
| `github_app.pr_review_workflow_id` | string | Workflow that pull-request-opened tasks run under, separate from the issue-task router. Empty falls back to the effective reply workflow. |
| `github_app.ci_workflow_id` | string | Workflow that a completed CI run runs under. Empty falls back to the pull-request review workflow, since a CI outcome is about code. |
| `github.use_registration` | bool | Takes the App from the instance's GitHub App registration and the installation id from its signed binding; the block then names no App fields itself. |
| `github.app_id` | int | Numeric id of the GitHub App that mints short-lived installation tokens. Tokens are minted only when app_id, installation_id and private_key_path are all set. |
| `github.installation_id` | int | Installation id of the GitHub App for the target organisation or account. |
| `github.private_key_path` | string | Path of the GitHub App's PEM private key. |
| `github.api_base_url` | string | GitHub REST API base URL, for GitHub Enterprise. Empty means https://api.github.com. |
| `github.repo` | string | Primary owner/repo for outbound work not tied to an inbound event, such as backlog-autonomy draft pull requests. Empty disables event-less outbound work; inbound flows still take their repository from the event. |
| `git.enabled` | bool | Opts this project into git-over-HTTPS access. False by default, in which case the daemon returns 404 for all git routes on the project. |
| `workspace.refresh_before_work` | bool | Opts the project into refreshing its clone before scheduled work. The clone then becomes origin's: a commit that reached only the workspace is moved off HEAD and kept in a refs/vornik/discarded ref at the next scheduled task. |
| `workspace.refresh_branch` | string | Branch to reset to during the workspace refresh. Empty uses the clone's current branch; a detached HEAD is then skipped rather than guessed. |
| `forge.provider` | string | Forge provider to use for this project: github or gitlab. Any other value is refused. |
| `forge.github.use_registration` | bool | Takes the App from the instance's GitHub App registration and the installation id from its signed binding; the block then names no App fields itself. |
| `forge.github.app_id` | int | Numeric id of the GitHub App that mints short-lived installation tokens. Tokens are minted only when app_id, installation_id and private_key_path are all set. |
| `forge.github.installation_id` | int | Installation id of the GitHub App for the target organisation or account. |
| `forge.github.private_key_path` | string | Path of the GitHub App's PEM private key. |
| `forge.github.api_base_url` | string | GitHub REST API base URL, for GitHub Enterprise. Empty means https://api.github.com. |
| `forge.github.repo` | string | Primary owner/repo for outbound work not tied to an inbound event, such as backlog-autonomy draft pull requests. Empty disables event-less outbound work; inbound flows still take their repository from the event. |
| `forge.gitlab.base_url` | string | GitLab instance URL. Empty uses https://gitlab.com; set it for a self-managed instance. Use https: over http the access token travels unencrypted, and the daemon logs a warning at start. |
| `forge.gitlab.token_env` | string | Name of the variable in the daemon's secrets that holds a project or group access token with the api and write_repository scopes. Empty uses GITLAB_TOKEN. |
| `forge.gitlab.allowed_cidrs` | list | Private address ranges the GitLab client may reach, for a self-managed instance on a private network. Every other private, loopback and link-local address stays refused. |
| `forge.gitlab.labels_on_open` | bool | Lets an issue that is opened with a label already on it start the issue workflow, when its author has the Developer role or higher. Off by default: only a label that is added to an existing issue starts one. |
| `forge.mention_handle` | string | Bot handle that comment commands are addressed to, without the leading @. Empty falls back to the forge review default handle, which is the App's own slug. |
| `forge.auto_review_on_push` | bool | Controls whether a new commit pushed to a pull-request branch triggers a fresh review. Unset falls back to the github_app spelling, then to the default of true; false keeps later pushes quiet, while the per-PR pause command remains available. |
| `forge.review_draft_prs` | bool | Whether draft pull requests are reviewed automatically. Unset falls back to github_app.review_draft_prs, then to false. |
| `forge.ci.enabled` | bool | Turns on CI run ingestion for the project. Off by default, because it needs a GitHub App permission each repository owner must accept. |
| `forge.ci.artifact_name` | string | Name of a CI artifact to download from completed runs. Empty records conclusions only; naming an artifact opts into reading its content. |
| `forge.ci.max_artifact_bytes` | int | Maximum CI artifact size in bytes accepted for download; larger artifacts are refused before reading. |
| `forge.ci.max_excerpt_bytes` | int | Maximum number of bytes of CI artifact content stored; longer content is truncated and the truncation is recorded. |
| `forge.ci.review_on_failure` | bool | Lets a failed CI run trigger a review, coalesced through the same coordinator as a push burst. |
| `forge.ci.success_workflow_id` | string | Workflow to start once per successful CI run. Empty disables the success trigger; a workflow requiring a pull request runs only for runs that have one, while a green run without one is recorded and starts nothing. |
| `forge.ci.comment_on_failure` | bool | Posts a factual status comment when a failure lands on a commit whose review is already posted and a new review would be refused. Defaults to true; false loses that signal. |
| `forge.ci.block_approval_on_failure` | bool | Withholds an APPROVE while a recorded run for the reviewed commit has failed, posting a non-gating comment naming the failing workflow instead. Defaults to true; false lets an approval reach the pull request despite failing CI. |
| `forge.ci.workflow_paths` | list | Workflow file paths whose CI runs are ingested, matched by path rather than display name. Empty records every workflow. |
| `forge.ci.trigger_workflow_paths` | list | Workflow file paths whose ingested runs may trigger actions, narrowing the runs selected by workflow_paths. Empty lets every ingested run trigger; a path excluded from ingestion cannot be made to trigger here. |
| `forge.issues.repos` | list | Repositories (owner/repo, or a GitLab project with all its groups, such as group/subgroup/project) task agents may read and write issues in, together with the project's other configured repositories. Never inferred from task input. |
| `forge.issues.labels_enabled` | bool | Lets task agents add labels from allowed_labels. Off by default. |
| `forge.issues.allowed_labels` | list | The only labels task agents may add; every requested label must be on the list. |
| `forge.issues.close_enabled` | bool | Lets task agents close an issue as a duplicate of another, with an explanation. |
| `forge.issues.writes_without_approval` | bool | Explicitly accepts that a task agent steered by untrusted issue text may label and close issues with no human approval. Every such write is refused without it. |
| `forge.issues.removable_labels` | list | The only labels forge_move_label may remove; must be a subset of allowed_labels. |
| `forge.issues.evidence_labels` | list | Labels that may be added only with a default-branch commit citing the issue; must be a subset of allowed_labels. |
| `forge.issues.comments_enabled` | bool | Lets a role post marked status comments, at most max_comments_per_run per run. |
| `forge.issues.max_comments_per_run` | int | Most status comments a role posts in one run, 1 to 500; required when comments_enabled is on. |
| `forge.issues.max_label_writes_per_run` | int | Caps label additions and moves in one run. Zero means no cap, as before this key existed; it must be set once removable_labels is configured. |
| `forge.issues.close_batches_enabled` | bool | Lets the grooming run propose issue closes as approval rows, at most max_close_proposals_per_run per run; each issue closes only when approved. This is separate from close_enabled, which controls the agents' duplicate-only close. |
| `forge.issues.max_close_proposals_per_run` | int | Most close proposals a grooming run submits, 1 to 500; required when close_batches_enabled is on. |
| `forge.issues.customer_lines_enabled` | bool | Lets the grooming run add a plain-words 'For the customer' line at the top of an open issue that has none, at most max_customer_lines_per_run per run. It never replaces a line a person wrote. |
| `forge.issues.max_customer_lines_per_run` | int | Most customer lines the grooming run adds in one run, 1 to 500; required when customer_lines_enabled is on. |
| `forge.issues.open_change_requests` | bool | Lets a mission start a task for an open, unassigned issue and lets that task open a draft pull request (on GitLab a draft merge request), when its workflow has the step forge.open_change_request. The repository is the origin of the project's clone and must be in repos. The GitHub App then needs write access to contents and pull requests there; a GitLab access token needs the Developer role and the scopes api and write_repository. The mission may also add commits and one comment to such a draft of its own, for its review comments and failed checks (on GitLab failed jobs); the App then needs read access to checks and Actions. Nothing marks the draft ready or merges it. |
| `forge.issues.max_reads_per_run` | int | Raises one task's forge read budget above the default 100 calls. Zero keeps the default of 100; the byte ceiling is unchanged. |
| `forge.issues.dry_run` | bool | Makes every issue-write tool report what it would do without writing anything, and submits no close proposal. |
| `forge.canary.floor_detections` | int | Minimum number of planted findings a canary run must detect; a run detecting fewer fails. |
| `forge.canary.ceiling_decoys` | int | Maximum number of decoy findings a canary run may flag before it fails. |
| `email.imap_host` | string | Hostname of the IMAP server used for inbound mail, for example imap.gmail.com. Required for the email channel. |
| `email.imap_port` | int | TCP port of the IMAP server. Zero defaults to 993 with TLS. |
| `email.imap_username` | string | Login username for the IMAP server. Required for the email channel. |
| `email.imap_password_env` | string | Name of the environment variable holding the IMAP login password; the daemon resolves it at boot. Required for inbound mail. |
| `email.imap_mailbox` | string | IMAP folder the channel polls for inbound mail. Empty defaults to INBOX. |
| `email.smtp_host` | string | Hostname of the SMTP server used for outbound mail, for example smtp.gmail.com. Empty disables outbound sending. |
| `email.smtp_port` | int | TCP port of the SMTP server. Zero defaults to 587 with STARTTLS. |
| `email.smtp_username` | string | Login username for the SMTP server. |
| `email.smtp_password_env` | string | Name of the environment variable holding the SMTP login password. Required for outbound mail. |
| `email.from_address` | string | From header for outbound mail. Required for outbound mail. |
| `email.sender_allowlist` | list | Filters inbound mail by full sender address or bare domain. Empty allows EVERY sender, on any installation. |
| `email.poll_interval` | string | How often the channel polls IMAP, as a Go duration string such as 60s or 2m. Empty defaults to 60s; sub-second values are accepted but discouraged. |
| `email.attachment_size_cap_bytes` | int | Refuses inbound messages whose total attachment payload exceeds this many bytes. Zero means unlimited. |
| `email.attachment_store_dir` | string | Local directory under which inbound attachment bytes are stored, with one subdirectory per Message-ID. Empty: a folder for the project under email-inbound in storage.artifacts_path. |
| `email.verify_inbound_auth` | bool | Enables checking Authentication-Results and Received-SPF headers from upstream mail relays, rejecting mail whose SPF or DKIM verdicts fail policy. False by default, which leaves inbound mail ungated by relay verdicts. |
| `email.auth_policy` | string | Selects header-authentication strictness when inbound authentication verification is enabled: relaxed (the default) rejects only an explicit SPF or DKIM failure, while strict also requires a DMARC pass, or an SPF or DKIM pass for the domain of the From address. |
| `email.trusted_auth_servers` | list | Authserv-ids whose Authentication-Results headers are trusted, typically the terminating mail relay. When set, headers stamped by any other authserv-id are ignored; when empty, every Authentication-Results header is consulted. |
| `web.write_allowlist` | list | Deny-by-default list of hosts web_submit may write to when the daemon web.writes toggle is on; empty, the default, means no writes for this project. Entries are exact hosts or label-anchored *.domain wildcards, where a wildcard covers every subdomain; apex/www equivalence is not applied and a bare * is rejected. |
| `slack.team_id` | string | The workspace ID (T...), required. Events from other workspaces sharing this app are dropped; multi-workspace installs map each workspace to its own project YAML. |
| `slack.signing_secret_env` | string | Names the environment variable holding the app's signing secret, which the daemon resolves at boot for HMAC verification. Required: an empty signing secret would accept every inbound payload, so the channel rejects it at construction. |
| `slack.bot_token_env` | string | Names the environment variable holding the workspace bot token (xoxb-...) used for outbound chat.postMessage calls. Empty disables outbound while inbound webhook reception still works. |
| `slack.channel_allowlist` | list | Filters inbound shared channels by channel ID (C...); empty denies every shared channel, with DMs exempt, unless allow_unlisted_senders restores fail-open behaviour. Set it so the bot is not exposed to unrelated channels. |
| `slack.sender_allowlist` | list | Filters inbound messages by user ID (U...); empty denies every user unless allow_unlisted_senders restores fail-open behaviour. A non-empty list rejects unknown users without consuming LLM budget. |
| `slack.allow_unlisted_senders` | bool | Restores fail-open behaviour in which empty channel or sender allowlists admit everyone. Leave false unless every member of the workspace is intentionally allowed to drive the project's dispatcher, spend its budget, and reach its tools. |
| `slack.verify_inbound_signature` | bool | Has no effect today: the Slack signature and the replay window of each inbound request are always checked, also with false. |
| `slack.post_message_rps` | int | Sets the sustained outbound message rate per workspace and channel, in messages per second. Zero uses the Tier-3 default of 1 message per second. |
| `slack.post_message_burst` | int | Sets the outbound message burst allowance per workspace and channel, as a count of messages. Zero uses the Tier-3 default burst of 1. |
| `slack.slash_command` | string | The slash command this deployment answers, such as /vornik (the default) or /helper for a differently branded instance. A leading slash is optional and added by the resolver; the value must match the command registered in the chat app's manifest, and this setting only controls which command the daemon accepts. |
| `slack.progress_signal` | bool | Controls the working-on-it placeholder that stands in for a typing indicator during a turn. Default on; unset keeps it enabled, and false opts out and accepts the silence. |
| `slack.progress_signal_gap` | string | How long a turn may run before the placeholder appears, as a Go duration such as 2s. Empty uses the channel default; raising it suppresses the placeholder for medium-length turns, and lowering it makes the bot appear busier. |
| `voice.stt.provider` | string | Has no effect today (set voice in config.yaml). Speech-to-text implementation; whisper-local is the only supported value, while deepgram and openai-whisper are accepted but ignored. Empty disables inbound transcription for the project. |
| `voice.stt.model` | string | Has no effect today (set voice in config.yaml). Provider-specific speech-recognition model: for whisper-local, a model file path or a known whisper.cpp model name such as base, small, medium, or large-v3. |
| `voice.stt.binary_path` | string | Has no effect today (set voice in config.yaml). Absolute path to the whisper.cpp main CLI binary. Empty looks up whisper-cpp, then main, on PATH. |
| `voice.stt.ffmpeg_path` | string | Has no effect today (set voice in config.yaml). Absolute path to ffmpeg, used to normalise inbound audio to the 16 kHz mono PCM that whisper.cpp expects. Empty looks up ffmpeg on PATH. |
| `voice.stt.language_hint` | string | Has no effect today (set voice in config.yaml). Optional BCP-47 language hint for the recogniser. |
| `voice.tts.provider` | string | Has no effect today (set voice in config.yaml). Text-to-speech implementation; piper is the only supported value. Empty disables outbound synthesis for the project. |
| `voice.tts.voice` | string | Has no effect today (set voice in config.yaml). Voice-model identifier; for Piper it is the .onnx file path or a name the operator's wrapper resolves. |
| `voice.tts.binary_path` | string | Has no effect today (set voice in config.yaml). Absolute path to the piper binary. Empty looks up piper on PATH. |
| `voice.tts.ffmpeg_path` | string | Has no effect today (set voice in config.yaml). Absolute path to ffmpeg, used to transcode Piper's WAV output into the channel-native audio format. Empty looks up ffmpeg on PATH. |
| `voice.tts.speed` | float | Has no effect today (set voice in config.yaml). Playback-speed multiplier; 1.0 is natural speed. Values outside 0.5-2.0 are clipped at synthesis time, and zero falls back to 1.0. |
| `voice.tts.max_text_runes` | int | Has no effect today (set voice in config.yaml). Maximum text length per synthesis call, in runes. Zero uses the provider default of 1500 runes. |
| `memory.write_channels` | list | Lists channel names (slack, telegram, github, web) that may change durable project memory from a chat, with the remember, memory_correct and memory_forget tools; empty allows none. Personal-scope writes are allowed on any listed channel, while email is not recommended because its sender authentication is not checked. |
| `memory.provenance_clone` | string | Absolute path to a daemon-only clone of the project's repository that the memory provenance verifier reads instead of the workspace and whose trusted branch the hourly sweep fetches. It must exist, be non-bare, have an origin whose normalised URL equals repo_scope, and lie outside the project workspace root; empty reads the workspace and fetches nothing. |
| `memory.provenance_branch` | string | Names the clone's trusted branch. Empty uses workspace.refresh_branch; either way the branch is checked against the clone's origin/HEAD. |
| `memory.mirror_paths` | list | Repository path prefixes, each ending in /, whose Markdown files the hourly provenance sweep ingests into this project's memory from the trusted branch and verifies by provenance. Files with a disclosure mark of never, an unreadable mark or excluded sections are kept out, and earlier versions of them leave this memory, unless mirror_marked_files is on; this requires repo_scope, and empty mirrors nothing. |
| `memory.mirror_marked_files` | bool | Also mirrors the files that disclosure marks keep out: marked never, with an unreadable mark, or with excluded sections, which are then served whole. For a project that only the repository's own team can ask, never one that answers customers. Off by default; switched off again, those files leave the memory after the next restart or when they change. |
| `memory.shared_with_namespace` | bool | Makes an agent project read and write its namespace's shared memory (<ns>--home) instead of its own. It is rendered by admin verbs and approved on the phone, and is refused for an operator project and for the home project itself. |
| `firewall.mode` | string | Project memory-firewall mode: off, advisory, enforce, or empty to inherit the daemon default. Empty or an unknown value falls through to the daemon default. |
| `taint_lineage.mode` | string | Taint-lineage mode: off, advisory, enforce, judge, or empty to inherit. Empty or unset uses the daemon default; a project file with any other value is refused. judge without a judge_model here or on the daemon runs as enforce. |
| `taint_lineage.judge_model` | string | The model that decides this project's held writes in mode judge. Empty uses the daemon's. It must be of another model family than the models that do the work, and it receives the goal, the action and the outside text. |
| `taint_lineage.include_subtasks` | bool | In mode enforce or judge, also hold a task's write when only a task below it read the outside text: a delegated or routed child, or a task it called in another project. advisory marks such a write. true here adds it to this project; false does not switch off the daemon's. Recommended for a new project with enforce or judge. |
| `verifiers` | list | List of declarative outcome checks that run after each agent step finalises; an empty list configures none. A failing verifier fails the step so the scheduler retries it. |
| `assistant.model` | string | Overrides the assistant's default model resolution. Empty falls through to the swarm lead role's model and then to the daemon default. |
| `hallucinationJudge.enabled` | bool | Runs the LLM judge on this project's finished tasks; its verdicts appear on the task. Off by default. |
| `hallucinationJudge.model` | string | Model the judge uses. Empty uses the daemon's default judge model. |
| `hallucinationJudge.prompt` | string | Judge prompt. Empty uses the built-in prompt. |
| `pedantic` | bool | When true, disables swarm recovery for every task under this project: on_fail routing goes straight to the configured terminal failure target instead of surfacing a decision checkpoint with proposed alternatives. Unset leaves recovery on, and workflow- and task-level flags can override this setting. |
| `config_assistant_enabled` | bool | Per-project kill switch for the configuration assistant. Only an explicit false disables it; absent or unparseable values leave it enabled. |
| `acceptCallsFrom` | list | Allowlist of caller project IDs that may invoke this project with a call_project step. Empty rejects all cross-project calls; ["*"] accepts any project in the tenant with a load-time warning, and entries may be exact IDs or path.Match-style globs such as "team-*". |
| `canCallProjects` | list | Outbound allowlist of project IDs this project may target with a call_project step. Empty allows any target, subject to the callee's acceptCallsFrom gate; entries may be exact IDs or path.Match-style globs, and other targets are refused. |
| `allowSpawn.templates` | list | Allowlist of templates a spawn_project step may use; a template not listed is rejected with TEMPLATE_NOT_ALLOWED. ["*"] allows any template, while an explicit list of approved templates is the recommended shape. |
| `allowSpawn.maxSpawnsPerDay` | int | Maximum number of projects this project can spawn in a rolling 24-hour window. Zero disables the per-day cap. |
| `maxCallDepth` | int | Caps inter-project call-chain depth originating from this project; the counter starts at 0 for an operator- or autonomy-created task and increases by one per call_project hop. A hop that would exceed the cap is refused with DEPTH_EXCEEDED; zero or unset uses the default of 8, and 1 forbids any further hop. |
| `lifecycle.status` | string | Lifecycle state: empty or active is the default, and archived marks the project archived. The sweeper and dispatch gates only test for archived, so any other value is treated as active. |
| `lifecycle.archivedAt` | string | Records when the operator archived the project, as an RFC3339 timestamp string parsed lazily. Zero value when the project is not archived. |
| `lifecycle.scheduledDeleteAt` | string | The time when the sweeper will hard-delete the project, set at archive time as archivedAt plus the grace period and stored as an RFC3339 string. Zero when not archived; a project past this time is wiped on the next sweeper tick. |
| `lifecycle.reason` | string | Optional free-text justification for the archive, shown in the project-detail banner so a reviewer can see why it was archived. |
| `lifecycle.archivedBy` | string | Identifies the principal that triggered the archive, such as an API key label or operator email, when the admin surface captures it. Empty when the archive path does not capture identity, such as the CLI without an admin gate. |
| `lifecycle.restrictedDeletionConfirmedBy` | string | Who confirmed, with delete-now, that the deletion may remove records under a restriction (GDPR Art 18). Written by delete-now, not by hand. Without it the deletion of a project with such records waits. |
| `backlogDeposits.maxPerTask` | int | Caps how many backlog lines a single task may append in one deposit call. Zero resolves to the package default of 10. |
| `narrator.chat_push` | bool | Opts this project's chat-originated tasks into pushing milestone narration lines back to the originating chat channel. Default false; it has no effect when no_narration is true or when the task is not chat-originated. |
| `narrator.no_narration` | bool | Suppresses the Narrated Execution worker for this project, so no narration lines are persisted or published, the story view falls back to the technical view, and chat_push is moot. Default false; it is independent of the daemon-wide narrator.enabled flag, which gates the whole worker. |
