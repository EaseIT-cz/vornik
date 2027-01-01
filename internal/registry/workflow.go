// Package registry provides in-memory registries for projects, swarms, and workflows.
package registry

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/quality"
	"vornik.io/vornik/internal/safepath"
	"vornik.io/vornik/internal/stepoutcome"
)

// jsonCanonical marshals v through encoding/json, which sorts map keys
// alphabetically. That makes the output deterministic and therefore
// hash-stable across processes and Go rebuilds. Pulled out so the
// Hash() behaviour is obvious at a glance.
func jsonCanonical(v any) ([]byte, error) {
	return json.Marshal(v)
}

// Hash returns a stable SHA-256-prefix hash of this workflow's content.
// Used by the executor to pin an execution to the workflow revision
// that launched it (see ExecutionState). On resume, a mismatch means
// the operator edited the YAML mid-execution and the snapshot no
// longer matches the live definition — we fail WORKFLOW_DRIFT rather
// than silently running a hybrid of old state and new structure.
//
// Relies on encoding/json sorting map keys alphabetically (stable
// since Go 1.12). The prefix is short enough to be readable in logs
// and the DB column but long enough to be injection-resistant.
// SystemHandlers lists the handler names of the workflow's system steps,
// sorted and de-duplicated, so a caller can ask what a workflow DOES without
// knowing any handler's semantics (forgeci asks whether a success-triggered
// workflow can run on a build with no pull request). Nil when there are none.
func (w *Workflow) SystemHandlers() []string {
	if w == nil || len(w.Steps) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, step := range w.Steps {
		if step.Type != "system" || step.Handler == "" || seen[step.Handler] {
			continue
		}
		seen[step.Handler] = true
		out = append(out, step.Handler)
	}
	sort.Strings(out)
	return out
}

func (w *Workflow) Hash() string {
	if w == nil {
		return ""
	}
	buf, err := jsonCanonical(w)
	if err != nil {
		// Marshalling a struct with plain fields and string-keyed maps
		// shouldn't fail. If it does, fall back to a deterministic-ish
		// fingerprint so revision pinning still catches trivial edits.
		return w.ID + ":" + w.Version
	}
	sum := sha256.Sum256(buf)
	return fmt.Sprintf("%x", sum[:8])
}

// WorkflowDescriptionMaxLen is the validator cap on the workflow
// description field. Long descriptions belong in the body of the
// WORKFLOW.md file or in a dedicated docs/ page; the YAML field
// is for a one-paragraph summary surfaced in dashboards, doctor
// reports, and the workflow picker. The cap keeps the table view
// readable and bounds the hash payload — anything longer is a
// strong signal the operator wants prose, which belongs in the
// Markdown body, not the frontmatter.
const WorkflowDescriptionMaxLen = 1024

// Workflow represents a workflow definition loaded from workflows/*.yaml
type Workflow struct {

	// ID is the unique identifier for the workflow (required)
	ID string `yaml:"workflowId" doc:"The workflow's unique identifier; required."`

	// OwnerProject names the project that owns this definition, a copy made
	// when one of its users edited a shared definition (GitHub #1225; security
	// and tenancy design, amendment 2026-12-21). Only that project may
	// reference it. CopiedFrom names the source.
	OwnerProject string `yaml:"owner_project,omitempty" doc:"The project that owns this definition, a project copy made when one of its users edited a shared one. Only that project may reference it."`
	CopiedFrom   string `yaml:"copied_from,omitempty" doc:"The id of the shared definition this project copy was made from."`
	// DisplayName is a human-readable name for the workflow
	DisplayName string `yaml:"displayName" doc:"A human-readable name for the workflow."`
	// Description is a short, free-form summary of the workflow's
	// intent. Required by the workflow_md_shape doctor check so
	// every shipped workflow carries enough context for the
	// dashboard / picker / doctor report to render meaningfully
	// without forcing the operator to crack open the Markdown
	// body. Hard-capped at WorkflowDescriptionMaxLen characters
	// — see Validate for the rationale.
	Description string `yaml:"description" doc:"A short, free-form summary of the workflow's intent, surfaced in the dashboard, picker and doctor report. It is required by the workflow_md_shape doctor check and is hard-capped in length."`
	// Version is the workflow version (for tracking)
	Version string `yaml:"version" doc:"Records the workflow version for tracking."`
	// Entrypoint is the first step to execute (required)
	Entrypoint string `yaml:"entrypoint" doc:"The ID of the first step to execute; required."`
	// Steps defines all workflow steps
	Steps map[string]WorkflowStep `yaml:"steps"`
	// Terminals define end states for the workflow
	Terminals map[string]WorkflowTerminal `yaml:"terminals"`
	// QualityScoring declares an optional deterministic execution-quality
	// contract. It is captured in WorkflowSnapshot at execution start, so a
	// later config reload cannot reinterpret already-produced evidence.
	QualityScoring *quality.ScoringPolicy `yaml:"qualityScoring,omitempty"`
	// ConfigAssistantEnabled is the configuration assistant's per-subject
	// kill switch for this workflow (design §8.2): explicit false disables;
	// absent leaves it enabled.
	ConfigAssistantEnabled *bool `yaml:"config_assistant_enabled,omitempty" doc:"Per-workflow kill switch for the configuration assistant: only an explicit false disables it, while absent leaves it enabled."`
	// ResumeAfterChildren opts a custom workflow into the strict-adaptive
	// resume guard: when a step delegates child task(s) (selected_workflow)
	// and the parent pauses on WAITING_FOR_CHILDREN, the resumed execution
	// detects the existing children and advances to the step's OnSuccess
	// (e.g. a publish step) instead of re-running the delegate. The built-in
	// `adaptive` workflow gets this implicitly; custom workflows must opt in.
	ResumeAfterChildren bool `yaml:"resume_after_children" doc:"Opts a custom workflow into the strict-adaptive resume guard: after a step delegates child tasks and the parent waits for them, the resumed execution advances to the step's on-success target instead of re-running the delegate. Built-in adaptive workflows get this implicitly."`
	// MaxStepVisits limits how many times a single step can be visited
	// before the workflow fails. Prevents infinite rework loops. Default 3.
	MaxStepVisits int `yaml:"maxStepVisits" doc:"Limits how many times a single step can be visited before the workflow fails, preventing infinite rework loops. Default 3."`
	// MaxIterations limits the total number of step transitions in the
	// workflow loop before the execution is terminated. This acts as a
	// global circuit breaker complementing the per-step MaxStepVisits.
	// Default 20.
	MaxIterations int `yaml:"maxIterations" doc:"Limits the total number of step transitions in the workflow loop before the execution is terminated, acting as a global circuit breaker. Default 20."`
	// MaxWallClock is the hard ceiling on a single execution's
	// wall-clock duration. The executor cancels the run when this
	// elapses regardless of what the agents are doing — protects
	// against agents that pass per-step timeouts but loop slowly
	// just under the watchdog's no-progress threshold for hours.
	// Go duration string (e.g. "30m", "1h"). Empty = no cap (the
	// pre-feature behaviour). The cap should be generous enough not
	// to kill legitimate long autonomous runs (researcher scrapes,
	// scout walks); 1h is a sensible global default for code/dev
	// workflows, longer for research.
	MaxWallClock string `yaml:"maxWallClock" doc:"A Go duration string, such as \"30m\" or \"1h\", setting a hard ceiling on one execution's wall-clock time; the executor cancels the run when it elapses. Empty means no cap."`
	// CleanupArtifacts lists workspace-relative paths that the
	// executor MUST delete at workflow start, before the entrypoint
	// step runs. Use this for canonical artifacts the workflow's
	// agents are supposed to OVERWRITE — when an early-failing step
	// fails to do so, a downstream step reads the prior task's stale
	// content. The defense-in-depth pre-clean closes that gap.
	//
	// Authoritative on disk; round-trips through the workflow
	// editor verbatim. The 2026-05-18 incident traced silent loss
	// of this field to the editor stripping unknown keys on save —
	// every form-driven edit zeroed it. The editor now surfaces a
	// textarea fed from this field.
	//
	// Each entry is treated as a path relative to the project
	// workspace root (effective worktree dir when worktrees are
	// active). Missing files are silently OK; per-file delete errors
	// are logged but do not fail the workflow. Paths must stay
	// inside the workspace — absolute paths and `..` traversal are
	// rejected by the cleanup helper. Glob patterns are NOT
	// expanded; list each file explicitly.
	//
	// Example:
	//   cleanup_artifacts:
	//     - artifacts/out/research.md
	//     - artifacts/out/deliverable.md
	//     - artifacts/out/summary.txt
	CleanupArtifacts []string `yaml:"cleanup_artifacts,omitempty" doc:"Lists workspace-relative paths the executor deletes at workflow start, before the entrypoint runs, so downstream steps cannot read stale output. Paths must be explicit files inside the workspace; missing files are ignored, and per-file delete errors are logged without failing the workflow."`
	// Pedantic, when set true, disables the swarm-recovery flow for
	// every task running this workflow: on_fail routing falls
	// straight through to the configured terminal failure target
	// instead of surfacing a `decision` checkpoint with proposed
	// alternatives. Wins over the project-level pedantic flag (the
	// narrower scope), but is itself overridden by the task-level
	// pedantic flag in the task payload. Pointer so an absent field
	// reads as nil (defer to project / task scope). See
	// https://docs.vornik.io §6.
	Pedantic *bool `yaml:"pedantic,omitempty" doc:"When true, disables swarm recovery for every task running this workflow: on_fail routing goes straight to the configured terminal failure target instead of surfacing a decision checkpoint. It overrides the project-level flag, but a task-level flag can override it; absent defers to project and task scope."`
	// A2A controls the agent-to-agent boundary exposure for this
	// workflow. Default-off: an existing workflow doesn't
	// accidentally become a public A2A agent on a daemon upgrade.
	// See https://docs.vornik.io
	A2A WorkflowA2A `yaml:"a2a,omitempty"`
	// RequireInputArtifacts, when true, makes inputArtifacts
	// mandatory for companion delegate() calls targeting this
	// workflow. The delegate handler rejects artifact-less
	// delegations up front — a workflow that reads exclusively
	// from context.inputArtifacts otherwise no-ops silently
	// (2026-06-05 rag-ingest incident).
	RequireInputArtifacts bool `yaml:"require_input_artifacts,omitempty" doc:"When true, makes inputArtifacts mandatory for companion delegate() calls targeting this workflow; artifact-less delegations are rejected up front."`
	// IngestInputArtifacts, when true, makes the executor ingest the
	// task's staged input artifacts DIRECTLY into project RAG memory
	// after the workflow completes — no agent in the copy loop. This
	// is the deterministic bulk-ingest path: a weak rag-ingester model
	// used to claim it had copied files it never wrote, failing the
	// run (the 2026-06 ingest incidents). With this flag the workflow
	// needs no agent step at all (entrypoint can be a terminal); the
	// `handleSuccess` ingest hook enqueues each input artifact by ID,
	// preserving repo_scope and the full ingest pipeline. Gate is
	// essential: without it, every task with uploaded attachments
	// (Telegram/email/research inputs) would be dumped into RAG.
	// ContextInputs names the task context keys this workflow's agents read
	// (GitHub #1219, agent runtime contract design §15): the executor renders
	// them into each step's user prompt as a bounded block.
	ContextInputs        []string `yaml:"context_inputs,omitempty" doc:"The task-context keys (for example a REST caller's --context-json) that reach this workflow's agents, rendered into each step's prompt as a 'Task inputs' block. Undeclared keys reach no agent. System keys (prompt, args, repo_scope and the like) are refused."`
	IngestInputArtifacts bool     `yaml:"ingest_input_artifacts,omitempty" doc:"When true, the executor ingests the task's staged input artifacts directly into project RAG memory after the workflow completes, without an agent copy step. When false or unset, this deterministic ingest does not run."`
	// IngestOutputArtifacts, when set to false, keeps the task's OUTPUT
	// artifacts out of project memory (the executor's ingestOutputArtifacts
	// skips the workflow). Absent means ingest, today's behaviour. The A2A
	// architect sets it so nothing one caller's run writes can reach the
	// next caller's retrieval (architect design §4.2 C6, #614). Read it
	// through WantsOutputIngest.
	IngestOutputArtifacts *bool `yaml:"ingest_output_artifacts,omitempty" doc:"When set to false, keeps the task's output artifacts out of project memory. Absent means ingest them, matching the default behaviour."`
	// Broker, when set, makes this a broker workflow: a front-end agent's
	// key on a broker project may run it with typed inputs, and the
	// companion returns only the declared egress document. Nil for every
	// ordinary workflow. See broker.go and https://docs.vornik.io
	// 2026-09-29-companion-privileged-work-broker-design.md.
	Broker *WorkflowBroker `yaml:"broker,omitempty"`
	// Proposes lists daemon-tool proposals: writes the daemon stages from a
	// declared output and a person approves in /inbox (GitHub #965). Only
	// daemon tools (IsDaemonBrokerTool) are allowed here, so a workflow that
	// proposes them is not a broker workflow; MCP and API writes stay in
	// broker.proposes.
	Proposes []BrokerProposal `yaml:"proposes,omitempty" since:"2026.12.1"`
	// Deliverables names the output files meant for a person (GitHub #401;
	// scheduled-notifications design §12). Read it through
	// internal/deliverables, which also decides for child tasks.
	Deliverables []string `yaml:"deliverables,omitempty" since:"2027.1.0" doc:"The output files meant for the person who gets the result, as file names or globs without a folder, such as triage-report.md or deliverable.*. Only these are attached to or listed in a message; the others stay with the task, and the message says how many there are. When no file matches, none is sent and the message says so. The list also covers the tasks this workflow delegates to. Absent means every output file is delivered."`
}

