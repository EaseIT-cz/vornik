<!-- Generated from source — do not edit by hand. -->

# Workflow file reference

A workflow file (`configs/workflows/<id>.md`, YAML front matter) declares a capability: its steps, the role that runs each, and how steps hand work on. The keys below are the documented ones, by dotted YAML path; `[]` marks a field of each entry of a list or map.

| Key | Type | Description |
|---|---|---|
| `workflowId` | string | The workflow's unique identifier; required. |
| `owner_project` | string | The project that owns this definition, a project copy made when one of its users edited a shared one. Only that project may reference it. |
| `copied_from` | string | The id of the shared definition this project copy was made from. |
| `displayName` | string | A human-readable name for the workflow. |
| `description` | string | A short, free-form summary of the workflow's intent, surfaced in the dashboard, picker and doctor report. It is required by the workflow_md_shape doctor check and is hard-capped in length. |
| `version` | string | Records the workflow version for tracking. |
| `entrypoint` | string | The ID of the first step to execute; required. |
| `steps[].type` | string | The step type, required: agent, gate, approval, plan, call_project, spawn_project, a2a_call, system, parallel or decide. |
| `steps[].role` | string | Names the swarm role that performs this step when type is agent. |
| `steps[].prompt` | string | The instruction given to the agent for this step. |
| `steps[].maxToolIterations` | int | Lowers, but never raises, the step role's tool-call budget, in tool calls; zero or unset leaves the role's configured budget unchanged. |
| `steps[].on_success` | string | Names the next step to transition to when the step succeeds. |
| `steps[].on_fail` | string | Names the step to transition to when the agent fails. If empty, the failure fails the entire execution. |
| `steps[].gates[].condition` | string | The expression to evaluate for this gate, such as review.approved == true. |
| `steps[].gates[].target` | string | The step or terminal to transition to when condition is true. |
| `steps[].on_outcome` | map | Routes a system step by mapping the handler's reported outcome to a step or terminal. A failure still follows on_fail; otherwise an outcome absent from the map falls back to on_success. |
| `steps[].timeout` | string | Sets this step's time limit, using a duration string such as 30m. |
| `steps[].retry.on` | list | Lists step error classes to retry in addition to the executor's existing predicate; it can widen retries but never narrow them. Empty leaves the existing predicate unchanged, and values must belong to the step-outcome class vocabulary. |
| `steps[].retry.max_attempts` | int | Caps the number of attempts. Zero uses the executor's default infrastructure retry limit. |
| `steps[].retry.backoff` | string | Selects how retry delay grows; the only implemented strategy is exponential (RetryBackoffExponential). Empty uses the default, and validation rejects any other value. |
| `steps[].retry.initial_delay` | string | Sets the first retry sleep as a Go duration. Empty uses the executor's default infrastructure retry base delay. |
| `steps[].handler` | string | Names the system handler that runs a system step, resolved from the executor's handler registry. Required when type is system; ignored for other step types. |
| `steps[].gating_reviews` | bool | On a forge.post_review step, posts the verdict as an APPROVE or REQUEST_CHANGES review, which can satisfy branch protection and trigger auto-merge, instead of a plain comment. Defaults to false, preserving a non-gating comment; ignored for other step types. |
| `steps[].mask_secrets` | bool | On a forge.fetch_diff step, masks every value found by the secret detector and proves the mask with a rescan, failing closed. |
| `steps[].ground_findings` | bool | On a forge.post_review step, drops findings that are not on an added line or that contain a secret-shaped value. |
| `steps[].check_run` | bool | On a forge.post_review step, also posts a check run beside the review. |
| `steps[].check_conclusion` | string | Conclusion of the check run: empty for neutral, or from_verdict to fail it when a blocking finding is kept. |
| `steps[].gather` | list | Names the earlier steps whose messages a context.gather step re-emits for the next agent. |
| `steps[].description_from` | string | On a forge.open_change_request step, names the step whose result holds change_request.title and change_request.text. The draft that a mission's task opens then has that title and text, with secrets masked and without working links or mentions. Without it, or when one of the two is missing, the draft names the issue only. Other change requests ignore it. |
| `steps[].independent_of` | list | On an agent step that checks other steps' work, names those agent steps. The step's role should then run a model of another family than theirs, fallbacks included; vornikctl doctor warns when it does not. It does not stop a run. |
| `steps[].delegated_workflow` | string | Pins the workflow used by delegatedTasks emitted by this step when a delegation spec does not set its own. Empty uses the spec's own workflow, then the project default. |
| `steps[].require_output_glob` | string | Requires an agent step to write at least one file matching this glob during the step, or the step fails with a schema violation and receives one corrective retry before giving up. Globs starting with project/ resolve against the task's worktree or persistent project directory; all others resolve against the step's staging workspace. The step's role needs a file-writing tool (file_write, file_edit, run_shell or document_render, or no allowedTools list); otherwise the doctor's workflow_swarm_compat check warns. |
| `steps[].require_review_actions` | bool | Requires the review file matched by require_output_glob to open with a Verdict: line and a numbered ## Actions list, or No action: ship., within its first 150 words. A violation receives one corrective retry, then follows on_fail; a list that is complete and in its place but too long is accepted after that retry. |
| `steps[].require_csv` | list | On an agent step, CSV files whose form the daemon checks after the step. A file that is missing, larger than 4 MB or not as declared fails the step with a schema violation; the agent gets one corrective retry, then on_fail applies. A value that begins with =, +, - or @ is refused too, because a spreadsheet would run it as a formula. |
| `steps[].require_csv[].file` | string | The file's path. One that starts with project/ lies in the task's project folder, any other in the step's workspace. No wildcard. |
| `steps[].require_csv[].columns` | list | The column names. The first line of the file must be exactly these, in this order, and every other line must have as many fields. |
| `steps[].require_csv[].filled` | list | Those of the columns that may not be empty in any line. |
| `steps[].require_csv[].keep_lines_by` | string | The column that names a line. A line that the file held before the task must be, by that name, in this file or in another file of the list that has this key; else the step fails and names what is missing. Only for a file under project/. |
| `steps[].require_csv[].own_columns` | map | Columns that belong to a person, each with the value that a task writes into a new line. A line with another value there keeps it and stays in the file. Needs keep_lines_by. |
| `steps[].require_csv[].opened_page` | string | The column with the address of a page. When a line's name was in none of the files with keep_lines_by before the task, the agent must have opened that page with web_fetch in this step. Needs keep_lines_by. |
| `steps[].require_csv[].quote` | struct | Checks a copied sentence: in each line that is new, or whose sentence, page or date of the check changed, the agent must have opened the page with web_fetch in this step, and the sentence must stand on it. Needs keep_lines_by. |
| `steps[].require_csv[].quote.text` | string | The column with the sentence. |
| `steps[].require_csv[].quote.page` | string | The column with the address of the page. |
| `steps[].require_csv[].quote.checked` | string | The column with the date of the last check. |
| `steps[].require_tools` | list | Requires each named tool to have at least one successful call recorded in the step's tool audit log after an otherwise-successful agent run, or the step fails with a schema violation and receives one corrective retry. Names may be fully qualified as mcp__server__tool or use the bare tool segment. |
| `steps[].auth_failure_mode` | string | Decides whether an auth-class tool failure fails the step: "fail" (the default) or "continue". "continue" opts out of failure routing only; the failure is still recorded, counted by the connector-auth check and raises the operator alert. |
| `steps[].stage_child_artifacts` | bool | On a resume-after-children consumer step, stages the delegated children's output artifacts from durable storage into this step's artifacts/in/ and injects a summary of expected, staged, missing, and empty inputs into its context. Default false leaves existing behaviour unchanged. |
| `steps[].stage_child_artifacts_include` | string | Optionally narrows which child artifacts are staged, using filepath.Match syntax against each artifact's own filename; empty (the default) stages every artifact from each child's latest completed execution. A child that produced artifacts but none matching the glob is reported in the summary's empty list. |
| `steps[].maxVisits` | int | Caps how many times this step may be entered, tighter than the workflow-global visit cap. Zero or unset applies no per-step cap; exceeding it routes to on_fail with the prior step's result instead of raising the global hard error. |
| `steps[].target_project` | string | The callee project's ID. Required when type is call_project. |
| `steps[].target_workflow` | string | The workflow ID the callee project should run. Required when type is call_project. |
| `steps[].payload` | map | Input for the called task. The field prompt becomes its task text; all other fields follow as JSON. Values may contain ${outputs.<step>.<field>} references, which the executor interpolates when the step starts. |
| `steps[].expect.schema` | string | On a call_project step: id of the schema the result must name in its schema field, and match when the schema registry holds it. A mismatch rejects the call and takes the caller's on_fail. Unset accepts any result that is a JSON object. |
| `steps[].files` | list | On a call_project step: names of files that earlier steps wrote to artifacts/out/. The called task gets copies in artifacts/in/. At most 10 files and 5 MB together; a file no step wrote fails the step. |
| `steps[].cancel_on_timeout` | bool | When true, the timeout scanner also cascade-cancels the callee task in addition to recording the timeout. Default false leaves the callee running so its work may still be useful. |
| `steps[].template` | string | Project-template slug to materialise for a spawn_project step. Required for that type and must appear in both the project-template catalog and the spawning project's AllowSpawn.Templates allowlist. |
| `steps[].params` | map | Template parameter values used when rendering the spawned project's template. The catalog validator rejects unknown keys, missing required fields, and regex or enum violations; name conventionally supplies the project slug. |
| `steps[].initial_task.workflow` | string | Workflow, in the spawned project, that its first task runs. Empty uses that project's defaultWorkflowId. |
| `steps[].initial_task.payload` | map | Input for the spawned project's first task. The field prompt becomes its task text; all other fields follow as JSON. |
| `steps[].agent_url` | string | The partner agent's endpoint, typically <host>/a2a/v1/agents/<project>/<workflow>. Required when the step type is "a2a_call"; the step posts to its tasks endpoint and consumes the resulting SSE stream. |
| `steps[].api_key_env` | string | Names the environment variable holding the X-API-Key header value for outbound calls. Empty sends no auth header, suitable only for open or public endpoints; the secret itself stays out of the workflow file. |
| `steps[].branches[].id` | string | A workflow-unique, non-empty identifier for the branch leg, surfaced in fan-in and observability so a missing leg can be named. |
| `steps[].branches[].role` | string | The swarm role that runs the leg; required. |
| `steps[].branches[].prompt` | string | The instruction handed to the leg's agent; required. |
| `steps[].branches[].workflow` | string | Pins the sub-workflow the leg runs under; it must resolve to a known workflow ID. Empty makes a default single-agent leg. |
| `steps[].branches[].model` | string | Runs the leg on this model instead of its role's model. Empty uses the role's model. |
| `steps[].join` | string | Names the non-parallel consumer step where the parent resumes after the fan-out legs terminate, subject to join_policy. Required for a parallel step and its only forward edge; that step cannot set on_success, on_fail, or gates. |
| `steps[].join_policy` | string | Controls when the parent proceeds to join after all legs are terminal: all (the default) requires all legs to succeed, best_effort requires at least one, and quorum:<n> requires at least n. Evaluation happens only after every leg is terminal, with no early short-circuit or cancellation. |
| `steps[].attempts.role` | string | Role that runs every attempt. |
| `steps[].attempts.prompt` | string | The instruction given to each attempt; empty uses the step's prompt. |
| `steps[].attempts.models` | list | Models to try the same work on, one attempt each. |
| `steps[].attempts.count` | int | Number of attempts on the role's own model, when models is empty. |
| `steps[].attempts.workflow` | string | Sub-workflow each attempt runs under. Empty runs a single-agent attempt. |
| `steps[].decide.candidate` | string | Names the file under artifacts/out/ that each branch writes for the decide step. |
| `steps[].decide.command` | string | The evidence command to run in each candidate's tree. Empty means the verifier role decides instead. |
| `steps[].decide.timeout` | string | Bounds one candidate's command. Empty defaults to 10 minutes. |
| `steps[].decide.max_total` | string | Bounds the whole decide step as a duration. Empty defaults to N times the per-candidate timeout. |
| `steps[].decide.protected` | list | Lists globs for files a candidate may not add, edit, or delete. Empty uses the default decide protection set. |
| `steps[].decide.verifier_role` | string | Names the role that decides when command is empty. |
| `steps[].decide.mode` | string | Selects command (the default), where each candidate's tree runs command over protected tests, or cross_test, where each candidate's implementation runs against the other candidates' tests. |
| `steps[].decide.tests` | list | Lists the globs that classify a changed file as a test file in cross_test mode. Empty uses the default decide test globs. |
| `terminals[].status` | string | The terminal's final status: COMPLETED, FAILED, or CANCELLED. |
| `terminals[].message` | string | What the terminal says about the way the task ended. A FAILED terminal's message starts the task's error. A COMPLETED terminal's message is shown on the task page, in the task's API answer (endMessage) and in the companion result (end_message); the companion result leaves it out for a broker workflow or project and for a broker-project or agent-admin key. With recovery: true it also opens the completion notice. Write a fixed text that is true on every route to the end: values are not substituted. |
| `terminals[].recovery` | bool | Marks a COMPLETED terminal as an intentional graceful-recovery exit reached through on_fail, so it is not reported as a failure silently masquerading as success. |
| `qualityScoring.kind` | string | How the execution's quality is scored: pinned_case_validation or contract_satisfaction. |
| `qualityScoring.producerStep` | string | Step whose output the scorer reads as the work produced. |
| `qualityScoring.verifierStep` | string | Step whose output the scorer reads as the verifier's evidence. |
| `config_assistant_enabled` | bool | Per-workflow kill switch for the configuration assistant: only an explicit false disables it, while absent leaves it enabled. |
| `resume_after_children` | bool | Opts a custom workflow into the strict-adaptive resume guard: after a step delegates child tasks and the parent waits for them, the resumed execution advances to the step's on-success target instead of re-running the delegate. Built-in adaptive workflows get this implicitly. |
| `maxStepVisits` | int | Limits how many times a single step can be visited before the workflow fails, preventing infinite rework loops. Default 3. |
| `maxIterations` | int | Limits the total number of step transitions in the workflow loop before the execution is terminated, acting as a global circuit breaker. Default 20. |
| `maxWallClock` | string | A Go duration string, such as "30m" or "1h", setting a hard ceiling on one execution's wall-clock time; the executor cancels the run when it elapses. Empty means no cap. |
| `cleanup_artifacts` | list | Lists workspace-relative paths the executor deletes at workflow start, before the entrypoint runs, so downstream steps cannot read stale output. Paths must be explicit files inside the workspace; missing files are ignored, and per-file delete errors are logged without failing the workflow. |
| `pedantic` | bool | When true, disables swarm recovery for every task running this workflow: on_fail routing goes straight to the configured terminal failure target instead of surfacing a decision checkpoint. It overrides the project-level flag, but a task-level flag can override it; absent defers to project and task scope. |
| `a2a.publish` | bool | When true, makes the workflow discoverable through the daemon's agent card index and reachable through its A2A task endpoint; the workflow's project still controls access through API-key auth. |
| `a2a.projects` | list | Lists the project IDs under which the workflow is published as an A2A agent. When empty, publishing falls back to the project whose default workflow it is. |
| `a2a.answer.artifact` | string | Names the output file the answer is read from, using the name the agent gave it before the executor's disambiguation suffix. |
| `a2a.answer.fields` | list | Lists the only top-level keys of the artifact's JSON object that are sent to the caller. |
| `a2a.answer.maxBytes` | int | Caps the re-encoded answer in bytes; over the cap the caller receives nothing. |
| `a2a.answer.codeBlocks` | string | Sets how fenced code blocks in the answer are handled: "refuse" (the default when empty) or "strip". |
| `a2a.dailyQuotaPerKey` | int | Sets how many tasks of this workflow one caller key may create per UTC day. 0 uses the daemon's default daily quota. |
| `require_input_artifacts` | bool | When true, makes inputArtifacts mandatory for companion delegate() calls targeting this workflow; artifact-less delegations are rejected up front. |
| `context_inputs` | list | The task-context keys (for example a REST caller's --context-json) that reach this workflow's agents, rendered into each step's prompt as a 'Task inputs' block. Undeclared keys reach no agent. System keys (prompt, args, repo_scope and the like) are refused. |
| `ingest_input_artifacts` | bool | When true, the executor ingests the task's staged input artifacts directly into project RAG memory after the workflow completes, without an agent copy step. When false or unset, this deterministic ingest does not run. |
| `ingest_output_artifacts` | bool | When set to false, keeps the task's output artifacts out of project memory. Absent means ingest them, matching the default behaviour. |
| `broker.input_schema` | map | The JSON Schema object that delegate() validates the caller's inputs against; broker workflows refuse a prompt. |
| `broker.egress.artifacts` | list | Names additional approved whole-file outputs for egress; empty denies all. |
| `broker.egress.output` | string | Identifies the original file name, before the executor's disambiguation suffix, of the output artifact used for egress. |
| `broker.egress.schema` | map | Supplies the JSON Schema that the egress output document is validated against. |
| `broker.egress.max_bytes` | int | Caps the egress document in bytes; 0 uses the daemon's default egress cap. |
| `broker.egress.provenance` | string | Marks egress provenance as "third_party" (the default) or "first_party". |
| `broker.egress.expects_reply` | bool | Says the answer asks the person something, so a voice client should listen for a reply (it opens a conversation instead of announcing). catalog and result carry it; Vornik keeps no conversation state. |
| `broker.proposes[].action` | string | Names the proposal's action kind; it must be unique within the workflow. |
| `broker.proposes[].tool` | string | The MCP tool the daemon calls after approval, named as mcp__<server>__<tool>. The server must be declared broker_write, and no role may hold the tool. |
| `broker.proposes[].output` | string | The bare .json file name the agent writes the proposal to. |
| `broker.proposes[].args_schema` | map | The JSON Schema that bounds the arguments the agent may draft. |
| `broker.proposes[].max_args_bytes` | int | Caps the proposal file size in bytes; 0 uses the daemon's default proposal-argument cap. |
| `broker.proposes[].approval_ttl` | string | A duration string for how long a proposal waits for approval; empty means 24 hours. |
| `broker.proposes[].standing.key` | list | Arguments a standing grant pins exactly; must include every argument the args_schema marks x-destination, so a covered write cannot add a recipient. Setting standing makes the proposal eligible for standing grants. |
| `broker.proposes[].standing.max_days` | int | Longest a standing grant lasts, in days. 0 or unset means the ceiling of 7; the daemon may lower it, never raise it. |
| `broker.proposes[].standing.max_uses` | int | Most writes one standing grant covers. 0 or unset means the ceiling of 20; the daemon may lower it, never raise it. |
| `broker.proposes[].batch` | bool | When true, the proposal file is a list of items and each is staged as its own row. Allowed only for a daemon tool whose schema the daemon owns. |
| `broker.schedule.cron` | string | A 5-field POSIX cron expression, evaluated in the schedule's timezone. |
| `broker.schedule.timezone` | string | An IANA timezone name for the schedule; empty means UTC. |
| `broker.schedule.inputs` | map | Fixed inputs for every scheduled run; they must be valid against the workflow's input_schema. |
| `broker.schedule.notify` | struct | Where each scheduled run pushes its state (end, input-required, approval-required, its write actions), as delegate's notify does. Approved with the schedule. |
| `broker.schedule.notify.url` | string | The push URL: http or https, never localhost, loopback or link-local; a private address must also be in the project's companion_push.allowed_cidrs. |
| `broker.schedule.notify.token_from` | string | The bearer token, as a secret:// reference in the workflow's namespace and the project's permissions.secrets. Unset: pushes carry no bearer. |
| `broker.hand_over.workflow` | string | The full ID of the target workflow in ns--project--slug form. |
| `broker.hand_over.documents` | map | Maps each target document property to an artifacts/out path among this workflow's harvested outputs. |
| `broker.hand_over.inputs` | map | Supplies fixed values for the target workflow's other inputs. |
| `proposes[].action` | string | Names the proposal's action kind; it must be unique within the workflow. |
| `proposes[].tool` | string | The MCP tool the daemon calls after approval, named as mcp__<server>__<tool>. The server must be declared broker_write, and no role may hold the tool. |
| `proposes[].output` | string | The bare .json file name the agent writes the proposal to. |
| `proposes[].args_schema` | map | The JSON Schema that bounds the arguments the agent may draft. |
| `proposes[].max_args_bytes` | int | Caps the proposal file size in bytes; 0 uses the daemon's default proposal-argument cap. |
| `proposes[].approval_ttl` | string | A duration string for how long a proposal waits for approval; empty means 24 hours. |
| `proposes[].standing.key` | list | Arguments a standing grant pins exactly; must include every argument the args_schema marks x-destination, so a covered write cannot add a recipient. Setting standing makes the proposal eligible for standing grants. |
| `proposes[].standing.max_days` | int | Longest a standing grant lasts, in days. 0 or unset means the ceiling of 7; the daemon may lower it, never raise it. |
| `proposes[].standing.max_uses` | int | Most writes one standing grant covers. 0 or unset means the ceiling of 20; the daemon may lower it, never raise it. |
| `proposes[].batch` | bool | When true, the proposal file is a list of items and each is staged as its own row. Allowed only for a daemon tool whose schema the daemon owns. |
| `deliverables` | list | The output files meant for the person who gets the result, as file names or globs without a folder, such as triage-report.md or deliverable.*. Only these are attached to or listed in a message; the others stay with the task, and the message says how many there are. When no file matches, none is sent and the message says so. The list also covers the tasks this workflow delegates to. Absent means every output file is delivered. |
