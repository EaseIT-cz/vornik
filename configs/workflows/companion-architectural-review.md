---
workflowId: "companion-architectural-review"
displayName: "Companion: Architectural review"
description: "Reviews an attached document, diff, or PR for architectural issues. Host LLM clients (Claude Code etc.) delegate this when they want a second opinion without burning their own context. Attach the artifact under review as an input file — the reviewer reads the staged content, never project memory."
version: "1.3.1"
author: "Vadim Grinco <vadim@grinco.eu>"
license: "Proprietary"
entrypoint: "review"
# The review step reads the STAGED input artifact as its source of truth
# (v1.1.0+). Without an attached artifact the agent hard-fails at
# file_read(/app/input/task.json) → not-found. Declaring this makes the
# companion delegate handler REJECT an artifact-less delegation at submit with a
# clear message (companion_mcp.go), instead of queuing a doomed task that aborts
# opaquely. Attach via the /upload skill or delegate inputArtifacts.
require_input_artifacts: true
maxStepVisits: 1
maxIterations: 8
# 2026-09-23: 20m -> 40m. maxWallClock is the execution-level deadline and
# caps every step inside it: the step timeout raise to 1800s below was inert
# while this said 20m (executions kept dying at exactly 20m00s), and the model
# fallback doubles the step budget on top. 40m lets a full 1800s primary step
# run with 10m left for the fallback — NOT a full doubled fallback; this still
# caps the execution, which is its job.
maxWallClock: "40m"
cleanup_artifacts:
  - artifacts/out/review.md
# Scores this workflow's DECLARED output obligations — the
# require_output_glob entries above — as met/declared (2026-08-18).
# Chosen over pinned_case_validation because that kind needs the verifier to
# emit testing.cases[], which the local benchmark model managed 15% of the
# time against 100% for a 397B; "write the file you promised" is a contract a
# small model can actually keep. It measures delivery, NOT correctness: a
# workflow writing a valid but empty file scores 1.0. See
# https://docs.vornik.io
qualityScoring:
  kind: "contract_satisfaction"
steps:
  review:
    type: "agent"
    # Output contract (customer report 2026-08-03): the role schema permits a
    # declared refusal, so without this a step that writes nothing still
    # counted as success. At least one file matching this glob must be written
    # DURING this step or the step fails into on_fail. Filename-specific on
    # purpose — a wildcard would be satisfied by an upstream artifact re-staged
    # into artifacts/out/ while this step runs.
    require_output_glob: "artifacts/out/review.md"
    # GitHub #751: the review opens with the verdict and the actions
    # (reviewable-output design §6.12); the prompt below states the format.
    require_review_actions: true
    role: "reviewer"
    on_success: "measure"
    on_fail: "failed"
    # 2026-09-23: raised 814s -> 1800s. Three consecutive round-3 reviews of
    # ~50KB design documents were killed mid-step ("task left executor in
    # non-terminal status RUNNING", ~20min per attempt across 3 attempts). The
    # round-2 review of a 39.5KB doc completed in ~9.5min, so the step was
    # sitting just under the old ceiling and the documents grew across rounds.
    timeout: "1800s"
  # GitHub #633: the daemon measures the reviewed documents (words, sentence
  # length, hedges, vague references) and attaches readability.md to the
  # result, with no model in between. AFTER the review on purpose: a step
  # before the reviewer would frame the caller's brief "for reference"
  # (agent_input_context.go; reviewable-output design §6.4). Both outcomes
  # end the task: the review's own outcome decides it.
  measure:
    type: "system"
    handler: "text.readability"
    on_success: "done"
    on_fail: "done_unmeasured"
    timeout: "2m"
terminals:
  done:
    status: "COMPLETED"
  # A failed readability measurement does not change the review's own outcome,
  # but it must not be recorded like a measured one: recovery:true records a
  # recovery event with this terminal's name, and tells the
  # workflow_onfail_masking doctor check that the route is intentional. The
  # caller reads the message as end_message in `result` (GitHub #1268).
  done_unmeasured:
    status: "COMPLETED"
    recovery: true
    message: "Architectural review completed; the readability measurement failed, so readability.md is missing"
  failed:
    status: "FAILED"
    message: "Architectural review failed"
---

# Companion: Architectural review

One-shot reviewer pass. The host LLM client attaches the artifact
under review (a design doc, a diff, a PR description) as an input
file; the reviewer role reads that staged content and produces
`artifacts/out/review.md` with a verdict + findings + suggestions,
which the plugin returns to the host on its next `result(task_id)`
call.

## Prompts

### review

**Review the STAGED INPUT, not memory.** The artifact under review
is attached to this task as an input file — read it from the staged
inputs (the `inputFiles` / `inputExtractions` in your context,
materialised under `/app/input/uploads/`). Treat that file's content
as the single source of truth for what you are reviewing.

Do **NOT** review from `recall` / project memory. The RAG store can
hold several stale revisions of the same document, and reviewing
those yields contradictory, out-of-date findings (e.g. flagging a
"contradiction" that is just two ingested drafts, or a "missing"
piece that shipped after the snapshot). Use `recall` ONLY to
cross-reference *other* components the reviewed artifact depends on
— never as the source of the artifact itself. You also cannot see
the wider repo: do not assume `read_many_files`/`grep`/`glob` over
source paths will return anything, and never infer "drift from
shipped code" from absent files — say the code wasn't available
instead.

Fallbacks: for a diff or PR passed inline in the task payload
(`diff:`, `pr_url:`), review that text directly. If no input
artifact is staged and the payload carries no inline content, write
a review that says exactly that — "no reviewable content was
provided" — rather than reviewing memory chunks.

**Start with the verdict and the actions** (GitHub #751). The first lines
of `review.md` are a line `Verdict: …` with at most two sentences of why,
then a heading `## Actions` with a numbered list: one thing to do per item,
with `file:line` where it applies. When nothing needs doing, write the single
line `No action: ship.` instead of the heading. All of it within the first
150 words. The findings and their evidence come after. The daemon checks
this and sends the review back once if it is missing.

Produce `artifacts/out/review.md` per the reviewer role's contract.
Focus on architectural concerns over micro-style: coupling,
cohesion, separation of concerns, error boundaries, observability
hooks, surprise blast radius. Formatting nits (whitespace, Markdown
style) are out of scope.

Add a "Readability" section: whether a person can review the subject in
reasonable time. Each finding quotes the passage (at most two lines), names one class
(verbose, jargon, vague-reference, hedge, buried-lead, repetition,
passive-abstract, over-complex-code) and gives the rewrite. A rewrite keeps
every fact of the passage; do not offer one that drops a fact. Count what
you cite (words, sentences over 30 words, references a reader cannot
resolve); never estimate. The daemon attaches its own counts to the result
after your review.

If the subject cannot be reviewed in reasonable time, say why with those
counts; the verdict is then not GREEN. Otherwise readability findings are
minor and alone never change the verdict.