// WorkflowA2A is the per-workflow A2A protocol surface
// configuration. Operator-opt-in; default zero (no publish).
type WorkflowA2A struct {
	// Publish, when true, makes this workflow discoverable via
	// the daemon's agent card index and reachable via POST
	// /a2a/v1/agents/<project>/<workflow>/tasks. The workflow's
	// project still gates access via the existing API-key auth.
	Publish bool `yaml:"publish,omitempty" doc:"When true, makes the workflow discoverable through the daemon's agent card index and reachable through its A2A task endpoint; the workflow's project still controls access through API-key auth."`

	// Projects lists the project IDs under which this workflow is
	// published as an A2A agent. Workflows are a global shared
	// library, so publishing needs an explicit project binding —
	// without one a published workflow would appear under EVERY
	// project (a cartesian over the registry). When empty, publish
	// falls back to the project whose default workflow this is
	// (back-compat with the original default-workflow-only gate).
	Projects []string `yaml:"projects,omitempty" doc:"Lists the project IDs under which the workflow is published as an A2A agent. When empty, publishing falls back to the project whose default workflow it is."`

	// Answer, when set, is the egress policy for what an A2A caller
	// receives: only this artifact, only these keys, only from a COMPLETED
	// task, within MaxBytes, with fenced code refused or stripped.
	// Without it every OUTPUT artifact is sent (architect design §4.2 C5
	// and C7, #614).
	Answer *WorkflowA2AAnswer `yaml:"answer,omitempty"`

	// DailyQuotaPerKey is how many tasks of this workflow one caller key may
	// create per UTC day; 0 means DefaultA2ADailyQuotaPerKey (#617, federation
	// design, amendment 2026-11-06).
	DailyQuotaPerKey int `yaml:"dailyQuotaPerKey,omitempty" doc:"Sets how many tasks of this workflow one caller key may create per UTC day. 0 uses the daemon's default daily quota."`
}

// DefaultA2ADailyQuotaPerKey is twice the busiest measured A2A day (21 tasks
// from all callers, 2026-08-10 to 2026-11-04) and leaves room for the
// 12-question set.
const DefaultA2ADailyQuotaPerKey = 50

// EffectiveDailyQuotaPerKey is the per-key daily task quota in force.
func (a WorkflowA2A) EffectiveDailyQuotaPerKey() int {
	if a.DailyQuotaPerKey > 0 {
		return a.DailyQuotaPerKey
	}
	return DefaultA2ADailyQuotaPerKey
}

// WorkflowA2AAnswer is the answer-only egress policy of a published
// workflow (architect design §4.2 C5, C7).
type WorkflowA2AAnswer struct {
	// Artifact is the output file name the answer is read from (the name the
	// agent gave it, before the executor's disambiguation suffix).
	Artifact string `yaml:"artifact" doc:"Names the output file the answer is read from, using the name the agent gave it before the executor's disambiguation suffix."`
	// Fields are the only top-level keys of the artifact's JSON object sent.
	Fields []string `yaml:"fields" doc:"Lists the only top-level keys of the artifact's JSON object that are sent to the caller."`
	// MaxBytes caps the re-encoded answer; over it the caller gets nothing.
	MaxBytes int `yaml:"maxBytes" doc:"Caps the re-encoded answer in bytes; over the cap the caller receives nothing."`
	// CodeBlocks is "refuse" (the default when empty) or "strip".
	CodeBlocks string `yaml:"codeBlocks,omitempty" doc:"Sets how fenced code blocks in the answer are handled: \"refuse\" (the default when empty) or \"strip\"."`
}

// A2AAnswerReadBound is the most an answer artifact may hold before it is
// parsed; it matches the stream's inline answer budget.
const A2AAnswerReadBound = 64 * 1024

