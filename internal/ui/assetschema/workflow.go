package assetschema

import "vornik.io/vornik/internal/registry"

// Workflow schema — curated editable surface for registry.Workflow and
// its repeating steps{} MAP collection. The difference from the swarm's
// roles[] is map-key identity (KeyIsMapKey): a step's id is the YAML map
// key, not a struct field, so it's rendered/bound as a synthetic key.
//
// Storage split (WORKFLOW.md = frontmatter + body): a step's prompt is
// body-backed (## Prompts → ### <stepId>); everything else is frontmatter.
// The parser lets a frontmatter `prompt:` silently override the body, so
// the editor removes the inline key and keeps the body canonical.
//
// Deferred (still YAML-editable, tracked):
//   - terminals — end-state map; scoped out of P3 (steps editor).
//   - pedantic — *bool tri-state (nil = inherit) not expressible as a
//     true/false select.
//   - step gates / payload / params / initial_task.* — complex nested
//     blocks edited as a unit.

// WorkflowSchema returns the curated form schema for a workflow asset.
func WorkflowSchema() AssetSchema {
	return markZeroChoices(AssetSchema{
		Asset: "workflow",
		Sections: []Section{
			{
				Title: "Identity",
				Fields: []Field{
					{Path: "workflowId", Label: "Workflow ID", Kind: KindString, Required: true, ReadOnly: true, Help: "Unique identifier; matches the WORKFLOW.md filename. Renaming would orphan the file."},
					{Path: "displayName", Label: "Display name", Kind: KindString},
					{Path: "description", Label: "Description", Kind: KindString, Multiline: true, Help: "One-paragraph summary; required by the workflow-shape doctor check and shown in the picker."},
					{Path: "version", Label: "Version", Kind: KindString},
					{Path: "config_assistant_enabled", Label: "Configuration assistant enabled", Kind: KindBool, Advanced: true, Help: "Per-workflow assistant kill switch. Only explicit false disables; unset keeps it enabled."},
				},
			},
			{
				Title: "Execution",
				Fields: []Field{
					{Path: "entrypoint", Label: "Entrypoint", Kind: KindString, Required: true, Help: "The first step (or terminal) to execute. Must match a step/terminal id."},
					{Path: "maxStepVisits", Label: "Max step visits", Kind: KindInt, Default: "3", Help: "Per-step rework cap before the workflow fails."},
					{Path: "maxIterations", Label: "Max iterations", Kind: KindInt, Default: "20", Help: "Global cap on step transitions per execution."},
					{Path: "maxWallClock", Label: "Max wall-clock", Kind: KindDuration, Help: `Hard ceiling on one execution (e.g. "30m", "1h"). Empty = no cap.`},
					{Path: "cleanup_artifacts", Label: "Cleanup artifacts", Kind: KindStringList, Help: "Workspace-relative paths the executor deletes before the entrypoint runs."},
					{Path: "deliverables", Label: "Deliverables", Kind: KindStringList, Help: "File names or globs, without a folder, of the output files meant for the person who gets the result. Only these are sent; the message says how many others stay with the task. Empty = every output file is sent."},
					{Path: "context_inputs", Label: "Context inputs", Kind: KindStringList, Help: "Task context keys (such as a REST caller's --context-json) that reach this workflow's agents as a 'Task inputs' block in every step's prompt. Undeclared keys reach no agent; system keys such as prompt, args and repo_scope are refused."},
				},
			},
			{
				Title:    "Behavior",
				Advanced: true,
				Fields: []Field{
					{Path: "resume_after_children", Label: "Resume after children", Kind: KindBool, Help: "Opt a custom workflow into the strict-adaptive resume guard for delegated children."},
					{Path: "require_input_artifacts", Label: "Require input artifacts", Kind: KindBool, Help: "Reject companion delegations that arrive without input artifacts."},
					{Path: "ingest_input_artifacts", Label: "Ingest input artifacts", Kind: KindBool, Help: "Deterministically ingest the task's input artifacts into project RAG on completion."},
					{Path: "a2a.publish", Label: "Publish as A2A agent", Kind: KindBool, Help: "Make this workflow discoverable + reachable via the A2A agent endpoint."},
					// Publishing without a project binding would expose the workflow
					// under EVERY project (workflows are a global shared library), so
					// the binding belongs next to the publish toggle in the form — not
					// deferred to raw YAML.
					{Path: "a2a.projects", Label: "Publish under projects", Kind: KindStringList, Help: "Project IDs this workflow is published as an A2A agent under. Empty falls back to the project whose default workflow this is."},
					{Path: "qualityScoring.kind", Label: "Quality score kind", Kind: KindString, Help: "Optional deterministic execution-quality contract. Currently supported: pinned_case_validation."},
					{Path: "qualityScoring.producerStep", Label: "Quality producer step", Kind: KindString, Help: "Step that pins the validation case IDs before implementation."},
					{Path: "qualityScoring.verifierStep", Label: "Quality verifier step", Kind: KindString, Help: "Later step that reports a result for each pinned case ID."},
				},
			},
		},
		Collections: []Collection{
			{
				Path:        "steps",
				Singular:    "step",
				Title:       "Steps",
				Help:        "Workflow steps, keyed by id. Add / remove / rename via the id field; on_success / on_fail reference other step or terminal ids.",
				IDField:     "stepId",
				KeyIsMapKey: true,
				KeyLabel:    "Step ID",
				KeyHelp:     "The step's map key. Renaming = delete + re-add under the new key.",
				ItemSchema:  workflowStepItemSchema(),
				ItemDeferredPaths: []string{
					"gates", // []WorkflowGate — conditional transitions
					// map[string]string — a system step's outcome→target routing
					// (2026-09-01-forge-rereview-triggers-design.md §17.2). Deferred
					// with `gates` and for the same reason: the form has no editor
					// for a free-keyed map, and a half-rendered one that dropped
					// keys on save would be worse than editing the YAML.
					"on_outcome",
					"require_csv",           // []WorkflowCSV: a list of blocks, like gates (GitHub #1372)
					"payload",               // map[string]any — call_project input
					"params",                // map[string]any — spawn_project params
					"initial_task.workflow", // *WorkflowInitialTask
					"initial_task.payload",
					// parallel-step structural contract (raw-YAML-only, no form
					// field yet) — pre-existing drift, deferred here to keep the
					// schema guard green.
					"branches",    // []WorkflowBranch — parallel fan-out legs
					"join",        // consumer step the parent resumes at
					"join_policy", // all | any | quorum:<n>
					// #606 attempts and the decide join (collaborative-steps
					// design §2.1): raw-YAML-only like branches, which attempts
					// expands into; the form has no editor for either yet.
					"attempts.count", "attempts.models", "attempts.prompt",
					"attempts.role", "attempts.workflow",
					"decide.candidate", "decide.command", "decide.max_total",
					"decide.protected", "decide.timeout", "decide.verifier_role",
					// #606 cross_test (design §2.6): YAML only, like the rest of decide.
					"decide.mode", "decide.tests",
				},
			},
		},
	}, registry.Workflow{})
}

