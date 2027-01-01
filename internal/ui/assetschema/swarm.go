package assetschema

import (
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// Swarm schema — the curated editable surface for registry.Swarm and its
// repeating roles[] collection. The drift-guard (swarm_test.go) keeps
// both struct surfaces honest: every Swarm leaf is a field or the roles
// collection key; every SwarmRole leaf is an item field or a conscious
// ItemDeferredPaths entry.
//
// Storage split (SWARM.md = YAML frontmatter + Markdown body):
//   - Swarm displayName / leadRole / rolePrelude and all role
//     frontmatter (model, runtime, permissions, …) live in the
//     frontmatter and patch through the yaml.Node patcher.
//   - A role's systemPrompt lives in the body (## Role prompts →
//     ### <name>) and routes through ReplaceSwarmRolePrompts — hence
//     Backing: BackingBody.
//
// Deferred (still YAML-editable, tracked so they aren't "missing"):
//   - outputSchema.* + injectSchemaIntoPrompt — the structured-output
//     contract; a recursive JSON-schema shape edited as a unit.
//   - plausibilityRules — a list of conditional rule objects.
//   - runtime.envVars — a free-form string map.

// SwarmDeferredPaths are registry.Swarm top-level leaves with no form
// field: a project copy's ownership (GitHub #1225), written by the project
// user's save and never by a form, since changing it reassigns the copy.
var SwarmDeferredPaths = []string{"owner_project", "copied_from"}

// SwarmSchema returns the curated form schema for a swarm asset.
func SwarmSchema() AssetSchema {
	return markZeroChoices(AssetSchema{
		Asset: "swarm",
		Sections: []Section{
			{
				Title: "Identity",
				Fields: []Field{
					{Path: "swarmId", Label: "Swarm ID", Kind: KindString, Required: true, ReadOnly: true, Help: "Unique identifier; matches the SWARM.md filename. Renaming would orphan the file."},
					{Path: "displayName", Label: "Display name", Kind: KindString},
					{Path: "leadRole", Label: "Lead role", Kind: KindString, Help: "Name of the role that acts as the lead/planner. Must match one of the roles below."},
					{Path: "rolePrelude", Label: "Role prelude", Kind: KindString, Multiline: true, Help: "Operator text prepended to every role's system prompt (after the built-in safety prelude)."},
					{Path: "config_assistant_enabled", Label: "Configuration assistant enabled", Kind: KindBool, Advanced: true, Help: "Per-swarm assistant kill switch. Only explicit false disables; unset keeps it enabled."},
					{Path: "suppressedGuidanceBlocks", Label: "Suppressed guidance blocks", Kind: KindStringList, Advanced: true, Help: "Daemon-authored ADVISORY guidance blocks this swarm's agents should NOT receive: canonical-context, tool-budget, writing-style. A list of block names, never prompt text — to ADD guidance use the role prelude. reporting-integrity is invariant and cannot be listed: the check behind it runs whatever the prompt says, so suppressing it would remove the warning and not the rule."},
				},
			},
		},
		Collections: []Collection{
			{
				Path:       "roles",
				Singular:   "role",
				Title:      "Roles",
				Help:       "Agent roles in this swarm. Order matters for display; each role is matched by name when patching.",
				IDField:    "name",
				Ordered:    true,
				ItemSchema: swarmRoleItemSchema(),
				ItemDeferredPaths: []string{
					// Structured-output contract — recursive JSON-schema
					// shape; edited as a unit via raw YAML.
					"outputSchema.type", "outputSchema.version", "outputSchema.properties",
					"outputSchema.required", "outputSchema.enum", "outputSchema.items",
					"outputSchema.minLength", "outputSchema.plausibility",
					"outputSchema.description", "outputSchema.onViolation",
					"injectSchemaIntoPrompt",
					// Conditional plausibility rule objects.
					"plausibilityRules",
					// Free-form container env map.
					"runtime.envVars",
				},
			},
		},
	}, registry.Swarm{})
}

// swarmRoleItemSchema is the per-item form for one registry.SwarmRole.
// Field paths are relative to the role element (e.g. "runtime.image").
func swarmRoleItemSchema() AssetSchema {
	return AssetSchema{
		Asset: "swarmRole",
		Sections: []Section{
			{
				Title: "Role",
				Fields: []Field{
					{Path: "name", Label: "Name", Kind: KindString, Required: true, Help: "Unique within the swarm; the identity key for patching."},
					{Path: "description", Label: "Description", Kind: KindString, Help: "One-line summary; shown to the lead as a role catalog for adaptive workflows."},
					{Path: "count", Label: "Count", Kind: KindInt, Default: "1", Help: "Number of agents for this role."},
					{Path: "runtimePolicy", Label: "Runtime policy", Kind: KindEnum, Enum: []string{"ephemeral", "warm"}, Help: "Every step gets its own container. \"warm\" is accepted and means the same as \"ephemeral\" since 2027.1.0."},
					{Path: "aliases", Label: "Aliases", Kind: KindStringList, Help: "Alternate names the lead's plan may use that resolve to this role."},
					{Path: "suppressedGuidanceBlocks", Label: "Suppressed guidance blocks", Kind: KindStringList, Advanced: true, Help: "ADVISORY guidance blocks this role's agents should NOT receive, on top of the swarm's list: canonical-context, tool-budget, writing-style. Block names, never prompt text. Invariant blocks cannot be listed."},
				},
			},
			{
				Title: "Model",
				Fields: []Field{
					{Path: "modelTier", Label: "Model tier", Kind: KindEnum, Enum: []string{"trivial", "standard", "complex", "coding", "vision"}, Help: "What the role needs from a model, without naming one. The instance's runtime.agent_llm.tiers maps it to a model; unmapped, the setup model runs it. A Model set below wins (GitHub #880)."},
					{Path: "model", Label: "Model", Kind: KindString, Help: "Overrides the tier and the daemon model for this role. Empty = the tier's model, else the daemon default."},
					{Path: "modelFallback", Label: "Model fallback", Kind: KindString, Help: "Backup model on a model-shaped failure (schema/plausibility/iteration). Prefer a different vendor."},
					{Path: "requiredModalities", Label: "Required modalities", Kind: KindStringList, Help: "What this role must be able to PERCEIVE: text, vision, audio. Config load refuses a model or fallback that cannot — so a role whose prompt promises sight can't be pointed at a blind model. Empty = unchecked."},
					{Path: "maxTokens", Label: "Max output tokens", Kind: KindInt, Help: "0 = daemon/model default."},
					{Path: "contextSize", Label: "Context size", Kind: KindInt, Help: "0 = daemon/model default."},
					{Path: "reasoning", Label: "Reasoning", Kind: KindEnum, Enum: config.ReasoningLevels, Help: "How much the model reasons before answering. A model may treat neighbouring levels as the same; the thinking cap is the finer control. Empty = the model's model_limits default, else the model's own. Off saves output tokens; each provider maps the level to its own field (GitHub #869)."},
					{Path: "reasoningBudgetTokens", Label: "Thinking cap (tokens)", Kind: KindInt, Help: "Caps how many tokens the model may spend thinking, where the provider takes such a cap. Set a reasoning level with it, and keep it below the max output tokens. 0 = the model's model_limits default, else no cap (GitHub #1259)."},
					{Path: "responseFormat", Label: "Response format", Kind: KindString, Help: `Gateway output constraint. "json_object" enforces a parseable JSON envelope; empty = free-form.`},
				},
			},
			{
				// #550: a role-pinned retrieval policy for memory_search; the
				// daemon enforces it for the role's task key.
				Title: "Memory search",
				Fields: []Field{
					{Path: "memorySearch.repoScope", Label: "Repo scope", Kind: KindString, Help: "Limit memory_search to one repository's scope (or '*'). Required when strict scope or an authority is set."},
					{Path: "memorySearch.strictScope", Label: "Strict scope", Kind: KindBool, Help: "Drop chunks with no repo scope (the migration-grace bucket)."},
					{Path: "memorySearch.authority", Label: "Authority", Kind: KindEnum, Enum: []string{"any", "provenance"}, Help: "provenance = only design documents the daemon checked against the trusted branch. Not allowed on a role that holds run_shell."},
					{Path: "memorySearch.limit", Label: "Limit", Kind: KindInt, Help: "Default and maximum hits per search (1-20). 0 = the tool's default."},
					{Path: "memorySearch.sourcePrefixes", Label: "Source prefixes", Kind: KindStringList, Help: "Only chunks whose source path begins with one of these, e.g. docs/public/ (each ends in /). Needs a repo scope; not allowed on a role that holds run_shell."},
					{Path: "memorySearch.maxSensitivity", Label: "Max sensitivity", Kind: KindEnum, Enum: []string{"public", "internal", "confidential"}, Help: "Cap the sensitivity tier of what memory_search returns; leave unset for no cap. public = only provenance-verified files under the daemon's memory.public_source_prefixes and chunks an operator set public. A chunk with no tier counts as confidential. Needs a repo scope; not allowed on a role that holds run_shell."},
				},
			},
			{
				Title: "Prompt",
				Fields: []Field{
					// Lives in the SWARM.md body, not the frontmatter.
					{Path: "systemPrompt", Label: "System prompt", Kind: KindString, Backing: BackingBody, Help: "Role's system message. Prepended with the built-in safety prelude + the swarm rolePrelude at runtime."},
				},
			},
			{
				Title:    "Output contract",
				Advanced: true,
				Help:     "Lightweight output checks. The richer outputSchema block stays in raw YAML.",
				Fields: []Field{
					{Path: "requiredOutputKeys", Label: "Required output keys", Kind: KindStringList, Help: "Top-level result.json keys the role must emit."},
					{Path: "shapeRetryHint", Label: "Shape-retry hint", Kind: KindString, Help: "Role-specific corrective text appended when a shape retry fires."},
				},
			},
			{
				Title:    "Runtime",
				Advanced: true,
				Fields: []Field{
					{Path: "runtime.image", Label: "Container image", Kind: KindString, Help: "Image for this role's agent container."},
					{Path: "runtime.cpu", Label: "CPU limit", Kind: KindString, Help: "Recorded, not applied: agent containers have no CPU limit."},
					{Path: "runtime.memory", Label: "Memory limit", Kind: KindString, Help: "Recorded, not applied: runtime.agent_memory_limit in config.yaml limits every agent container."},
					{Path: "runtime.network", Label: "Network mode", Kind: KindEnum, Enum: []string{"daemon-only", "egress", "none", "host"}, Help: "Empty = runtime.default_network in config.yaml. egress = internet access from the container's own network. host shares the host's network and is refused unless the host sets VORNIK_ALLOW_NETWORK_HOST=1."},
				},
			},
			{
				Title:    "Permissions",
				Advanced: true,
				Fields: []Field{
					{Path: "permissions.allowedTools", Label: "Allowed tools", Kind: KindStringList, Help: "Agent runtime tools this role may use."},
					{Path: "permissions.autonomousTaskCreation", Label: "Autonomous task creation", Kind: KindBool, Help: "Has no effect. What lets a role create tasks is its list of allowed tools."},
					{Path: "permissions.delegationAllowed", Label: "Delegation allowed", Kind: KindBool, Help: "false: this role's model cannot start other tasks. Unset or true: it can. A step that names a delegated workflow may start that one in any case."},
					{Path: "permissions.maxDelegations", Label: "Max delegations", Kind: KindInt, Help: "Has no effect. The daemon limits how many tasks one task may create (delegation_fanout_limit)."},
				},
			},
		},
	}
}