// validateA2AAnswer refuses a policy the stream could not enforce as written.
func (w *Workflow) validateA2AAnswer(filename string) error {
	if w.A2A.DailyQuotaPerKey < 0 {
		return WorkflowValidationError{File: filename, Field: "a2a.dailyQuotaPerKey", Message: "dailyQuotaPerKey must be 0 (the default) or more"}
	}
	a := w.A2A.Answer
	if a == nil {
		return nil
	}
	bad := func(field, msg string) error {
		return WorkflowValidationError{File: filename, Field: "a2a.answer." + field, Message: msg}
	}
	if a.Artifact == "" || strings.ContainsAny(a.Artifact, `/\`) || !strings.HasSuffix(a.Artifact, ".json") {
		return bad("artifact", "artifact must be a bare .json file name")
	}
	if len(a.Fields) == 0 {
		return bad("fields", "fields must list at least one key")
	}
	seen := map[string]bool{}
	for _, f := range a.Fields {
		if f == "" || seen[f] {
			return bad("fields", "fields must be non-empty and unique")
		}
		seen[f] = true
	}
	if a.MaxBytes <= 0 || a.MaxBytes > A2AAnswerReadBound {
		return bad("maxBytes", fmt.Sprintf("maxBytes must be between 1 and %d", A2AAnswerReadBound))
	}
	switch a.CodeBlocks {
	case "", "refuse", "strip":
	default:
		return bad("codeBlocks", `codeBlocks must be "refuse" or "strip"`)
	}
	return nil
}

// validStepTypes are the step types a workflow may use. The validation
// error lists them from this table, so the two cannot drift (GitHub #1121:
// the message had left out decide). a2a_call shipped 2026-05-25 (A2A Phase
// B); system powers document-ingest (B-7).
var validStepTypes = map[string]bool{
	"agent": true, "gate": true, "approval": true, "plan": true, "call_project": true,
	"spawn_project": true, "a2a_call": true, "system": true, "parallel": true, "decide": true,
}

// validStepTypeList is validStepTypes, sorted and comma-separated.
func validStepTypeList() string {
	names := make([]string, 0, len(validStepTypes))
	for n := range validStepTypes {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// WorkflowStep represents a single step in a workflow
type WorkflowStep struct {
	// Type is the step type (required); validStepTypes lists them.
	Type string `yaml:"type" doc:"The step type, required: agent, gate, approval, plan, call_project, spawn_project, a2a_call, system, parallel or decide."`
	// Role specifies which swarm role performs this step (for agent type)
	Role string `yaml:"role" doc:"Names the swarm role that performs this step when type is agent."`
	// Prompt is the instruction given to the agent
	Prompt string `yaml:"prompt" doc:"The instruction given to the agent for this step."`
	// MaxToolIterations lowers, never raises, the tool-call budget the step's
	// role would get (VORNIK_MAX_TOOL_ITERATIONS); zero means unset
	// (GitHub #953, dynamic-tool-budget-design.md §15).
	MaxToolIterations int `yaml:"maxToolIterations,omitempty" doc:"Lowers, but never raises, the step role's tool-call budget, in tool calls; zero or unset leaves the role's configured budget unchanged."`
	// OnSuccess is the next step to transition to on success
	OnSuccess string `yaml:"on_success" doc:"Names the next step to transition to when the step succeeds."`
	// OnFail is the step to transition to when the agent fails.
	// If empty, a failure causes the entire execution to fail.
	OnFail string `yaml:"on_fail" doc:"Names the step to transition to when the agent fails. If empty, the failure fails the entire execution."`
	// Gates define conditional transitions
	Gates []WorkflowGate `yaml:"gates"`

	// OnOutcome routes a SYSTEM step on the outcome its handler reported,
	// mapping that outcome to a step or terminal.
	//
	// Gates cannot do this and look as though they should: they work by
	// injecting their conditions into an AGENT's prompt so the model emits
	// matching JSON (buildGatePromptSuffix). A system step has no prompt and
	// no model, so a `gates:` block on one silently never matches — which is
	// how a reviewer kept running on a diff with nothing in it (design
	// 2026-09-01-forge-rereview-triggers-design.md §16.3, §17.2).
	//
	// Precedence: a FAILURE takes OnFail, unchanged. Otherwise the handler's
	// reported outcome is looked up here, and OnSuccess is the fallback — an
	// outcome absent from the map routes normally, so a handler growing a new
	// outcome value cannot break a workflow that does not name it.
	OnOutcome map[string]string `yaml:"on_outcome,omitempty" doc:"Routes a system step by mapping the handler's reported outcome to a step or terminal. A failure still follows on_fail; otherwise an outcome absent from the map falls back to on_success."`
	// Timeout for this step (e.g., "30m")
	Timeout string `yaml:"timeout" doc:"Sets this step's time limit, using a duration string such as 30m."`
	// Retry configures this step's retry ladder. Optional: a zero value
	// reproduces the executor's built-in behaviour exactly, so omitting it
	// changes nothing.
	//
	// Replaces `retryPolicy:` (WorkflowRetryPolicy), which parsed but was
	// never read by the executor — `grep -rn RetryPolicy internal/executor/`
	// returned nothing. Both spellings were dead; this is the one ten deployed
	// configs already used, it carries the error-class filter the hardcoded
	// ladder cannot express, and it matches the snake_case of every other step
	// key.
	Retry WorkflowStepRetry `yaml:"retry"`

	// Handler is the SystemHandler name for `system`-typed steps.
	// Looked up at dispatch in the executor's handler registry
	// (e.g. "rag.extract", "rag.index"). Required when Type ==
	// "system"; ignored for other types. B-7.
	Handler string `yaml:"handler,omitempty" doc:"Names the system handler that runs a system step, resolved from the executor's handler registry. Required when type is system; ignored for other step types."`

	// GatingReviews, on a `forge.post_review` step, opts the change-request
	// review into a REAL forge review state: the reviewer's verdict is posted
	// as an APPROVE / REQUEST_CHANGES review (which can satisfy branch
	// protection and trigger auto-merge) instead of a plain non-gating comment.
	// The verdict comes from the reviewer's explicit `event` field if present,
	// else its structured `review.approved` bool (true → APPROVE, false →
	// REQUEST_CHANGES). Default false keeps the safe legacy behavior — the
	// review prose (incl. the "✅ Approved" header) is posted as a COMMENT and
	// never gates the PR. Ignored for non-`forge.post_review` steps.
	GatingReviews bool `yaml:"gating_reviews,omitempty" doc:"On a forge.post_review step, posts the verdict as an APPROVE or REQUEST_CHANGES review, which can satisfy branch protection and trigger auto-merge, instead of a plain comment. Defaults to false, preserving a non-gating comment; ignored for other step types."`

	// GitHub #801 (github-app-channel design, "A review good by default").
	// MaskSecrets, on forge.fetch_diff, masks every value the secret detector
	// finds and proves the mask by a rescan, failing closed. GroundFindings,
	// on forge.post_review, drops findings not on an added line or holding a
	// secret-shaped value. CheckRun posts a check run beside the review;
	// CheckConclusion "from_verdict" makes it fail on a kept blocker (default
	// neutral). Gather, on context.gather, names the earlier steps whose
	// messages it re-emits for the next agent.
	MaskSecrets     bool     `yaml:"mask_secrets,omitempty" doc:"On a forge.fetch_diff step, masks every value found by the secret detector and proves the mask with a rescan, failing closed."`
	GroundFindings  bool     `yaml:"ground_findings,omitempty" doc:"On a forge.post_review step, drops findings that are not on an added line or that contain a secret-shaped value."`
	CheckRun        bool     `yaml:"check_run,omitempty" doc:"On a forge.post_review step, also posts a check run beside the review."`
	CheckConclusion string   `yaml:"check_conclusion,omitempty" doc:"Conclusion of the check run: empty for neutral, or from_verdict to fail it when a blocking finding is kept."`
	Gather          []string `yaml:"gather,omitempty" doc:"Names the earlier steps whose messages a context.gather step re-emits for the next agent."`

	// DescriptionFrom, on forge.open_change_request, names the step that wrote
	// the draft's title and text (GitHub #1300; missions design 10.15).
	DescriptionFrom string `yaml:"description_from,omitempty" since:"2027.1.0" doc:"On a forge.open_change_request step, names the step whose result holds change_request.title and change_request.text. The draft that a mission's task opens then has that title and text, with secrets masked and without working links or mentions. Without it, or when one of the two is missing, the draft names the issue only. Other change requests ignore it."`

	// IndependentOf names the steps whose work this step checks (GitHub #1306;
	// missions design 10.19). The doctor check independent_checkers reads it.
	IndependentOf []string `yaml:"independent_of,omitempty" since:"2027.1.0" doc:"On an agent step that checks other steps' work, names those agent steps. The step's role should then run a model of another family than theirs, fallbacks included; vornikctl doctor warns when it does not. It does not stop a run."`

	// DelegatedWorkflow pins the workflow that `delegatedTasks` emitted by THIS
	// step run under, when a delegation spec doesn't set its own. It makes
	// subtask routing deterministic instead of trusting the LLM to emit the
	// per-task `workflow` field (incident 2026-06-13: issue-fix's decompose lead
	// omitted it, so subtasks fell back to the project default `dev-pipeline`).
	// Empty = the spec's own workflow, else the project default.
	DelegatedWorkflow string `yaml:"delegated_workflow,omitempty" doc:"Pins the workflow used by delegatedTasks emitted by this step when a delegation spec does not set its own. Empty uses the spec's own workflow, then the project default."`

	// RequireOutputGlob declares a file-output contract for an agent step:
	// after a successful run, at least one file matching this glob must
	// have been written during the step, or the step fails with a
	// "schema violation:" error (which the shape-retry layer corrects
	// once before giving up). Globs starting with "project/" resolve
	// against the task's worktree / persistent project dir; anything else
	// resolves against the step's ephemeral staging workspace. Incident
	// task_20260712143854_429a3500d692d23c: 7 of 8 deep-research subtasks
	// COMPLETED without writing their promised findings file, and the
	// chain "succeeded" all the way to a publisher holding no deliverable.
	RequireOutputGlob string `yaml:"require_output_glob,omitempty" doc:"Requires an agent step to write at least one file matching this glob during the step, or the step fails with a schema violation and receives one corrective retry before giving up. Globs starting with project/ resolve against the task's worktree or persistent project directory; all others resolve against the step's staging workspace. The step's role needs a file-writing tool (file_write, file_edit, run_shell or document_render, or no allowedTools list); otherwise the doctor's workflow_swarm_compat check warns."`

	// RequireReviewActions (GitHub #751, reviewable-output design §6.12): the
	// file require_output_glob matched is a review that must open with a
	// "Verdict:" line and a numbered "## Actions" list, or "No action:
	// ship.", within its first 150 words. Refused like the output contract:
	// one corrective retry, then on_fail; length alone never costs the
	// review (#1628). Set by the companion review workflows, whose prompts state the format.
	RequireReviewActions bool `yaml:"require_review_actions,omitempty" since:"2026.11.7" doc:"Requires the review file matched by require_output_glob to open with a Verdict: line and a numbered ## Actions list, or No action: ship., within its first 150 words. A violation receives one corrective retry, then follows on_fail; a list that is complete and in its place but too long is accepted after that retry."`

	// RequireCSV (GitHub #1372, missions design 10.28) names CSV files whose
	// form the daemon checks after an agent step. Refused like the output
	// contract: one corrective retry, then on_fail.
	RequireCSV []WorkflowCSV `yaml:"require_csv,omitempty" since:"2027.1.0" doc:"On an agent step, CSV files whose form the daemon checks after the step. A file that is missing, larger than 4 MB or not as declared fails the step with a schema violation; the agent gets one corrective retry, then on_fail applies. A value that begins with =, +, - or @ is refused too, because a spreadsheet would run it as a formula."`

	// RequireTools declares a TOOL contract for an agent step: after an
	// otherwise-successful run, each named tool must have at least one
	// SUCCESSFUL call recorded in this step's tool_audit_log, or the step
	// fails with a "schema violation:" error (which the shape-retry layer
	// corrects once before giving up).
	//
	// The sibling of RequireOutputGlob, and it exists for the same reason at
	// one remove. On 2026-08-25 an outreach agent on vornik-marketing was told
	// in PROSE that its Jira duplicate check was mandatory. The Atlassian
	// connector had lost auth, so the check 401'd; the agent correctly refused
	// to file without it, wrote a draft, said what a human must do — and the
	// task reported success. The workflow had no way to say the tool was
	// mandatory, so prose-mandatory was the only kind available, and
	// prose-mandatory is not mandatory.
	//
	// Names match the fully-qualified `mcp__server__tool` form, falling back
	// to the bare tool segment — the same two-shape rule the role allowlist
	// uses, so an author writes what they already write in allowedTools.
	//
	// Design: https://docs.vornik.io §3.3
	RequireTools []string `yaml:"require_tools,omitempty" doc:"Requires each named tool to have at least one successful call recorded in the step's tool audit log after an otherwise-successful agent run, or the step fails with a schema violation and receives one corrective retry. Names may be fully qualified as mcp__server__tool or use the bare tool segment."`

	// AuthFailureMode decides whether an AUTH-class tool failure fails this
	// step. "fail" (the default, and the value for every step that does not
	// set it) or "continue".
	//
	// The default is deliberately not opt-in. A connector that loses auth
	// degrades every workflow that touches it, and none of them were going to
	// be edited for a failure nobody knew was happening — so an auth-class
	// failure fails its step with no config change required.
	//
	// "continue" exists for the one shape that legitimately absorbs a
	// credential rejection: a step that deliberately degrades across
	// connectors — try Slack, fall back to email; enrich from two sources and
	// proceed on whichever answers. The default rule cannot see that a
	// DIFFERENT tool covered for the failed one, so those steps say so.
	//
	// It opts out of ROUTING ONLY. The failure is still recorded with
	// outcome_class 'auth', still counted by the connector_auth doctor check,
	// and still raises the operator alert. There is no way to make a
	// connector failure invisible.
	AuthFailureMode string `yaml:"auth_failure_mode,omitempty" doc:"Decides whether an auth-class tool failure fails the step: \"fail\" (the default) or \"continue\". \"continue\" opts out of failure routing only; the failure is still recorded, counted by the connector-auth check and raises the operator alert."`

	// StageChildArtifacts, when true on the step that runs AFTER a
	// `delegatedTasks` fan-out (a resume_after_children consumer step),
	// makes the executor deterministically gather this step's delegated
	// children's output artifacts from the durable store and stage them
	// into the step's `artifacts/in/` on resume — plus inject an
	// `inputArtifactsSummary` (expected/staged/missing/empty) into the
	// step's agent input context. The gate is a GRAPH property keyed on the
	// declaring step: staging fires ONLY for that consumer step, ONLY on a
	// resume-after-children re-entry, and ONLY when ≥1 delegation-engine
	// child exists — NEVER on the initial decompose pass (no children yet)
	// and NEVER on a non-declaring step. Default false → behaviour is
	// byte-identical to today (I2). Workflow-agnostic: deep-research is the
	// first adopter, but any aggregating workflow opts in with this one flag.
	// See https://docs.vornik.io §3.1–§3.5.
	StageChildArtifacts bool `yaml:"stage_child_artifacts,omitempty" doc:"On a resume-after-children consumer step, stages the delegated children's output artifacts from durable storage into this step's artifacts/in/ and injects a summary of expected, staged, missing, and empty inputs into its context. Default false leaves existing behaviour unchanged."`

	// StageChildArtifactsInclude optionally narrows WHICH of the children's
	// artifacts stage, as a filepath.Match glob against each artifact's own
	// name (not the <childShortID>- prefixed staged name — authors write the
	// filename their child produced).
	//
	// Empty (the default) stages every artifact of each child's latest
	// COMPLETED execution — the canonical rule from the delegated-child-
	// artifact-handoff design §3.2, unchanged.
	//
	// Why this exists (T-1089, 2026-07-28): a child harvests its DECLARED
	// output plus the executor's own `<step>-response-*.md` transcript, and
	// another response per shape retry. deep-research therefore staged 26
	// entries for 10 subtasks — the findings AND the verbose transcripts that
	// largely duplicate them. That roughly doubled the consumer's input and
	// contributed directly to the writer exhausting its prompt-token budget
	// before it could write the deliverable. Setting `findings-*.md` here
	// stages only what the aggregation actually needs.
	//
	// A child whose latest COMPLETED execution produced artifacts but NONE
	// matching the glob is reported in inputArtifactsSummary.empty[] — the
	// completeness contract is preserved under filtering, so a silently
	// over-narrow glob still surfaces to the consumer rather than looking like
	// a child that had nothing to say.
	StageChildArtifactsInclude string `yaml:"stage_child_artifacts_include,omitempty" doc:"Optionally narrows which child artifacts are staged, using filepath.Match syntax against each artifact's own filename; empty (the default) stages every artifact from each child's latest completed execution. A child that produced artifacts but none matching the glob is reported in the summary's empty list."`

	// MaxVisits optionally bounds how many times THIS step may be entered,
	// tighter than the workflow-global MaxStepVisits. On the (MaxVisits+1)-th
	// entry the executor routes to the step's on_fail (preserving the prior
	// step's result so the terminal carries it), instead of the global cap's
	// hard error. 0 / unset = no per-step cap (global cap applies). Used to
	// bound rework loopbacks — e.g. issue-fix's `remediate` caps the
	// review→remediate loop at 2 rounds (design
	// https://docs.vornik.io).
	MaxVisits int `yaml:"maxVisits,omitempty" doc:"Caps how many times this step may be entered, tighter than the workflow-global visit cap. Zero or unset applies no per-step cap; exceeding it routes to on_fail with the prior step's result instead of raising the global hard error."`

	// --- call_project step fields (Phase A of inter-project
	// orchestration; LLD https://docs.vornik.io
	// orchestration-design.md §6.1) ---

	// TargetProject is the callee project's ID. Required when
	// Type == "call_project".
	TargetProject string `yaml:"target_project,omitempty" doc:"The callee project's ID. Required when type is call_project."`
	// TargetWorkflow is the workflow ID the callee project
	// should run for this call. Required when Type ==
	// "call_project".
	TargetWorkflow string `yaml:"target_workflow,omitempty" doc:"The workflow ID the callee project should run. Required when type is call_project."`
	// Payload is the typed input passed to the callee task.
	// Keys are arbitrary strings (matched to the callee
	// workflow's expected inputs); values can contain
	// ${outputs.<step>.<field>} references that the executor
	// interpolates at step entry.
	Payload map[string]any `yaml:"payload,omitempty" doc:"Input for the called task. The field prompt becomes its task text; all other fields follow as JSON. Values may contain ${outputs.<step>.<field>} references, which the executor interpolates when the step starts."`
	// Expect declares the result envelope schema the caller requires. Without
	// one, any JSON object is an answer (GitHub #1312).
	Expect WorkflowCallExpect `yaml:"expect,omitempty"`
	// Files names outputs of earlier steps the called task gets as input files.
	Files []string `yaml:"files,omitempty" since:"2027.1.0" doc:"On a call_project step: names of files that earlier steps wrote to artifacts/out/. The called task gets copies in artifacts/in/. At most 10 files and 5 MB together; a file no step wrote fails the step."`

	// CancelOnTimeout, when true, instructs the timeout
	// scanner to cascade-cancel the callee task in addition
	// to flipping the CPC to status=timed_out. Default false
	// (LLD §8.1 — preserves the "callee work may still be
	// useful" default). Set to true for expensive long-running
	// workflows where the operator would rather kill the
	// callee than have it consume more budget after the
	// caller has moved on.
	CancelOnTimeout bool `yaml:"cancel_on_timeout,omitempty" doc:"When true, the timeout scanner also cascade-cancels the callee task in addition to recording the timeout. Default false leaves the callee running so its work may still be useful."`

	// --- spawn_project step fields (Phase B; LLD §6.2) ---

	// Template is the project-template slug to materialise from.
	// Required when Type == "spawn_project". Must be in the
	// project-templates catalog AND the spawning project's
	// AllowSpawn.Templates allowlist.
	Template string `yaml:"template,omitempty" doc:"Project-template slug to materialise for a spawn_project step. Required for that type and must appear in both the project-template catalog and the spawning project's AllowSpawn.Templates allowlist."`
	// Params are the template parameter values used at render
	// time. The catalog validator rejects unknown keys, missing
	// required fields, regex / enum violations, etc. The "name"
	// param is conventionally the spawned project's slug — the
	// LLD recommends workflows interpolate a uniqueness suffix
	// (date / ulid) to avoid PROJECT_EXISTS collisions.
	Params map[string]any `yaml:"params,omitempty" doc:"Template parameter values used when rendering the spawned project's template. The catalog validator rejects unknown keys, missing required fields, and regex or enum violations; name conventionally supplies the project slug."`
	// InitialTask, when set, drops a seed task into the spawned
	// project's queue. Optional; spawning a project without an
	// initial_task is valid (the spawned project's autonomy
	// loop or a later call_project will drive work into it).
	InitialTask *WorkflowInitialTask `yaml:"initial_task,omitempty"`

	// --- a2a_call step fields (A2A Phase B; LLD docs/low-level-
	// design/a2a-protocol-design.md "Outbound A2A client") ---

	// AgentURL is the partner agent's endpoint, typically
	// `<host>/a2a/v1/agents/<project>/<workflow>`. Required when
	// Type == "a2a_call". The step POSTs `/tasks` to this URL
	// and consumes the resulting SSE stream.
	AgentURL string `yaml:"agent_url,omitempty" doc:"The partner agent's endpoint, typically <host>/a2a/v1/agents/<project>/<workflow>. Required when the step type is \"a2a_call\"; the step posts to its tasks endpoint and consumes the resulting SSE stream."`
	// APIKeyEnv names the environment variable carrying the
	// X-API-Key header for outbound calls. Empty → no auth
	// header (use only against open / public endpoints).
	// Reading the value at step time keeps the workflow file
	// free of secrets that could leak through `vornikctl
	// workflow show` or a `git diff`.
	APIKeyEnv string `yaml:"api_key_env,omitempty" doc:"Names the environment variable holding the X-API-Key header value for outbound calls. Empty sends no auth header, suitable only for open or public endpoints; the secret itself stays out of the workflow file."`

	// --- parallel step fields (declarative intra-workflow fan-out /
	// fan-in; LLD https://docs.vornik.io
	// fanout-design.md §4.1) ---

	// Branches declares the static legs of a `parallel` fan-out step.
	// Each branch becomes one PARALLEL delegated child task at runtime
	// (via the existing delegation engine), so parallelism lives at the
	// task level and the executor's single-threaded invariants are
	// untouched. Required (≥1) when Type == "parallel"; ignored
	// otherwise. See §4.2.
	Branches []WorkflowBranch `yaml:"branches,omitempty"`
	// Join is the non-`parallel` consumer step the parent resumes at once
	// the fan-out legs terminate (subject to JoinPolicy). Required when
	// Type == "parallel"; it is the parallel step's ONLY forward edge —
	// a parallel step may not set on_success/on_fail/gates (§4.3/§5).
	Join string `yaml:"join,omitempty" doc:"Names the non-parallel consumer step where the parent resumes after the fan-out legs terminate, subject to join_policy. Required for a parallel step and its only forward edge; that step cannot set on_success, on_fail, or gates."`
	// JoinPolicy governs when the parent proceeds to Join after all legs
	// are terminal: `all` (default / empty), `best_effort` (≥1 leg
	// succeeded), or `quorum:<n>` (≥n legs succeeded, 1≤n≤len(branches)).
	// v1 evaluates only AFTER all legs are terminal — no early
	// short-circuit or cancellation. See §4.3.
	JoinPolicy string `yaml:"join_policy,omitempty" doc:"Controls when the parent proceeds to join after all legs are terminal: all (the default) requires all legs to succeed, best_effort requires at least one, and quorum:<n> requires at least n. Evaluation happens only after every leg is terminal, with no early short-circuit or cancellation."`
	// Attempts expands into Branches at load (collaborative steps, #606).
	Attempts *WorkflowAttempts `yaml:"attempts,omitempty"`
	// Decide configures a `type: decide` join (collaborative steps, #606).
	Decide *WorkflowDecide `yaml:"decide,omitempty"`
}

// WorkflowBranch is one statically-declared leg of a `parallel` fan-out
// step. It mirrors the runtime delegatedTaskSpec (inline role+prompt, with
// an optional sub-workflow) so an author who knows the legs up front can
// declare them without routing through an LLM `decompose` step. See
// https://docs.vornik.io §4.1.
type WorkflowBranch struct {
	// ID is a workflow-unique, non-empty identifier for the leg. Surfaced
	// in the fan-in / observability path so a missing leg can be named.
	ID string `yaml:"id" doc:"A workflow-unique, non-empty identifier for the branch leg, surfaced in fan-in and observability so a missing leg can be named."`
	// Role is the swarm role that runs the leg (required).
	Role string `yaml:"role" doc:"The swarm role that runs the leg; required."`
	// Prompt is the instruction handed to the leg's agent (required).
	Prompt string `yaml:"prompt" doc:"The instruction handed to the leg's agent; required."`
	// Workflow optionally pins the sub-workflow the leg runs under. Empty
	// = a default single-agent leg. Must resolve to a known workflow id
	// (validated at config-set load, cross-workflow).
	Workflow string `yaml:"workflow,omitempty" doc:"Pins the sub-workflow the leg runs under; it must resolve to a known workflow ID. Empty makes a default single-agent leg."`
	// Model optionally runs the leg on this model instead of its role's
	// (set by `attempts`, GitHub #606). Empty = the role's model.
	Model string `yaml:"model,omitempty" doc:"Runs the leg on this model instead of its role's model. Empty uses the role's model."`
}

// HasExternalSideEffects reports whether running this step mutates state
// OUTSIDE the execution's own workspace/state machine — effects that a
// retry-from-step will NOT replay and cannot roll back. Used by the
// retry-from-step containment guard to warn an operator that preserved
// upstream steps already produced effects (a posted forge review, an
// indexed RAG batch, a spawned callee task) that the re-run treats as
// done.
//
//   - "system" steps invoke a SystemHandler (forge.post_review, rag.index,
//     rag.extract, …) that writes to an external system.
//   - "call_project" steps spawn/await a task in another project.
//
// "agent" steps CAN call mutating tools, but the workflow has no per-step
// idempotency declaration to key on, so they are conservatively NOT flagged
// here (flagging every agent step would make the warning noise). "gate",
// "approval", and "plan" steps are pure control flow.
func (s WorkflowStep) HasExternalSideEffects() bool {
	switch s.Type {
	case "system", "call_project":
		return true
	default:
		return false
	}
}

// WorkflowCallExpect carries the call_project step's
// schema-validation contract. The runtime resolves Schema
// against the schema_registry and validates the callee's
// result envelope before resolving the CPC; a mismatch
// resolves the CPC as rejected and fires the caller's
// on_fail branch.
type WorkflowCallExpect struct {
	Schema string `yaml:"schema,omitempty" doc:"On a call_project step: id of the schema the result must name in its schema field, and match when the schema registry holds it. A mismatch rejects the call and takes the caller's on_fail. Unset accepts any result that is a JSON object."`
}

// --- spawn_project step fields (Phase B of inter-project
// orchestration; LLD §6.2) ---
//
// The fields live on WorkflowStep below alongside the
// call_project fields so existing YAML shape stays uniform.
// They're all omitempty so a workflow that doesn't use
// spawn_project parses unchanged.

// checkCallFiles says what is wrong with a step's files, "" when nothing is.
func checkCallFiles(step *WorkflowStep) string {
	if len(step.Files) == 0 {
		return ""
	}
	if step.Type != "call_project" {
		return "only a call_project step sends files"
	}
	if len(step.Files) > 10 {
		return fmt.Sprintf("at most 10 files, got %d", len(step.Files))
	}
	seen := map[string]bool{}
	for _, name := range step.Files {
		if clean, err := safepath.CleanFileName(name); err != nil || clean != name {
			return fmt.Sprintf("%q must be the plain name of a file in artifacts/out/", name)
		}
		if seen[name] {
			return fmt.Sprintf("%q is named twice", name)
		}
		seen[name] = true
	}
	return ""
}

// WorkflowInitialTask describes the optional seed task created
// in a newly-spawned project. Lets the spawning workflow drop
// the spawned project straight into a useful first action
// (e.g. "run the kickoff workflow with this brief") rather
// than leaving it idle until the operator manually creates
// the first task.
//
// Workflow is the workflow ID inside the spawned project the
// initial task should run; defaults to the spawned project's
// defaultWorkflowId when empty. Payload is the JSON body the
// task starts with — interpolated against the spawning step's
// params + outputs (Phase B v1 = pass-through; Phase C will
// add ${outputs.x.y} resolution).
type WorkflowInitialTask struct {
	Workflow string         `yaml:"workflow,omitempty" doc:"Workflow, in the spawned project, that its first task runs. Empty uses that project's defaultWorkflowId."`
	Payload  map[string]any `yaml:"payload,omitempty" doc:"Input for the spawned project's first task. The field prompt becomes its task text; all other fields follow as JSON."`
}

// WorkflowGate defines a conditional transition
type WorkflowGate struct {
	// Condition is the expression to evaluate (e.g., "review.approved == true")
	Condition string `yaml:"condition" doc:"The expression to evaluate for this gate, such as review.approved == true."`
	// Target is the step or terminal to transition to if condition is true
	Target string `yaml:"target" doc:"The step or terminal to transition to when condition is true."`
}

// RetryBackoffExponential is the only implemented backoff strategy. Named so
// the validator and any future strategy share one spelling.
const RetryBackoffExponential = "exponential"

// WorkflowStepRetry configures a step's retry ladder.
//
// EVERY ZERO VALUE MAPS TO THE EXECUTOR'S CURRENT CONSTANT, so a step with no
// `retry:` block — or one that omits a field — behaves byte-identically to
// before this existed. The constants remain the single statement of the
// default; this struct only overrides them.
type WorkflowStepRetry struct {
	// On lists step error classes worth retrying, as stepoutcome.Class*
	// values. Validated against that vocabulary at load time.
	//
	// WIDENS, never narrows. Empty means the executor's existing predicate
	// (isInfraFailure); non-empty means that PLUS these classes. A config
	// cannot switch off a retry that happens today, because that would let a
	// config edit make the fleet less resilient in a way nobody measured.
	// Narrowing is a real want and is tracked separately.
	On []string `yaml:"on" doc:"Lists step error classes to retry in addition to the executor's existing predicate; it can widen retries but never narrow them. Empty leaves the existing predicate unchanged, and values must belong to the step-outcome class vocabulary."`
	// MaxAttempts caps attempts. 0 = the executor's infraRetryMaxAttempts.
	MaxAttempts int `yaml:"max_attempts" doc:"Caps the number of attempts. Zero uses the executor's default infrastructure retry limit."`
	// Backoff is the growth strategy. "" means the default, and
	// RetryBackoffExponential is the only implemented value — validation
	// REJECTS anything else rather than accepting a knob that does nothing,
	// which is the defect this whole type exists to close. When a second
	// strategy lands, widen the validator and the executor together.
	Backoff string `yaml:"backoff" doc:"Selects how retry delay grows; the only implemented strategy is exponential (RetryBackoffExponential). Empty uses the default, and validation rejects any other value."`
	// InitialDelay is the first sleep, as a Go duration. "" = the executor's
	// infraRetryBaseDelay.
	InitialDelay string `yaml:"initial_delay" doc:"Sets the first retry sleep as a Go duration. Empty uses the executor's default infrastructure retry base delay."`
}

// WorkflowTerminal defines an end state for the workflow
type WorkflowTerminal struct {
	// Status is the final status: "COMPLETED", "FAILED", "CANCELLED"
	Status string `yaml:"status" doc:"The terminal's final status: COMPLETED, FAILED, or CANCELLED."`
	// Message is an optional message for the terminal state
	Message string `yaml:"message" doc:"What the terminal says about the way the task ended. A FAILED terminal's message starts the task's error. A COMPLETED terminal's message is shown on the task page, in the task's API answer (endMessage) and in the companion result (end_message); the companion result leaves it out for a broker workflow or project and for a broker-project or agent-admin key. With recovery: true it also opens the completion notice. Write a fixed text that is true on every route to the end: values are not substituted."`
	// Recovery marks a COMPLETED terminal that is an INTENTIONAL
	// graceful-recovery exit reached via an on_fail route (e.g.
	// dev-pipeline's `checkpoint`: a hard step failure routes to a
	// recovery step that parks a partial result and exits here so the
	// next autonomy tick resumes from the next subtask instead of
	// dead-ending). The workflow_onfail_masking doctor check skips such
	// terminals — reaching them via on_fail is by design, not failures
	// silently masquerading as success.
	Recovery bool `yaml:"recovery" doc:"Marks a COMPLETED terminal as an intentional graceful-recovery exit reached through on_fail, so it is not reported as a failure silently masquerading as success."`
}

// WorkflowValidationError represents a validation error for a workflow
type WorkflowValidationError struct {
	File    string
	Field   string
	Message string
}

func (e WorkflowValidationError) Error() string {
	return fmt.Sprintf("workflow validation error in %s: %s - %s", e.File, e.Field, e.Message)
}

// Validate validates a Workflow struct
func (w *Workflow) Validate(filename string) error {
	for _, glob := range w.Deliverables {
		if problem := deliverableProblem(glob); problem != "" {
			return WorkflowValidationError{File: filename, Field: "deliverables", Message: problem}
		}
	}
	if err := validateContextInputs(w.ContextInputs); err != nil {
		return fmt.Errorf("%s: context_inputs: %w", filename, err)
	}
	if w.ID == "" {
		return WorkflowValidationError{File: filename, Field: "workflowId", Message: "workflowId is required"}
	}
	if w.Entrypoint == "" {
		return WorkflowValidationError{File: filename, Field: "entrypoint", Message: "entrypoint is required"}
	}
	// Description is optional for backward compatibility — the
	// workflow_md_shape doctor check flags a missing description
	// without making the workflow unloadable. The length cap is
	// enforced here so a runaway paste (e.g. an operator dumping
	// a design doc into the YAML field) fails fast at load time.
	if len(w.Description) > WorkflowDescriptionMaxLen {
		return WorkflowValidationError{
			File:    filename,
			Field:   "description",
			Message: fmt.Sprintf("description must be ≤%d characters (got %d)", WorkflowDescriptionMaxLen, len(w.Description)),
		}
	}
	// A workflow normally needs at least one agent step. The exception
	// is a deterministic ingest workflow (ingest_input_artifacts): the
	// executor deposits the staged input artifacts directly in
	// handleSuccess, so the workflow body is just an entrypoint that
	// routes straight to a terminal — no agent step required.
	if len(w.Steps) == 0 && !w.IngestInputArtifacts {
		return WorkflowValidationError{File: filename, Field: "steps", Message: "at least one step is required"}
	}
	if err := w.validateQualityScoring(filename); err != nil {
		return err
	}
	if err := w.validateA2AAnswer(filename); err != nil {
		return err
	}
	if err := w.validateRetryClasses(filename); err != nil {
		return err
	}
	if err := w.validatePromptOutputRefs(filename); err != nil {
		return err
	}

	// Validate entrypoint exists
	if _, exists := w.Steps[w.Entrypoint]; !exists {
		// Check if entrypoint is a terminal
		if _, isTerminal := w.Terminals[w.Entrypoint]; !isTerminal {
			return WorkflowValidationError{
				File:    filename,
				Field:   "entrypoint",
				Message: fmt.Sprintf("entrypoint '%s' not found in steps or terminals", w.Entrypoint),
			}
		}
	}

	// Validate each step
	for stepID, step := range w.Steps {
		if step.Type == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.type", stepID),
				Message: "step type is required",
			}
		}

		if step.MaxToolIterations < 0 {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.maxToolIterations", stepID),
				Message: fmt.Sprintf("maxToolIterations must be zero (unset) or positive (got %d)", step.MaxToolIterations),
			}
		}

		// auth_failure_mode is validated rather than compared raw, so a typo
		// fails at LOAD time instead of silently selecting the default. A
		// misspelled "continue" that quietly meant "fail" would be merely
		// annoying; the reverse — a value that quietly meant "continue" —
		// would reinstate the silent degradation this field exists to bound.
		// Review round 2 of the connector-auth design asked for exactly this.
		if _, ok := NormalizeAuthFailureMode(step.AuthFailureMode); !ok {
			return WorkflowValidationError{
				File:  filename,
				Field: fmt.Sprintf("steps.%s.auth_failure_mode", stepID),
				Message: fmt.Sprintf("auth_failure_mode must be %q or %q (got %q)",
					AuthFailureModeFail, AuthFailureModeContinue, step.AuthFailureMode),
			}
		}

		// Validate step type. Two drift catches landed 2026-05-28:
		// `a2a_call` shipped on 2026-05-25 (A2A Phase B) but was
		// never added to the allowlist; `system` is the new B-7
		// type powering the document-ingest workflow.
		if !validStepTypes[step.Type] {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.type", stepID),
				Message: fmt.Sprintf("invalid step type '%s', must be one of: %s", step.Type, validStepTypeList()),
			}
		}

		// parallel steps carry their own structural contract (branches,
		// join, join_policy) and forbid the ordinary success/fail edges —
		// their only forward edge is `join`. Validate the whole shape in
		// one place; the transition/gate checks below are skipped for a
		// well-formed parallel step because it sets none of those fields.
		if step.Type == "parallel" {
			if err := w.validateParallelStep(filename, stepID, step); err != nil {
				return err
			}
		}

		// Agent and plan steps require a role
		if (step.Type == "agent" || step.Type == "plan") && step.Role == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.role", stepID),
				Message: "role is required for agent and plan steps",
			}
		}

		// system steps require a handler name (the executor's
		// SystemHandlerRegistry resolves this at dispatch). Without
		// the field set the workflow is unrunnable; catch it here.
		if step.Type == "system" && step.Handler == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.handler", stepID),
				Message: "handler is required for system steps (e.g. 'rag.extract' / 'rag.index')",
			}
		}

		if from := step.DescriptionFrom; from != "" {
			if _, ok := w.Steps[from]; !ok || from == stepID || step.Handler != "forge.open_change_request" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.description_from", stepID),
					Message: fmt.Sprintf("%q must be another step of this workflow, and only a forge.open_change_request step can name it", from),
				}
			}
		}

		for _, c := range step.RequireCSV {
			if problem := c.problem(step.Type); problem != "" {
				return WorkflowValidationError{File: filename, Field: fmt.Sprintf("steps.%s.require_csv", stepID), Message: problem}
			}
		}

		for _, checked := range step.IndependentOf {
			other, ok := w.Steps[checked]
			if !ok || checked == stepID || step.Type != "agent" || other.Type != "agent" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.independent_of", stepID),
					Message: fmt.Sprintf("%q must be another agent step of this workflow, and only an agent step can name it", checked),
				}
			}
		}

		// spawn_project steps require template. Params is optional
		// (some templates have no parameters); initial_task is
		// optional (spawned project can be created idle).
		if step.Type == "spawn_project" {
			if step.Template == "" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.template", stepID),
					Message: "template is required for spawn_project steps",
				}
			}
		}

		// call_project steps require target_project and target_workflow.
		// Payload, expect.schema and on_fail are optional; on_fail is
		// strongly recommended (LLD §6.1).
		if step.Type == "call_project" {
			if step.TargetProject == "" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.target_project", stepID),
					Message: "target_project is required for call_project steps",
				}
			}
			if step.TargetWorkflow == "" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.target_workflow", stepID),
					Message: "target_workflow is required for call_project steps",
				}
			}
		}
		if msg := checkCallFiles(&step); msg != "" {
			return WorkflowValidationError{File: filename, Field: fmt.Sprintf("steps.%s.files", stepID), Message: msg}
		}

		// Plan steps require on_success
		if step.Type == "plan" && step.OnSuccess == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.on_success", stepID),
				Message: "on_success is required for plan steps",
			}
		}

		// Validate on_success references
		if step.OnSuccess != "" {
			if err := w.validateTransition(stepID, "on_success", step.OnSuccess, filename); err != nil {
				return err
			}
		}
		if step.OnFail != "" {
			if err := w.validateTransition(stepID, "on_fail", step.OnFail, filename); err != nil {
				return err
			}
		}

		// Validate gates
		for i, gate := range step.Gates {
			if gate.Condition == "" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.gates[%d].condition", stepID, i),
					Message: "gate condition is required",
				}
			}
			if gate.Target == "" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.gates[%d].target", stepID, i),
					Message: "gate target is required",
				}
			}
			if err := w.validateTransition(stepID, fmt.Sprintf("gates[%d].target", i), gate.Target, filename); err != nil {
				return err
			}
		}

		// A `gates:` block outside an agent or gate step is INERT, and was
		// accepted in silence until 2026-09-09. Gates route by injecting their
		// conditions into an agent's PROMPT (buildGatePromptSuffix) and reading
		// the JSON the model emits back; a system, approval or plan step has
		// neither. Two attempts to gate a system step were made during a P1,
		// both parsed, both validated, both did nothing, and both posted the
		// review the gate existed to prevent.
		//
		// An ERROR rather than a warning, for the reason the incident turned
		// on: the whole cost was that nothing said anything, and a warning in a
		// log nobody is reading reproduces that exactly. Safe to fail the load,
		// because such a block does nothing today — no behaviour can regress.
		//
		// Design: 2026-09-01-forge-rereview-triggers-design.md §17.3.
		if len(step.Gates) > 0 && step.Type != "agent" && step.Type != "gate" {
			hint := ""
			if step.Type == "system" {
				hint = " — use on_outcome to route a system step on what its handler reported"
			}
			return WorkflowValidationError{
				File:  filename,
				Field: fmt.Sprintf("steps.%s.gates", stepID),
				Message: fmt.Sprintf("gates are only evaluated on agent and gate steps; on a %q step they parse and are never evaluated%s",
					step.Type, hint),
			}
		}

		// on_outcome targets are transitions like any other: an unknown one
		// must fail the LOAD, not dead-end a task at runtime.
		for outcome, target := range step.OnOutcome {
			if step.Type != "system" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.on_outcome", stepID),
					Message: fmt.Sprintf("on_outcome routes on a SYSTEM handler's reported outcome; a %q step has none — use gates (agent) or on_success", step.Type),
				}
			}
			if target == "" {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.on_outcome.%s", stepID, outcome),
					Message: "on_outcome target is required",
				}
			}
			if err := w.validateTransition(stepID, fmt.Sprintf("on_outcome.%s", outcome), target, filename); err != nil {
				return err
			}
		}

		// Agent steps route via on_success first: the executor does
		// `nextStepID := step.OnSuccess` and only evaluates inline gates
		// when on_success is empty (internal/executor/workflow.go ~L791).
		// So an agent step that sets BOTH has dead gates — a silent
		// footgun that FAILED a real task with no PR opened (incident
		// 2026-06-13, issue-fix resume gate). Gate-type steps are exempt:
		// they evaluate gates first and use on_success as the legitimate
		// default/fallback (e.g. trading.md `maybe_execute`).
		if step.Type == "agent" && step.OnSuccess != "" && len(step.Gates) > 0 {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.on_success", stepID),
				Message: "an agent step must not set both on_success and gates — on_success shadows the gates, leaving them dead; remove on_success and let the gates route (use on_fail as the catch-all)",
			}
		}
	}

	// Validate terminals
	for termID, term := range w.Terminals {
		if term.Status == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("terminals.%s.status", termID),
				Message: "terminal status is required",
			}
		}
		validStatuses := map[string]bool{"COMPLETED": true, "FAILED": true, "CANCELLED": true}
		if !validStatuses[term.Status] {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("terminals.%s.status", termID),
				Message: fmt.Sprintf("invalid terminal status '%s', must be one of: COMPLETED, FAILED, CANCELLED", term.Status),
			}
		}
	}

	// Check for reachability (all steps should be reachable from entrypoint)
	if err := w.validateReachability(filename); err != nil {
		return err
	}

	// Structural placement guard for stage_child_artifacts (§3.3).
	if err := w.validateStageChildArtifacts(filename); err != nil {
		return err
	}

	// Cumulative fan-out load check across parallel steps on any single
	// root-to-terminal path (parallel-fanout LLD §5). Partial approximation
	// — the runtime N4 guard is authoritative.
	if err := w.validateDecideSteps(filename); err != nil {
		return err
	}
	if err := w.validateCumulativeFanOut(filename); err != nil {
		return err
	}

	if err := w.Broker.Validate(); err != nil {
		return WorkflowValidationError{File: filename, Field: "broker", Message: err.Error()}
	}
	if err := validateDaemonProposals(w.Proposes, w.Broker); err != nil {
		return WorkflowValidationError{File: filename, Field: "proposes", Message: err.Error()}
	}
	if w.Broker != nil {
		if err := validateHandOver(w.ID, w.Broker.HandOver); err != nil {
			return WorkflowValidationError{File: filename, Field: "broker", Message: err.Error()}
		}
	}

	return nil
}