// workflowStepItemSchema is the per-item form for one registry.WorkflowStep.
// Paths are relative to the step value (the map key is the synthetic
// IDField, handled by the collection, not a field here).
func workflowStepItemSchema() AssetSchema {
	return AssetSchema{
		Asset: "workflowStep",
		Sections: []Section{
			{
				Title: "Step",
				Fields: []Field{
					{Path: "type", Label: "Type", Kind: KindString, Required: true, Help: "agent | gate | approval | plan | system | call_project | spawn_project | a2a_call | forge.post_review …"},
					{Path: "role", Label: "Role", Kind: KindString, Help: "Swarm role that performs an agent step."},
					{Path: "on_success", Label: "On success", Kind: KindString, Help: "Next step/terminal id on success."},
					{Path: "on_fail", Label: "On fail", Kind: KindString, Help: "Step/terminal id on failure. Empty = fail the execution."},
					{Path: "timeout", Label: "Timeout", Kind: KindDuration, Help: `Per-step wall-clock (e.g. "30m"). Empty = no per-step cap.`},
					{Path: "maxToolIterations", Label: "Max tool calls", Kind: KindInt, Help: "Lowers, never raises, the tool-call budget the step's role gets. Empty = the role's budget."},
				},
			},
			{
				Title: "Prompt",
				Fields: []Field{
					// Lives in the WORKFLOW.md body (## Prompts → ### id).
					{Path: "prompt", Label: "Prompt", Kind: KindString, Backing: BackingBody, Help: "Instruction for an agent step. Stored in the body; required for agent steps."},
				},
			},
			{
				Title:    "Retry",
				Advanced: true,
				Fields: []Field{
					{Path: "retry.on", Label: "Retry on", Kind: KindStringList, Help: `Step error classes worth retrying, e.g. "llm_call_failed". Empty keeps the built-in predicate; entries WIDEN it, never narrow.`},
					{Path: "retry.max_attempts", Label: "Max attempts", Kind: KindInt, Help: `0 inherits the executor default.`},
					{Path: "retry.backoff", Label: "Backoff", Kind: KindString, Help: `e.g. "5s", "exponential". Empty inherits the default.`},
					{Path: "retry.initial_delay", Label: "Initial delay", Kind: KindString, Help: `e.g. "30s". Empty inherits the default.`},
				},
			},
			{
				Title:    "Routing & handlers",
				Advanced: true,
				Help:     "Type-specific fields. Leave blank unless the step type uses them.",
				Fields: []Field{
					{Path: "handler", Label: "Handler", Kind: KindString, Help: "SystemHandler name for system-typed steps (e.g. rag.index)."},
					{Path: "maxVisits", Label: "Max visits", Kind: KindInt, Help: "Per-step visit cap, tighter than the workflow-global maxStepVisits. On the (N+1)-th entry the engine routes to on_fail. 0 = no per-step cap. Used to bound rework loopbacks (e.g. review→remediate)."},
					{Path: "delegated_workflow", Label: "Delegated workflow", Kind: KindString, Help: "Pins the workflow delegated tasks from this step run under."},
					{Path: "stage_child_artifacts", Label: "Stage child artifacts", Kind: KindBool, Help: "On a resume-after-children consumer step: stage this job's delegated children's output artifacts into artifacts/in/ (job-scoped by task lineage). For aggregating workflows like deep-research."},
					{Path: "stage_child_artifacts_include", Label: "Stage child artifacts: include glob", Kind: KindString, Help: "Optional filter on stage_child_artifacts: stage only the children's artifacts whose name matches this glob (e.g. findings-*.md). Matched against the artifact's own name, not the staged <childID>- prefix. Empty stages every artifact of each child's latest completed execution. Use it to keep response transcripts out of an aggregating step's input. A child with no matching artifact is reported under inputArtifactsSummary.empty."},
					{Path: "require_output_glob", Label: "Required output glob", Kind: KindString, Help: "Output-file contract: a file matching this glob must be freshly written during the step or it fails (one corrective retry). Prefix project/ to check the task worktree; otherwise the ephemeral staging workspace is checked."},
					{Path: "require_review_actions", Label: "Require review actions", Kind: KindBool, Help: "The file require_output_glob matched is a review: within its first 150 words it must open with a Verdict: line and a numbered ## Actions list, or No action: ship. Refused like the output contract: one corrective retry, then on_fail. A complete list that is only too long is accepted after the retry."},
					{Path: "require_tools", Label: "Required tools", Kind: KindStringList, Help: "Tool contract: each named tool must complete SUCCESSFULLY at least once during the step, or it fails (one corrective retry). The sibling of require_output_glob — it exists because prose-mandatory is not mandatory: on 2026-08-25 an agent was told in its prompt that a Jira duplicate check was mandatory, the check 401'd, and the task still reported success. Names match the qualified mcp__server__tool form or the bare tool name, like allowedTools."},
					{Path: "auth_failure_mode", Label: "On connector auth failure", Kind: KindEnum, Enum: []string{"fail", "continue"}, Help: "Whether an auth-class (HTTP 401/403) tool failure fails this step. Default fail, and it needs no declaration — a connector that loses auth degrades every workflow that touches it. Choose continue ONLY for a step that deliberately degrades across connectors (try Slack, fall back to email). It opts out of ROUTING only: the failure is still recorded, still counted by the connector_auth doctor check, and still raises the operator alert."},
					{Path: "gating_reviews", Label: "Gating reviews", Kind: KindBool, Help: "On forge.post_review: post a real APPROVE/REQUEST_CHANGES review."},
					{Path: "mask_secrets", Label: "Mask secrets", Kind: KindBool, Help: "On forge.fetch_diff: mask every secret-shaped value before any model reads the diff, and prove the mask by a rescan; fails closed (GitHub #801)."},
					{Path: "ground_findings", Label: "Ground findings", Kind: KindBool, Help: "On forge.post_review: drop findings not on an added line of the diff, or holding a secret-shaped value (GitHub #801)."},
					{Path: "check_run", Label: "Check run", Kind: KindBool, Help: "On forge.post_review: also post a 'Vornik review' check run, neutral unless check_conclusion says otherwise (GitHub #801)."},
					{Path: "check_conclusion", Label: "Check-run conclusion", Kind: KindEnum, Enum: []string{"", "from_verdict"}, Help: "Empty: neutral. from_verdict: failure when a blocker is kept, success otherwise (GitHub #801)."},
					{Path: "gather", Label: "Gather steps", Kind: KindStringList, Help: "On context.gather: the earlier steps whose messages are re-emitted for the next agent, in order (GitHub #801)."},
					{Path: "description_from", Label: "Description from step", Kind: KindString, Help: "On forge.open_change_request: the step whose result holds change_request.title and change_request.text. A mission's draft then has that title and text; without it, the draft names the issue only."},
					{Path: "independent_of", Label: "Checks the work of", Kind: KindStringList, Help: "On an agent step that checks other steps: those steps. Its role should run a model of another family than theirs; vornikctl doctor warns when it does not."},
					{Path: "cancel_on_timeout", Label: "Cancel callee on timeout", Kind: KindBool, Help: "call_project: cascade-cancel the callee on timeout."},
					{Path: "target_project", Label: "Target project", Kind: KindString, Help: "call_project: callee project id."},
					{Path: "target_workflow", Label: "Target workflow", Kind: KindString, Help: "call_project: callee workflow id."},
					{Path: "expect.schema", Label: "Expect schema", Kind: KindString, Help: "call_project: schema the result must name and match. Empty accepts any JSON object."},
					{Path: "files", Label: "Files to send", Kind: KindStringList, Help: "call_project: names of files earlier steps wrote to artifacts/out/. At most 10 files, 5 MB together."},
					{Path: "template", Label: "Template", Kind: KindString, Help: "spawn_project: project-template slug."},
					{Path: "agent_url", Label: "Agent URL", Kind: KindString, Help: "a2a_call: partner agent endpoint."},
					{Path: "api_key_env", Label: "API key env", Kind: KindString, Help: "a2a_call: env var holding the X-API-Key."},
				},
			},
		},
	}
}

