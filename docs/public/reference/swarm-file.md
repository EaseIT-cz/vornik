<!-- Generated from source — do not edit by hand. -->

# Swarm file reference

A swarm file (`configs/swarms/<id>.md`) declares a team of roles: each role's model, tools, limits and output contract. The keys below are the documented ones, by dotted YAML path; `[]` marks a field of each entry of a list or map.

| Key | Type | Description |
|---|---|---|
| `swarmId` | string | Unique identifier for the swarm; required. |
| `owner_project` | string | The project that owns this definition, a project copy made when one of its users edited a shared one. Only that project may reference it. |
| `copied_from` | string | The id of the shared definition this project copy was made from. |
| `displayName` | string | Human-readable name for the swarm. |
| `roles[].name` | string | Unique name for this role within the swarm; required. |
| `roles[].description` | string | One-line summary of the role's purpose, injected into the lead agent's planning prompt as part of the role catalog for adaptive workflows. |
| `roles[].count` | int | Has no effect today: each step that names the role starts one agent. |
| `roles[].suppressedGuidanceBlocks` | list | Names daemon-authored advisory guidance blocks that this role's agents should not receive, in addition to the swarm-level list. Entries must be block names, not prose; an invariant name fails the file and an unknown name produces a warning. |
| `roles[].runtimePolicy` | string | Container lifecycle for this role: ephemeral. Every step gets its own container. The older value warm is accepted and means the same. |
| `roles[].model` | string | Overrides the daemon-level LLM model for this role. Empty uses the daemon's configured model. |
| `roles[].modelFallback` | string | Names a backup model the executor switches to when the primary model fails in a model-shaped way, such as a schema or plausibility violation or an iteration-limit failure. Empty disables fallback; it is tried at most once per step, and if it also fails the most recent error is reported. |
| `roles[].modelTier` | string | Declares the capability the role needs instead of naming a model: trivial, standard, complex, coding or vision. The instance's runtime.agent_llm.tiers map resolves it to a model and fallback at load; if unmapped, the role uses the setup model. |
| `roles[].memorySearch.repoScope` | string | Limits memory-search hits to one repository scope, or to all scopes with '*'. Required whenever strictScope or authority is set. |
| `roles[].memorySearch.strictScope` | bool | When true, drops memory chunks with no repository scope, which are the migration-grace bucket. |
| `roles[].memorySearch.authority` | string | Which memory chunks search returns: any (the default) or provenance, only chunks the daemon checked against the trusted branch. |
| `roles[].memorySearch.limit` | int | Default number of memory-search hits returned when the tool call names none, and the maximum a call may request. 0 uses the tool's default. |
| `roles[].memorySearch.sourcePrefixes` | list | When set, admits only memory chunks whose source name begins with one of the listed prefixes. The daemon applies this to the role's own key, so the model cannot widen it. |
| `roles[].memorySearch.maxSensitivity` | string | Caps the sensitivity tier of memory chunks returned to this role at public, internal or confidential; empty applies no cap. Untiered chunks count as confidential unless they are provenance-verified files under the daemon's memory.public_source_prefixes, and the daemon enforces the cap on the role's key so the model cannot widen it. |
| `roles[].requiredModalities` | list | Declares what the role's work needs to perceive, such as vision for images or audio for sound. Validation rejects a primary or fallback model that lacks a declared modality; empty skips the check entirely. |
| `roles[].maxTokens` | int | Overrides the daemon-level maximum output tokens for this role. 0 uses the daemon default, or the model's model_limits entry when the role overrides the model. |
| `roles[].contextSize` | int | Overrides the daemon-level context window for this role. 0 uses the daemon default, or the model's model_limits entry when the role overrides the model. |
| `roles[].reasoning` | string | Sets how much the role's model reasons: off, low, medium, high, xhigh or max. A model may treat neighbouring levels as the same. Empty uses the model's model_limits entry, or sends no reasoning setting if none exists; each provider maps the level to its own field. |
| `roles[].reasoningBudgetTokens` | int | Caps how many tokens the role's model may spend thinking, for providers that take such a cap. Set a reasoning level with it, and keep it below maxTokens. 0 uses the model's model_limits entry, or sends no cap if none exists. |
| `roles[].systemPrompt` | string | System message for this role; when set, it replaces the agent's default role-based system prompt. The effective prompt still includes the daemon's always-on hardening prelude and any swarm rolePrelude. |
| `roles[].requiredOutputKeys` | list | Top-level JSON keys that the role's result.json must contain; the executor checks them after each step, and a missing key fails the step as INVALID_OUTPUT. An empty list disables this validation. |
| `roles[].responseFormat` | string | Constrains the role's output shape at the gateway; currently json_object enforces a parseable JSON envelope. Empty applies no constraint and leaves free-form text; an unknown value is passed to the gateway, which returns a 400 and fails the step with a descriptive error. |
| `roles[].aliases` | list | Lists alternate names that the lead's adaptive plan may use for this role; a listed alias resolves to the canonical role name instead of being rejected. Empty (the default) preserves strict name matching. |
| `roles[].shapeRetryHint` | string | Custom role-specific corrective text appended when this role's shape retry fires, in addition to the generic prior-attempt anchor and schema error. Empty uses only the generic anchor and schema error. |
| `roles[].plausibilityRules[].name` | string | Short identifier surfaced in error messages and audit output. Optional but strongly recommended; without it, violations are reported as rule[i], which makes log triage harder when a role has several rules. |
| `roles[].plausibilityRules[].when` | map | Activation condition mapping top-level result.json keys to expected literal values; the rule fires only when every entry matches. An empty map makes the rule unconditional. |
| `roles[].plausibilityRules[].require` | list | Lists top-level result.json keys that must be present and non-empty when the rule's when condition matches. Non-empty excludes null, empty strings, empty arrays and objects, and zero numbers. |
| `roles[].plausibilityRules[].warnOnly` | bool | When true, turns the rule into an advisory log entry instead of a gate that fails the step. Useful for staging a rule against historical data before enforcing it. |
| `roles[].outputSchema.version` | int | Operator-managed integer bumped when the schema's contract changes in a way consumers need to know about, such as a renamed or newly required field or tighter plausibility. Defaults to 0 and is metadata only: the daemon does not enforce monotonicity or reject version mismatches. |
| `roles[].outputSchema.type` | string | Sets the JSON type for this schema node: object, array, string, number, bool or any. Empty means any non-null value, preserving legacy bare-key behavior. |
| `roles[].outputSchema.description` | string | LLM-facing prose explaining what this schema node must contain. It is included in the provider JSON Schema and rendered as a comment above the property in the prompt skeleton. |
| `roles[].outputSchema.required` | list | Lists property names that must exist on this object. Entries are also converted into required-output-key path and type checks, including multiple paths for nested objects. |
| `roles[].outputSchema.properties` | map | Declares the nested schema for each property of an object; only meaningful when type is object. Properties not listed in required remain optional but are typed when present. |
| `roles[].outputSchema.items` | struct | Schema that every array element must satisfy; meaningful only when type is array. |
| `roles[].outputSchema.minLength` | int | Minimum length for string values. Currently only 1 is honored, rejecting an empty string through an implicit plausibility rule; other values are not enforced. |
| `roles[].outputSchema.enum` | list | Constrains a string or number to a fixed set of allowed values. It is sent to the provider in the JSON Schema and enforced by the executor's output validator on receipt; provider-side enforcement applies only where the provider honors JSON Schema. |
| `roles[].outputSchema.onViolation` | string | Defines what an out-of-enum value means: fail (the default) rejects the step as INVALID_OUTPUT and enters the shape-retry ladder, while warn logs and counts it but lets it through for a downstream fallback. Only meaningful alongside enum. |
| `roles[].outputSchema.plausibility[].name` | string | Short identifier surfaced in error messages and audit output. Optional but strongly recommended; without it, violations are reported as rule[i], which makes log triage harder when a role has several rules. |
| `roles[].outputSchema.plausibility[].when` | map | Activation condition mapping top-level result.json keys to expected literal values; the rule fires only when every entry matches. An empty map makes the rule unconditional. |
| `roles[].outputSchema.plausibility[].require` | list | Lists top-level result.json keys that must be present and non-empty when the rule's when condition matches. Non-empty excludes null, empty strings, empty arrays and objects, and zero numbers. |
| `roles[].outputSchema.plausibility[].warnOnly` | bool | When true, turns the rule into an advisory log entry instead of a gate that fails the step. Useful for staging a rule against historical data before enforcing it. |
| `roles[].injectSchemaIntoPrompt` | bool | When true, appends the output schema's rendered prose to the role's step prompt at runtime. Off by default, so adding an output schema only affects validation until this is enabled. |
| `roles[].runtime.image` | string | Container image to use for this role; required. |
| `roles[].runtime.cpu` | string | CPU limit meant for the role's container, for example "2". Recorded, but not applied today: agent containers have no CPU limit. |
| `roles[].runtime.memory` | string | Memory limit meant for the role's container, for example "4Gi". Recorded, but not applied today: runtime.agent_memory_limit in the daemon's configuration sets the limit, the same for every role. |
| `roles[].runtime.envVars` | map | Map of environment variable names to values passed to the role's container. |
| `roles[].runtime.network` | string | The container's network: empty (the daemon's runtime.default_network), daemon-only (only the daemon), egress (internet access from the container's own network; the choice for a role that needs the internet), none, or host. host shares the host's network and is refused unless the daemon runs with VORNIK_ALLOW_NETWORK_HOST set. |
| `roles[].permissions.allowedTools` | list | Lists the tools this role is allowed to use, restricting its tool set. Empty is not "none": the role gets file_read, file_write, run_shell, current_time and every MCP tool of its project. |
| `roles[].permissions.delegationAllowed` | bool | Whether this role's model may create tasks through delegatedTasks in its result. Only an explicit false denies it: the answer is refused, the model is told why and answers once more, and no task is created. Left out means allowed; from 2027.2 it will mean not allowed. A step that names delegated_workflow may start that workflow whatever this says; parallel steps, call_project and the adaptive route step are not affected. |
| `roles[].permissions.autonomousTaskCreation` | bool | Has no effect; accepted so that existing files load. What lets a role create tasks is its allowedTools list. |
| `roles[].permissions.maxDelegations` | int | Has no effect; accepted so that existing files load. The daemon's runtime.delegation_fanout_limit (default 20) limits how many tasks one task may create. |
| `leadRole` | string | The role that acts as the lead agent. Optional. |
| `rolePrelude` | string | Operator-authored text prepended to every role's system prompt in this swarm, so a shared instruction does not need to be repeated per role. It is combined with the daemon's built-in prelude and the role's own system prompt. |
| `config_assistant_enabled` | bool | Boolean per-swarm kill switch for the configuration assistant. Only an explicit false disables it; leaving it unset keeps the assistant enabled. |
| `suppressedGuidanceBlocks` | list | Names daemon-authored advisory guidance blocks that this swarm's agents should not receive, rather than accepting replacement prose. Invariant blocks cannot be listed; unknown names warn and suppress nothing. |