func (w *Workflow) validateQualityScoring(filename string) error {
	p := w.QualityScoring
	if p == nil {
		return nil
	}
	switch p.Kind {
	case quality.ScoreKindPinnedCaseValidation:
		// Needs the producer/verifier pair validated below.
	case quality.ScoreKindContractSatisfaction:
		// Scores the workflow's DECLARED output obligations, so it names no
		// producer or verifier step — there is no evidence-producing pair,
		// just the globs the workflow already declares. Demanding steps it has
		// no concept of would make the kind undeclarable.
		return nil
	default:
		return WorkflowValidationError{
			File: filename, Field: "qualityScoring.kind",
			Message: fmt.Sprintf("unsupported quality scoring kind %q", p.Kind),
		}
	}
	if strings.TrimSpace(p.ProducerStep) == "" {
		return WorkflowValidationError{File: filename, Field: "qualityScoring.producerStep", Message: "producerStep is required"}
	}
	if _, ok := w.Steps[p.ProducerStep]; !ok {
		return WorkflowValidationError{
			File: filename, Field: "qualityScoring.producerStep",
			Message: fmt.Sprintf("producerStep %q not found in steps", p.ProducerStep),
		}
	}
	if strings.TrimSpace(p.VerifierStep) == "" {
		return WorkflowValidationError{File: filename, Field: "qualityScoring.verifierStep", Message: "verifierStep is required"}
	}
	if _, ok := w.Steps[p.VerifierStep]; !ok {
		return WorkflowValidationError{
			File: filename, Field: "qualityScoring.verifierStep",
			Message: fmt.Sprintf("verifierStep %q not found in steps", p.VerifierStep),
		}
	}
	if p.ProducerStep == p.VerifierStep {
		return WorkflowValidationError{
			File: filename, Field: "qualityScoring",
			Message: "producerStep and verifierStep must be distinct",
		}
	}
	return nil
}