// WorkflowDeferredPaths are registry.Workflow top-level leaves not given a
// structured form yet (tracked so they aren't confused with "missing").
var WorkflowDeferredPaths = []string{
	// GitHub #1225: a project copy's ownership. Written by the project
	// user's save, never by a form: changing it reassigns the copy.
	"owner_project",
	"copied_from",
	// GitHub #965: top-level daemon-tool proposals (the grooming close
	// batch), set by the housekeeping template; YAML-only, validated by the
	// loader.
	"proposes",
	// End-state map — scoped out of the P3 steps editor.
	"terminals",
	// *bool tri-state (nil = inherit project/task) — a true/false select
	// can't express "unset"; edit via raw YAML.
	"pedantic",
	// *bool with a default of true (#614 C6): an unticked checkbox removes
	// the key, which means "ingest", so a form could never set false; and a
	// confidentiality switch is YAML-only like the broker block below.
	"ingest_output_artifacts",
	// A2A answer-only egress (#614 C5, C7): what an external caller may
	// receive. A confidentiality boundary, so YAML-only like the broker block.
	"a2a.answer.artifact",
	"a2a.answer.fields",
	"a2a.answer.maxBytes",
	"a2a.answer.codeBlocks",
	// The per-key daily task quota (#617): a caller limit beside the answer
	// policy, so YAML-only too.
	"a2a.dailyQuotaPerKey",
	// Broker block (privileged-work broker design 2026-09-29) — a security
	// boundary (typed inputs, egress schema). Deliberately YAML-only: the
	// load rules reject most shapes a form could produce by accident.
	"broker.input_schema",
	"broker.egress.output",
	"broker.egress.schema",
	"broker.egress.max_bytes",
	"broker.egress.provenance",
	"broker.egress.expects_reply", // #1126
	// Additional whole-file reach (#318) stays YAML-only alongside the
	// JSON egress contract and is approved through define_workflow.
	"broker.egress.artifacts",
	"broker.proposes",
	// Agent schedules (agent-administered Vornik design §17): rendered by the
	// agent admin verbs and approved on a device, never edited in a form.
	"broker.schedule.cron",
	"broker.schedule.timezone",
	"broker.schedule.inputs",
	// #1114 part 3: the schedule's push target, approved with it.
	"broker.schedule.notify.url",
	"broker.schedule.notify.token_from",
	// Part 24 (#920): written by define_workflow, approved on the phone.
	"broker.hand_over.workflow",
	"broker.hand_over.documents",
	"broker.hand_over.inputs",
}