// parallelCumulativeFanOutLimit is the static bound used by the load-time
// cumulative fan-out check. It mirrors the delegation engine's default
// per-parent fan-out limit (defaultDelegationFanOutLimit = 20 in the
// executor). The registry has no access to runtime config, so this is a
// fail-fast convenience for the static-only case; the runtime N4 guard —
// which counts actual cumulative children including sub-workflow
// delegations the static check cannot see — is the authoritative bound
// (parallel-fanout LLD §5).
const parallelCumulativeFanOutLimit = 20

// ParseJoinPolicy validates and decodes a parallel step's join_policy.
// Empty is treated as "all". Returns the normalized kind ("all",
// "best_effort", or "quorum") and, for quorum, the threshold n. branchCount
// bounds a quorum threshold to 1 ≤ n ≤ branchCount. A malformed policy
// returns an error. Shared by the registry validator and the executor's
// wake-path policy evaluation so the two never drift (parallel-fanout LLD
// §4.3/§5).
func ParseJoinPolicy(policy string, branchCount int) (kind string, n int, err error) {
	switch {
	case policy == "" || policy == "all":
		return "all", 0, nil
	case policy == "best_effort":
		return "best_effort", 0, nil
	case strings.HasPrefix(policy, "quorum:"):
		raw := strings.TrimPrefix(policy, "quorum:")
		q, convErr := strconv.Atoi(raw)
		if convErr != nil {
			return "", 0, fmt.Errorf("join_policy quorum threshold %q is not an integer", raw)
		}
		if q < 1 {
			return "", 0, fmt.Errorf("join_policy quorum threshold must be ≥1, got %d", q)
		}
		if branchCount > 0 && q > branchCount {
			return "", 0, fmt.Errorf("join_policy quorum threshold %d exceeds branch count %d", q, branchCount)
		}
		return "quorum", q, nil
	default:
		return "", 0, fmt.Errorf("join_policy %q is not one of: all, best_effort, quorum:<n>", policy)
	}
}

// validateParallelStep enforces the structural contract for a `parallel`
// step (parallel-fanout LLD §5): ≥1 branch each with a unique non-empty id
// + role + prompt; a non-empty `join` resolving to an existing non-parallel
// step; a well-formed `join_policy`; and NO on_success/on_fail/gates (the
// only forward edge is `join`; proceed-false is handled by the runtime
// child-failure bubble-up, not a graph edge). Branch `workflow` references
// are checked cross-workflow at config-set load (validateConfigSet), not
// here, because a single-file Validate cannot see other workflows.
func (w *Workflow) validateParallelStep(filename, stepID string, step WorkflowStep) error {
	// A `parallel` step MUST be the workflow entrypoint (parallel-fanout LLD
	// v0.6 §1). The whole resume model depends on it: a WAITING_FOR_CHILDREN →
	// QUEUED parent is re-dispatched as a FRESH execution at the entrypoint with
	// empty state (executor.go), so the parallel step must be that entrypoint to
	// (a) be re-entered on resume, (b) have no predecessor steps to re-run, and
	// (c) have no predecessor-created children to poison first-pass detection.
	// This also makes a second parallel step impossible (one entrypoint), which
	// eliminates the "second parallel sees the first's children" bug (C2).
	if stepID != w.Entrypoint {
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s", stepID),
			Message: fmt.Sprintf("a parallel step must be the workflow entrypoint (entrypoint is '%s'); the resume model requires it (LLD v0.6 §1)", w.Entrypoint),
		}
	}
	if len(step.Branches) == 0 {
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s.branches", stepID),
			Message: "a parallel step requires at least one branch",
		}
	}
	// A parallel step's only forward edge is `join`. Mirrors the agent-step
	// on_success-vs-gates footgun guard.
	if step.OnSuccess != "" || step.OnFail != "" || len(step.Gates) > 0 {
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s", stepID),
			Message: "a parallel step must not set on_success, on_fail, or gates — its only edge is `join`; a proceed-false join is handled by the runtime child-failure bubble-up",
		}
	}
	if step.Join == "" {
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s.join", stepID),
			Message: "join is required for parallel steps (the non-parallel consumer step to resume at)",
		}
	}
	if step.Join == stepID {
		// A self-join (join == the parallel step, which is the entrypoint) would
		// resume the parent right back into the fan-out — an infinite loop.
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s.join", stepID),
			Message: "join target must not be the parallel step itself (a self-join would resume back into the fan-out)",
		}
	}
	if _, isStep := w.Steps[step.Join]; !isStep {
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s.join", stepID),
			Message: fmt.Sprintf("join target '%s' not found in steps (a parallel step must join a non-parallel step, not a terminal)", step.Join),
		}
	}
	// Note: a join target cannot itself be a parallel step — the entrypoint
	// rule above guarantees at most one parallel step (the entrypoint), and
	// join != entrypoint, so any second parallel step is already rejected as
	// non-entrypoint. No separate join-type check is needed (LLD v0.6 §1).
	if _, _, err := ParseJoinPolicy(step.JoinPolicy, len(step.Branches)); err != nil {
		return WorkflowValidationError{
			File:    filename,
			Field:   fmt.Sprintf("steps.%s.join_policy", stepID),
			Message: err.Error(),
		}
	}
	return validateParallelBranches(filename, stepID, step.Branches)
}

// validateParallelBranches checks each declared leg has a workflow-unique,
// non-empty id plus a role and prompt (parallel-fanout LLD §5). Split out of
// validateParallelStep to keep that function within the lint length budget.
func validateParallelBranches(filename, stepID string, branches []WorkflowBranch) error {
	seen := make(map[string]bool, len(branches))
	for i, b := range branches {
		if b.ID == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.branches[%d].id", stepID, i),
				Message: "branch id is required and must be non-empty",
			}
		}
		if seen[b.ID] {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.branches[%d].id", stepID, i),
				Message: fmt.Sprintf("duplicate branch id '%s'", b.ID),
			}
		}
		seen[b.ID] = true
		if b.Role == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.branches[%d].role", stepID, i),
				Message: fmt.Sprintf("branch '%s' role is required", b.ID),
			}
		}
		if b.Prompt == "" {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.branches[%d].prompt", stepID, i),
				Message: fmt.Sprintf("branch '%s' prompt is required", b.ID),
			}
		}
	}
	return nil
}

// validateBranchWorkflowRefs checks that every `parallel` branch's optional
// `workflow` sub-workflow reference resolves to a known workflow id. Run at
// config-set load (validateConfigSet) where the full workflow set is
// available; a single-file Validate cannot see other workflows. v1 does NOT
// recursively inspect the referenced sub-workflow for a nested parallel step
// — that nesting is bounded at runtime by the delegation depth guard
// (parallel-fanout LLD §5).
func (w *Workflow) validateBranchWorkflowRefs(filename string, known map[string]*Workflow) error {
	for stepID, step := range w.Steps {
		if step.Type != "parallel" {
			continue
		}
		for i, b := range step.Branches {
			ref := strings.TrimSpace(b.Workflow)
			if ref == "" {
				continue
			}
			if _, ok := known[ref]; !ok {
				return WorkflowValidationError{
					File:    filename,
					Field:   fmt.Sprintf("steps.%s.branches[%d].workflow", stepID, i),
					Message: fmt.Sprintf("branch '%s' references non-existent workflow '%s'", b.ID, ref),
				}
			}
		}
	}
	return nil
}

// validateCumulativeFanOut rejects a `parallel` step whose static branch count
// exceeds the fan-out limit at load. Because a parallel step MUST be the
// workflow entrypoint (LLD v0.6 §1), there is at most one per workflow, so the
// old cross-parallel path-sum is gone — a single branch-count check suffices.
// This is a fail-fast convenience for the obvious static breach; the runtime N4
// guard (which counts actual cumulative children incl. sub-workflow
// delegations, and across retries) remains the authoritative bound
// (parallel-fanout LLD §5).
func (w *Workflow) validateCumulativeFanOut(filename string) error {
	for stepID, step := range w.Steps {
		if step.Type != "parallel" {
			continue
		}
		if len(step.Branches) > parallelCumulativeFanOutLimit {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.branches", stepID),
				Message: fmt.Sprintf("parallel fan-out declares %d branches, exceeding the static limit of %d (the runtime N4 guard is authoritative, but this obvious breach is rejected at load)", len(step.Branches), parallelCumulativeFanOutLimit),
			}
		}
	}
	return nil
}

// validateStageChildArtifacts enforces the structural placement guard for the
// stage_child_artifacts step flag (delegated-child-artifact-handoff design
// §3.3; Task 3 Part B). It is defense-in-depth on top of the step-level opt-in.
//
// WHY a STRUCTURAL lint and NOT a "git-merge-back-typed" refusal: the design and
// review originally framed the guard as "refuse stage_child_artifacts on
// git-merge-back workflows" — to protect issue-fix's diff-based review from
// being perturbed by staged child artifacts. But EVERY project workspace is a
// git repo (ensureGitRepo) and every task runs in a per-task worktree merged
// back onto the single default branch, so ALL workflows are effectively
// "git-merge-back-typed". It is NOT a clean, statically detectable workflow
// property, and any heuristic approximating it would be fragile and misleading.
// The real, implementable protection is two-fold: (1) the flag is a step-level
// opt-in, so a git/diff workflow like issue-fix is protected simply by never
// declaring it; (2) this lint refuses the flag anywhere it is structurally
// nonsensical. Together they make it impossible for a future author to
// accidentally perturb a git workflow by mis-placing the flag.
//
// The flag is valid ONLY on a step that is the post-delegation resume consumer:
//   - the workflow must be resume_after_children — the only mode in which a
//     parent pauses for delegated children and later resumes to consume them
//     (this alone refuses leaf / non-aggregating workflows); AND
//   - the declaring step must be reachable AFTER a fan-out origin (the
//     resume_after_children entrypoint, or any step pinning delegated_workflow)
//     and must NOT itself be a fan-out origin — a decompose / router step spawns
//     the children, it is never the consumer that reads them back.
//
// This refuses the three real footguns — the flag on a leaf workflow, on the
// decompose/delegator step, and on the entrypoint — while imposing nothing on
// the git workflows that never declare it.
func (w *Workflow) validateStageChildArtifacts(filename string) error {
	// Cheap pre-scan: skip all graph work unless some step opts in.
	var declared bool
	for _, step := range w.Steps {
		if step.StageChildArtifacts {
			declared = true
			break
		}
	}

	// The include glob is meaningless without the flag, and a malformed pattern
	// would silently match nothing — staging an empty artifacts/in/ that looks
	// exactly like "the children had nothing to say". Both are config errors, so
	// fail at LOAD time rather than at 3am mid-run. Checked before the `declared`
	// early-return so an include-without-flag typo can't hide behind it.
	for stepID, step := range w.Steps {
		if step.StageChildArtifactsInclude == "" {
			continue
		}
		if !step.StageChildArtifacts {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.stage_child_artifacts_include", stepID),
				Message: "stage_child_artifacts_include has no effect without stage_child_artifacts: true on the same step",
			}
		}
		if _, err := filepath.Match(step.StageChildArtifactsInclude, "probe"); err != nil {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.stage_child_artifacts_include", stepID),
				Message: fmt.Sprintf("stage_child_artifacts_include is not a valid glob (%v) — a malformed pattern matches nothing and would silently stage an empty artifacts/in/", err),
			}
		}
	}

	if !declared {
		return nil
	}

	origins := w.fanOutOrigins()
	reachedAfterFanOut := w.stepsReachableAfterOrigins(origins)

	for stepID, step := range w.Steps {
		if !step.StageChildArtifacts {
			continue
		}
		if !w.ResumeAfterChildren {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.stage_child_artifacts", stepID),
				Message: "stage_child_artifacts is only valid on a resume_after_children workflow (it stages a resuming step's delegated children's artifacts; a leaf/non-aggregating workflow has no such children)",
			}
		}
		if origins[stepID] {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.stage_child_artifacts", stepID),
				Message: "stage_child_artifacts must not be set on a fan-out step (the entrypoint / a delegated_workflow decompose step spawns the children) — set it on the post-delegation consumer step that runs after the children complete",
			}
		}
		if !reachedAfterFanOut[stepID] {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.stage_child_artifacts", stepID),
				Message: "stage_child_artifacts must be set on a step reachable after a delegation fan-out (the post-delegation resume consumer), not on a step outside the delegation path",
			}
		}
	}
	return nil
}

// fanOutOrigins returns the set of step IDs that spawn delegated children: the
// entrypoint of a resume_after_children workflow (which is the strict-adaptive
// router / decompose, per isStrictRouteStep) and any step that pins
// delegated_workflow (the deterministic delegator marker, per isDelegatorStep).
// These are the origins from which a post-delegation consumer must be reachable
// — and are themselves never valid consumers.
func (w *Workflow) fanOutOrigins() map[string]bool {
	origins := make(map[string]bool)
	if w.ResumeAfterChildren && w.Entrypoint != "" {
		if _, ok := w.Steps[w.Entrypoint]; ok {
			origins[w.Entrypoint] = true
		}
	}
	for id, step := range w.Steps {
		if strings.TrimSpace(step.DelegatedWorkflow) != "" {
			origins[id] = true
		}
		// A `parallel` step is a static fan-out origin: its `join` step is
		// the legal post-delegation consumer (where stage_child_artifacts
		// belongs), and the parallel step itself is never a valid consumer
		// (parallel-fanout LLD §5).
		if step.Type == "parallel" {
			origins[id] = true
		}
	}
	return origins
}

// stepsReachableAfterOrigins returns the set of step IDs reachable via a
// forward transition FROM any fan-out origin (i.e. the origins' successors and
// everything downstream), which is exactly the set of "post-delegation" steps.
// An origin itself is included only if it is reachable from another origin;
// callers additionally exclude origins from being valid consumers.
func (w *Workflow) stepsReachableAfterOrigins(origins map[string]bool) map[string]bool {
	reached := make(map[string]bool)
	for originID := range origins {
		step, ok := w.Steps[originID]
		if !ok {
			continue
		}
		// Follow every forward edge INCLUDING a parallel step's join edge
		// (stepSuccessors), so the join consumer of a parallel fan-out
		// origin is correctly recognised as a post-delegation step.
		for _, next := range w.stepSuccessors(step) {
			w.reachableFrom(next, reached)
		}
	}
	return reached
}

// validateTransition checks that a transition target exists
func (w *Workflow) validateTransition(fromStep, field, target, filename string) error {
	if _, isStep := w.Steps[target]; !isStep {
		if _, isTerminal := w.Terminals[target]; !isTerminal {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s.%s", fromStep, field),
				Message: fmt.Sprintf("transition target '%s' not found in steps or terminals", target),
			}
		}
	}
	return nil
}

// validateReachability ensures all steps are reachable from the entrypoint
func (w *Workflow) validateReachability(filename string) error {
	visited := make(map[string]bool)
	w.reachableFrom(w.Entrypoint, visited)

	for stepID := range w.Steps {
		if !visited[stepID] {
			return WorkflowValidationError{
				File:    filename,
				Field:   fmt.Sprintf("steps.%s", stepID),
				Message: "step is not reachable from entrypoint",
			}
		}
	}

	return nil
}

// stepSuccessors returns the forward-transition targets of a step: the
// ordinary on_success / on_fail / gate / on_outcome edges (on_outcome since
// GitHub #1239: a step behind it alone was refused as unreachable), PLUS a
// `parallel` step's `join` edge (it has no on_success — without this its join
// consumer would be mis-read as unreachable and cycle/fan-out walks would
// skip through it). Shared by reachableFrom, stepsReachableAfterOrigins, and
// validateCumulativeFanOut so all graph walkers follow the same rule
// (parallel-fanout LLD §5).
func (w *Workflow) stepSuccessors(step WorkflowStep) []string {
	var out []string
	if step.Type == "parallel" {
		if step.Join != "" {
			out = append(out, step.Join)
		}
		return out
	}
	out = successEdges(step)
	if step.OnFail != "" {
		out = append(out, step.OnFail)
	}
	return out
}

// reachableFrom performs a DFS to find all reachable steps
func (w *Workflow) reachableFrom(current string, visited map[string]bool) {
	if visited[current] {
		return
	}
	visited[current] = true

	step, exists := w.Steps[current]
	if !exists {
		return // It's a terminal
	}

	for _, next := range w.stepSuccessors(step) {
		w.reachableFrom(next, visited)
	}
}

// LoadWorkflows loads all workflow YAML files from the specified directory
func LoadWorkflows(dir string) (map[string]*Workflow, error) {
	return loadWorkflows(dir, nil)
}

// loadWorkflows is LoadWorkflows recording each accepted file into the index
// (nil-safe). A workflow that fails to parse or validate is fatal to the whole
// load, as it always was.
func loadWorkflows(dir string, index *TreeIndex) (map[string]*Workflow, error) {
	workflows := make(map[string]*Workflow)

	workflowsDir := filepath.Join(dir, "workflows")
	entries, err := os.ReadDir(workflowsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return workflows, nil // No workflows directory is ok
		}
		return nil, fmt.Errorf("failed to read workflows directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		// WORKFLOW.md is the only supported workflow file format
		// (2026-05-17 — YAML removed). Stale `.yaml` / `.yml`
		// files left over from the migration are silently
		// ignored, same as any unrelated file type.
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		// A README.md documenting the workflows/ dir is not a workflow
		// definition; skip it (mirrors rolelibrary.Load + LoadSwarms). Without
		// this, a plain-prose README would fail frontmatter parse and abort the
		// ENTIRE registry reload (keep-last-good) — and since 2026-07-17 the
		// config watcher tracks .md, so a stray README edit would trigger that
		// abort and block a real concurrent workflow edit from applying.
		if strings.EqualFold(name, "README.md") {
			continue
		}

		path := filepath.Join(workflowsDir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("failed to read workflow file %s: %w", name, err)
		}

		parsed, err := ParseWorkflowMarkdown(data, name)
		if err != nil {
			return nil, err
		}
		workflow := *parsed

		// Validate the workflow
		if err := workflow.Validate(name); err != nil {
			return nil, err
		}

		// Check for duplicate IDs
		if _, exists := workflows[workflow.ID]; exists {
			return nil, WorkflowValidationError{
				File:    name,
				Field:   "workflowId",
				Message: fmt.Sprintf("duplicate workflowId: %s", workflow.ID),
			}
		}

		workflows[workflow.ID] = &workflow
		index.source("workflow", workflow.ID, filepath.Join("workflows", name))
	}

	return workflows, nil
}

// Auth-failure routing modes for WorkflowStep.AuthFailureMode.
const (
	// AuthFailureModeFail — an auth-class tool failure fails the step. The
	// default, and the behaviour of every step that says nothing.
	AuthFailureModeFail = "fail"
	// AuthFailureModeContinue — an auth-class tool failure is recorded and
	// alerted on, but does not fail the step. For steps that deliberately
	// degrade across connectors.
	AuthFailureModeContinue = "continue"
)

// NormalizeAuthFailureMode canonicalises a step's auth_failure_mode and reports
// whether it was a legal value.
//
// Empty means "not set" and normalises to the default. Case and surrounding
// space are forgiven — "Continue" and " continue " are what an operator types —
// but an unrecognised word is REJECTED rather than defaulted, so a typo cannot
// silently choose a routing policy the author did not write.
func NormalizeAuthFailureMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		return AuthFailureModeFail, true
	case AuthFailureModeFail:
		return AuthFailureModeFail, true
	case AuthFailureModeContinue:
		return AuthFailureModeContinue, true
	default:
		return "", false
	}
}

// FailsOnAuthError reports whether an auth-class tool failure must fail this
// step. An unparseable mode fails closed — load-time validation rejects it, so
// reaching here with one means a step was constructed in code, and "fail" is
// the safe reading.
func (s *WorkflowStep) FailsOnAuthError() bool {
	if s == nil {
		return true
	}
	mode, ok := NormalizeAuthFailureMode(s.AuthFailureMode)
	return !ok || mode == AuthFailureModeFail
}

// validateRetryClasses checks every step's `retry.on` against the step-outcome
// vocabulary.
//
// Without this, a class the executor can never emit would sit in a config
// matching nothing — a retry policy that reads as configured and never fires,
// which is the exact defect this whole change exists to close. It is not
// hypothetical: the ten deployed configs that motivated the change all name
// `container_non_zero_exit`, which migration 170 removed, so wiring `retry.on`
// without this check would have recreated the defect one layer down on the
// same day it was fixed.
//
// The valid set is read from internal/stepoutcome's declarations rather than a
// second hand-kept list. internal/playbook/vocabulary_test.go already derives
// the same constants via go/ast and fails the build when one lacks a playbook
// entry, so the list is proven complete by a test rather than by convention.
func (w *Workflow) validateRetryClasses(filename string) error {
	for _, stepID := range sortedStepIDs(w.Steps) {
		step := w.Steps[stepID]
		if d := step.Retry.InitialDelay; d != "" {
			// A duration that does not parse would fall back to the default at
			// runtime and produce no signal — `initial_delay: "30"` accepted,
			// ignored, and nobody the wiser. That is the defect this whole
			// change closes, so it fails here instead.
			if parsed, err := time.ParseDuration(d); err != nil || parsed <= 0 {
				return WorkflowValidationError{
					File:  filename,
					Field: fmt.Sprintf("steps.%s.retry.initial_delay", stepID),
					Message: fmt.Sprintf(
						"%q is not a positive Go duration (e.g. \"30s\", \"1m500ms\")", d),
				}
			}
		}
		// Only one strategy is implemented. Accepting others would be a field
		// that reads as configuration and changes nothing — see above.
		if b := step.Retry.Backoff; b != "" && b != RetryBackoffExponential {
			return WorkflowValidationError{
				File:  filename,
				Field: fmt.Sprintf("steps.%s.retry.backoff", stepID),
				Message: fmt.Sprintf(
					"unsupported backoff %q; the only implemented strategy is %q (empty means the same)",
					b, RetryBackoffExponential),
			}
		}
		for _, class := range step.Retry.On {
			if !stepoutcome.IsErrorClass(class) {
				return WorkflowValidationError{
					File:  filename,
					Field: fmt.Sprintf("steps.%s.retry.on", stepID),
					Message: fmt.Sprintf(
						"unknown step error class %q; valid classes are: %s",
						class, strings.Join(stepoutcome.ErrorClasses(), ", ")),
				}
			}
			// A known class that names a DETERMINISTIC failure is refused too:
			// the ladder re-runs with identical inputs, which cannot change a
			// schema violation or a budget stop (incident T-0d3c; design
			// 2026-08-27-step-retry-configuration-design.md §9 D9.2).
			if !stepoutcome.IsInfraRetryableClass(class) {
				return WorkflowValidationError{
					File:  filename,
					Field: fmt.Sprintf("steps.%s.retry.on", stepID),
					Message: fmt.Sprintf(
						"step error class %q is deterministic and cannot be retried with identical inputs; "+
							"it goes to the shape retry, model fallback and on_fail instead. "+
							"retry.on may name only: %s",
						class, strings.Join(stepoutcome.InfraRetryableClasses(), ", ")),
				}
			}
		}
	}
	return nil
}

// sortedStepIDs gives validation a deterministic order, so a workflow with two
// bad steps always reports the same one first.
func sortedStepIDs(steps map[string]WorkflowStep) []string {
	out := make([]string, 0, len(steps))
	for id := range steps {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// ---- derived network capability ------------------------------------
//
// https://docs.vornik.io §3.
//
// An LLM agent acts only through its tools. A container with permissive
// egress and no fetch tool cannot fetch — and that is the actual state
// of every companion role today. So "can this workflow reach the
// network?" is answered from the TOOL set, not from the container's
// network policy: SwarmRole.Network is the packet-level boundary and is
// deliberately not consulted here, because a container that *can* reach
// the internet is irrelevant to an agent with no tool to do it with.
// Neither field subsumes the other; this derivation uses the one that
// binds the agent.
//
// The derivation is an ALLOW-LIST of demonstrably inert tools, never a
// deny-list of recognised network tools, and the polarity is the whole
// design. A deny-list fails in the harmful direction as the tool surface
// grows: a future tool named, say, `curl_exec` matches no known pattern,
// so a workflow that genuinely can fetch would be judged incapable and
// its delegation WRONGLY REFUSED. Inverted, an unrecognised new tool
// makes a workflow look capable, the guard stays silent, and the worst
// case is the status quo ante. The check may under-fire; it cannot
// over-fire on a tool nobody taught it about.

// inertTools is the allow-list of tools proven unable to reach the
// network. A workflow counts as network-incapable only when every tool
// granted by every role its steps reach appears here.
//
// MAINTENANCE CONTRACT — read before adding an entry.
//
// What qualifies a tool: it must be incapable of originating a request
// to any host outside the daemon, under every argument a model can pass
// it. "Reads local files", "reads the project's own memory", "returns a
// clock value" qualify. Anything that takes a URL, shells out, calls an
// HTTP API, or dispatches to an MCP server does NOT — `run_shell`,
// `query_api` and every `mcp__*` name are the standing examples, and
// they are asserted absent by
// TestInertTools_ExcludesNetworkCapableTools.
//
// What a wrong entry costs: this list is the one thing the derivation
// cannot itself guard. Adding a tool that CAN fetch converts the guard
// into the over-firing form two review rounds were spent removing — it
// would start refusing delegations to workflows that were perfectly
// able to do the job, and the refusal names a workaround the caller
// does not need. Omitting an inert tool costs only silence: the guard
// declines to fire, which is the status quo ante. So when in doubt,
// leave it off.
//
// NOT consulted, and deliberately: the daemon's always-granted baseline
// (`memory_search`, `skill_fetch` — see internal/agenttools) is appended
// to every role's effective set at dispatch. The derivation reads the
// role's DECLARED allowlist only. Both baseline members read daemon-side
// state and neither can reach an external host, so the two views agree;
// if a future always-granted tool can fetch, this comment is where that
// changes.
var inertTools = map[string]struct{}{
	"current_time":            {},
	"file_read":               {},
	"file_write":              {},
	"file_edit":               {},
	"read_many_files":         {},
	"grep":                    {},
	"glob":                    {},
	"memory_search":           {},
	"set_reminder":            {},
	"cancel_reminder":         {},
	"update_reminder":         {},
	"update_operator_profile": {},
	"tool_result_read":        {},
	"get_conversation_window": {},
}

// ToolIsInert reports whether a tool name is on the inert allow-list.
// Anything not on the list — including a name this build has never seen
// — is treated as possibly network-capable.
func ToolIsInert(name string) bool {
	_, ok := inertTools[strings.TrimSpace(name)]
	return ok
}

// InertToolNames returns the allow-list, sorted. For tests and for
// operator-facing diagnostics that want to show what qualified.
func InertToolNames() []string {
	out := make([]string, 0, len(inertTools))
	for name := range inertTools {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// stepTypesGrantingOnlyDeclaredRoles lists the step types whose tool
// surface is fully described by the step's own `role`. Every other type
// can reach beyond it — `plan` lets a lead build an adaptive plan over
// the whole swarm, `parallel` fans out into other workflows,
// `call_project` / `spawn_project` / `a2a_call` cross the project
// boundary entirely, and `system` dispatches daemon-side handler code
// that this derivation cannot inspect. A workflow containing any of
// them is never claimed to be network-incapable, except a system step
// whose handler is in networkFreeSystemHandlers.
var stepTypesGrantingOnlyDeclaredRoles = map[string]struct{}{
	"agent":    {},
	"gate":     {},
	"approval": {},
}

// networkFreeSystemHandlers are system handlers whose package cannot reach
// the network: each one's package carries a test refusing every network
// import (net, net/http, netguard, the MCP and forge clients). A system step
// running one of these does not make a workflow network-capable. Only add a
// handler together with that test (GitHub #633: text.readability).
var networkFreeSystemHandlers = map[string]struct{}{
	"text.readability":        {},
	"grooming.check_ledger":   {}, // GitHub #1113: reads only the run's own artifacts
	"grooming.publish_report": {}, // GitHub #1336: the run's own artifacts
	"grooming.next_page":      {}, // GitHub #1239: the run's own artifacts and audit rows
}

// WorkflowIsNetworkIncapable reports whether wf, run by swarm, provably
// holds no tool that could reach the network.
//
// It returns false — "possibly capable", guard stays silent — whenever
// the answer cannot be PROVEN from the declared configuration:
//
//   - either argument is nil (an unknown / ad-hoc workflow, matching the
//     2026-06-05 require_input_artifacts guard's own carve-out);
//   - a step type that can reach roles or code outside its own `role`;
//   - a role the swarm does not define, so its tools are unknown;
//   - a role that declares NO allowedTools, which means UNRESTRICTED in
//     this codebase (see buildAgentInput and Server.roleToolAllowlist),
//     not "no tools";
//   - any granted tool that is not on the inert allow-list.
//
// A workflow with no agent-bearing steps at all is likewise not claimed
// incapable: there is nothing to have proven.
func WorkflowIsNetworkIncapable(wf *Workflow, swarm *Swarm) bool {
	if wf == nil || swarm == nil {
		return false
	}
	sawRole := false
	for _, step := range wf.Steps {
		if strings.TrimSpace(step.Type) == "system" {
			if _, ok := networkFreeSystemHandlers[strings.TrimSpace(step.Handler)]; ok {
				continue
			}
			return false
		}
		if _, ok := stepTypesGrantingOnlyDeclaredRoles[strings.TrimSpace(step.Type)]; !ok {
			return false
		}
		roleName := strings.TrimSpace(step.Role)
		if roleName == "" {
			continue
		}
		role := findSwarmRole(swarm, roleName)
		if role == nil {
			return false
		}
		if len(role.Permissions.AllowedTools) == 0 {
			return false
		}
		for _, tool := range role.Permissions.AllowedTools {
			if !ToolIsInert(tool) {
				return false
			}
		}
		sawRole = true
	}
	return sawRole
}

// findSwarmRole resolves a workflow step's role name against the swarm
// catalogue, honouring SwarmRole.Aliases the same way the executor's
// adaptive plan resolution does.
func findSwarmRole(swarm *Swarm, name string) *SwarmRole {
	for i := range swarm.Roles {
		if swarm.Roles[i].Name == name {
			return &swarm.Roles[i]
		}
	}
	for i := range swarm.Roles {
		for _, alias := range swarm.Roles[i].Aliases {
			if alias == name {
				return &swarm.Roles[i]
			}
		}
	}
	return nil
}

// AnswerSteps returns, sorted, the steps that can end a run, and so the ones
// that write a broker workflow's answer. A workflow define_workflow renders is
// a linear chain with exactly one; an operator workflow may branch and have
// several. The agent step template and the broker task prompt both take "the
// last step" from here (agent-administered design §18.10), so they cannot
// disagree.
//
// A step's success edges are its on_success, every gate target and every
// on_outcome target; on_fail is not one. gate and approval steps are
// pass-through: they write nothing, so they are never answer steps, and a
// terminal they reach is credited to the steps routing into them (§18.10,
// amendment 2026-10-12: counting on_success alone left a gate-routed broker
// workflow with no answer step, and its answer was refused as
// egress_no_output).
func (w *Workflow) AnswerSteps() []string {
	ends := map[string]bool{}    // pass-through step id -> reaches a terminal
	walking := map[string]bool{} // cycle guard
	var reachesEnd func(target string) bool
	reachesEnd = func(target string) bool {
		if _, ok := w.Terminals[target]; ok {
			return true
		}
		st, ok := w.Steps[target]
		if !ok || !isPassThroughStep(st.Type) {
			return false
		}
		if v, done := ends[target]; done {
			return v
		}
		if walking[target] {
			return false
		}
		walking[target] = true
		v := false
		for _, next := range successEdges(st) {
			if reachesEnd(next) {
				v = true
				break
			}
		}
		walking[target] = false
		ends[target] = v
		return v
	}
	out := []string{}
	for name, st := range w.Steps {
		if isPassThroughStep(st.Type) {
			continue
		}
		for _, next := range successEdges(st) {
			if reachesEnd(next) {
				out = append(out, name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// isPassThroughStep reports the step types that route without writing an
// artifact: a gate evaluates the previous step's result, an approval waits
// for a person. A future step type that writes no artifact must be added
// here, or it would be counted as an answer step (review-20261012-dac5).
func isPassThroughStep(typ string) bool {
	switch strings.TrimSpace(typ) {
	case "gate", "approval":
		return true
	}
	return false
}

// successEdges lists every transition a step takes when it does not fail:
// on_success, gate targets and on_outcome targets.
func successEdges(st WorkflowStep) []string {
	var out []string
	if st.OnSuccess != "" {
		out = append(out, st.OnSuccess)
	}
	for _, g := range st.Gates {
		if g.Target != "" {
			out = append(out, g.Target)
		}
	}
	for _, t := range st.OnOutcome {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// WantsOutputIngest reports whether the executor may ingest this workflow's
// OUTPUT artifacts into project memory: true unless ingest_output_artifacts
// is explicitly false. A nil workflow keeps the default (#614 C6).
func (w *Workflow) WantsOutputIngest() bool {
	return w == nil || w.IngestOutputArtifacts == nil || *w.IngestOutputArtifacts
}

// contextInputOwnedKeys are the task context keys another writer owns
// (design 09 §15, which owns this list): a workflow may not declare them.
var contextInputOwnedKeys = map[string]bool{
	"prompt": true, "inputFiles": true, "inputExtractions": true, "inputArtifactIDs": true,
	"inputDocumentPaths": true, "counterfactual": true, "companion": true, "repo_scope": true,
	"broker": true, "broker_inputs": true, "args": true, "callDepth": true,
	"cross_project_payload": true, "spawn_payload": true,
}

var contextInputName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

// deliverableProblem says what is wrong with one deliverables entry. Stored
// files have no folder, so an entry with one would never match.
func deliverableProblem(glob string) string {
	if strings.TrimSpace(glob) == "" || strings.TrimSpace(glob) != glob {
		return fmt.Sprintf("%q is empty or has spaces around it", glob)
	}
	if strings.Contains(glob, "/") {
		return fmt.Sprintf("%q names a folder: give the file name alone, as in report.md", glob)
	}
	if _, err := filepath.Match(glob, "probe"); err != nil {
		return fmt.Sprintf("%q is not a valid glob (%v)", glob, err)
	}
	return ""
}

// validateContextInputs checks a workflow's context_inputs (GitHub #1219).
func validateContextInputs(keys []string) error {
	if len(keys) > 16 {
		return fmt.Errorf("at most 16 keys, got %d", len(keys))
	}
	seen := map[string]bool{}
	for _, k := range keys {
		switch {
		case !contextInputName.MatchString(k):
			return fmt.Errorf("%q is not a key name (a letter, then letters, digits or _, at most 64)", k)
		case contextInputOwnedKeys[k]:
			return fmt.Errorf("%q is a key the daemon or another caller writes; declare your own key", k)
		case seen[k]:
			return fmt.Errorf("%q is listed twice", k)
		}
		seen[k] = true
	}
	return nil
}

// WorkflowCSV is one CSV file that an agent step keeps in a declared form.
type WorkflowCSV struct {
	File    string   `yaml:"file" since:"2027.1.0" doc:"The file's path. One that starts with project/ lies in the task's project folder, any other in the step's workspace. No wildcard."`
	Columns []string `yaml:"columns" since:"2027.1.0" doc:"The column names. The first line of the file must be exactly these, in this order, and every other line must have as many fields."`
	Filled  []string `yaml:"filled,omitempty" since:"2027.1.0" doc:"Those of the columns that may not be empty in any line."`
	// KeepLinesBy, OwnColumns and Quote: missions design 10.28.1.
	KeepLinesBy string            `yaml:"keep_lines_by,omitempty" since:"2027.1.0" doc:"The column that names a line. A line that the file held before the task must be, by that name, in this file or in another file of the list that has this key; else the step fails and names what is missing. Only for a file under project/."`
	OwnColumns  map[string]string `yaml:"own_columns,omitempty" since:"2027.1.0" doc:"Columns that belong to a person, each with the value that a task writes into a new line. A line with another value there keeps it and stays in the file. Needs keep_lines_by."`
	OpenedPage  string            `yaml:"opened_page,omitempty" since:"2027.1.0" doc:"The column with the address of a page. When a line's name was in none of the files with keep_lines_by before the task, the agent must have opened that page with web_fetch in this step. Needs keep_lines_by."`
	Quote       *WorkflowCSVQuote `yaml:"quote,omitempty" since:"2027.1.0" doc:"Checks a copied sentence: in each line that is new, or whose sentence, page or date of the check changed, the agent must have opened the page with web_fetch in this step, and the sentence must stand on it. Needs keep_lines_by."`
}

// WorkflowCSVQuote names the columns of a sentence that was copied from a page.
type WorkflowCSVQuote struct {
	Text    string `yaml:"text" since:"2027.1.0" doc:"The column with the sentence."`
	Page    string `yaml:"page" since:"2027.1.0" doc:"The column with the address of the page."`
	Checked string `yaml:"checked" since:"2027.1.0" doc:"The column with the date of the last check."`
}

// problem says why the rule cannot hold, or "".
func (c WorkflowCSV) problem(stepType string) string {
	switch {
	case stepType != "agent":
		return "only an agent step can have it"
	case strings.TrimSpace(c.File) == "" || filepath.IsAbs(c.File) || strings.Contains(c.File, "..") || strings.HasSuffix(c.File, "/") || strings.ContainsAny(c.File, "*?["):
		return fmt.Sprintf("file %q must be the relative path of one file, without .. and wildcards", c.File)
	case len(c.Columns) == 0:
		return fmt.Sprintf("%s: name at least one column", c.File)
	}
	for i, name := range c.Columns {
		if strings.TrimSpace(name) == "" || slices.Contains(c.Columns[:i], name) {
			return fmt.Sprintf("%s: column %d is empty or named twice", c.File, i+1)
		}
	}
	for _, name := range c.Filled {
		if !slices.Contains(c.Columns, name) {
			return fmt.Sprintf("%s: filled names %q, which is not one of the columns", c.File, name)
		}
	}
	switch {
	case c.KeepLinesBy == "" && (len(c.OwnColumns) > 0 || c.Quote != nil || c.OpenedPage != ""):
		return c.File + ": own_columns, opened_page and quote need keep_lines_by"
	case c.KeepLinesBy == "":
		return ""
	case !strings.HasPrefix(c.File, "project/"):
		return c.File + ": keep_lines_by is for a file under project/, any other is new in each task"
	case !slices.Contains(c.Filled, c.KeepLinesBy):
		return fmt.Sprintf("%s: keep_lines_by names %q, which is not one of filled", c.File, c.KeepLinesBy)
	}
	if c.OpenedPage != "" && !slices.Contains(c.Filled, c.OpenedPage) {
		return fmt.Sprintf("%s: opened_page names %q, which is not one of filled", c.File, c.OpenedPage)
	}
	for name := range c.OwnColumns {
		if !slices.Contains(c.Columns, name) {
			return fmt.Sprintf("%s: own_columns names %q, which is not one of the columns", c.File, name)
		}
	}
	if q := c.Quote; q != nil {
		for _, name := range []string{q.Text, q.Page, q.Checked} {
			if !slices.Contains(c.Filled, name) {
				return fmt.Sprintf("%s: quote names %q, which is not one of filled", c.File, name)
			}
		}
	}
	return ""
}
