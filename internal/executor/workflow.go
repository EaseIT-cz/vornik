package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/mediakind"
	"vornik.io/vornik/internal/memoryscope"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/stepid"
	"vornik.io/vornik/internal/stepoutcome"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/textutil"
)

// errExecutionPaused is returned when an execution is paused (e.g. awaiting approval
// or waiting for delegated child tasks to complete).
var errExecutionPaused = errors.New("execution paused awaiting approval")

// errDelegatedChildFailedTerminal marks a failure that re-running the task
// cannot fix: a delegating parent resumed after a delegated child FAILED,
// its entrypoint has no on_fail target, so it can only fast-fail again on
// the same terminal child. handleFailure treats this as non-retryable
// (exhausts the attempt budget) so the parent doesn't burn every attempt
// re-hitting the same wall in milliseconds — the retry-storm guard.
var errDelegatedChildFailedTerminal = errors.New("delegated child failed and the resume step has no on_fail target")

// executeWorkflowAttempt runs through the workflow steps starting from the
// current position until a terminal is reached or the execution is paused.
func (e *Executor) executeWorkflowAttempt(ctx context.Context, task *persistence.Task, execution *persistence.Execution, plan *executionPlan, timeout time.Duration) (string, []byte, []string, error) {
	state := loadExecutionState(execution)
	if state.PausedReason != "" && goesOn(state) {
		// A run is not paused. Kept, an earlier shutdown's reason would hide the
		// next one, and a restart would resume what a person has paused
		// (GitHub #1439). Written at once: a pause can come before a checkpoint.
		state.PausedReason = ""
		if err := e.saveExecutionState(ctx, execution, state); err != nil {
			e.logger.Warn().Err(err).Str("execution_id", execution.ID).Msg("workflow: the old pause reason stays until the next checkpoint")
		}
	}
	currentStepID := plan.workflow.Entrypoint
	if execution.CurrentStepID != nil && *execution.CurrentStepID != "" {
		currentStepID = *execution.CurrentStepID
	}

	completedSteps := append([]string{}, execution.CompletedSteps...)

	// Workflow-start artifact cleanup: when the workflow YAML lists
	// cleanup_artifacts, wipe those files from the workspace BEFORE
	// the entrypoint step runs. Defense-in-depth against a producer
	// agent (e.g. researcher) failing to overwrite a canonical file
	// (artifacts/out/research.md) — without this, a downstream step
	// (writer) silently consumes the prior task's content. Only
	// fires at the actual start of execution: a resumed/paused
	// execution that re-enters somewhere mid-workflow keeps its
	// already-written files. Errors NEVER fail the workflow.
	if currentStepID == plan.workflow.Entrypoint && len(completedSteps) == 0 {
		workspaceDir := workflowEffectiveWorkspaceDir(e, plan, task)
		_ = applyWorkflowArtifactCleanup(workspaceDir, plan.workflow, e.logger)
		// One-line announce of the pedantic flag at the start of
		// every fresh execution so operators can confirm at a
		// glance that strict-instruction-following took effect
		// (trading + compliance contexts; see swarm-recovery LLD §6).
		if resolvePedantic(task.Payload, plan.workflow, plan.project) {
			e.logger.Info().
				Str("task_id", task.ID).
				Str("execution_id", execution.ID).
				Str("workflow", plan.workflow.ID).
				Msg("pedantic mode active — recovery routing disabled, on_fail goes straight to terminal")
		}
	}
	var lastContainerID string
	var lastResult []byte
	// stepArtifacts is what the next step stages: the task's uploads plus
	// carriedOutputs, the outputs of every earlier succeeded agent step
	// (15-artifact-store.md §14, GitHub #918).
	var stepArtifacts []map[string]string
	var carriedOutputs []map[string]string
	var lastResultMessage string
	// systemChain accumulates consecutive system steps' output so an agent
	// receives ALL of it, not only the last step's. See the type's doc comment
	// for the incident (headmatch PR #53, 2026-09-09).
	var systemChain systemResultChain
	// lastResultErr carries the original error that produced lastResultMessage
	// so resolveTerminalOutcome can wrap it with %w and preserve the error
	// chain (e.g. context.Canceled) for ClassifyExecutionFailure. Only set
	// when a step fails; nil on success or when the error came from a string
	// source that has no underlying error value (Fix-3, 2026-06-21).
	var lastResultErr error

	// Fork-from-step prompt override (Feature #1 Phase B). Applied
	// at most once per execution — on the first time we hit the
	// forked step. Subsequent retries of the same step run with the
	// workflow's original prompt; the override is operator
	// guidance that's already "in the conversation" once consumed.
	forkOverrideApplied := false

	// Task-level input artifacts from task.Payload.context.inputFiles
	// (user uploads from Telegram, API attachments). Persisted across
	// every step of this workflow: each step's container starts from a
	// fresh tempRoot, so re-staging is mandatory for multi-step
	// workflows where a downstream step (e.g. `write` after
	// `research`) needs access to the original source material the
	// upstream step's output summary alone can't carry.
	//
	// Pre-2026-05-16 this was a one-shot prepend on stepArtifacts —
	// the writer step in a research workflow on an adaptive parent
	// silently lost the user's uploaded PDF because the executor
	// replaced stepArtifacts with the researcher's output artifacts
	// after step 1. Operator-reported on a CV-extraction task:
	// "writer claimed it preserved the CV but the file never
	// reached its container".
	//
	// Staging also follows what the roles can read (media routing LLD §4.2a):
	// a step whose role cannot open extractions forces the same staging a
	// declared require_input_artifacts does, within the same cap.
	stagingDecision := decideInputStaging(plan)
	taskInputArtifacts := extractTaskInputArtifacts(task.Payload, e.config.MediaStageMaxBytes,
		stagingDecision.force, requireInputStageMaxBytes)
	// GitHub #351: a payload path is only a selector among the project's own
	// artifact rows (15-artifact-store.md §13.2 C2).
	taskInputArtifacts = e.confineTaskInputArtifacts(ctx, task, taskInputArtifacts)
	e.observeInputStaging(task.ID, task.Payload, taskInputArtifacts, stagingDecision)
	stepArtifacts = append(stepArtifacts, taskInputArtifacts...)
	// An execution that re-enters mid-workflow (an automatic resume, an
	// approval's resume, a child wait, a daemon restart, RetryFromStep) has
	// no in-memory handoff: restage every completed step's checkpointed
	// outputs (GitHub #123, design §8.3 D4; 15-artifact-store.md §14.3,
	// #919). Nil for a fresh execution.
	carriedOutputs = autoResumeHandoff(state, completedSteps)
	stepArtifacts = append(stepArtifacts, carriedOutputs...)
	// ...and hand the resumed step the last carried step's message, as the
	// in-memory loop would have; empty for every other execution.
	lastResultMessage = autoResumePreviousMessage(state, completedSteps)

	// Before any step can use what a subtask brought back (GitHub #1311).
	if err := e.takeOverSubtaskSources(ctx, task); err != nil {
		return "", nil, completedSteps, markRetryable(err)
	}

	// A resume after a call_project step reads the call's outcome before
	// running anything (GitHub #636, #664; inter-project orchestration
	// design, amendment 2026-11-06).
	if state.CallResume != nil {
		out := e.applyCallResume(ctx, task, plan, &state)
		switch out.kind {
		case callResumeOnFail:
			lastResultMessage = out.err.Error()
			lastResultErr = out.err
			currentStepID = e.effectiveOnFail(task, plan, execution, out.stepID, out.onFail)
		case callResumeFail:
			return "", nil, completedSteps, out.err
		case callResumePause:
			if err := e.park(ctx, task, execution, out.stepID, persistence.TaskStatusWaitingForChildren); err != nil {
				return "", nil, completedSteps, err
			}
			// The call may have been closed since it was read. Its wake-up then
			// found this caller running and did nothing (GitHub #1338).
			// Whoever closes a call wakes the caller afterwards, so one look is enough.
			cpc, err := e.cpcRepo.Get(ctx, state.CallResume.CPCID)
			if err != nil {
				e.logger.Warn().Err(err).Str("task_id", task.ID).Str("cpc_id", state.CallResume.CPCID).
					Msg("call_project resume: the call could not be read again; the caller may wait although it is done")
			} else if callClosed(cpc) {
				e.unblockParentIfChildrenDone(ctx, task.ID)
			}
			return "", nil, completedSteps, errExecutionPaused
		}
		if err := e.saveCheckpoint(ctx, execution, currentStepID, completedSteps, state); err != nil {
			return "", nil, completedSteps, err
		}
	}

	// Loop protection: track how many times each step is visited.
	maxVisits := plan.workflow.MaxStepVisits
	if maxVisits <= 0 {
		maxVisits = 3
	}
	// Counterfactual budget override (VariableBudget) tightens
	// the cap when the operator wants to probe a smaller iter
	// budget. Override only LOWERS — a higher value than the
	// workflow's own cap is ignored so the replay doesn't gain
	// more headroom than the original had.
	cfBudget := e.counterfactualFor(task).Budget
	if cfBudget.MaxItersPerStep > 0 && cfBudget.MaxItersPerStep < maxVisits {
		maxVisits = cfBudget.MaxItersPerStep
	}
	maxIterations := plan.workflow.MaxIterations
	if maxIterations <= 0 {
		maxIterations = 20
	}
	visitCount := make(map[string]int)
	if state.VisitCounts != nil {
		for k, v := range state.VisitCounts {
			visitCount[k] = v
		}
	}
	iterations := state.Iterations

	// Publish the step we're about to run BEFORE running it, so the
	// execution detail page renders a live "running" Step Progress block
	// for the very first step. The in-loop checkpoints below only ever
	// persist the NEXT step's id (after a step completes), so without this
	// the entrypoint step has no persisted current_step_id for the whole
	// duration of its run and /ui/executions/<id> shows a blank panel
	// until step 1 finishes. A terminal entrypoint is published too: no step
	// runs, and the current step is what names the end a run reached (GitHub
	// #1268). The write is best-effort — losing UI metadata must not abort the
	// execution.
	if err := e.saveCheckpoint(ctx, execution, currentStepID, completedSteps, state); err != nil {
		e.logger.Warn().
			Str("execution_id", execution.ID).
			Str("step_id", currentStepID).
			Err(err).
			Msg("failed to publish initial current_step_id — detail page may show a blank first step")
	}

	for {
		// Step guard (05-scheduler.md §4.11, GitHub #300): a task whose row
		// is already terminal gets no further step and no terminal outcome.
		if stop, gerr := e.taskTerminalBeforeStep(ctx, task, execution, currentStepID); stop {
			return "", nil, completedSteps, gerr
		}
		if terminal, ok := plan.workflow.Terminals[currentStepID]; ok {
			cid, res, termErr := e.resolveTerminalOutcome(ctx, task, execution, terminal,
				currentStepID, completedSteps, lastContainerID, lastResult, lastResultMessage, lastResultErr)
			return cid, res, completedSteps, termErr
		}

		step, ok := plan.workflow.Steps[currentStepID]
		if !ok {
			return "", nil, completedSteps, fmt.Errorf("workflow step %s not found", currentStepID)
		}

		// Per-step dispatch trace (2026-06-13): make the workflow loop's step
		// sequence visible in the journal so a "completed without running the
		// publish step" regression is diagnosable directly, rather than inferred
		// from the absence of a handler log. Cheap (one line per transition).
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("step", currentStepID).
			Str("type", step.Type).
			Str("handler", step.Handler).
			Int("iteration", iterations+1).
			Msg("workflow: dispatching step")

		// Global iteration counter: fail if total step transitions exceed the limit.
		iterations++
		state.Iterations = iterations
		if iterations > maxIterations {
			return "", nil, completedSteps, fmt.Errorf("workflow exceeded %d total iterations — terminating", maxIterations)
		}

		// Entering a step clears its readable result (GitHub #632, F2): success
		// writes it again (recordStepResult); failure, a pause or a cancel
		// leaves it absent, so a later ${outputs.<step>.<field>} fails closed
		// instead of reading the previous run as current. The checkpoint
		// written after the step carries the absence.
		delete(state.StepResults, currentStepID)

		// Per-step loop protection: fail if a step is visited too many times.
		visitCount[currentStepID]++
		state.VisitCounts = visitCount
		if visitCount[currentStepID] > maxVisits {
			return "", nil, completedSteps, fmt.Errorf("step %s visited %d times (max %d) — likely infinite rework loop", currentStepID, visitCount[currentStepID], maxVisits)
		}

		// Optional per-step cap, tighter than the global one — bounds a rework
		// loopback (e.g. issue-fix's review→remediate at 2 rounds). On exceed,
		// route to the step's on_fail WITHOUT running it, preserving
		// lastResultMessage/lastResultErr so the terminal carries the prior
		// step's output (e.g. the final review's rejection). Falls back to a
		// hard error when no on_fail is wired. See design
		// 2026-07-09-issue-fix-remediation-loopback.
		if perStepVisitCapExceeded(step, visitCount[currentStepID]) {
			e.logger.Warn().
				Str("task_id", task.ID).
				Str("execution_id", execution.ID).
				Str("step", currentStepID).
				Int("visits", visitCount[currentStepID]).
				Int("max_visits", step.MaxVisits).
				Str("on_fail", step.OnFail).
				Msg("workflow: per-step maxVisits exceeded — routing to on_fail")
			if step.OnFail == "" {
				return "", nil, completedSteps, fmt.Errorf("step %s visited %d times (per-step max %d) and has no on_fail", currentStepID, visitCount[currentStepID], step.MaxVisits)
			}
			onFail := step.OnFail
			if resolvePedantic(task.Payload, plan.workflow, plan.project) {
				if redirected, changed := pedanticOnFail(plan.workflow, onFail); changed {
					e.logger.Info().Str("execution_id", execution.ID).Str("step", currentStepID).
						Str("recovery_hop", onFail).Str("terminal", redirected).
						Msg("pedantic: skipping recovery hop, routing to the failed terminal")
					onFail = redirected
				}
			}
			if err := e.saveCheckpoint(ctx, execution, onFail, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = onFail
			continue
		}

		// A decide step runs through the agent-step path (#606): with
		// tests as a no-model decider container, without as the verifier.
		var decideSpec map[string]any
		isDecideStep := step.Type == "decide"
		if isDecideStep {
			converted, spec, decErr := e.decideAsAgentStep(ctx, task, currentStepID, step, &state)
			if decErr != nil {
				return "", nil, completedSteps, decErr
			}
			step, decideSpec = converted, spec
		}

		// Resolve per-step timeout from workflow YAML. Fall back to the
		// execution-level timeout (from executor config) if not specified.
		stepTimeout := timeout
		if step.Timeout != "" {
			if d, err := time.ParseDuration(step.Timeout); err == nil && d > 0 {
				stepTimeout = d
			}
		}
		// The declared (or default) value before any inference scaling: a
		// system step does no inference, so it is bounded by this one
		// (outcome-quality LLD §S5 #3).
		nativeStepTimeout := stepTimeout
		// Dynamic tool budget: scale the step's time budget by the same
		// complexity factor as its iteration budget so the two move
		// together (raise iterations → raise wall-clock; downscale a
		// small task → less of both). Applied BEFORE the counterfactual
		// cap so the "override only LOWERS" invariant holds against the
		// scaled native. Ephemeral roles only — see applyStepTimeoutBudget.
		// See https://docs.vornik.io §6/§7.
		// Then the declared inference-speed factor (§6.2.1b), then the
		// counterfactual cap, which only LOWERS, as max_iters_per_step does.
		// One pure function owns the order: resolveStepTimeout.
		{
			roleConfig, _ := findSwarmRole(plan.swarm, step.Role)
			autonomous := false
			if e.config.ToolBudget.Enabled {
				// Item 5 (2026-07-18): same origin-resolving autonomous
				// determination as the iteration budget (container.go) — the
				// two budgets MUST move together (parent design §6.1).
				autonomous = e.budgetAutonomous(ctx, task)
			}
			cfCap := time.Duration(cfBudget.StepTimeoutSeconds) * time.Second
			stepTimeout = resolveStepTimeout(stepTimeout, roleConfig, state.ComplexityTier, autonomous, e.config.ToolBudget, e.config.StepSpeedFactor, cfCap)
		}

		switch step.Type {
		case "agent":
			// Feature #3 live observation — emit step_started at
			// the top of each agent-step iteration. Nil-safe when
			// the publisher isn't wired.
			stepStartedAt := time.Now()
			// step.Model isn't on the workflow definition (roles
			// carry models in the swarm config); leave empty so
			// the consumer pulls from per-step usage rows.
			e.emitStepStarted(ctx, execution.ID, currentStepID, step.Role, "", 1)
			// Assemble the agent input (operator hints, prompt
			// assembly, strategist prewarm, adaptive candidates,
			// recovery forwarding, complexity tier, role resolution).
			// Extracted as Phase 1 of the agent-case decomposition
			// (Track B); behaviour is identical. forkOverrideApplied is
			// threaded by pointer because the helper flips it on the
			// first visit to a forked step.
			opts, roleConfig, prepErr := e.prepareAgentStepInput(
				ctx, task, execution, plan, currentStepID, step,
				stepArtifacts, lastResultMessage, &state, &forkOverrideApplied,
			)
			if prepErr == nil && decideSpec != nil && opts != nil {
				opts.Decide = decideSpec
			}
			if prepErr != nil {
				// Today this is only an unresolved ${outputs.<step>.<field>}
				// in the step prompt. Load-time validation already rejects a
				// reference to a step the workflow does not define, so
				// reaching here means the referenced step genuinely produced
				// no readable value on this path. Fail loudly rather than
				// send the model a prompt with an empty contract in it —
				// that is the failure this mechanism exists to prevent.
				e.logger.Error().
					Err(prepErr).
					Str("execution_id", execution.ID).
					Str("step_id", currentStepID).
					Msg("step input preparation failed")
				return "", nil, completedSteps, prepErr
			}
			// Resume guard (Track-B Phase 2): detect a re-entry after this
			// step's delegated children already ran. routeAlreadyHandled
			// means skip the LLM + spawn and synthesise the children's
			// outcomes; resumeChildFailed routes to on_fail instead of
			// publishing partial work.
			routeAlreadyHandled, resumeChildFailed, resumeChildren := e.resolveResumeGuard(ctx, task, plan, currentStepID)

			// Publish-on-success guard: a delegating parent (e.g. github-router)
			// resuming after a FAILED child must NOT advance to its OnSuccess
			// (publish) step — that would open a change request from rejected or
			// partial work. Route to OnFail so the parent ends cleanly with no PR.
			// (checkParentUnblock re-queues the parent when retry budget remains,
			// so without this the retry would resume straight to publish.)
			if routeAlreadyHandled && resumeChildFailed {
				e.logger.Warn().
					Str("task_id", task.ID).
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("on_fail", step.OnFail).
					Msg("resume: delegated child failed — routing to on_fail, NOT publishing")
				completedSteps = append(completedSteps, currentStepID)
				if step.OnFail != "" {
					next := step.OnFail
					if resolvePedantic(task.Payload, plan.workflow, plan.project) {
						if redirected, changed := pedanticOnFail(plan.workflow, next); changed {
							e.logger.Info().Str("execution_id", execution.ID).Str("step", currentStepID).
								Str("recovery_hop", next).Str("terminal", redirected).
								Msg("pedantic: skipping recovery hop, routing to the failed terminal")
							next = redirected
						}
					}
					if err := e.saveCheckpoint(ctx, execution, next, completedSteps, state); err != nil {
						return "", nil, completedSteps, err
					}
					currentStepID = next
					continue
				}
				return "", nil, completedSteps, fmt.Errorf("%w (step %q)", errDelegatedChildFailedTerminal, currentStepID)
			}

			// F1 staging gate (design §3.2): if THIS step declares
			// stage_child_artifacts and we are resuming after its delegated
			// children ran, deterministically stage the children's durable
			// output artifacts onto this step's inputs + inject the
			// completeness summary. No-op for every other step/pass.
			resumeWorkflowID := ""
			if plan.workflow != nil {
				resumeWorkflowID = plan.workflow.ID
			}
			e.stageResumeChildArtifacts(ctx, task, step, opts, resumeWorkflowID)

			// Single-candidate auto-route: when the project's adaptive
			// candidate list has exactly one entry, the lead has nothing
			// to pick — synthesize the routing result directly and skip
			// the LLM call. Saves tokens, and (more importantly) closes
			// off the failure mode where flash-tier models invent a
			// "config missing" refusal instead of emitting the only
			// valid pick. Observed live 2026-05-18 with family project
			// (candidates: [research], lead model: zai.glm-4.7-flash).
			// Per-task cost governor step-boundary gate (LLD 2026-07-24 §3.3).
			// Fires once per agent-step dispatch, before the step runs, at the
			// single-threaded-per-task boundary (the prior step's usage rows
			// are committed). TierHard / fail-closed park the task
			// AWAITING_INPUT and return errLeadHandoff (handled below like any
			// lead handoff); TierSoft warns; TierOK proceeds. No-op when the
			// per-task budget is disabled.
			if berr := e.enforceTaskBudget(ctx, task, execution, plan, currentStepID); berr != nil {
				if IsLeadHandoff(berr) {
					// M5 (cosmetic): the parked step did NOT run, but we append
					// it to completedSteps for parity with every other lead-
					// handoff checkpoint. It's harmless — a budget resume mints a
					// FRESH execution from the workflow entrypoint (no
					// completed_steps replay, §3.6), so this list is not consulted
					// on resume.
					completedSteps = append(completedSteps, currentStepID)
				}
				return "", nil, completedSteps, berr
			}

			// Dispatch the agent step (Track-B Phase 3): synthesise the
			// children's outcomes on a resume, auto-route a single
			// candidate without an LLM call, or run the agent with the
			// model-fallback retry layer. Behaviour is identical to the
			// inline three-way branch it replaces.
			containerID, resultBytes, err := e.dispatchAgentStep(
				ctx, task, execution, plan, currentStepID, step, stepTimeout,
				opts, roleConfig, routeAlreadyHandled, resumeChildren,
			)
			if decideSpec != nil {
				e.recordDecideOutcome(ctx, task, plan)
			}
			if err != nil {
				// Terminal verifier failures short-circuit on_fail
				// routing — see container.go's TerminalVerifierError
				// docstring. The canonical case is rate-limit
				// detection: looping back through "route" three times
				// just hammers an already-blocking portal. Surface
				// the error directly so the operator (and post-
				// mortem) see "the portal blocked us" instead of
				// "the route step failed three times".
				if isTerminalVerifierError(err) {
					e.logger.Warn().
						Str("execution_id", execution.ID).
						Str("step", currentStepID).
						Str("role", step.Role).
						Str("error", truncateStr(err.Error(), 500)).
						Msg("agent step failed with terminal verifier — skipping on_fail retry")
					return "", nil, completedSteps, err
				}

				e.logger.Warn().
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("role", step.Role).
					Str("on_fail", step.OnFail).
					Str("error", truncateStr(err.Error(), 500)).
					Msg("agent step failed")

				// Shutdown guard (Fix-2): if the daemon is shutting down or
				// the context has been cancelled, do NOT route to on_fail.
				// Routing on_fail during teardown walks the failure graph
				// while the runtime is being torn down — it starts more
				// containers against a closing socket, exhausts retry budget,
				// and overwrites the PAUSED status with FAILED (Signature B,
				// restart-induced in-flight FAILED, 2026-06-21). Return the
				// error upward; the existing isShuttingDown() bail-out arm in
				// runExecution (executor.go ~line 1975) handles it cleanly →
				// PAUSED-for-resume, NOT FAILED.
				if e.isShuttingDown() || ctx.Err() != nil {
					return "", nil, completedSteps, err
				}

				// Nothing ran, and the on_fail step would be refused for the
				// same missing dependencies: the task waits (GitHub #1365).
				if refusedBeforeWork(err, completedSteps) {
					return "", nil, completedSteps, err
				}

				// If the step has an on_fail transition, route there
				// instead of failing the entire execution.
				if step.OnFail != "" {
					completedSteps = append(completedSteps, currentStepID)
					state.LastResult = errorResultJSON(err)
					// A decide step's failure record (decision.json and the
					// losing candidates' patches) is a deliberate product:
					// hand it on to the on_fail step, an escalation, as a
					// successful step's outputs are (collaborative-steps
					// design §2.5, #1070). Other failed steps' files may be
					// half-written and stay behind.
					if isDecideStep {
						handoff := taggedOutputs(plan.stepOutputArtifacts)
						carriedOutputs = mergeCarriedOutputs(carriedOutputs, handoff)
						stepArtifacts = append(append([]map[string]string{}, taskInputArtifacts...), carriedOutputs...)
						// Checkpointed as a successful step's handoff is, so a
						// resume of the escalation restages it (#123).
						if len(handoff) > 0 {
							if state.StepHandoffs == nil {
								state.StepHandoffs = map[string][]map[string]string{}
							}
							state.StepHandoffs[currentStepID] = cloneArtifactHandoffEntries(handoff)
						}
					}
					// Capture structured failure signals so the recovery step
					// can propose alternatives. nil in pedantic mode (recovery
					// opted out) — leave any prior PendingRecovery untouched, so
					// on_fail drops straight through to the terminal failure
					// target with no checkpoint surfacing.
					if rc := buildStepFailureRecovery(err, currentStepID, task, plan); rc != nil {
						state.PendingRecovery = rc
					}
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					lastResultMessage = err.Error()
					lastResultErr = err
					continue
				}
				return "", nil, completedSteps, err
			}
			lastContainerID = containerID
			lastResult = resultBytes
			completedSteps = append(completedSteps, currentStepID)
			// Dynamic tool budget (agent-step producer path): if this
			// step emitted a complexity verdict (the dev-pipeline analyst
			// emits analysis.complexity), record it on state so later
			// subtask workers scale their tool-iteration budget. The
			// lead-driven path sets this from LeadOutcome.Complexity in
			// runLeadPlanning instead. See
			// https://docs.vornik.io §5.2.
			if tier := extractComplexityFromResult(resultBytes); tier != "" {
				state.ComplexityTier = tier
			}
			// Feature #3 — step_completed event. Cost is sourced
			// from per-step LLM usage later in the loop; v1 emits
			// a 0 cost (the live view's running-total reconciles
			// from the per-step usage rows out-of-band).
			e.emitStepCompleted(ctx, execution.ID, currentStepID, "ok", stepStartedAt, 0)

			// Extract output artifacts, message, and delegated tasks from result.
			// The step's outputs come from plan.stepOutputArtifacts, the
			// STORE-backed handoff (task e9a5): persistArtifacts harvested
			// them into the durable artifact store and recorded each
			// {name, sourcePath} with sourcePath the store StoragePath (under
			// an allowed staging root). Tagged class="output", they are staged
			// into artifacts/out/ (where roles read upstream products), not
			// artifacts/in/. The raw result.OutputArtifacts are not forwarded:
			// they carry the agent's container path, which resolveStagingSrc
			// rejects. They merge into carriedOutputs, so every later step,
			// not only the next, finds them (#918); task uploads stay
			// untagged and go to artifacts/in/.
			thisStepOutputs := taggedOutputs(plan.stepOutputArtifacts)
			carriedOutputs = mergeCarriedOutputs(carriedOutputs, thisStepOutputs)
			stepArtifacts = append(append([]map[string]string{}, taskInputArtifacts...), carriedOutputs...)
			lastResultMessage = ""
			lastResultErr = nil
			// The agent has now been handed the chain, so it is spent. Without
			// this a later agent in the same workflow would receive the system
			// context belonging to the first one.
			systemChain.Reset()
			// Set when a step that pins delegated_workflow finished a fresh
			// pass with zero schedulable subtasks (see the guard below).
			emptyDelegation := false
			if len(resultBytes) > 0 {
				var result agentStepResult
				if json.Unmarshal(resultBytes, &result) == nil {
					lastResultMessage = stripReasoning(result.Message)

					// Robustness: recover a delegatedTasks plan the model
					// emitted as prose (fenced ```json in `message`) into the
					// structured field the branches below read. Incident
					// task_20260709102613_79c570a868fefedb.
					if salvageDelegatedTasksFromMessage(&result) {
						e.logger.Warn().
							Str("task_id", task.ID).
							Str("execution_id", execution.ID).
							Str("step", currentStepID).
							Int("delegated_tasks", len(result.DelegatedTasks)).
							Msg("delegation: salvaged delegatedTasks from message prose (empty structured field)")
					}

					// Strict adaptive routing (Track-B Phase 4): when the lead
					// emits {"selected_workflow": "<id>"}, validate/repair the
					// pick against the project's candidate list and delegate the
					// real work to a child task, pausing the parent. fired=false
					// means this isn't a strict route with candidates and the
					// loop falls through to the normal post-step flow.
					if fired, pCID, pRes, pCompleted, pErr := e.handleSelectedWorkflowRoute(
						ctx, task, execution, plan, currentStepID, step, stepTimeout,
						opts, roleConfig, &result, routeAlreadyHandled, &state,
						completedSteps, lastContainerID, lastResult,
					); fired {
						if pErr != nil {
							return "", nil, pCompleted, pErr
						}
						plan.notDoneAgain = isStrictRouteStep(plan.workflow, currentStepID)
						return pCID, pRes, pCompleted, errExecutionPaused
					}

					// Delegation (Track-B Phase 4): if the agent requested
					// delegatedTasks, create the child tasks (topology from
					// delegationMode) and pause the parent until they complete.
					if fired, dErr := e.handleDelegatedTasks(
						ctx, task, execution, currentStepID, step, roleConfig, &result, &state, completedSteps,
					); fired {
						if dErr != nil {
							return "", nil, completedSteps, dErr
						}
						plan.notDoneAgain = isStrictRouteStep(plan.workflow, currentStepID)
						return lastContainerID, lastResult, completedSteps, errExecutionPaused
					}

					// Loud guard: a delegating step that produced no subtasks on
					// a fresh pass must route to on_fail with an accurate cause,
					// not silently advance to on_success (which would hand an
					// empty worktree to a review that rejects an empty diff).
					emptyDelegation = emptyDelegationGuardTripped(step, &result, routeAlreadyHandled)
				}
			}

			nextStepID := step.OnSuccess
			if emptyDelegation {
				next, terminate, guardErr := e.failEmptyDelegation(ctx, execution, currentStepID, step)
				if terminate {
					return "", nil, completedSteps, guardErr
				}
				nextStepID = next
				lastResultMessage = guardErr.Error()
				lastResultErr = guardErr
			}
			// If no on_success but gates are defined, evaluate gates on
			// the agent result. This enables rework patterns where a
			// reviewer agent routes work back to an earlier step. (Skipped
			// when the empty-delegation guard above already picked on_fail.)
			if nextStepID == "" && len(step.Gates) > 0 {
				var (
					gateErr   error
					gateTrace GateEvalTrace
				)
				nextStepID, gateTrace, gateErr = evaluateGateStepTraced(step, append(json.RawMessage(nil), resultBytes...))
				e.logGateTrace(ctx, task, execution, currentStepID, gateTrace, gateErr, nextStepID)
				if gateErr != nil {
					// Gate evaluation failed. The failure class depends on
					// the error shape: malformed JSON from the agent is a
					// parse_error attributed to the *producer* (this step's
					// output couldn't be read). "No matching condition" is
					// a semantic rejection — downstream_rejected. Gate spec
					// bugs are gate_failed. Classifying here keeps the
					// outcome row's blame aimed correctly.
					producerOutcome, producerClass := classifyGateEvalError(gateErr)
					e.finalizePendingOutcome(ctx, execution.ID, currentStepID, producerOutcome, producerClass, gateErr.Error(), nil)

					// Fall back to on_fail if available rather than crashing
					// the entire execution — LLMs produce non-conformant
					// JSON frequently enough that this is a major source
					// of random task failures.
					if step.OnFail != "" {
						// Shutdown guard: do NOT route to on_fail during
						// daemon teardown — same invariant as the agent-step
						// guard above (Fix-2, 2026-06-21). Return the error
						// upward so runExecution's shuttingDown arm handles it
						// → PAUSED-for-resume, NOT FAILED.
						if e.shuttingDownOrCancelled(ctx) {
							return "", nil, completedSteps, gateErr
						}
						// Through effectiveOnFail, NOT raw: a gate failure is a
						// failure, so pedantic must redirect its recovery hop to
						// the failed terminal exactly as it does for the seven
						// ordinary transitions. Assigning step.OnFail directly
						// here is what let a pedantic dev-pipeline run
						// recover-checkpoint and finish at the COMPLETED
						// `checkpoint` terminal with its review contract unmet.
						nextStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
						lastResultMessage = gateErr.Error()
						lastResultErr = gateErr
					} else {
						return "", nil, completedSteps, fmt.Errorf("gate evaluation failed for step %s: %w", currentStepID, gateErr)
					}
				}
			}
			if nextStepID == "" {
				// No on_success, no matching gates — try on_fail as last resort.
				if step.OnFail != "" {
					// Same resolver as every other failure transition — see the
					// gate-eval branch above.
					nextStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					lastResultMessage = "no gate condition matched and no on_success defined"
					// The producer ran fine; the workflow author just didn't
					// wire a default. Leave pending for the terminal sweep.
				} else {
					return "", nil, completedSteps, fmt.Errorf("workflow step %s has no on_success transition and no matching gates", currentStepID)
				}
			} else {
				// Happy path: the consumer (gate or on_success target)
				// accepted the producer's output. Finalize now rather than
				// waiting for the terminal sweep — the sweep can't tell
				// which steps' output was actually consumed mid-run.
				e.finalizePendingOutcome(ctx, execution.ID, currentStepID, string(stepoutcome.OK), "", "", nil)
			}
			state.LastResult = stepResultJSON(resultBytes)
			// Phase D — per-step result mirror for the
			// ${outputs.<step>.<field>} interpolator. Stored
			// alongside LastResult so the same checkpoint write
			// covers both (no extra DB round-trip).
			recordStepResult(&state, currentStepID, resultBytes)
			// Checkpoint the handoff this step just gave the next one, so an
			// automatic resume can restage it (GitHub #123, design §8.3 D4).
			// Only this step's own outputs: a resume merges them (§14).
			if len(thisStepOutputs) > 0 {
				if state.StepHandoffs == nil {
					state.StepHandoffs = map[string][]map[string]string{}
				}
				state.StepHandoffs[currentStepID] = cloneArtifactHandoffEntries(thisStepOutputs)
			}
			state.ApprovalPendingStep = ""
			state.ApprovalGrantedStep = ""
			if err := e.saveCheckpoint(ctx, execution, nextStepID, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = nextStepID
		case "gate":
			nextStepID, gateErr := e.runGateStep(ctx, task, execution, currentStepID, step, completedSteps, state)
			if gateErr != nil {
				return "", nil, completedSteps, gateErr
			}
			completedSteps = append(completedSteps, currentStepID)
			if err := e.saveCheckpoint(ctx, execution, nextStepID, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = nextStepID
		case "approval":
			nextStepID, paused, apErr := e.runApprovalStep(ctx, task, execution, currentStepID, step, completedSteps, &state)
			if apErr != nil {
				return "", nil, completedSteps, apErr
			}
			if paused {
				return "", nil, completedSteps, errExecutionPaused
			}
			completedSteps = append(completedSteps, currentStepID)
			if err := e.saveCheckpoint(ctx, execution, nextStepID, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = nextStepID
			continue
		case "plan":
			if berr := e.enforceTaskBudget(ctx, task, execution, plan, currentStepID); berr != nil {
				return "", nil, completedSteps, berr
			}
			// Plan steps use PlanIndex for progress; undo the generic visit
			// increment so checkpoint resumes don't trigger the loop guard.
			visitCount[currentStepID]--
			state.VisitCounts = visitCount

			containerID, result, nextStepID, planCompletedSteps, err := e.executePlanStep(
				ctx, task, execution, plan, currentStepID, step, stepTimeout, &state, completedSteps, stepArtifacts,
			)
			// Adopt the sub-step-augmented slice returned by executePlanStep so
			// each plan role (plan_0_analyst, plan_1_coder, …) is visible in
			// the UI's step-progress panel instead of a single opaque "plan".
			completedSteps = planCompletedSteps
			if err != nil {
				// Phase 25 — lead handoff is NOT a failure: the
				// lead emitted a checkpoint / external_wait /
				// closure_request and the executor already
				// transitioned the task. Propagate the sentinel
				// straight up so the retry loop's IsLeadHandoff
				// guard can finalize cleanly. Without this,
				// plan-step OnFail would route handoff to the
				// fail-step and the retry loop would re-run the
				// lead, emitting duplicate checkpoints until
				// max_attempts.
				if IsLeadHandoff(err) {
					return "", nil, completedSteps, err
				}
				e.logger.Warn().
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("on_fail", step.OnFail).
					Str("error", truncateStr(err.Error(), 500)).
					Msg("plan step failed")
				if step.OnFail != "" {
					// Shutdown guard (Fix-2, 2026-06-21): abort on_fail routing
					// during daemon teardown → PAUSED-for-resume, NOT FAILED.
					if e.shuttingDownOrCancelled(ctx) {
						return "", nil, completedSteps, err
					}
					completedSteps = append(completedSteps, currentStepID)
					state.LastResult = errorResultJSON(err)
					state.PlanSteps = nil
					state.PlanIndex = 0
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					lastResultMessage = err.Error()
					lastResultErr = err
					continue
				}
				return "", nil, completedSteps, err
			}
			lastContainerID = containerID
			lastResult = result
			completedSteps = append(completedSteps, currentStepID)
			state.PlanSteps = nil
			state.PlanIndex = 0
			state.LastResult = stepResultJSON(result)
			recordStepResult(&state, currentStepID, result) // #632 F1
			state.ApprovalPendingStep = ""
			state.ApprovalGrantedStep = ""
			if err := e.saveCheckpoint(ctx, execution, nextStepID, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = nextStepID
		case "spawn_project":
			// Inter-project orchestration Phase B (LLD §6.2).
			// Fire-and-forget — handler materialises the new
			// project + lineage row + optional initial_task,
			// then proceeds to OnSuccess immediately (no pause,
			// no CPC wait). To synchronously wait on the
			// spawned project's first task, the workflow author
			// pairs spawn_project with a follow-on call_project
			// step.
			result, err := e.handleSpawnProjectStep(ctx, task, execution, currentStepID, &step, state.StepResults)
			if err != nil {
				e.logger.Warn().
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("on_fail", step.OnFail).
					Err(err).
					Msg("spawn_project step failed")
				if step.OnFail != "" {
					// Shutdown guard (Fix-2, 2026-06-21): abort on_fail routing
					// during daemon teardown → PAUSED-for-resume, NOT FAILED.
					if e.shuttingDownOrCancelled(ctx) {
						return "", nil, completedSteps, err
					}
					completedSteps = append(completedSteps, currentStepID)
					state.LastResult = errorResultJSON(err)
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					lastResultMessage = err.Error()
					lastResultErr = err
					continue
				}
				return "", nil, completedSteps, err
			}
			completedSteps = append(completedSteps, currentStepID)
			state.LastResult = resultJSON(map[string]any{
				"spawned_project": result.SpawnedProject,
				"spawn_id":        result.SpawnID,
				"initial_task_id": result.InitialTaskID,
				"skipped":         result.Skipped,
			})
			recordStepResult(&state, currentStepID, state.LastResult) // #632 F1
			if err := e.saveCheckpoint(ctx, execution, step.OnSuccess, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = step.OnSuccess
		case "call_project":
			// Inter-project orchestration Phase A (LLD: docs/
			// low-level-design/inter-project-orchestration-design.md).
			// Handler creates the CPC ledger row + callee task and
			// transitions THIS task to WAITING_FOR_CHILDREN. The
			// caller is woken when the callee terminates via the
			// existing checkParentUnblock pathway — same primitive
			// as in-project delegation.
			result, err := e.handleCallProjectStep(ctx, task, execution, currentStepID, &step, state.StepResults,
				autoResumeHandoff(state, completedSteps))
			if err != nil {
				e.logger.Warn().
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("on_fail", step.OnFail).
					Err(err).
					Msg("call_project step failed")
				if step.OnFail != "" {
					// Shutdown guard (Fix-2, 2026-06-21): abort on_fail routing
					// during daemon teardown → PAUSED-for-resume, NOT FAILED.
					if e.shuttingDownOrCancelled(ctx) {
						return "", nil, completedSteps, err
					}
					completedSteps = append(completedSteps, currentStepID)
					state.LastResult = errorResultJSON(err)
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					lastResultMessage = err.Error()
					lastResultErr = err
					continue
				}
				return "", nil, completedSteps, err
			}
			// Mark the step done in the visit + completed lists,
			// pin the next step to OnSuccess so the resume re-
			// enters the workflow at the right place, then pause
			// the execution under PauseReasonAwaitingChildren —
			// mirrors the in-project delegation pause shape.
			completedSteps = append(completedSteps, currentStepID)
			nextStep := step.OnSuccess
			state.LastResult = resultJSON(map[string]any{
				"cross_project_call_id": result.CPCId,
				"callee_task_id":        result.CalleeTaskID,
			})
			state.PausedReason = result.PauseReason
			recordCallResume(&state, currentStepID, result)
			if err := e.saveCheckpoint(ctx, execution, nextStep, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			if err := e.park(ctx, task, execution, currentStepID, persistence.TaskStatusWaitingForChildren); err != nil {
				return "", nil, completedSteps, err
			}
			// Self-heal the create→flip window for any in-tree child
			// that terminated before the flip above (bug-sweep
			// follow-up 2026-06-04). A cross-project callee that isn't
			// visible via GetChildren makes this a no-op — the CPC
			// completion scanner owns that wake.
			e.unblockParentIfChildrenDone(ctx, task.ID)
			return "", nil, completedSteps, errExecutionPaused
		case "a2a_call":
			// Outbound A2A Phase B (LLD: https://docs.vornik.io
			// a2a-protocol-design.md "Outbound A2A client"). The
			// step POSTs a task to the partner agent's endpoint
			// and consumes the SSE stream synchronously within
			// this goroutine. No CPC ledger, no
			// WAITING_FOR_CHILDREN pause — A2A's wire is
			// stateless from vornik's persistence model. The
			// step's existing Timeout caps the call.
			result, callErr := e.handleA2ACallStep(ctx, currentStepID, &step)
			if callErr != nil {
				e.logger.Warn().
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("on_fail", step.OnFail).
					Err(callErr).
					Msg("a2a_call step failed")
				if step.OnFail != "" {
					// Shutdown guard (Fix-2, 2026-06-21): abort on_fail routing
					// during daemon teardown → PAUSED-for-resume, NOT FAILED.
					if e.shuttingDownOrCancelled(ctx) {
						return "", nil, completedSteps, callErr
					}
					completedSteps = append(completedSteps, currentStepID)
					if result != nil {
						if buf, _ := json.Marshal(result); len(buf) > 0 {
							state.LastResult = buf
						} else {
							state.LastResult = errorResultJSON(callErr)
						}
					} else {
						state.LastResult = errorResultJSON(callErr)
					}
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					lastResultMessage = callErr.Error()
					lastResultErr = callErr
					continue
				}
				return "", nil, completedSteps, callErr
			}
			completedSteps = append(completedSteps, currentStepID)
			if buf, mErr := json.Marshal(result); mErr == nil {
				state.LastResult = buf
				recordStepResult(&state, currentStepID, buf) // #632 F1
			} else {
				state.LastResult = []byte(`{}`)
			}
			if err := e.saveCheckpoint(ctx, execution, step.OnSuccess, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = step.OnSuccess
		case "system":
			// B-7: deterministic step backed by a registered Go
			// handler (no agent container, no LLM). The handler
			// is looked up by step.Handler from the executor's
			// SystemHandlerRegistry. Errors take the OnFail branch
			// when set; otherwise abort the execution.
			handler, ok := e.systemHandlers.Get(step.Handler)
			// #1076: a replay runs only replay-safe handlers; any other is
			// refused through the handler error path (on_fail as usual).
			if isReplayTask(task) && !replaySafeHandlers[step.Handler] {
				handler, ok = refusingHandler{e: e, task: task, name: step.Handler}, true
			}
			if !ok {
				err := fmt.Errorf("system step %s: no handler registered for %q (registered: %v)",
					currentStepID, step.Handler, e.systemHandlers.Names())
				e.recordStepOutcome(ctx, task, execution, currentStepID, stepoutcome.RoleSystem, step.Handler,
					string(stepoutcome.GateFailed), "unknown_handler", err.Error(), nil, nil)
				if step.OnFail != "" {
					// Shutdown guard (Fix-2, 2026-06-21): abort on_fail routing
					// during daemon teardown → PAUSED-for-resume, NOT FAILED.
					if e.shuttingDownOrCancelled(ctx) {
						return "", nil, completedSteps, err
					}
					completedSteps = append(completedSteps, currentStepID)
					// Surface the real handler error in the failed-terminal
					// "reason:" line (LLD 2026-07-12-system-step-handler-error-
					// terminal). Set lastResultMessage ONLY — NOT lastResultErr —
					// so resolveTerminalOutcome returns a flat fmt.Errorf("%s")
					// with no %w chain feeding the task-level failure classifier
					// (message-only avoids classifier coupling). The prefix names
					// the handler so an operator doesn't read it as an agent
					// message. state.LastResult is unchanged (bare error) so a
					// downstream step's PrevResult sees the same shape as before.
					// REPLACE, not append: on_fail usually routes to a
					// recovery agent, which needs the error unambiguous rather
					// than buried under a heading after 200 KiB of diff.
					systemChain.Reset()
					lastResultMessage = fmt.Sprintf("system step %s failed: %s", step.Handler, err.Error())
					state.LastResult = errorResultJSON(err)
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					continue
				}
				return "", nil, completedSteps, err
			}
			// Behind a panic barrier: a handler bug must fail THIS step, not the
			// daemon. rag.index's nil dereference crash-looped bench 28 times on
			// 2026-08-19 (see runSystemHandlerSafely).
			//
			// Bounded by the step's declared timeout, or the executor default
			// (outcome-quality LLD §S5 #3, GitHub #142): the value was resolved
			// above and, before 2026-10-13, never applied to a system step.
			sysCtx, cancelSys := systemStepContext(ctx, nativeStepTimeout)
			sysResult, sysErr := runSystemHandlerSafely(sysCtx, handler, step.Handler, SystemStepInput{
				Task:        task,
				Execution:   execution,
				StepID:      currentStepID,
				Step:        &step,
				Workflow:    plan.workflow,
				PrevResult:  state.LastResult,
				StepResults: maps.Clone(state.StepResults),
			})
			// Classify BEFORE cancelSys: cancelling first would make every
			// failure read as a cancel.
			sysOutcome, sysClass, sysErr := systemStepFailure(sysCtx, sysErr, nativeStepTimeout)
			cancelSys()
			if sysErr != nil && strings.Contains(sysErr.Error(), "panicked") {
				// Loud, with the stack, because a panic is a bug rather than a
				// data condition and the operator-facing error deliberately
				// carries no stack.
				e.logger.Error().
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("handler", step.Handler).
					Str("error", sysErr.Error()).
					Msg("system handler panicked — step failed, daemon survived; this is a bug")
			}
			if sysErr != nil {
				e.recordStepOutcome(ctx, task, execution, currentStepID, stepoutcome.RoleSystem, step.Handler,
					sysOutcome, sysClass, sysErr.Error(), nil, nil)
				if step.OnFail != "" {
					// Shutdown guard (Fix-2, 2026-06-21): abort on_fail routing
					// during daemon teardown → PAUSED-for-resume, NOT FAILED.
					if e.shuttingDownOrCancelled(ctx) {
						return "", nil, completedSteps, sysErr
					}
					completedSteps = append(completedSteps, currentStepID)
					// Surface the real handler error in the failed-terminal
					// "reason:" line (LLD 2026-07-12-system-step-handler-error-
					// terminal). lastResultMessage ONLY (no lastResultErr → no
					// %w chain into the failure classifier), a forge's rate
					// limit excepted; prefix names the
					// handler. state.LastResult keeps the bare error for the
					// next step's PrevResult (unchanged shape).
					// REPLACE, not append — see the sibling failure path above.
					systemChain.Reset()
					lastResultMessage = fmt.Sprintf("system step %s failed: %s", step.Handler, sysErr.Error())
					if _, limited := forge.AsRateLimited(sysErr); limited {
						lastResultErr = sysErr // the retry waits for it (GitHub #1381)
					}
					state.LastResult = errorResultJSON(sysErr)
					if saveErr := e.saveCheckpoint(ctx, execution, step.OnFail, completedSteps, state); saveErr != nil {
						return "", nil, completedSteps, saveErr
					}
					currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)
					continue
				}
				return "", nil, completedSteps, sysErr
			}
			e.recordStepOutcome(ctx, task, execution, currentStepID, stepoutcome.RoleSystem, step.Handler,
				string(stepoutcome.OK), "", "", nil, nil)
			// 2026-06-13 diagnostic: surface the system handler's result envelope
			// (e.g. forge.open_change_request's {cr_url, branch, state}) so a
			// "publish dispatched but opened no PR" outcome (state=no_change) is
			// visible in the journal instead of inferred from GitHub's absence.
			e.logger.Info().
				Str("task_id", task.ID).
				Str("execution_id", execution.ID).
				Str("step", currentStepID).
				Str("handler", step.Handler).
				Str("result", truncateStr(string(sysResult.Result), 400)).
				Msg("workflow: system step succeeded")
			completedSteps = append(completedSteps, currentStepID)
			if len(sysResult.Result) > 0 {
				state.LastResult = stepResultJSON(sysResult.Result)
				// Readable by ANY later agent through ${outputs.<step>.<field>};
				// the chain below reaches only the next one (GitHub #631; one
				// write for every recording type since #632, F1).
				recordStepResult(&state, currentStepID, sysResult.Result)
				// Carry the handler's own rendering to the NEXT agent step, the
				// same way an agent step's message is carried (see the agent
				// success path above).
				//
				// CUSTOMER-REPORTED 2026-09-03: this assignment did not exist, so
				// every agent step following a successful system step received an
				// empty previousStepResult — in every workflow. forge.fetch_diff
				// returned the whole diff and the review agent never saw it; told
				// by its prompt that the diff "was provided as your input", it
				// improvised from memory_search and posted fabricated reviews.
				//
				// The asymmetry that gives the game away: the FAILURE paths below
				// DO set lastResultMessage. The executor reported a system step's
				// failure to the next agent and stayed silent about its success.
				//
				// Design: https://docs.vornik.io
				//
				// APPEND, not assign (amendment 2026-09-09). A chain of system
				// steps used to leave the agent holding only the last one's
				// output: when github-review became fetch_diff → fetch_ci →
				// review, the reviewer got the CI summary instead of the diff
				// and invented a review of a different pull request.
				systemChain.Append(currentStepID, step.Handler, sysResult.Result)
				lastResultMessage = systemChain.Render()
			} else {
				state.LastResult = []byte(`{}`)
				// An empty result CONTRIBUTES NOTHING and no longer clears.
				//
				// It used to clear, correctly: without accumulation, leaving
				// the carried message alone let the PREVIOUS step's text stand
				// in as if it were this step's — on the interesting path the
				// error of the step whose on_fail routed here, presented as its
				// predecessor's output (the 2026-09-04 addendum).
				//
				// The accumulator cannot go stale that way: it holds only the
				// unbroken run of system steps since the last agent step, and
				// resets there. So a handler that returns no `message` adds no
				// section and leaves earlier steps' output intact, which is
				// what "contributes nothing" should have meant all along.
				// Clearing here now would re-create the original bug one step
				// further along — a fetch_ci returning nothing would wipe the
				// diff fetch_diff had just supplied.
				lastResultMessage = systemChain.Render()
			}
			// A system handler can request an AWAITING_INPUT PARK instead of
			// routing onward (forge.open_change_request when a push is rejected):
			// the task cannot proceed without operator action, so we hand off
			// exactly like a lead checkpoint — no failure, no retry, no loop.
			// Propagate errLeadHandoff straight up (mirrors the plan-step handoff
			// above) so the retry loop's IsLeadHandoff guard finalizes cleanly.
			if sig, ok := AsPublishBlocked(sysResult.Result); ok {
				if sig.StepOnly {
					e.holdPublish(ctx, task, execution, nil)
				}
				if hErr := e.handleSystemStepBlocked(ctx, task, execution, currentStepID, sig); hErr != nil {
					return "", nil, completedSteps, hErr
				}
				return "", nil, completedSteps, errLeadHandoff
			}
			// A system handler (forge.open_change_request) can also request an
			// untrusted-content review PARK before its write: same AWAITING_INPUT
			// hand-off, but with the taint checkpoint (decision.kind=
			// untrusted_review) + source-set latch (taint-lineage-tracking §4.5).
			if tsig, ok := AsTaintReview(sysResult.Result); ok {
				if tsig.SourceSetHash != "" {
					e.holdPublish(ctx, task, execution, tsig)
				}
				if hErr := e.parkForTaintReview(ctx, task, execution, tsig); hErr != nil {
					return "", nil, completedSteps, hErr
				}
				return "", nil, completedSteps, errLeadHandoff
			}
			// A system step may route on the outcome its handler reported
			// (design 2026-09-01-forge-rereview-triggers-design.md §17.2), so
			// a `no-change` diff can reach a terminal without paying for a
			// reviewer that has nothing to review. No on_outcome map, or an
			// outcome the map does not name, is exactly on_success — which is
			// what makes this additive to every workflow already deployed.
			nextAfterSystem := nextAfterSystemStep(step.OnSuccess, step.OnOutcome, sysResult.Result)
			if nextAfterSystem != step.OnSuccess {
				e.logger.Info().
					Str("task_id", task.ID).
					Str("execution_id", execution.ID).
					Str("step", currentStepID).
					Str("handler", step.Handler).
					Str("outcome", systemStepOutcome(sysResult.Result)).
					Str("next", nextAfterSystem).
					Str("instead_of", step.OnSuccess).
					Msg("workflow: system step routed on its outcome")
			}
			if err := e.saveCheckpoint(ctx, execution, nextAfterSystem, completedSteps, state); err != nil {
				return "", nil, completedSteps, err
			}
			currentStepID = nextAfterSystem
		case "parallel":
			// Declarative intra-workflow fan-out (parallel-fanout LLD §4.2).
			// First pass: create one PARALLEL delegated child per static
			// branch (reusing createDelegatedTasks — inherits the N4 guards
			// + rollback), write the ParallelJoin descriptor, and pause
			// WAITING_FOR_CHILDREN. Resume (children already exist — the wake
			// path re-queued the parent): skip re-fan-out, emit the
			// parallel_join observability signal, and advance to the join
			// step. All of it is a no-op for non-parallel workflows (this
			// case is never entered), so legacy behaviour is byte-identical.
			var (
				nextStepID string
				paused     bool
				pErr       error
			)
			completedSteps, nextStepID, paused, pErr = e.handleParallelStep(
				ctx, task, execution, currentStepID, step, completedSteps, &state,
			)
			if pErr != nil {
				return "", nil, completedSteps, pErr
			}
			if paused {
				return "", nil, completedSteps, errExecutionPaused
			}
			currentStepID = nextStepID
		default:
			return "", nil, completedSteps, fmt.Errorf("workflow step type %s is not implemented yet", step.Type)
		}
	}
}

// resolveTerminalOutcome maps a reached workflow terminal to the
// (containerID, result, error) tuple executeWorkflowAttempt returns.
// Extracted from the attempt loop (Track-B decomposition); behaviour is
// identical. The COMPLETED+Recovery case records a best-effort recovery
// marker so a graceful on_fail recovery exit stays observable.
// agentStepResult is the subset of an agent step's result.json the workflow
// loop interprets: the human message, output artifacts to forward to the next
// step, and the delegation/routing directives (delegatedTasks /
// selected_workflow). Named (was an inline anonymous struct repeated three
// times in the agent case) for the Track-B Phase 4 extraction.
type agentStepResult struct {
	Message          string              `json:"message"`
	OutputArtifacts  []map[string]string `json:"outputArtifacts"`
	DelegatedTasks   []delegatedTaskSpec `json:"delegatedTasks"`
	DelegationMode   string              `json:"delegationMode"`
	SelectedWorkflow string              `json:"selected_workflow"`
	// Reason is the router's one sentence; the schema has always required
	// it, and the "none" answer reports it (#641).
	Reason string `json:"reason"`
}

// pauseAwaitingChildren flips the task + execution to the awaiting-children
// pause state and checkpoints the resume step, then self-heals the
// create→flip window. Shared pause tail for both delegation branches
// (selected_workflow route + delegatedTasks); extracted in Track-B Phase 4.
//
// PauseReasonAwaitingChildren marks the pause so Recover() on the next daemon
// start does NOT auto-resume this row — awaiting-children resumes are driven
// by the scheduler when the last child completes. The unblockParentIfChildrenDone
// re-check closes the create→flip race (bug-sweep follow-up 2026-06-04): a
// child can be leasable the instant it is created and finish BEFORE the
// WAITING_FOR_CHILDREN flip lands, in which case its terminal finaliser saw a
// RUNNING parent and skipped the wake — leaving the parent hung until a restart
// sweep. Runs after the checkpoint save so a re-queued parent resumes with its
// state (incl. the resume guard's view) intact.
func (e *Executor) pauseAwaitingChildren(ctx context.Context, task *persistence.Task, execution *persistence.Execution, resumeStepID string, completedSteps []string, state *executionState) error {
	if err := e.park(ctx, task, execution, resumeStepID, persistence.TaskStatusWaitingForChildren); err != nil {
		return err
	}
	state.PausedReason = PauseReasonAwaitingChildren
	if err := e.saveCheckpoint(ctx, execution, resumeStepID, completedSteps, *state); err != nil {
		return err
	}
	e.unblockParentIfChildrenDone(ctx, task.ID)
	return nil
}

// handleSelectedWorkflowRoute handles a strict-adaptive route step's
// {"selected_workflow": "<id>"} directive. Extracted from the agent case
// (Track-B Phase 4); behaviour is identical.
//
// fired=false means this step is NOT a strict route with a candidate list (the
// caller falls through to the normal post-step flow — step.OnSuccess, the
// `delegated` terminal, becomes nextStepID). When fired, the parent has
// delegated the real work to a child and is paused: on err==nil the caller
// returns (containerID, result, completedSteps, errExecutionPaused); on err!=nil
// it returns ("", nil, completedSteps, err). The route step is one-shot — its
// only job is dispatching to the chosen workflow; the child carries the real
// output and is observable on its own task ID.
//
// Fix C (2026-05-15 incident) + empty-pick fallback (2026-05-18): the lead's
// pick must be in the candidate list AND non-empty. Bad picks silently created
// unbounded routing loops on the assistant project (default=adaptive); empty
// picks (a refusal — "config missing, add this JSON file" prose instead of a
// JSON pick) fell through to legacy free-form planning and surfaced the refusal
// text to the operator as if it were a deliverable. Both failure modes share
// one corrective-retry path with a one-shot cap and an explicit hint; an empty
// pick on retry fails loud rather than falling through to free-form planning.
//
// Pausing on WAITING_FOR_CHILDREN (2026-05-21) holds the dispatcher's "task
// done" signal until the child (and its descendants) actually produced output —
// pre-fix the parent completed straight to OnSuccess and the dispatcher resumed
// on the parent's "selected_workflow=research" outcome, useless for single-shot
// channels (email, voice). Safe against the historical unbounded-respawn loop:
// the pre-step resume guard detects existing children on resume and bypasses the
// LLM call, so checkParentUnblock → fresh-execution transitions cleanly through
// OnSuccess instead of re-running the lead pick.
func (e *Executor) handleSelectedWorkflowRoute(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	plan *executionPlan,
	currentStepID string,
	step registry.WorkflowStep,
	stepTimeout time.Duration,
	opts *agentInputOpts,
	roleConfig *registry.SwarmRole,
	result *agentStepResult,
	routeAlreadyHandled bool,
	state *executionState,
	completedSteps []string,
	lastContainerID string,
	lastResult []byte,
) (bool, string, []byte, []string, error) {
	if routeAlreadyHandled || !isStrictRouteStep(plan.workflow, currentStepID) || plan.project == nil || len(plan.project.AdaptiveCandidateWorkflows) == 0 {
		return false, "", nil, completedSteps, nil
	}
	// A delegator step (pinned delegated_workflow, or a result already
	// carrying delegatedTasks) is not a router: handleDelegatedTasks owns it.
	// Without this, a delegating entrypoint in a project WITH a candidate
	// list gets corrective-retried into picking a workflow — incident
	// task_20260712143854_429a3500d692d23c (see isDelegatorStep).
	if isDelegatorStep(step) || len(result.DelegatedTasks) > 0 {
		return false, "", nil, completedSteps, nil
	}
	// A first "none" gets one corrective re-run; the re-run's "none" is final
	// (delegation-engine design, #641 and #889).
	firstNoFit := routeAnsweredNoFit(result, plan.project.AdaptiveCandidateWorkflows)
	badPick := !firstNoFit && result.SelectedWorkflow != "" && !slices.Contains(plan.project.AdaptiveCandidateWorkflows, result.SelectedWorkflow)
	emptyPick := result.SelectedWorkflow == ""
	// usedStepID is the attempt whose answer the delegation uses: the first,
	// or the corrective re-run (GitHub #649).
	usedStepID := currentStepID
	if firstNoFit || badPick || emptyPick {
		retryStepID := currentStepID + "_route_retry"
		// The rejected answer is the route model's own failure, charged to it
		// rather than left for the orphan sweep (outcome-quality design,
		// amendment 2026-11-05).
		e.rejectRoutePick(ctx, execution.ID, currentStepID, result.SelectedWorkflow, plan.project.AdaptiveCandidateWorkflows)
		usedStepID = retryStepID
		retryReason := "out_of_list"
		hint := buildRouteCorrectiveHint(result.SelectedWorkflow, plan.project.AdaptiveCandidateWorkflows)
		switch {
		case emptyPick:
			retryReason = "empty_selected_workflow"
		case firstNoFit:
			retryReason = "no_fit"
			hint = routeNoFitRetryHint(result.Reason)
		}
		e.logger.Warn().
			Str("execution_id", execution.ID).
			Str("step", currentStepID).
			Str("retry_step", retryStepID).
			Str("bad_pick", result.SelectedWorkflow).
			Str("retry_reason", retryReason).
			Strs("candidates", plan.project.AdaptiveCandidateWorkflows).
			Msg("strict adaptive: lead pick invalid; re-running with corrective hint")
		correctedOpts := *opts
		correctedOpts.StepPrompt = opts.StepPrompt + hint
		retryCID, retryBytes, retryErr := e.executeAgentStepWithFallback(ctx, task, execution, plan, retryStepID, step, stepTimeout, &correctedOpts, roleConfig)
		if retryErr != nil {
			return true, "", nil, completedSteps, fmt.Errorf("strict adaptive: corrective re-run failed: %w", retryErr)
		}
		lastContainerID = retryCID
		lastResult = retryBytes
		completedSteps = append(completedSteps, retryStepID)
		*result = agentStepResult{}
		// A re-run whose answer is not used is not ok either: without these
		// the failure path's sweep would finalise it ok, and the pair would
		// read "the second attempt fixed it" (review ea30 N2).
		if unmarshalErr := json.Unmarshal(retryBytes, result); unmarshalErr != nil {
			e.finalizePendingOutcome(ctx, execution.ID, retryStepID, string(stepoutcome.ParseError),
				stepoutcome.ClassParseInvalidJSON, unmarshalErr.Error(), nil)
			return true, "", nil, completedSteps, fmt.Errorf("strict adaptive: corrective re-run produced unparseable result: %w", unmarshalErr)
		}
		if result.SelectedWorkflow == "" {
			e.rejectRoutePick(ctx, execution.ID, retryStepID, "", plan.project.AdaptiveCandidateWorkflows)
			return true, "", nil, completedSteps, fmt.Errorf("strict adaptive: corrective re-run did not emit selected_workflow")
		}
		if routeAnsweredNoFit(result, plan.project.AdaptiveCandidateWorkflows) {
			return true, "", nil, completedSteps, e.routeNoFitFailure(task, plan.project, result.Reason)
		}
	}

	if !slices.Contains(plan.project.AdaptiveCandidateWorkflows, result.SelectedWorkflow) {
		// Reached only by a re-run that also picked outside the candidates;
		// delegateSelectedWorkflow refuses it below.
		e.rejectRoutePick(ctx, execution.ID, usedStepID, result.SelectedWorkflow, plan.project.AdaptiveCandidateWorkflows)
	}
	chosen, err := e.delegateSelectedWorkflow(ctx, task, plan.project, result.SelectedWorkflow)
	if err != nil {
		return true, "", nil, completedSteps, fmt.Errorf("strict adaptive: %w", err)
	}
	// The child exists: the delegation has used the answer. Finalised now,
	// before the pause, so a child that finishes at once cannot let the
	// parent's terminal sweep reach the row first (review df9e F5).
	e.finalizeDelegatingStep(ctx, execution.ID, usedStepID)
	e.logger.Info().
		Str("task_id", task.ID).
		Str("execution_id", execution.ID).
		Str("requested_workflow", result.SelectedWorkflow).
		Str("delegated_workflow", chosen).
		Msg("strict adaptive: lead picked workflow; child task spawned — pausing parent")
	completedSteps = append(completedSteps, currentStepID)
	if pErr := e.pauseAwaitingChildren(ctx, task, execution, currentStepID, completedSteps, state); pErr != nil {
		return true, "", nil, completedSteps, pErr
	}
	return true, lastContainerID, lastResult, completedSteps, nil
}

// rejectRoutePick records a route answer outside the candidates (or empty)
// as the route model's schema violation (GitHub #649).
func (e *Executor) rejectRoutePick(ctx context.Context, executionID, stepID, pick string, candidates []string) {
	e.finalizePendingOutcome(ctx, executionID, stepID, string(stepoutcome.SchemaViolation),
		stepoutcome.ClassRouteOutsideCandidates,
		textutil.TruncateRunes(fmt.Sprintf("picked %q; candidates %v", pick, candidates), 500), nil)
}

// finalizeDelegatingStep records that the delegation consumed the step's
// output: it was parsed, checked and used to create the children, so the
// step is ok (outcome-quality design, "Amendment 2026-11-05 — the
// delegation consumes the step that delegates", GitHub #649). Without it the
// row stayed pending until the orphan sweep, and doctor model_health read
// every route model as 100% failing.
func (e *Executor) finalizeDelegatingStep(ctx context.Context, executionID, stepID string) {
	e.finalizePendingOutcome(ctx, executionID, stepID, string(stepoutcome.OK), "", "", nil)
}

// handleDelegatedTasks creates the child tasks an agent requested via
// delegatedTasks and pauses the parent until they complete. Extracted from the
// agent case (Track-B Phase 4); behaviour is identical. fired=false means the
// step requested no delegation (the loop continues). When fired, the caller
// returns errExecutionPaused on err==nil, or the error otherwise. The requested
// delegationMode (SEQUENTIAL / PARALLEL / FAN_OUT) selects the child execution
// topology (see createDelegatedTasks + https://docs.vornik.io
// 10-delegation-engine.md §3). A step-level DelegatedWorkflow deterministically
// pins the subtask workflow when the LLM didn't set it per-task — so subtasks
// run the intended workflow (e.g. issue-subtask) rather than silently falling
// back to the project default (dev-pipeline).
func (e *Executor) handleDelegatedTasks(ctx context.Context, task *persistence.Task, execution *persistence.Execution, currentStepID string, step registry.WorkflowStep, role *registry.SwarmRole, result *agentStepResult, state *executionState, completedSteps []string) (bool, error) {
	if len(result.DelegatedTasks) == 0 {
		return false, nil
	}
	// refuseDelegation has already refused these while the step could still be
	// corrected; this is the last check before a child is stored (#1428).
	if reason, msg := delegationRefusal(step, role, result.DelegatedTasks); reason != "" {
		e.recordDelegationRefusal(ctx, task, execution.WorkflowID, currentStepID, step.Role, reason, len(result.DelegatedTasks))
		return true, &delegationGuardError{reason: reason, msg: msg}
	}
	if step.DelegatedWorkflow != "" {
		for i := range result.DelegatedTasks {
			if strings.TrimSpace(result.DelegatedTasks[i].Workflow) == "" {
				result.DelegatedTasks[i].Workflow = step.DelegatedWorkflow
			}
		}
	}
	if err := e.createDelegatedTasks(ctx, task, result.DelegatedTasks, parseDelegationMode(result.DelegationMode)); err != nil {
		return true, fmt.Errorf("failed to create delegated tasks: %w", err)
	}
	e.finalizeDelegatingStep(ctx, execution.ID, currentStepID)
	if err := e.pauseAwaitingChildren(ctx, task, execution, currentStepID, completedSteps, state); err != nil {
		return true, err
	}
	return true, nil
}

// handleParallelStep runs one declarative `parallel` fan-out step, sourcing
// its legs from the static step.Branches instead of an LLM's delegatedTasks
// (parallel-fanout LLD v0.6 §4.2/§4.3/§6). A parallel step is always the
// workflow entrypoint (enforced by validation), so on the fresh-execution
// resume the re-queued parent re-enters exactly here with EMPTY state — hence
// resume cannot be inferred from state.ParallelJoin (nil) and must be derived
// from the child tasks, ATTEMPT-SCOPED:
//
//   - FIRST PASS (no child tagged for THIS parallel step at THIS parent
//     attempt): build one delegatedTaskSpec per branch — each tagged with
//     {parallel_step_id, parent_attempt} — call createDelegatedTasks(PARALLEL)
//     (which enforces the N4 guards and rolls back partial batches, so an
//     over-limit fan-out returns a *delegationGuardError with NO children),
//     record the ParallelJoin descriptor, append the step to completedSteps,
//     and pauseAwaitingChildren with the resume step pinned to step.Join.
//     Returns paused=true.
//
//   - RESUME (this attempt's legs exist and are terminal — the wake path
//     evaluated the policy proceed-true and re-queued the parent WITHOUT
//     bumping the attempt): do NOT re-fan-out. Emit the parallel_join
//     observability signal (idempotent on task+step), clear the descriptor,
//     append the step to completedSteps, and advance to step.Join.
//
// A proceed-FALSE retry bumps parent.Attempt (bubbleUpChildFailure), so the
// prior attempt's tagged legs no longer match — the parent takes the FIRST
// PASS branch and genuinely re-fans-out, and NO parallel_join is emitted for
// the failed attempt (honouring §4.3 "re-runs the whole fan-out" and the
// proceed-false non-emission invariant).
//
// The parent is single-threaded throughout: the first pass pauses before any
// leg runs, and the resume runs after every leg is terminal. All five
// single-threaded invariants hold — parallelism lives entirely at the task
// level (parallel-fanout LLD §2).
func (e *Executor) handleParallelStep(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	currentStepID string,
	step registry.WorkflowStep,
	completedSteps []string,
	state *executionState,
) (newCompleted []string, nextStep string, paused bool, err error) {
	attempt := parallelAttempt(task)
	// A GetChildren error on entry is a genuine DB failure — surface it rather
	// than risk a double fan-out (we cannot classify first-pass vs resume).
	children, gcErr := e.taskRepo.GetChildren(ctx, task.ID)
	if gcErr != nil {
		return completedSteps, "", false, fmt.Errorf("parallel step %q: failed to list children: %w", currentStepID, gcErr)
	}
	// Attempt-scoped resume detection: only legs tagged for THIS step at THIS
	// attempt count. A prior attempt's legs (lower parent_attempt) are ignored,
	// so a proceed-false retry re-fans-out instead of resuming on stale legs.
	if matching := filterParallelChildren(children, currentStepID, attempt); len(matching) > 0 {
		// RESUME (proceed-true). Emit the observability signal (idempotent on
		// task+step so a crash between emit and advance re-emits as a no-op on
		// re-attach), clear the descriptor, advance to the join step.
		e.emitParallelJoinOutcome(ctx, task, execution, currentStepID, step)
		state.ParallelJoin = nil
		// A resume may run on a fresh execution whose state lacks the
		// fan-out's record; rebuild it from this attempt's children, which
		// carry the base commit (#606, design §2.2a).
		if pb := state.ParallelBase; pb == nil || pb.StepID != currentStepID || pb.Attempt != attempt {
			state.ParallelBase = parallelBaseFor(step, currentStepID, attempt, baseFromChildren(matching))
		}
		completedSteps = append(completedSteps, currentStepID)
		if saveErr := e.saveCheckpoint(ctx, execution, step.Join, completedSteps, *state); saveErr != nil {
			return completedSteps, "", false, saveErr
		}
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("step", currentStepID).
			Str("join", step.Join).
			Int("attempt", attempt).
			Int("legs", len(matching)).
			Msg("parallel: resume after legs terminal — advancing to join step")
		return completedSteps, step.Join, false, nil
	}

	// FIRST PASS (for this attempt): fan out one PARALLEL child per branch,
	// each tagged with this parallel step id + parent attempt.
	baseHead := gitHEAD(ctx, e.projectDirFor(task, ""))
	specs := buildParallelBranchSpecs(step, currentStepID, attempt, baseHead, extractPromptFromTask(task))
	if createErr := e.createDelegatedTasks(ctx, task, specs, persistence.DelegationModeParallel); createErr != nil {
		// N4 guard rejection (fan-out/depth/cycle) or a repo error — no
		// partial children (createDelegatedTasks rolls back). Surface it;
		// the parallel step has no on_fail edge by design.
		return completedSteps, "", false, fmt.Errorf("parallel step %q: %w", currentStepID, createErr)
	}

	// Collect THIS attempt's freshly-created child ids for the descriptor.
	// Best-effort: the descriptor is telemetry — the policy is re-derived from
	// GetChildren at wake/resume, so a read miss here does not affect
	// correctness. Filter to this attempt so a retry's descriptor names only
	// its own legs.
	created, _ := e.taskRepo.GetChildren(ctx, task.ID)
	childIDs := make([]string, 0, len(step.Branches))
	for _, c := range filterParallelChildren(created, currentStepID, attempt) {
		childIDs = append(childIDs, c.ID)
	}
	branchIDs := make([]string, 0, len(step.Branches))
	for _, b := range step.Branches {
		branchIDs = append(branchIDs, b.ID)
	}
	state.ParallelJoin = &ParallelJoinState{
		JoinStepID:   step.Join,
		Policy:       step.JoinPolicy,
		ChildTaskIDs: childIDs,
		BranchIDs:    branchIDs,
	}
	// Every fan-out, retries included, records its own base (#606).
	state.ParallelBase = parallelBaseFor(step, currentStepID, attempt, baseHead)
	completedSteps = append(completedSteps, currentStepID)
	if pauseErr := e.pauseAwaitingChildren(ctx, task, execution, step.Join, completedSteps, state); pauseErr != nil {
		return completedSteps, "", false, pauseErr
	}
	e.logger.Info().
		Str("task_id", task.ID).
		Str("execution_id", execution.ID).
		Str("step", currentStepID).
		Str("join", step.Join).
		Str("join_policy", joinPolicyOrDefault(step.JoinPolicy)).
		Int("attempt", attempt).
		Int("branches", len(step.Branches)).
		Msg("parallel: fanned out static branches as PARALLEL children — pausing for join")
	return completedSteps, "", true, nil
}

// parallelAttempt returns the parent task's effective attempt number for
// tagging / matching parallel legs, normalised to ≥1 (runExecution treats a
// zero/uninitialised Attempt as 1). Both the tag write (first pass) and the
// filter (resume detection) use this so a proceed-true resume — same attempt —
// matches while a proceed-false retry — attempt+1 — does not.
func parallelAttempt(task *persistence.Task) int {
	if task == nil || task.Attempt <= 0 {
		return 1
	}
	return task.Attempt
}

// parallelChildTag is the attempt-scoping stamp createDelegatedTasks writes
// into a parallel leg's Payload.
type parallelChildTag struct {
	ParallelStepID string `json:"parallel_step_id"`
	ParentAttempt  int    `json:"parent_attempt"`
}

// parallelChildMatches reports whether a child task is a leg of the given
// parallel step launched at the given parent attempt (by reading its payload
// tag). Untagged children (legacy delegation, LLM delegatedTasks) never match.
func parallelChildMatches(child *persistence.Task, stepID string, attempt int) bool {
	if child == nil || len(child.Payload) == 0 {
		return false
	}
	var tag parallelChildTag
	if err := json.Unmarshal(child.Payload, &tag); err != nil {
		return false
	}
	return tag.ParallelStepID == stepID && tag.ParentAttempt == attempt
}

// filterParallelChildren returns the subset of children that are legs of the
// given parallel step at the given parent attempt.
func filterParallelChildren(children []*persistence.Task, stepID string, attempt int) []*persistence.Task {
	out := make([]*persistence.Task, 0, len(children))
	for _, c := range children {
		if parallelChildMatches(c, stepID, attempt) {
			out = append(out, c)
		}
	}
	return out
}

// filterChildrenByIDs returns the subset of children whose ID is in ids. Used
// by the wake path to scope a parallel join's policy count to the CURRENT
// cohort (the descriptor's ChildTaskIDs) so a retry never counts prior
// attempts' stale terminal legs (parallel-fanout LLD v0.6 §4.3, NEW-1). An
// empty ids set yields an empty cohort (the descriptor always names ≥1 leg for
// a real fan-out; an empty set can only arise from a malformed descriptor, and
// counting nothing is safer than counting stale legs).
func filterChildrenByIDs(children []*persistence.Task, ids []string) []*persistence.Task {
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	out := make([]*persistence.Task, 0, len(ids))
	for _, c := range children {
		if c == nil {
			continue
		}
		if _, ok := want[c.ID]; ok {
			out = append(out, c)
		}
	}
	return out
}

// buildParallelBranchSpecs maps a parallel step's static branches to the
// delegatedTaskSpec the delegation engine consumes, tagging each with the
// parallel step id + parent attempt for attempt-scoped resume detection
// (parallel-fanout LLD v0.6 §4.3). Priority is left 0 so createDelegatedTasks
// inherits the parent's priority (§4.2). Pure — no I/O — so it is unit-testable.
func buildParallelBranchSpecs(step registry.WorkflowStep, stepID string, parentAttempt int, baseCommit, taskPrompt string) []delegatedTaskSpec {
	specs := make([]delegatedTaskSpec, 0, len(step.Branches))
	attempts := step.Attempts != nil
	for _, b := range step.Branches {
		sp := delegatedTaskSpec{
			Prompt:         b.Prompt,
			Role:           b.Role,
			Workflow:       b.Workflow,
			parallelStepID: stepID,
			parentAttempt:  parentAttempt,
			model:          b.Model,
		}
		// An `attempts` child starts at the fan-out's base and never merges
		// back; only the decide join's winner reaches the project (#606).
		if attempts {
			sp.noMergeBack, sp.baseCommit, sp.branchID = true, baseCommit, b.ID
			// An attempt is the same work as its parent, so it gets the
			// parent's task after its own prompt; a child otherwise sees only
			// the attempts prompt (design §2.1b, 2026-12-12).
			if tp := strings.TrimSpace(taskPrompt); tp != "" {
				sp.Prompt = b.Prompt + "\n\n## The task\n\n" + tp
			}
		}
		// A branch without a workflow runs its role, not the project default
		// (#1067).
		if strings.TrimSpace(b.Workflow) == "" {
			sp.branchRole = b.Role
		}
		specs = append(specs, sp)
	}
	return specs
}

// joinPolicyOrDefault normalises an empty join policy to "all" for logging /
// telemetry display. It does NOT validate — ParseJoinPolicy does that at load.
func joinPolicyOrDefault(policy string) string {
	if policy == "" {
		return "all"
	}
	return policy
}

// emitParallelJoinOutcome records the proceed-true `parallel_join`
// observability stepoutcome, keyed on the parallel step id, with
// {policy, succeeded, total} in ErrorDetail (parallel-fanout LLD v0.6 §6).
//
// Idempotency is keyed on (TASK_id, step_id) — NOT execution_id, which changes
// on every fresh-execution resume (I-4). A proceed-true join runs once per
// task, so a prior parallel_join row for this task+step short-circuits the
// write; a crash/reattach re-emit is therefore a no-op even though it runs
// under a different execution_id, yielding exactly one row per task.
//
// Tolerant by construction: it never fails the parent for telemetry. If the
// outcome repo isn't wired it no-ops; if the succeeded/total GetChildren read
// errors it logs and SKIPS the row (the parent still advances to the join
// step). Counts only THIS attempt's legs (attempt-scoped). Emitted ONLY here
// (proceed-true) — a proceed-false join is observed via the task last_error +
// child FAILED outcomes, never a parallel_join row.
func (e *Executor) emitParallelJoinOutcome(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	parallelStepID string,
	step registry.WorkflowStep,
) {
	if e.outcomeRepo == nil || task == nil {
		return
	}
	// Idempotency guard: skip if a parallel_join row already exists for this
	// (task, step) across ANY execution. Filtered in-memory so it holds
	// regardless of whether the repo honours the List filter.
	pj := string(stepoutcome.ParallelJoin)
	existing, listErr := e.outcomeRepo.List(ctx, persistence.ExecutionStepOutcomeFilter{
		TaskID:  &task.ID,
		StepID:  &parallelStepID,
		Outcome: &pj,
	})
	if listErr != nil {
		// The dedup query failed — we cannot prove a prior row does not exist.
		// A reattach runs under a NEW execution_id, so the repo's
		// execution-scoped idempotency would not catch a re-emit; emitting
		// blindly risks a DUPLICATE parallel_join row. Prefer a MISSING
		// telemetry row over a duplicate: log and skip (NEW-3). The parent
		// still advances to the join — this never fails the run.
		e.logger.Warn().Err(listErr).
			Str("task_id", task.ID).
			Str("step", parallelStepID).
			Msg("parallel_join: dedup List failed — skipping observability outcome to avoid a duplicate row")
		return
	}
	for _, r := range existing {
		if r != nil && r.TaskID == task.ID && r.StepID == parallelStepID && r.Outcome == pj {
			e.logger.Debug().
				Str("task_id", task.ID).
				Str("step", parallelStepID).
				Msg("parallel_join outcome already recorded for task+step — skipping idempotent re-emit")
			return
		}
	}

	children, gcErr := e.taskRepo.GetChildren(ctx, task.ID)
	if gcErr != nil {
		// Never fail the parent for a telemetry read — log and skip the row.
		e.logger.Warn().Err(gcErr).
			Str("execution_id", execution.ID).
			Str("step", parallelStepID).
			Msg("parallel_join: GetChildren failed at resume — skipping observability outcome, still advancing to join")
		return
	}
	succeeded, total := countParallelLegs(filterParallelChildren(children, parallelStepID, parallelAttempt(task)))
	detail, _ := json.Marshal(struct {
		Policy    string `json:"policy"`
		Succeeded int    `json:"succeeded"`
		Total     int    `json:"total"`
	}{
		Policy:    joinPolicyOrDefault(step.JoinPolicy),
		Succeeded: succeeded,
		Total:     total,
	})
	e.recordStepOutcome(ctx, task, execution, parallelStepID, "", "",
		string(stepoutcome.ParallelJoin), "", string(detail), nil, nil)
	e.logger.Info().
		Str("execution_id", execution.ID).
		Str("step", parallelStepID).
		Str("policy", joinPolicyOrDefault(step.JoinPolicy)).
		Int("succeeded", succeeded).
		Int("total", total).
		Msg("parallel_join: recorded observability outcome on proceed-true resume")
}

// countParallelLegs returns (succeeded, total) over a fan-out's children:
// succeeded counts terminal COMPLETED legs; total is the child count.
// Shared by the wake-path policy evaluation and the resume-time telemetry so
// both count legs identically (parallel-fanout LLD §4.3/§6).
func countParallelLegs(children []*persistence.Task) (succeeded, total int) {
	for _, c := range children {
		if c == nil {
			continue
		}
		total++
		if c.Status == persistence.TaskStatusCompleted {
			succeeded++
		}
	}
	return succeeded, total
}

// parallelJoinProceeds evaluates a join policy against a terminal-legs
// snapshot: all → succeeded==total; quorum:n → succeeded>=n; best_effort →
// succeeded>=1. A malformed policy (should be impossible post-validation)
// falls back to the strict `all` semantics. Shared decision function so the
// wake path and any future caller agree (parallel-fanout LLD §4.3).
func parallelJoinProceeds(policy string, succeeded, total int) bool {
	kind, n, err := registry.ParseJoinPolicy(policy, total)
	if err != nil {
		return succeeded == total
	}
	switch kind {
	case "quorum":
		return succeeded >= n
	case "best_effort":
		return succeeded >= 1
	default: // "all"
		return succeeded == total
	}
}

// salvageDelegatedTasksFromMessage recovers a delegation plan a model emitted
// as prose into the structured DelegatedTasks/DelegationMode fields the engine
// actually reads. No-op when DelegatedTasks is already populated or the message
// carries no parseable delegatedTasks array.
//
// Incident task_20260709102613_79c570a868fefedb (headmatch issue #34,
// 2026-07-09): the issue-fix `decompose` lead reasoned out a correct 7-subtask
// plan but its file_write to .autonomy/result.json failed ("content is
// required"), so it dumped the delegatedTasks JSON as a fenced ```json block
// inside its free-text `message`. The empty structured field made the engine
// schedule zero subtasks and fail a downstream review on an empty diff. This
// salvage closes that failure mode (open-weight leads emit fenced JSON even
// when told not to — the memetic architect strips the same fence for the same
// reason).
func salvageDelegatedTasksFromMessage(result *agentStepResult) bool {
	if len(result.DelegatedTasks) > 0 {
		return false
	}
	s := strings.TrimSpace(result.Message)
	// Decode the first complete JSON object starting at the first '{'. Using
	// a streaming decoder (rather than first-'{'..last-'}') tolerates a
	// ```json fence and any trailing prose after the object, and — crucially —
	// a TRUNCATED object (the model ran past its output-token cap mid-JSON, as
	// in the fefedb incident) fails cleanly rather than mis-parsing a partial
	// span. Truncated output is unrecoverable here by design; the loud
	// empty-delegation guard turns it into an accurate failure.
	i := strings.IndexByte(s, '{')
	if i < 0 {
		return false
	}
	var salvaged struct {
		DelegatedTasks []delegatedTaskSpec `json:"delegatedTasks"`
		DelegationMode string              `json:"delegationMode"`
	}
	if err := json.NewDecoder(strings.NewReader(s[i:])).Decode(&salvaged); err != nil || len(salvaged.DelegatedTasks) == 0 {
		return false
	}
	result.DelegatedTasks = salvaged.DelegatedTasks
	if strings.TrimSpace(result.DelegationMode) == "" {
		result.DelegationMode = salvaged.DelegationMode
	}
	return true
}

// failEmptyDelegation finalizes the empty-delegation outcome and selects the
// next step for a delegating step that produced no subtasks. It models the
// miss as a producer schema violation (empty required collection — cf.
// stepoutcome.SchemaViolation's "lead plan with zero steps") so dashboards
// blame the right role, then routes to on_fail — skipping the wasted
// downstream consumer call and reporting the real cause instead of a
// misleading "failed review". terminate=true (with guardErr) means unwind
// instead of routing: daemon teardown (runExecution's shuttingDown arm pauses
// for resume rather than FAILED) or no on_fail wired. Incident
// task_20260709102613_79c570a868fefedb.
func (e *Executor) failEmptyDelegation(ctx context.Context, execution *persistence.Execution, stepID string, step registry.WorkflowStep) (next string, terminate bool, guardErr error) {
	guardErr = fmt.Errorf(
		"step %q pins delegated_workflow %q but produced no delegatedTasks — "+
			"the lead returned no schedulable subtasks (its plan may be in prose; "+
			"expected a non-empty delegatedTasks JSON array as the final message)",
		stepID, step.DelegatedWorkflow)
	e.finalizePendingOutcome(ctx, execution.ID, stepID,
		string(stepoutcome.SchemaViolation), stepoutcome.ClassEmptyDelegation, guardErr.Error(), nil)
	if e.shuttingDownOrCancelled(ctx) || step.OnFail == "" {
		return "", true, guardErr
	}
	return step.OnFail, false, guardErr
}

// emptyDelegationGuardTripped reports whether a fresh (non-resume) agent step
// that pins a delegated_workflow produced zero schedulable subtasks. Such a
// step must NOT advance to on_success: with no children the worktree is
// unchanged, so a downstream consumer (e.g. issue-fix's review) sees an empty
// diff and fails with a misleading cause. Keying on DelegatedWorkflow scopes
// this to steps that are *contractually* delegators (only issue-fix.decompose
// today). routeAlreadyHandled is the resume signal — on resume the synthesised
// result legitimately carries no delegatedTasks (the children already ran), so
// the guard must not fire. Incident task_20260709102613_79c570a868fefedb.
func emptyDelegationGuardTripped(step registry.WorkflowStep, result *agentStepResult, routeAlreadyHandled bool) bool {
	return !routeAlreadyHandled &&
		strings.TrimSpace(step.DelegatedWorkflow) != "" &&
		len(result.DelegatedTasks) == 0
}

// perStepVisitCapExceeded reports whether a step that declares its own
// MaxVisits has been entered more times than that cap allows. MaxVisits<=0
// means "no per-step cap" (the workflow-global MaxStepVisits still applies).
// The cap trips on the (MaxVisits+1)-th entry — visits at or under the cap are
// allowed. Used to bound rework loopbacks tighter than the global cap (e.g.
// issue-fix's review→remediate at 2 rounds).
func perStepVisitCapExceeded(step registry.WorkflowStep, visits int) bool {
	return step.MaxVisits > 0 && visits > step.MaxVisits
}

// dispatchAgentStep runs one agent step and returns its container id, result
// bytes, and error. Extracted from executeWorkflowAttempt's agent case
// (Track-B decomposition, Phase 3); behaviour is identical. Three mutually
// exclusive paths:
//
//   - routeAlreadyHandled (resume): synthesise the delegated children's
//     OUTCOMES as the parent's result and skip the LLM call. The dispatcher
//     (and any single-shot channel) expects the child's work product back
//     from the parent, not an internal "route already executed" note. The
//     synthesised result carries NEITHER selected_workflow NOR
//     delegated_tasks, so both spawn branches in the caller short-circuit (no
//     re-spawn on resume) and the post-step transition advances to OnSuccess.
//   - single-candidate strict route: when the project's adaptive candidate
//     list has exactly one entry the lead has nothing to pick — synthesise the
//     routing result directly and skip the LLM call. Saves tokens and closes
//     the failure mode where flash-tier models invent a "config missing"
//     refusal instead of emitting the only valid pick (observed live
//     2026-05-18 with family project, lead zai.glm-4.7-flash).
//   - otherwise: run the agent through the model-fallback retry layer.
//
// containerID is empty for the two synthesised paths (no container runs).
func (e *Executor) dispatchAgentStep(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	plan *executionPlan,
	currentStepID string,
	step registry.WorkflowStep,
	stepTimeout time.Duration,
	opts *agentInputOpts,
	roleConfig *registry.SwarmRole,
	routeAlreadyHandled bool,
	resumeChildren []*persistence.Task,
) (string, []byte, error) {
	if routeAlreadyHandled {
		resultBytes := e.synthesizeResumeResult(ctx, resumeChildren)
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("step", currentStepID).
			Int("children", len(resumeChildren)).
			Msg("resume guard: parent resumed after children — surfacing child outcomes, skipping LLM + spawn")
		return "", resultBytes, nil
	}
	// Delegator steps (pinned delegated_workflow) are excluded: their LLM pass
	// produces the delegatedTasks plan, so auto-synthesising a
	// selected_workflow here would skip the decompose entirely (latent variant
	// of incident task_20260712143854_429a3500d692d23c on a single-candidate
	// project).
	if isStrictRouteStep(plan.workflow, currentStepID) && !isDelegatorStep(step) && plan.project != nil && len(plan.project.AdaptiveCandidateWorkflows) == 1 {
		only := plan.project.AdaptiveCandidateWorkflows[0]
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("step", currentStepID).
			Str("workflow", only).
			Msg("strict adaptive: single candidate — auto-routing without LLM call")
		synthesized, _ := json.Marshal(struct {
			Message          string `json:"message"`
			SelectedWorkflow string `json:"selected_workflow"`
		}{
			Message:          fmt.Sprintf("auto-routed (single candidate %s)", only),
			SelectedWorkflow: only,
		})
		return "", synthesized, nil
	}
	opts.JudgeDelegation = true
	return e.executeAgentStepWithFallback(ctx, task, execution, plan, currentStepID, step, stepTimeout, opts, roleConfig)
}

// buildStepFailureRecovery maps a failed agent step's error to the
// RecoveryContext the recovery step consumes, or nil when recovery is opted
// out (pedantic mode) — the caller then leaves any prior PendingRecovery
// untouched. Extracted from the agent case (Track-B Phase 3); behaviour is
// identical. Today only *RecoverableVerifierError carries BlockedURLs; all
// other failures route through the canonical classifier and map to the
// lead-facing recovery class so the lead's per-class playbook
// (budget_exhausted / hallucination_flagged / tool_error) is reachable.
// Unclassifiable failures collapse to agent_error, the lead's catch-all.
// (Slice 5 — previously every non-verifier failure hard-coded agent_error,
// leaving the other playbook branches dead.) See
// https://docs.vornik.io
func buildStepFailureRecovery(err error, currentStepID string, task *persistence.Task, plan *executionPlan) *RecoveryContext {
	if resolvePedantic(task.Payload, plan.workflow, plan.project) {
		return nil
	}
	var rve *RecoverableVerifierError
	if errors.As(err, &rve) {
		return &RecoveryContext{
			FailedStep:    currentStepID,
			FailureClass:  "verifier_block",
			FailureReason: truncateStr(err.Error(), 1500),
			BlockedURLs:   rve.BlockedURLs,
		}
	}
	return &RecoveryContext{
		FailedStep:    currentStepID,
		FailureClass:  recoveryFailureClass(ClassifyExecutionFailure(err, "")),
		FailureReason: truncateStr(err.Error(), 1500),
	}
}

// resolveResumeGuard detects whether an agent step is re-entering AFTER its
// delegated children already ran, and reports how the loop should treat it.
// Extracted from executeWorkflowAttempt's agent case (Track-B decomposition,
// Phase 2); behaviour is identical.
//
// 2026-05-21 resume guard: when a strict-adaptive parent pauses on
// WAITING_FOR_CHILDREN and is later requeued via checkParentUnblock, the
// scheduler spawns a fresh execution that restarts at
// workflow.Entrypoint=route. Re-running the route step's LLM would pick a
// workflow + spawn ANOTHER child — the unbounded loop bug observed
// pre-2026-05-15 (20+ czech-news tasks in one autonomy tick). Detect by
// querying for existing children. If any exist, this is a resume run: the
// caller synthesises a no-op result, skips the LLM call, skips the spawn
// branch via the returned handled=true, and lets the post-step transition
// advance the parent to OnSuccess.
//
// The guard applies to the built-in `adaptive` workflow AND to any custom
// workflow that opts in via `resume_after_children: true` (e.g. github-router:
// intake delegates issue-fix, then must advance to its publish step on resume
// instead of re-delegating). Note: no AdaptiveCandidateWorkflows requirement
// here. The resume guard must also cover resume_after_children workflows that
// delegate via `delegatedTasks` rather than `selected_workflow` (e.g.
// issue-fix's decompose step) — those have no candidate list. Re-running such
// a step on resume would re-spawn its subtasks (unbounded). The candidate-list
// checks stay on the auto-route + strict-route paths in the caller, which are
// selected_workflow-specific.
//
// CRITICAL: gate on isStrictRouteStep (entrypoint-confined for
// resume_after_children), NOT a bare ResumeAfterChildren check. A
// resume_after_children workflow has steps AFTER the delegating entrypoint
// that must genuinely run on resume — e.g. issue-fix's `review` agent step. A
// bare ResumeAfterChildren guard fires for the review step too (children
// exist), synthesises a no-op, skips the reviewer LLM, and leaves
// `review.approved` unset → no gate matches → on_success: failed → parent
// FAILS even though every child merged (task_20260613142534_c0ec8045970896cb).
// Confining to the entrypoint (decompose) lets review/publish execute
// normally on resume.
//
// Returns (handled, childFailed, children): handled=true when a resume was
// detected; childFailed=true when any detected child is FAILED; children is
// the detected child set (nil when not handled).
func (e *Executor) resolveResumeGuard(ctx context.Context, task *persistence.Task, plan *executionPlan, currentStepID string) (bool, bool, []*persistence.Task) {
	if !isStrictRouteStep(plan.workflow, currentStepID) || plan.project == nil || e.taskRepo == nil {
		return false, false, nil
	}
	children, gErr := e.taskRepo.GetChildren(ctx, task.ID)
	if gErr != nil || len(children) == 0 {
		return false, false, nil
	}
	for _, ch := range children {
		if ch.Status == persistence.TaskStatusFailed {
			return true, true, children
		}
	}
	return true, false, children
}

// maxForkOriginWalkDepth bounds the FORK→origin walk in
// resolveStagingRootTask. A fork of a fork is legal (the operator can fork a
// failed fork), so the walk must iterate — but a corrupt or cyclic
// parent-pointer chain must terminate rather than spin. Any real chain is 1–2
// hops; 8 is generous headroom that still fails fast.
const maxForkOriginWalkDepth = 8

// resolveStagingRootTask returns the task whose delegated children hold the
// artifacts a stage_child_artifacts step should consume, plus whether staging
// may proceed at all.
//
// For an ordinary task that is the task itself. For a FORK task it is the
// fork's ORIGIN — the task whose execution was forked. replay.Forker.Fork sets
// a fork task's ParentTaskID to the source execution's TaskID, so the
// delegated children the consumer step needs sit under the origin: they are
// the fork's SIBLINGS. A fork task never has delegated children of its own.
//
// Incident T-1089 (2026-07-28): after a deep-research synthesis produced no
// deliverable, the operator forked `synthesize` — the designed recovery
// action. GetChildren(fork) returned nothing, so no findings were staged into
// artifacts/in/ and no inputArtifactsSummary was injected. The writer
// correctly refused to fabricate a report, and the fork failed exactly like
// the run it was meant to repair. Every fork of a stage_child_artifacts
// consumer step was structurally guaranteed to fail this way, which is
// precisely the workflow class the primitive exists for.
//
// Containment is preserved. The walk only ever follows the fork's OWN lineage,
// so a fork still sees only its origin job's children — never a prior or
// concurrent job's (the T-06b5 invariant). gatherChildArtifacts' DelegationMode
// != nil filter keeps the fork task itself and any sibling forks out of the
// gather, so a fork can never stage an earlier fork's response as findings.
//
// Returns ok=false when the chain cannot be resolved (lookup error, missing
// origin row, depth exhausted). The caller then stages nothing — the honest
// outcome, since a fabricated-looking empty gather is worse than none: the
// declaring step's prompt contract makes the agent refuse rather than invent.
func (e *Executor) resolveStagingRootTask(ctx context.Context, task *persistence.Task) (*persistence.Task, bool) {
	cur := task
	for depth := 0; depth < maxForkOriginWalkDepth; depth++ {
		if cur.CreationSource != persistence.TaskCreationSourceFork {
			return cur, true
		}
		if cur.ParentTaskID == nil || *cur.ParentTaskID == "" {
			// A fork with no origin pointer shouldn't exist; treat it as
			// unresolvable rather than gathering the fork's empty children.
			e.logger.Warn().Str("task_id", cur.ID).
				Msg("stage_child_artifacts: fork task has no origin task; staging skipped")
			return nil, false
		}
		origin, err := e.taskRepo.Get(ctx, *cur.ParentTaskID)
		if err != nil || origin == nil {
			e.logger.Warn().Err(err).
				Str("task_id", cur.ID).
				Str("origin_task_id", *cur.ParentTaskID).
				Msg("stage_child_artifacts: fork origin task unreadable; staging skipped")
			return nil, false
		}
		cur = origin
	}
	e.logger.Warn().Str("task_id", task.ID).Int("max_depth", maxForkOriginWalkDepth).
		Msg("stage_child_artifacts: fork origin walk exceeded max depth (cyclic lineage?); staging skipped")
	return nil, false
}

// stageResumeChildArtifacts stages the output artifacts of the parent's
// delegated children into the inputs of a step that declares
// stage_child_artifacts, with the completeness summary as
// inputArtifactsSummary (delegated-child-artifact-handoff design §3.1-§3.4).
//
// It is not gated on routeAlreadyHandled: that is true only at the entrypoint
// of a resume_after_children workflow, while the flag stands on a later step,
// so the two never met and nothing was staged (T-06b5, 2026-07-20). The load
// check validateStageChildArtifacts allows the flag only on a step after the
// fan-out, so the children have ended by the time the step runs.
//
// gatherChildArtifacts takes delegation-engine children only (DelegationMode
// != nil), so checkpoint retries and call_project or spawn_project callees
// never contribute. The artifacts are appended to the task's own inputs, and
// opts is rebuilt on every step entry, so a second resume adds nothing twice.
func (e *Executor) stageResumeChildArtifacts(
	ctx context.Context,
	task *persistence.Task,
	step registry.WorkflowStep,
	opts *agentInputOpts,
	workflowID string,
) {
	if opts == nil || task == nil || !step.StageChildArtifacts || e.taskRepo == nil {
		return
	}
	// A FORK task holds no delegated children of its own — resolve the job
	// whose children actually carry the findings (see resolveStagingRootTask).
	root, ok := e.resolveStagingRootTask(ctx, task)
	if !ok {
		return
	}
	children, err := e.taskRepo.GetChildren(ctx, root.ID)
	if err != nil {
		e.logger.Warn().Err(err).Str("task_id", root.ID).
			Msg("stage_child_artifacts: GetChildren failed; staging skipped")
		return
	}
	if len(children) == 0 {
		return
	}
	arts, summary := e.gatherChildArtifacts(ctx, children, step.StageChildArtifactsInclude)
	if summary.Expected == 0 {
		// No delegation-engine children after filtering — nothing to stage.
		return
	}
	opts.InputArtifacts = append(opts.InputArtifacts, arts...)
	summaryCopy := summary
	opts.InputArtifactsSummary = &summaryCopy
	e.logger.Info().
		Int("expected", summary.Expected).
		Int("staged", summary.Staged).
		Int("missing", len(summary.Missing)).
		Int("empty", len(summary.Empty)).
		Msg("stage_child_artifacts: staged delegated children onto resuming step")
	// Observability (design §5): staged / missing / empty counters keyed by
	// the resuming workflow id. empty is the T-06b5 recurrence signal.
	e.metrics.RecordChildArtifactStaging(workflowID, summary.Staged, len(summary.Missing), len(summary.Empty))
}

// prepareAgentStepInput builds the agentInputOpts for an agent step and
// resolves the step's role config. Extracted from executeWorkflowAttempt's
// agent case (Track-B decomposition, Phase 1 — input-prep); behaviour is
// identical. It consumes operator hints, assembles the step prompt (via
// assembleStepPrompt), prewarms the strategist context, exposes the adaptive
// candidate list, forwards any pending recovery context, carries the
// complexity tier forward, and resolves the role's prompt/permissions/schema
// (via resolveRoleOpts). Mutates *state (recovery forwarding) and flips
// *forkOverrideApplied on the first visit to a forked step.
func (e *Executor) prepareAgentStepInput(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	plan *executionPlan,
	currentStepID string,
	step registry.WorkflowStep,
	stepArtifacts []map[string]string,
	lastResultMessage string,
	state *executionState,
	forkOverrideApplied *bool,
) (*agentInputOpts, *registry.SwarmRole, error) {
	// Feature #3 Phase C — consume any pending operator hints for this
	// step. Returns the concatenated <operator-hint>...</operator-hint>
	// blocks ready to prepend; empty string when no hints (or repo
	// unwired). Each consumed hint publishes a `hint_applied` live event.
	hintPrefix := e.consumeHintsForStep(ctx, task.ID, execution.ID, currentStepID)
	stepPrompt, err := e.assembleStepPrompt(execution, currentStepID, step, hintPrefix, forkOverrideApplied, state)
	if err != nil {
		return nil, nil, err
	}
	opts := &agentInputOpts{
		InputArtifacts: stepArtifacts,
		PreviousResult: lastResultMessage,
		StepPrompt:     stepPrompt,
	}
	e.attachPreviousAttempt(ctx, task, execution, state, opts)
	// Inject a structured recent-activity block into the strategist's
	// prompt so next-tick reasoning sees last 24h of fills, cancels, and
	// refusals as data rather than depending on memory_search recall.
	// Nil-safe: skips silently when the trading repo isn't wired or the
	// project has no recent rows.
	if step.Role == "strategist" {
		e.prewarmStrategistContext(ctx, plan, task, opts)
	}
	// Strict adaptive routing: when running the adaptive workflow's route
	// step, expose the project's candidate list so the lead's prompt can
	// reference it. Only fires when the project has opted in via
	// AdaptiveCandidateWorkflows; otherwise the field is unset and the
	// lead falls back to its legacy free-form planning behaviour.
	if plan.workflow != nil && plan.workflow.ID == "adaptive" && plan.project != nil && len(plan.project.AdaptiveCandidateWorkflows) > 0 {
		opts.AdaptiveCandidateWorkflows = plan.project.AdaptiveCandidateWorkflows
	}
	// Swarm recovery: a prior step's on_fail handler stashed the structured
	// failure context here. forwardPendingRecovery moves it onto this step's
	// agent input, clears it (so later steps don't see a stale banner), and
	// attaches the advisory learned-remediation overlay (Consumer A) — so an
	// agent-type recover step (e.g. dev-pipeline's analyst recover-checkpoint)
	// reaches the same instinct surface as the plan-step path.
	if e.forwardPendingRecovery(ctx, task, execution, state, opts) {
		e.logger.Info().
			Str("execution_id", execution.ID).
			Str("step", currentStepID).
			Str("failed_step", opts.RecoveryContext.FailedStep).
			Str("failure_class", opts.RecoveryContext.FailureClass).
			Int("blocked_urls", len(opts.RecoveryContext.BlockedURLs)).
			Int("learned_remediations", len(opts.RecoveryContext.LearnedRemediations)).
			Msg("recovery: forwarding failure context to recovery step")
	}
	// Dynamic tool budget: forward the planner's complexity tier (set on
	// state by an earlier planning step) so the worker spawn can scale this
	// role's tool-iteration budget. Empty = standard (no scaling). See
	// https://docs.vornik.io
	opts.ComplexityTier = state.ComplexityTier
	roleConfig := e.resolveRoleOpts(plan, step, task, opts)
	// D5: when this step is the verifier of a pinned_case_validation workflow,
	// narrow its emitted schema to the exact case ids the producer pinned, so a
	// wrong id is undecodable rather than merely discouraged. Must run AFTER
	// resolveRoleOpts, which builds the schema copies this rewrites.
	if installed := applyPinnedCaseEnum(opts, plan, currentStepID, roleConfig, state); installed > 0 {
		// D6.4: without this, a later violation reads as provider
		// non-enforcement even when the daemon simply never pinned.
		if e.metrics != nil && e.metrics.PinnedCaseEnumInstalledTotal != nil {
			e.metrics.PinnedCaseEnumInstalledTotal.WithLabelValues(roleConfig.Name).Inc()
		}
	}
	// The adaptive route step's contract: no tools, a schema whose enum is the
	// candidate list, a focused router prompt. LAST, so nothing above re-adds
	// the role's tools, prompt or schema. Incident 2026-09-28 (parent
	// task_20260928150654_7ddaa17fe3a66569); 10-delegation-engine.md, "The
	// route step is tool-free and schema-bound".
	if strictRouteContractApplies(plan.workflow, plan.project, currentStepID, step) {
		applyStrictRouteContract(opts, plan.project.AdaptiveCandidateWorkflows, e.describeWorkflow)
	}
	return opts, roleConfig, nil
}

// assembleStepPrompt builds the prompt sent to an agent step: the step's
// base prompt, plus the gate response-format suffix (when the step has
// gates), plus any operator-hint prefix, plus the fork-from-step operator
// override prepended on the FIRST visit to a forked step. Once the override
// is applied it flips *forkOverrideApplied so re-entries (shape retries,
// infra retries) run with the unmodified prompt. Extracted from the agent
// case (Track-B Phase 1) to keep prepareAgentStepInput under the ratchet.
func (e *Executor) assembleStepPrompt(
	execution *persistence.Execution,
	currentStepID string,
	step registry.WorkflowStep,
	hintPrefix string,
	forkOverrideApplied *bool,
	state *executionState,
) (string, error) {
	// When a step has gates, append response format instructions to the
	// prompt so the agent knows what structured JSON to produce.
	stepPrompt := step.Prompt
	if len(step.Gates) > 0 {
		stepPrompt += buildGatePromptSuffix(step.Gates)
	}
	if hintPrefix != "" {
		stepPrompt = hintPrefix + stepPrompt
	}
	if !*forkOverrideApplied &&
		execution.ForkedFromStepID != nil &&
		*execution.ForkedFromStepID == currentStepID &&
		execution.ForkedPromptOverride != nil &&
		*execution.ForkedPromptOverride != "" {
		stepPrompt = *execution.ForkedPromptOverride + "\n\n---\n\n" + stepPrompt
		*forkOverrideApplied = true
		e.logger.Info().
			Str("execution_id", execution.ID).
			Str("step_id", currentStepID).
			Msg("fork: applied prompt override on forked step's first iteration")
	}
	// LAST, so a ${outputs.<step>.<field>} reference works wherever it was
	// written — the step prompt, an operator hint, or a fork override — and
	// none of the composition stages can mask one. An unresolved reference
	// fails the step rather than substituting empty: see interpolatePromptRefs
	// (benchmark design, amendment 2026-09-18, D2).
	var stepResults map[string]json.RawMessage
	if state != nil {
		stepResults = state.StepResults
	}
	resolved, err := interpolatePromptRefs(stepPrompt, stepResults)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// resolveRoleOpts resolves the step's role from the swarm config and fills
// the role-specific fields on opts (system prompt, permissions, response
// format, shape-retry hint, output schema). Returns the matched role config
// so the fallback retry layer can see the role's `modelFallback:` field —
// the executor's primary role lookup happens deeper in container.go and isn't
// visible to retry.go. Composition goes through BuildEffectiveRolePrompt so
// every role inherits the builtin safety prelude and any swarm-wide clauses
// without the role YAML having to repeat them. Returns nil when no role
// matches (or the plan carries no swarm). Extracted from the agent case
// (Track-B Phase 1).
func (e *Executor) resolveRoleOpts(plan *executionPlan, step registry.WorkflowStep, task *persistence.Task, opts *agentInputOpts) *registry.SwarmRole {
	if plan.swarm == nil {
		return nil
	}
	for i, r := range plan.swarm.Roles {
		if r.Name != step.Role {
			continue
		}
		if prompt := registry.BuildEffectiveRolePrompt(plan.swarm, r); prompt != "" {
			opts.SystemPrompt = prompt
		}
		applyCounterfactualPromptOverride(opts, task, step.Role)
		perm := r.Permissions
		opts.Permissions = &perm
		opts.ResponseFormat = effectiveResponseFormat(&r)
		opts.ShapeRetryHint = r.ShapeRetryHint
		roleConfig := &plan.swarm.Roles[i]
		applyRoleSchemaOpts(opts, roleConfig)
		return roleConfig
	}
	return nil
}

func (e *Executor) resolveTerminalOutcome(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	terminal registry.WorkflowTerminal,
	currentStepID string,
	completedSteps []string,
	lastContainerID string,
	lastResult []byte,
	lastResultMessage string,
	lastResultErr error,
) (string, []byte, error) {
	switch terminal.Status {
	case "COMPLETED":
		if terminal.Recovery && e.recoveryEvents != nil {
			if recErr := e.recoveryEvents.Record(ctx, &persistence.RecoveryEvent{
				ID:          persistence.GenerateID("rcv"),
				ProjectID:   task.ProjectID,
				TaskID:      task.ID,
				ExecutionID: execution.ID,
				WorkflowID:  execution.WorkflowID,
				TerminalID:  currentStepID,
			}); recErr != nil {
				e.logger.Warn().Err(recErr).Str("execution_id", execution.ID).
					Str("terminal", currentStepID).Msg("failed to record recovery event")
			}
		}
		return lastContainerID, lastResult, nil
	case "FAILED":
		msg := terminal.Message
		if msg == "" {
			msg = "workflow failed"
		}
		lastStep := "unknown"
		if len(completedSteps) > 0 {
			lastStep = completedSteps[len(completedSteps)-1]
		}
		detail := fmt.Sprintf("%s (last step: %s", msg, lastStep)
		if lastResultMessage != "" {
			reason := lastResultMessage
			if len(reason) > 500 {
				reason = textutil.TruncateBytes(reason, 500) + "..."
			}
			detail += fmt.Sprintf(", reason: %s", reason)
		}
		detail += ")"
		// Fix-3 (2026-06-21): wrap the underlying cause with %w so the error
		// chain (e.g. context.Canceled) survives to ClassifyExecutionFailure.
		// Without this, errors.Is(err, context.Canceled) returns false at the
		// classifier and the task lands UNKNOWN instead of CANCELLED.
		// If no underlying error is available (the message came from a string
		// source only), fall back to %s to preserve the existing behavior.
		if lastResultErr != nil {
			return "", nil, fmt.Errorf("%s: %w", detail, lastResultErr)
		}
		return "", nil, fmt.Errorf("%s", detail)
	case "CANCELLED":
		return "", nil, fmt.Errorf("workflow cancelled at step %s", lastStepOrUnknown(completedSteps))
	default:
		return "", nil, fmt.Errorf("workflow reached unsupported terminal status %s", terminal.Status)
	}
}

// runGateStep evaluates a standalone gate step, records its outcome, and
// returns the next step id. Extracted from the attempt loop (Track-B
// decomposition); behaviour is identical. err is non-nil only for a hard
// gate failure with no on_fail target — the caller then aborts the
// attempt; otherwise the caller advances to the returned next step. (The
// completedSteps append + saveCheckpoint stay in the loop, shared with
// the other step types.)
func (e *Executor) runGateStep(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	currentStepID string,
	step registry.WorkflowStep,
	completedSteps []string,
	state executionState,
) (string, error) {
	nextStepID, gateTrace, err := evaluateGateStepTraced(step, state.LastResult)
	e.logGateTrace(ctx, task, execution, currentStepID, gateTrace, err, nextStepID)

	if err == nil {
		// Gate produced a routing decision cleanly. Record ok for
		// consistency with agent-step finalization.
		e.recordStepOutcome(ctx, task, execution, currentStepID, stepoutcome.RoleGate, "",
			string(stepoutcome.OK), "", "", nil, nil)
		return nextStepID, nil
	}

	// Standalone gate step failed. Attribute based on the error shape:
	// malformed upstream JSON blames the previous step (via its pending
	// row); gate spec or semantic mismatch blames the gate.
	producerOutcome, producerClass := classifyGateEvalError(err)

	// "No gate condition matched" with an on_success target on the gate
	// step is the explicit default route — a clean fall-through, not a
	// failure (same intuition as a switch's default case).
	if producerOutcome == string(stepoutcome.DownstreamRejected) && step.OnSuccess != "" {
		e.recordStepOutcome(ctx, task, execution, currentStepID, stepoutcome.RoleGate, "",
			string(stepoutcome.OK), "", "", nil, nil)
		return step.OnSuccess, nil
	}

	if producerOutcome == string(stepoutcome.ParseError) && len(completedSteps) > 0 {
		prev := completedSteps[len(completedSteps)-1]
		e.finalizePendingOutcome(ctx, execution.ID, prev, producerOutcome, producerClass, err.Error(), &currentStepID)
	}
	// The gate step itself is recorded as gate_failed (its own evaluation
	// didn't produce a routing decision).
	e.recordStepOutcome(ctx, task, execution, currentStepID, stepoutcome.RoleGate, "",
		string(stepoutcome.GateFailed), producerClass, err.Error(), nil, nil)
	if step.OnFail == "" {
		return "", err
	}
	return step.OnFail, nil
}

// runApprovalStep handles an approval step. When approval was already
// granted, it clears the approval state and returns the next step id with
// paused=false — the caller advances via the shared append + checkpoint.
// Otherwise it persists the awaiting-approval pause state, flips task/execution
// status to paused, and returns paused=true — the caller returns
// errExecutionPaused. Extracted from the attempt loop (Track-B
// decomposition); behaviour is identical. Mutates *state.
func (e *Executor) runApprovalStep(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	currentStepID string,
	step registry.WorkflowStep,
	completedSteps []string,
	state *executionState,
) (string, bool, error) {
	if isReplayTask(task) { // #1076: no approval request reaches a human
		return "", false, e.refuseInReplay(task, "approval", currentStepID)
	}
	if state.ApprovalGrantedStep == currentStepID {
		nextStepID := step.OnSuccess
		if nextStepID == "" {
			return "", false, fmt.Errorf("approval step %s has no on_success transition", currentStepID)
		}
		state.ApprovalPendingStep = ""
		state.ApprovalGrantedStep = ""
		return nextStepID, false, nil
	}
	state.CurrentStepID = currentStepID
	state.CompletedSteps = append([]string{}, completedSteps...)
	state.ApprovalPendingStep = currentStepID
	state.ApprovalPendingSince = time.Now().UTC().Format(time.RFC3339Nano)
	// Its own reason, not the operator's (outcome-quality LLD §S7 #13): the
	// release is different (resuming the execution grants the approval), and
	// a reader must be able to say so. Recover() still does not auto-resume it
	// — its allowlist names only shutdown and retry_from_step.
	state.PausedReason = PauseReasonAwaitingApproval
	if err := e.saveExecutionState(ctx, execution, *state); err != nil {
		return "", false, err
	}
	if err := e.park(ctx, task, execution, currentStepID, persistence.TaskStatusPending); err != nil {
		return "", false, err
	}
	e.emitApprovalWait(ctx, execution.ID, currentStepID, state.ApprovalPendingSince)
	return "", true, nil
}

// prewarmStrategistContext fills the strategist's agent input with the
// recent-activity block plus pre-warmed watchlist quote + indicator tables
// (fetched in parallel), so next-tick reasoning gets ready-made data
// instead of ~16 sequential get_quote + ~80 bars/TA tool calls. All
// best-effort: the fields stay empty when the trading repo/broker is
// unavailable, and the strategist falls back to the per-symbol path.
// Extracted from executeWorkflowAttempt's agent-step prep (Track-B).
func (e *Executor) prewarmStrategistContext(ctx context.Context, plan *executionPlan, task *persistence.Task, opts *agentInputOpts) {
	opts.RecentActivityBlock = e.buildRecentActivityBlock(ctx, task.ProjectID)
	var prewarmWg sync.WaitGroup
	prewarmWg.Add(2)
	go func() {
		defer prewarmWg.Done()
		opts.WatchlistQuotesBlock = e.buildWatchlistQuotesBlock(ctx, plan.project)
	}()
	go func() {
		defer prewarmWg.Done()
		opts.WatchlistIndicatorsBlock = e.buildWatchlistIndicatorsBlock(ctx, plan.project)
	}()
	prewarmWg.Wait()
}

// effectiveOnFail is the uniform on_fail resolver for the plain
// `currentStepID = e.effectiveOnFail(task, plan, execution, currentStepID, step.OnFail)` transitions. Two sites resolve it inline
// instead, because they need the destination BEFORE the assignment (the
// maxVisits path checkpoints it; the delegated-child path guards on emptiness).
func (e *Executor) effectiveOnFail(task *persistence.Task, plan *executionPlan, execution *persistence.Execution, fromStep, onFail string) string {
	if !resolvePedantic(task.Payload, plan.workflow, plan.project) {
		return onFail
	}
	redirected, changed := pedanticOnFail(plan.workflow, onFail)
	if !changed {
		return onFail
	}
	e.logger.Info().
		Str("execution_id", execution.ID).
		Str("step", fromStep).
		Str("recovery_hop", onFail).
		Str("terminal", redirected).
		Msg("pedantic: skipping recovery hop, routing to the failed terminal")
	return redirected
}

// pedanticOnFail resolves a step's on_fail target under pedantic mode.
//
// Pedantic has always been DOCUMENTED as disabling recovery routing — the
// daemon announces "on_fail goes straight to terminal" at every pedantic
// execution start, dev-pipeline's config says "skip recovery population in the
// executor and fall through", research.md says pedantic projects "skip this
// hop", and publish.md says they "fall through to terminal fail". None of that
// was implemented: the only thing pedantic did was make
// buildStepFailureRecovery return nil, so the recovery STEP still ran, just
// without the context.recovery it exists to read.
//
// Measured 2026-08-18: dev-pipeline under pedantic: true routed
// test → recover-checkpoint → COMPLETED on all three runs with the contract
// unmet, and a benchmark reading task status scored 3/3 for a workflow whose
// verification step failed every attempt.
//
// This makes the documented behaviour real, and only where recovery routing is
// what is happening: an on_fail naming a TERMINAL is untouched, so a workflow
// that simply routes failures to its own failed terminal behaves identically.
// An on_fail naming a STEP is a recovery hop, and under pedantic it goes to the
// workflow's FAILED terminal instead. If the workflow declares no failed
// terminal there is nothing honest to redirect to, so the hop is left alone
// rather than inventing a terminal.
func pedanticOnFail(wf *registry.Workflow, onFail string) (string, bool) {
	if wf == nil || onFail == "" {
		return onFail, false
	}
	if _, isStep := wf.Steps[onFail]; !isStep {
		return onFail, false // already a terminal
	}
	for id, term := range wf.Terminals {
		if strings.EqualFold(term.Status, "FAILED") {
			return id, true
		}
	}
	return onFail, false
}

// resolvePedantic computes whether pedantic mode is active for the
// given task + workflow + project, applying the narrower-wins
// precedence per the swarm-recovery LLD §6:
//
//  1. Task-level (task.payload.context.pedantic) wins if set.
//  2. Else workflow.Pedantic if set.
//  3. Else project.Pedantic if set.
//  4. Else false (recovery flow active — today's "more creative"
//     default for every project that hasn't opted into strict
//     instruction following).
//
// All three scope fields are *bool so an absent field is
// distinguishable from an explicit false. The function never
// dereferences a nil pointer; callers can pass nil plan / project
// safely (returns false — non-pedantic).
func resolvePedantic(payload []byte, workflow *registry.Workflow, project *registry.Project) bool {
	if len(payload) > 0 {
		var parsed struct {
			Context struct {
				Pedantic *bool `json:"pedantic"`
			} `json:"context"`
		}
		if json.Unmarshal(payload, &parsed) == nil && parsed.Context.Pedantic != nil {
			return *parsed.Context.Pedantic
		}
	}
	if workflow != nil && workflow.Pedantic != nil {
		return *workflow.Pedantic
	}
	if project != nil && project.Pedantic != nil {
		return *project.Pedantic
	}
	return false
}

// extractTaskInputArtifacts parses task.Payload.context.inputFiles
// and converts each path into the {name, sourcePath} shape the
// per-step container staging expects. Returns nil for empty or
// unparseable payloads (best-effort; a malformed payload should
// not stop the workflow — only the input files are lost).
//
// SKIPS files whose extraction can stand in for the original —
// documents. When extraction succeeded at create_task time, the
// worker reaches a document's content via mcp__vornik__document_*
// (Phase 2 tools). Staging the raw binary on top of that has caused
// operators to observe the worker file_read'ing the EPUB and blowing
// the 32 MB chat-proxy cap (2026-05-21 incident, tasks
// T-fa9e/T-7f98/T-8889). Removing the staged copy structurally
// eliminates that failure.
//
// MEDIA IS DIFFERENT, and conflating the two cost us T-1df3
// (2026-07-29). An image's extraction is OCR plus EXIF — on that task,
// 115 bytes of "1280x1280 jpeg; OCR found no text" replacing 218 KB of
// pixels. A transcript is not what a video looked like. For image,
// audio, video, and unclassifiable inputs the extraction is a LOSSY
// derivative, so the raw file is staged *in addition to* it; otherwise
// the agent runtime's image detection (which reads staged paths) can
// never fire and a vision-capable role receives nothing to look at.
// mediakind.ExtractionSufficient owns that distinction so this and the
// dispatcher's attachment trailer cannot disagree about it.
//
// maxMediaBytes bounds the raw media staging; zero means unbounded.
// Over the cap the extraction stands alone — a degradation, but a
// bounded and operator-chosen one rather than a silent drop at any
// size. Documents ignore the cap: they are never staged anyway.
//
// Classification is by filename extension, because the payload carries
// paths and extraction summaries but no MIME type. That is the weaker
// of mediakind's two signals; a mis-extensioned image is staged or
// skipped wrongly. The cost is bounded either way — a wrongly staged
// document is one extra file in artifacts/in/, and a wrongly skipped
// image degrades to the pre-existing behaviour.
//
// Extracted into a free function so the contract can be unit-
// tested without booting a full Executor + plan + container
// stack.
//
// see LLD § https://docs.vornik.io §4.2
// requireInputArtifacts, when true, means the RUNNING workflow declares that it reads its
// input from the staged file (/app/workspace/artifacts/in/<name>). Then the raw bytes are
// staged even for a document that already has an extraction.
//
// This is the creation-path-independent half of the B-10 / T-8f69 guarantee. The other half,
// resolveSkipAutoExtract, derives skip_auto_extract from the workflow named in the REQUEST —
// which cannot see an adaptive re-route: an upload delegated to a router workflow is
// auto-extracted (the router requires no artifacts), the router picks a real workflow, and
// delegateSelectedWorkflow copies the parent payload — inputExtractions included — onto the
// child. By then nothing can re-decide the upload, so the child of a router could be a
// workflow that reads staged files and finds none.
//
// Deciding it here, where the running workflow is finally known, makes the promise
// unconditional: a workflow that DECLARES it reads staged input artifacts gets them, whatever
// created the task and however it was routed. The class has recurred five times against
// creation-side fixes.
func extractTaskInputArtifacts(payload []byte, maxMediaBytes int64, requireInputArtifacts bool, requireStageMaxBytes int64) []map[string]string {
	in, ok := parseTaskInputContext(payload)
	if !ok {
		return nil
	}
	extractedBasenames := extractedBasenameSet(in.InputFiles, in.InputExtractions)

	out := make([]map[string]string, 0, len(in.InputFiles))
	for _, path := range in.InputFiles {
		if path == "" {
			continue
		}
		base := filepath.Base(path)
		var limit int64
		switch {
		case !extractedBasenames[base]:
			// Never extracted — staging is the only way the agent sees it.
		case requireInputArtifacts && withinStageCap(path, requireStageMaxBytes):
			// Declared dependency, and small enough to hand over.
			limit = requireStageMaxBytes
		case requireInputArtifacts:
			// Declared dependency but over the cap. Staging anyway is how a 32 MB
			// EPUB blew an agent's context (T-fa9e/T-7f98/T-8889) — the failure this
			// suppression exists to prevent — and the declaration cannot make a large
			// file small. The extraction stands alone, which is degraded but bounded;
			// the prompt's ATTACHED FILES block already distinguishes staged from
			// extracted, so the agent is not told a file is present that is not.
			continue
		case !stageRawAlongsideExtraction(path, base, maxMediaBytes):
			continue
		default:
			limit = maxMediaBytes
		}
		art := map[string]string{"name": base, "sourcePath": path}
		if limit > 0 {
			if _, err := os.Stat(path); err != nil {
				art[stageLimitKey] = strconv.FormatInt(limit, 10)
			}
		}
		out = append(out, art)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// stageLimitKey carries a size limit from extractTaskInputArtifacts, when the
// file is not on this disk, to confineTaskInputArtifacts, which knows the size
// from the artifact's row and removes the key.
const stageLimitKey = "stageMaxBytes"

// taskInputContext is the slice of a task payload that input staging reads.
type taskInputContext struct {
	InputFiles       []string         `json:"inputFiles"`
	InputExtractions []map[string]any `json:"inputExtractions"`
}

// parseTaskInputContext is the ONE parse of it, shared by staging and the
// §4.2a observer so the observer cannot go dark on a payload staging accepts.
func parseTaskInputContext(payload []byte) (taskInputContext, bool) {
	var parsed struct {
		Context taskInputContext `json:"context"`
	}
	if len(payload) == 0 || json.Unmarshal(payload, &parsed) != nil {
		return taskInputContext{}, false
	}
	return parsed.Context, true
}

// extractedBasenameSet marks which input files were extracted. Shared by
// extractTaskInputArtifacts and the §4.2a staging observer so they count the
// same files.
func extractedBasenameSet(inputFiles []string, extractions []map[string]any) map[string]bool {
	// Build a basename → extracted? lookup so positional matches
	// don't drag stale references when the dispatcher records
	// fewer extractions than files (e.g. one EPUB ingested, one
	// .bin pass-through). When extractions equal inputFiles in
	// count we treat all as extracted; the positional join is
	// exactly what buildAttachedFilesBlock uses upstream.
	extractedBasenames := make(map[string]bool, len(extractions))
	if len(extractions) == 0 {
		return extractedBasenames
	}
	if len(extractions) != len(inputFiles) {
		// Mismatched counts — flag every basename as extracted
		// to favour memory-only access over a maybe-staged copy.
		// Mirrors buildAttachedFilesBlock's fallback shape.
		for _, path := range inputFiles {
			if path != "" {
				extractedBasenames[filepath.Base(path)] = true
			}
		}
		return extractedBasenames
	}
	for i, path := range inputFiles {
		if path == "" {
			continue
		}
		if _, ok := extractions[i]["extracted_document_id"]; ok {
			extractedBasenames[filepath.Base(path)] = true
		}
	}
	return extractedBasenames
}

// requireInputStageMaxBytes bounds the raw bytes staged for a workflow that declares
// require_input_artifacts over an already-extracted document.
//
// A CONST rather than a config key, deliberately. media.stage_max_bytes exists and
// defaults to 0 = unbounded, and "a knob nobody sets" is precisely how unbounded staging
// became the default behaviour it took three incidents to notice. A built-in bound cannot
// be left at unlimited by accident; if a deployment genuinely needs more, that is a config
// addition with a real request behind it.
//
// 8 MiB: comfortably above the diffs and design documents the require_input_artifacts
// workflows actually consume (the companion upload path caps a single file at 512 KiB),
// and far below the 32 MB EPUB that blew an agent's context.
const requireInputStageMaxBytes = 8 << 20

// withinStageCap reports whether the file at path is small enough to stage. A cap of zero
// or below means unbounded.
//
// A stat failure returns TRUE, matching stageRawAlongsideExtraction: stageInputArtifacts
// is the component that actually reads the bytes and already skips sources it cannot read,
// so refusing here would drop a readable file over a transient error on a path this
// function only inspects.
func withinStageCap(path string, maxBytes int64) bool {
	if maxBytes <= 0 {
		return true
	}
	fi, err := os.Stat(path)
	if err != nil {
		return true
	}
	return fi.Size() <= maxBytes
}

// stageRawAlongsideExtraction decides whether a file that ALREADY has an
// extraction should nonetheless have its raw bytes staged into the
// container.
//
// False for documents: the extraction carries the content, and staging the
// binary too is what let a worker file_read a 32 MB EPUB into the
// chat-proxy cap (2026-05-21, T-fa9e/T-7f98/T-8889).
//
// True for image, audio, video, and unclassifiable inputs, because their
// extractions are lossy derivatives — the OCR text is not the picture
// (T-1df3) — bounded by maxMediaBytes so "the bytes travel" cannot mean
// "any number of bytes travel". Zero is unbounded.
//
// A stat failure returns true. stageInputArtifacts is the component that
// actually reads the bytes and already skips sources it cannot read, so
// refusing here would drop a perfectly readable file over a transient
// error on a path this function only inspects by name.
//
// see LLD § https://docs.vornik.io §4.2
func stageRawAlongsideExtraction(path, base string, maxMediaBytes int64) bool {
	if mediakind.ExtractionSufficient(mediakind.Classify(base, "")) {
		return false
	}
	if maxMediaBytes <= 0 {
		return true
	}
	fi, err := os.Stat(path)
	if err != nil {
		return true
	}
	return fi.Size() <= maxMediaBytes
}

// ResultMessage is the text a finished run's notice carries: the result's own
// message, or fallback when it has none.
func ResultMessage(result []byte, fallback string) string {
	var r struct {
		Message string `json:"message"`
	}
	if len(result) > 0 && json.Unmarshal(result, &r) == nil && r.Message != "" {
		return r.Message
	}
	return fallback
}

// CompletionNotice is what a person is told about a completed run: the
// result's own message, after endText when the run ended in a recovery
// terminal, which says what is missing (GitHub #1268).
func CompletionNotice(endText string, result []byte) string {
	if endText == "" {
		return ResultMessage(result, "Task completed successfully")
	}
	// The result is humanised here, before the two are one text: a reader of
	// the joined text cannot tell a structured result from an answer that
	// quotes JSON.
	if own := textutil.HumanizeTaskMessage(ResultMessage(result, "")); own != "" {
		return endText + "\n\n" + own
	}
	return endText
}

// recoveryEndText is the message of the recovery terminal the run ended in, or
// "". A model may have written the workflow, and a reminder sends a
// success without a view, so secrets are redacted here.
func (e *Executor) recoveryEndText(ctx context.Context, execution *persistence.Execution) string {
	snapshot, err := e.execRepo.GetWorkflowSnapshot(ctx, execution.ID)
	if err != nil {
		e.logger.Warn().Err(err).Str("execution_id", execution.ID).
			Msg("workflow snapshot could not be read; the completion notice omits what the end says")
		return ""
	}
	end, _ := registry.CompletedEnd(snapshot, execution.CurrentStepID)
	if !end.Recovery || end.Message == "" {
		return ""
	}
	if redact := e.redactEnumValue(); redact != nil {
		return redact(end.Message)
	}
	return end.Message
}

// handleSuccess processes a successful execution.
func (e *Executor) handleSuccess(ctx context.Context, task *persistence.Task, execution *persistence.Execution, containerID string, result []byte) {
	// Operator-pause guard — same reasoning as handleFailure.
	// Writing COMPLETED over PAUSED would silently discard the
	// operator's pause intent and force the task to terminal.
	// The re-fetch catches a pause that arrived between goroutine
	// start and finaliser; the goroutine's `task` argument is a
	// pre-pause snapshot.
	if fresh, ferr := e.taskRepo.Get(context.Background(), task.ID); ferr == nil &&
		fresh != nil && fresh.Status == persistence.TaskStatusPaused {
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Msg("handleSuccess: task already PAUSED by operator — skipping terminal status write")
		return
	}

	// Broker write proposals are staged BEFORE the COMPLETED write, so a
	// completed task never lacks its actions (broker write-actions design
	// §5.1). A store error is a retryable failure of this execution: the
	// ordinary failure path owns attempts, execution status and the lease.
	if err := e.stageBrokerActions(ctx, task, execution); err != nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).
			Msg("handleSuccess: broker actions could not be staged; failing the attempt")
		e.handleFailure(ctx, task, execution, err)
		return
	}

	// Calculate duration
	duration := time.Since(e.getStartTime(task.ID))

	// Any remaining pending_validation rows belong to steps whose output
	// was never explicitly finalized as a parse_error / schema_violation /
	// etc. Since the execution as a whole completed, the absence of
	// explicit attribution means the outputs were consumable — sweep to
	// "ok". (Real parse failures would have been finalized at the
	// consumer site in plan_step.go before we got here.)
	e.sweepPendingOutcomes(ctx, execution.ID, string(stepoutcome.OK))

	// Update execution record
	if err := e.recordFinished(ctx, func() error { return e.execRepo.RecordCompletion(ctx, execution.ID, result) }); err != nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).Str("execution_id", execution.ID).
			Msg("handleSuccess: the execution's result could not be written")
	}

	// Update task status. Mirror the DB write into the in-memory
	// struct so anything that consumes `task` after this point
	// (notifier, judge, post-mortem) sees a coherent terminal
	// status — pre-fix the executor handed off a stale "LEASED" /
	// "RUNNING" Status to NotifyTaskCompleted, which rendered as
	// "[Task X reached terminal status: LEASED.]" in the synthetic
	// follow-up turn (see 2026-05-21 watchlist incident).
	//
	// The write is CONDITIONAL (05-scheduler.md §4.11, GitHub #300): it was a
	// plain UpdateStatus, and on 2026-10-08 it wrote COMPLETED over a task a
	// companion had cancelled minutes earlier. The PAUSED re-read above
	// cannot close that race on its own — a cancel can land between the read
	// and the write — so the write itself is gated on the row still being
	// one this execution may finish.
	// Repeated while the database is locked or away (GitHub #1128, #1395): a
	// lost write leaves the row RUNNING, and the scheduler would run the
	// finished work again.
	lost := false
	moved, terr := e.recordCompleted(ctx, task.ID, func() (bool, error) {
		// Each time: the database may have been away for longer than the lease.
		if lost = e.runLost(ctx, task.ID); lost {
			return false, nil
		}
		return e.taskRepo.TransitionConditional(ctx, task.ID,
			completableTaskStatuses, persistence.TaskStatusCompleted, persistence.TransitionOpts{})
	})
	if lost {
		e.stoodDown(task, execution)
		return
	}
	if terr != nil {
		e.logger.Warn().Err(terr).Str("task_id", task.ID).Str("execution_id", execution.ID).
			Msg("handleSuccess: COMPLETED could not be written; the scheduler may run the task again")
	} else if !moved && e.deferToForeignTerminal(ctx, task, execution, "handleSuccess") {
		return
	}
	e.clearStalls(task.ID)
	task.Status = persistence.TaskStatusCompleted
	// Staged proposals become visible in /inbox only now, and before any
	// notification, so a front agent released by the completion always
	// finds them (design §5.1).
	e.promoteBrokerActions(ctx, task)
	// Credit a "worked" maturity signal to every knowledge skill
	// injected into this task's executions (learning-loop §D.1).
	if !isReplayTask(task) { // #1076: a replay credits no skill
		e.creditSkillsWorked(ctx, task.ID)
	}
	e.settleBudgetReservation(ctx, task.ID)
	e.cascadeOrphanExecutions(ctx, task.ID)
	// Inter-project orchestration: if this task is a callee
	// of a `call_project` step, resolve the matching CPC row
	// before the parent unblock fires. The wake itself flows
	// through checkParentUnblock just below — same path as
	// in-project delegation.
	e.resolveCrossProjectCallForTask(ctx, task, true)

	// Containers are cleaned up per-step in executeAgentStep after reading
	// result.json + artifacts. No additional cleanup needed here.

	// Record metrics
	if e.metrics != nil {
		e.metrics.RecordCompleted(task.ProjectID, duration.Seconds())
	}

	// Check if this task is a child — unblock parent if all children are done.
	e.checkParentUnblock(ctx, task)

	// Ingest OUTPUT artifacts into project memory (async-safe — errors are logged).
	e.ingestOutputArtifacts(ctx, task, execution)

	// Deterministic bulk-ingest: for workflows that opt in via
	// ingest_input_artifacts, deposit the task's STAGED INPUT artifacts
	// directly into RAG — no agent copy loop (the hardened
	// companion-rag-ingest path). Gated on the workflow flag so ordinary
	// tasks with uploaded attachments are NOT auto-ingested.
	if e.workflows != nil && execution.WorkflowID != "" {
		if wf := e.workflows.GetWorkflow(execution.WorkflowID); wf != nil && wf.IngestInputArtifacts {
			e.ingestInputArtifacts(ctx, task, execution)
		}
	}

	// Part 24 §24.3 (#920): after its outputs are in memory, a job may start
	// the next job of the namespace. It never changes this task.
	e.handOver(ctx, task, execution)

	// Ingest structured trading activity into project memory so the
	// next tick's strategist memory_search has rich context (fills,
	// skips, cancels) without depending on the LLM correctly
	// summarising its own placed/skipped arrays. Only fires when the
	// task ran a trading workflow that produced an executor result.
	e.ingestTradingActivity(ctx, task, execution, result)

	// Extract message from result for a meaningful notification.
	notifyMsg := CompletionNotice(e.recoveryEndText(ctx, execution), result)

	// Distil a draft skill from this successful task (learning-loop §E1).
	// Async + best-effort so it never delays completion; a detached
	// context so it survives the request ctx unwinding.
	if e.distillerLLM != nil {
		distillTask, distillResult := task, string(result)
		go func() {
			dctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			e.maybeDistillSkill(dctx, distillTask, distillResult)
		}()
	}

	// Notify watchers
	e.notifyCompletion(ctx, task, true, notifyMsg, true)

	// Phase 3: fire the LLM-as-judge async if the project opts
	// in. Done after notify so the judge's latency doesn't
	// delay user-facing telegram messages. Detached context
	// because the parent ctx may already be in shutdown by the
	// time the judge LLM call returns.
	e.fireJudgeIfEnabled(task)
}

// fireJudgeIfEnabled launches the Phase 3 LLM-as-judge runner
// for this task in a goroutine when the project opts in. No-op
// when no runner is wired or the project hasn't enabled it.
// Detached context with a 90s budget — judges are interactive,
// not background work, but we cap so a stuck LLM doesn't pin
// the goroutine forever.
//
// Every early-exit logs the reason (and skip reason as a
// structured field): Debug for configuration, Warn plus a
// judge_evaluations_total count for a missing resolver or
// project (GitHub #369, §S8.11 row 16a), so operators can see whether
// the judge is silent because it ran-and-passed vs. silent
// because something is misconfigured. Pre-2026-05-04 the
// function was completely silent on every skip path, which
// made "no verdicts in the panel" indistinguishable from
// "the judge code path was never entered."
func (e *Executor) fireJudgeIfEnabled(task *persistence.Task) {
	if task == nil {
		return
	}
	if e.judgeRunner == nil {
		e.logger.Debug().Str("task_id", task.ID).Str("skip_reason", "no_runner").
			Msg("judge: skipped — no runner wired (chat client unavailable at executor build time?)")
		return
	}
	// The resolver and project skips are failures, not configuration: a
	// runner is wired, so a judge was meant to run. They Warn and are counted
	// in judge_evaluations_total, nil-safe on the metrics (GitHub #369,
	// outcome-quality-design §S8.11 row 16a). no_runner and judge_not_enabled
	// are configuration and stay at Debug, uncounted.
	countSkip := func(outcome string) {
		if e.hallucinationMetrics != nil && e.hallucinationMetrics.JudgeEvaluationsTotal != nil {
			e.hallucinationMetrics.JudgeEvaluationsTotal.WithLabelValues(task.ProjectID, outcome).Inc()
		}
	}
	if e.workflows == nil {
		e.logger.Warn().Str("task_id", task.ID).Str("project_id", task.ProjectID).
			Str("skip_reason", "no_workflow_resolver").
			Msg("judge: skipped — workflow resolver not wired")
		countSkip("skipped_no_resolver")
		return
	}
	getter, ok := e.workflows.(interface {
		GetProject(string) *registry.Project
	})
	if !ok {
		e.logger.Warn().Str("task_id", task.ID).Str("project_id", task.ProjectID).
			Str("skip_reason", "resolver_no_GetProject").
			Msg("judge: skipped — workflow resolver does not implement GetProject")
		countSkip("skipped_no_resolver")
		return
	}
	p := getter.GetProject(task.ProjectID)
	if p == nil {
		e.logger.Warn().Str("task_id", task.ID).Str("project_id", task.ProjectID).
			Str("skip_reason", "project_not_found").
			Msg("judge: skipped — project not in registry (deleted? config reload race?)")
		countSkip("skipped_project_not_found")
		return
	}
	if !p.HallucinationJudge.Enabled {
		e.logger.Debug().Str("task_id", task.ID).Str("project_id", task.ProjectID).
			Str("skip_reason", "judge_not_enabled").
			Msg("judge: skipped — project's HallucinationJudge.Enabled is false")
		return
	}
	e.logger.Info().Str("task_id", task.ID).Str("project_id", task.ProjectID).
		Str("status", string(task.Status)).
		Msg("judge: firing async runner for terminal task")
	go func() {
		jctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := e.judgeRunner.Run(jctx, task); err != nil {
			e.logger.Warn().Err(err).Str("task_id", task.ID).Msg("judge: runner returned error")
		}
	}()
}

// requireProducerSuccess reports whether the producer-success gate is armed
// (LLD 2026-07-12-rag-ingest-producer-success-gate). Default-on: a nil
// config pointer (the operator didn't set memory.ingest_require_producer_success)
// or an explicit true → gate active; explicit false → passthrough.
func (e *Executor) requireProducerSuccess() bool {
	if e == nil || e.config == nil || e.config.RequireProducerSuccess == nil {
		return true
	}
	return *e.config.RequireProducerSuccess
}

// ingestOutputArtifacts reads OUTPUT-class artifacts for this execution and
// ingests their content into project memory. Skips *-response.md files (execution
// transcripts). Errors are logged but do not affect task completion.
func (e *Executor) ingestOutputArtifacts(ctx context.Context, task *persistence.Task, execution *persistence.Execution) {
	if isReplayTask(task) { // #1076: a replay writes nothing to memory
		return
	}
	if e.memoryIndexer == nil {
		return
	}
	// ingest_output_artifacts: false (architect design §4.2 C6 and §4.8,
	// #614): the workflow's outputs never enter memory, so one A2A caller's
	// run cannot feed the next caller's retrieval. A workflow the registry no
	// longer resolves (removed by a reload while the task ran) fails closed:
	// its flag cannot be read, and losing one run's ingest is the cheaper
	// mistake.
	if e.workflows != nil && execution.WorkflowID != "" {
		wf := e.workflows.GetWorkflow(execution.WorkflowID)
		if wf == nil || !wf.WantsOutputIngest() {
			if wf == nil {
				e.logger.Warn().Str("task_id", task.ID).Str("workflow_id", execution.WorkflowID).
					Msg("memory: skipped output ingest — the workflow no longer resolves")
			}
			return
		}
	}

	// Producer-success gate (LLD 2026-07-12-rag-ingest-producer-success-gate
	// §12): ingest a task's OUTPUT artifacts only when the task reached
	// COMPLETED. A parked (AWAITING_INPUT/AWAITING_EXTERNAL) or
	// FAILED/CANCELLED/CLOSED task's outputs are not authoritative — the
	// dossier task that "couldn't resolve the person → parked" incident is
	// the case this prevents. CRITICAL ordering invariant: task.Status must
	// be set to its final value BEFORE this call (true at both call sites —
	// workflow.go:1812 sets Completed before :1837; the lead_handoff.go
	// per-outcome handlers set it before :346). The gate is task-level
	// because the in-memory execution.Status is never set to COMPLETED in
	// the executor (design §12). `enabled: false`
	// (memory.ingest_require_producer_success) is a passthrough.
	if e.requireProducerSuccess() && task.Status != persistence.TaskStatusCompleted {
		status := strings.ToLower(string(task.Status))
		if e.metrics != nil {
			e.metrics.RecordIngestSkippedProducerFailed(task.ProjectID, status)
		}
		e.logger.Warn().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("task_status", string(task.Status)).
			Msg("memory: skipped ingest — producing task did not reach COMPLETED")
		return
	}

	execID := execution.ID
	artifacts, err := e.artifactRepo.List(ctx, persistence.ArtifactFilter{
		ExecutionID: &execID,
		PageSize:    200,
	})
	if err != nil {
		e.logger.Warn().Err(err).
			Str("task_id", task.ID).
			Msg("memory: failed to list artifacts for ingestion")
		return
	}

	// Migration 75/76: resolve repo_scope once for the whole batch. The
	// companion delegate() stamps it into the payload when the host LLM (or its
	// plugin) passed it; every OTHER creation path — chat, REST POST /tasks, an
	// autonomy tick, a channel message — leaves it absent, which is why the
	// project default exists. Empty after both is still a no-op downstream.
	repoScope := memoryscope.Resolve(task.Payload, e.projectRepoScope(task.ProjectID))
	// Part 24 §24.2 A2 (#920): an agent namespace's projects share one memory.
	memProject := e.memoryProject(task.ProjectID)

	brokerDeclared := e.brokerDeclaredOutputs(execution.WorkflowID)
	for _, a := range artifacts {
		if a == nil {
			continue
		}
		if a.ArtifactClass != persistence.ArtifactClassOutput {
			continue
		}
		// Skip execution transcript artifacts (e.g. plan-response.md
		// or its post-2026-05-15 disambiguated form
		// route-response-20260515-0f96.md). See isTranscriptArtifact.
		if isTranscriptArtifact(a.Name) {
			continue
		}
		// A broker workflow's egress and proposal outputs never enter
		// memory: the proposal holds drafted third-party-derived arguments,
		// and the egress is already the one thing allowed to leave (broker
		// write-actions design §5.1). By name, whatever the extension.
		if brokerDeclared[OriginalArtifactName(a.Name)] {
			continue
		}
		// Only ingest markdown files.
		if !strings.HasSuffix(a.Name, ".md") {
			continue
		}
		if a.StoragePath == "" {
			continue
		}

		// Route through artifactStore.Retrieve so the read works
		// under both the LocalBackend (filesystem) and S3 Backend.
		// Falling back to artifactStore == nil keeps the legacy
		// direct-disk path alive for tests that don't wire a Store.
		var content []byte
		if e.artifactStore != nil {
			content, err = e.artifactStore.Retrieve(ctx, a.ID)
		} else {
			content, err = os.ReadFile(a.StoragePath)
		}
		if err != nil {
			e.logger.Warn().Err(err).
				Str("artifact_id", a.ID).
				Str("path", a.StoragePath).
				Msg("memory: failed to read artifact for ingestion")
			continue
		}
		if len(content) == 0 {
			continue
		}

		// Phase 1 (memory hardening): route through the ingest
		// queue when wired. The IngestWorker drains and calls
		// IngestText asynchronously. Nil-queue deployments keep
		// the legacy synchronous path so old configs Just Work.
		if e.ingestQueue != nil {
			execID := execution.ID
			// Resolve the workflow once per execution so the role
			// helper can look up step.Role for workflows that don't
			// use the dev-pipeline `plan_<n>_<role>` step-ID
			// convention (research, plan-and-write, adaptive,
			// trading, …). Nil resolver / unknown workflow falls
			// back to the old stepIDToRole-only behaviour.
			wf := e.workflowAsRun(task.ProjectID, execution.WorkflowID)
			scopePtr := memoryscope.Ptr(repoScope)
			item := &persistence.IngestQueueItem{
				ProjectID:          memProject,
				SourceArtifactID:   a.ID,
				ProducerRole:       producerRoleForExecution(execution, wf),
				IngestExecutionID:  &execID,
				Priority:           50, // default; Phase 2 derives from class
				ProposedConfidence: 0.5,
				RepoScope:          scopePtr,
			}
			if err := e.ingestQueue.Enqueue(ctx, item); err != nil {
				e.logger.Warn().Err(err).
					Str("artifact_id", a.ID).
					Str("source_name", a.Name).
					Msg("memory: failed to enqueue artifact for ingest — falling back to synchronous indexer")
				// Surface the fallback as a metric so dashboards
				// see what was previously only in the daemon log.
				// The sync path bypasses Phase 2 pipeline gates
				// and quarantine routing — operators need to know
				// when it kicks in so a transient outage doesn't
				// quietly become a permanent regression.
				if e.ingestEnqueueFallbackRecorder != nil {
					e.ingestEnqueueFallbackRecorder(task.ProjectID)
				}
				// Fall through to the synchronous path so the
				// chunk still lands; better-than-nothing on a
				// transient enqueue error.
			} else {
				continue
			}
		}

		artifactID := a.ID
		if err := e.memoryIndexer.IngestText(ctx, memProject, task.ID, artifactID, a.Name, string(content)); err != nil {
			e.logger.Warn().Err(err).
				Str("artifact_id", a.ID).
				Str("source_name", a.Name).
				Msg("memory: failed to ingest artifact")
			continue
		}
		// Migration 75: stamp repo_scope on the just-landed chunks so
		// scoped recall finds them under the right partition. Empty
		// scope = no-op at the indexer layer.
		if repoScope != "" {
			if err := e.memoryIndexer.PatchScopeByArtifact(ctx, memProject, artifactID, repoScope); err != nil {
				e.logger.Warn().Err(err).
					Str("artifact_id", a.ID).
					Str("repo_scope", repoScope).
					Msg("memory: failed to stamp repo_scope on chunks (ingest succeeded)")
			}
		}
	}
}

// documentTextWriter is the memory indexer's document ingest, which stores a
// version whole (salted chunk hashes, memory rollback x supersession design
// A.7); *memory.Indexer implements it.
type documentTextWriter interface {
	IngestDocumentText(ctx context.Context, projectID, taskID, artifactID, documentPath, content string) error
}

// documentSuperseder is the memory indexer's document supersession, which
// retires a document's earlier uploads; *memory.Indexer implements it.
type documentSuperseder interface {
	SupersedeDocument(ctx context.Context, projectID, repoScope, documentPath, epochID string) (int, error)
}

// inputArtifactRef pairs a staged input artifact's store ID with its
// best-effort display name (storage-path basename) for the sync ingest
// fallback. The enqueue path needs only the ID — the worker reads the
// name from the artifact row.
type inputArtifactRef struct {
	ID   string
	Name string
	// DocumentPath is the file's path in its repository when the uploader
	// declared one (context.inputDocumentPaths; memory rollback x
	// supersession design, amendment 2026-09-26). Empty = not a document.
	DocumentPath string
}

// inputArtifactRefsFromPayload reads the API-folded
// context.inputArtifactIDs (and the parallel context.inputFiles storage
// paths) out of the task payload. Returns nil when no input artifacts
// were staged.
func inputArtifactRefsFromPayload(payload []byte) []inputArtifactRef {
	if len(payload) == 0 {
		return nil
	}
	var p struct {
		Context struct {
			InputArtifactIDs   []string          `json:"inputArtifactIDs"`
			InputFiles         []string          `json:"inputFiles"`
			InputDocumentPaths map[string]string `json:"inputDocumentPaths"`
		} `json:"context"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil
	}
	ids := p.Context.InputArtifactIDs
	if len(ids) == 0 {
		return nil
	}
	refs := make([]inputArtifactRef, 0, len(ids))
	for i, id := range ids {
		if strings.TrimSpace(id) == "" {
			continue
		}
		name := ""
		if i < len(p.Context.InputFiles) {
			name = filepath.Base(p.Context.InputFiles[i])
		}
		refs = append(refs, inputArtifactRef{ID: id, Name: name, DocumentPath: p.Context.InputDocumentPaths[id]})
	}
	return refs
}

// ingestInputArtifacts deterministically deposits the task's STAGED
// INPUT artifacts into project RAG memory — directly, with no agent in
// the copy loop. It runs from handleSuccess only for workflows that set
// ingest_input_artifacts: true (see registry.Workflow); the gate is
// load-bearing — without it, every task carrying uploaded attachments
// (Telegram / email / research inputs) would be dumped into RAG.
//
// This is the hardened bulk-ingest path. The legacy companion-rag-ingest
// workflow had a weak `rag-ingester` LLM `cp` each artifacts/in/<file>
// to artifacts/out/ for ingestOutputArtifacts to commit; the model
// routinely claimed produced_files it never wrote (round-tripping large
// files through its context, or just hallucinating success), failing the
// run and forcing the operator to retry / "try a different tool" (the
// 2026-06 ingest incidents). Here the executor enqueues each input
// artifact by ID — same pipeline, same repo_scope stamping as
// ingestOutputArtifacts — so file size and model quality are irrelevant.
func (e *Executor) ingestInputArtifacts(ctx context.Context, task *persistence.Task, execution *persistence.Execution) {
	if isReplayTask(task) { // #1076: a replay writes nothing to memory
		return
	}
	if e.memoryIndexer == nil {
		return
	}
	refs := inputArtifactRefsFromPayload(task.Payload)
	if len(refs) == 0 {
		return
	}

	repoScope := memoryscope.Resolve(task.Payload, e.projectRepoScope(task.ProjectID))
	// Part 24 §24.2 A2 (#920): an agent namespace's projects share one memory.
	memProject := e.memoryProject(task.ProjectID)
	scopePtr := memoryscope.Ptr(repoScope)
	wf := e.workflowAsRun(task.ProjectID, execution.WorkflowID)
	producer := producerRoleForExecution(execution, wf)
	if producer == "" {
		producer = "rag-ingester"
	}
	execID := execution.ID

	committed, failed := 0, 0
	// GitHub #351 (15-artifact-store.md §13.2 C4): the IDs are caller-written
	// on several create surfaces; only rows of the task's own project are
	// ingested, and without a row lookup none are (fail closed).
	getter, canCheck := e.artifactRepo.(artifactRowGetter)
	for _, ref := range refs {
		if !canCheck || getter == nil {
			e.logger.Warn().Str("artifact_id", ref.ID).Str("task_id", task.ID).
				Msg("memory: no artifact row lookup wired; input artifact not ingested (fail closed)")
			failed++
			continue
		}
		row, gErr := getter.Get(ctx, ref.ID)
		if gErr != nil || row == nil {
			e.logger.Warn().Err(gErr).Str("artifact_id", ref.ID).Str("task_id", task.ID).
				Msg("memory: input artifact row unreadable; not ingested")
			failed++
			continue
		}
		if row.ProjectID != task.ProjectID {
			e.logger.Warn().Str("artifact_id", ref.ID).Str("task_id", task.ID).
				Str("task_project", task.ProjectID).Str("artifact_project", row.ProjectID).
				Msg("memory: refusing to ingest another project's artifact")
			failed++
			continue
		}
		// Preferred: enqueue by artifact ID. The IngestWorker retrieves
		// the stored bytes and runs IngestText asynchronously, carrying
		// repo_scope through to chunk stamping — identical to the output
		// path. File bytes never touch this process.
		if e.ingestQueue != nil {
			item := &persistence.IngestQueueItem{
				ProjectID:          memProject,
				SourceArtifactID:   ref.ID,
				ProducerRole:       producer,
				IngestExecutionID:  &execID,
				Priority:           50,
				ProposedConfidence: 0.5,
				RepoScope:          scopePtr,
			}
			if ref.DocumentPath != "" {
				path := ref.DocumentPath
				item.DocumentPath = &path
			}
			if err := e.ingestQueue.Enqueue(ctx, item); err != nil {
				e.logger.Warn().Err(err).Str("artifact_id", ref.ID).
					Msg("memory: failed to enqueue input artifact — falling back to synchronous indexer")
				if e.ingestEnqueueFallbackRecorder != nil {
					e.ingestEnqueueFallbackRecorder(task.ProjectID)
				}
				// fall through to the synchronous path
			} else {
				committed++
				continue
			}
		}

		// Synchronous fallback (no queue wired, or enqueue failed):
		// retrieve the stored bytes by ID and ingest directly.
		if e.artifactStore == nil {
			failed++
			continue
		}
		content, err := e.artifactStore.Retrieve(ctx, ref.ID)
		if err != nil || len(content) == 0 {
			if err != nil {
				e.logger.Warn().Err(err).Str("artifact_id", ref.ID).
					Msg("memory: failed to read input artifact for ingest")
			}
			failed++
			continue
		}
		sourceName := ref.Name
		if sourceName == "" {
			sourceName = ref.ID
		}
		ingest := e.memoryIndexer.IngestText
		if ref.DocumentPath != "" {
			sourceName = ref.DocumentPath
			// A document version is stored whole (salted hashes); without
			// that method it fails rather than landing unsalted (A.7, R3).
			dw, ok := e.memoryIndexer.(documentTextWriter)
			if !ok {
				e.logger.Warn().Str("artifact_id", ref.ID).Str("document_path", ref.DocumentPath).
					Msg("memory: the indexer cannot store a document version whole; not ingested")
				failed++
				continue
			}
			ingest = dw.IngestDocumentText
		}
		if err := ingest(ctx, memProject, task.ID, ref.ID, sourceName, string(content)); err != nil {
			e.logger.Warn().Err(err).Str("artifact_id", ref.ID).Str("source_name", sourceName).
				Msg("memory: input artifact IngestText failed")
			failed++
			continue
		}
		if repoScope != "" {
			if err := e.memoryIndexer.PatchScopeByArtifact(ctx, memProject, ref.ID, repoScope); err != nil {
				e.logger.Warn().Err(err).Str("artifact_id", ref.ID).Str("repo_scope", repoScope).
					Msg("memory: failed to stamp repo_scope on input chunks (ingest succeeded)")
			}
		}
		// Document supersession runs after the scope stamp, because it keys
		// on the scope. This path has no epoch, so the supersession records
		// NULL provenance (the design's epochless rule).
		if ref.DocumentPath != "" && repoScope != "" {
			if sup, ok := e.memoryIndexer.(documentSuperseder); ok {
				if _, err := sup.SupersedeDocument(ctx, task.ProjectID, repoScope, ref.DocumentPath, ""); err != nil {
					e.logger.Warn().Err(err).Str("artifact_id", ref.ID).Str("document_path", ref.DocumentPath).
						Msg("memory: document supersession failed (ingest succeeded; the next ingest converges it)")
				}
			}
		}
		committed++
	}

	e.logger.Info().
		Str("task_id", task.ID).
		Str("workflow_id", execution.WorkflowID).
		Int("committed", committed).
		Int("failed", failed).
		Int("total", len(refs)).
		Str("repo_scope", repoScope).
		Msg("memory: deterministic input-artifact ingest")
}

// projectRepoScope returns the project's default repo_scope, or "" when the
// project is unknown, unresolvable, or deliberately not repo-bound.
//
// The payload extraction that used to live here moved to internal/memoryscope:
// it had been copied byte-for-byte into internal/executor/handlers/rag, and a
// third caller (this default) would have made three copies of the rule that
// decides where a chunk lands.
//
// Nil-resolver safe. A missing project must not fail an ingest — the chunk lands
// unscoped, which is the same outcome as before this default existed.
func (e *Executor) projectRepoScope(projectID string) string {
	if e == nil || e.workflows == nil || projectID == "" {
		return ""
	}
	proj := e.workflows.GetProject(projectID)
	if proj == nil {
		return ""
	}
	return proj.RepoScope
}

// workflowAsRun returns a workflow with the roles this project's swarm runs it
// in, so that what a plan step wrote is credited to the role that wrote it
// (GitHub #1373). Nil when there is no resolver or no such workflow.
func (e *Executor) workflowAsRun(projectID, workflowID string) *registry.Workflow {
	if e.workflows == nil || workflowID == "" {
		return nil
	}
	wf := e.workflows.GetWorkflow(workflowID)
	if p := e.workflows.GetProject(projectID); p != nil {
		wf = withLeadRole(wf, e.workflows.GetSwarm(p.SwarmID))
	}
	return wf
}

// producerRoleForExecution best-effort extracts the producing role
// from an execution's completed steps. Two recognition strategies,
// tried in order per step:
//
//  1. stepIDToRole — the dev-pipeline convention
//     `plan_<index>_<role>[_retry_suffix]`. Works for dynamic plans.
//
//  2. Workflow-step lookup — `wf.Steps[base].Role`, where `base` is
//     the step ID with known retry suffixes stripped. Catches the
//     workflows that use semantic step names (`research`, `write`,
//     `route`, `plan`, etc.) — research, plan-and-write, adaptive,
//     trading, simple-workflow. Pre-2026-05-15 these all returned
//     empty role → unclassified at ingest; the assistant project
//     accumulated 79 such chunks.
//
// Walks completed steps newest-to-oldest and returns the first hit
// from a non-routing/non-gating role. The earlier "skip lead and
// feasibility" filter was lifted: legitimate lead-produced
// artifacts (autonomy digests, lead-authored summaries) need a role
// stamp too, and the per-artifact transcript filter
// (isTranscriptArtifact in artifacts.go) handles dev-pipeline's
// plan-response.md transcript exclusion at the source-name layer
// where it belongs.
//
// Empty-string return means "could not determine the producing
// role" — caller stamps producer_role=NULL on the chunk, which
// classify_by_role downstream treats as unclassified. The previous
// fallback string ("executor") collided with the ibkr-trader swarm's
// real `executor` role and caused 224 chunks in the assistant
// project to be misclassified as `commit_msg`; returning "" keeps
// the two meanings distinct.
func producerRoleForExecution(execution *persistence.Execution, wf *registry.Workflow) string {
	if execution == nil {
		return ""
	}
	for i := len(execution.CompletedSteps) - 1; i >= 0; i-- {
		stepID := execution.CompletedSteps[i]
		if role := stepIDToRole(stepID); role != "" {
			return role
		}
		if wf == nil {
			continue
		}
		base := stepid.StripRetrySuffix(stepID)
		if step, ok := wf.Steps[base]; ok && step.Role != "" {
			return step.Role
		}
	}
	return ""
}

// stepIDToRole extracts the role suffix from a `plan_<n>_<role>`
// step ID. Returns "" when the ID doesn't match the convention.
// Trailing variants (_shape_retry, _model_fallback, _infra_retry1)
// are the retry suffixes stepid names; the role token precedes them.
func stepIDToRole(stepID string) string {
	parts := strings.Split(stepID, "_")
	if len(parts) < 3 {
		return ""
	}
	if parts[0] != "plan" {
		return ""
	}
	// plan_<index>_<role>[...]. The role token is parts[2]; trailing
	// parts are retry/variant suffixes the executor appends.
	role := parts[2]
	// Special cases the executor uses verbatim as step IDs:
	//   plan_lead_lead, plan_lead_lead_shape_retry → role="lead"
	if parts[1] == "lead" {
		return "lead"
	}
	return role
}

// ingestTradingActivity writes a structured memory chunk
// summarising the executor step's placements + skips +
// observed fills, so the next tick's strategist memory_search
// surfaces concrete context like "ibkr-trader recent fills →
// 2026-05-04 13:40 SAP filled 1@$172.05; 2026-05-04 13:42 TSM
// cancelled (cancel_reason: market_moved)" rather than
// returning empty results.
//
// Bridges the Phase-3 fill-ingestion gap: until a real fills
// poller lands, the executor's terminal output is the
// authoritative record of what happened. Best-effort —
// memoryIndexer-nil and parse-failure paths are silent
// no-ops, never failing the task.
//
// Skips when the result doesn't carry the executor's tri-array
// shape (placed / skipped / fills_observed) — non-trading
// workflows produce different result shapes and shouldn't
// land here.
func (e *Executor) ingestTradingActivity(ctx context.Context, task *persistence.Task, execution *persistence.Execution, result []byte) {
	if isReplayTask(task) { // #1076: a replay writes nothing to memory
		return
	}
	if e.memoryIndexer == nil || len(result) == 0 {
		return
	}
	var r struct {
		Placed []struct {
			Symbol         string `json:"symbol"`
			BrokerOrderID  string `json:"broker_order_id"`
			Status         string `json:"status"`
			IdempotencyKey string `json:"idempotency_key"`
		} `json:"placed"`
		Skipped []struct {
			Symbol       string `json:"symbol"`
			Reason       string `json:"reason"`
			Detail       string `json:"detail"`
			CancelReason string `json:"cancel_reason"`
			CancelDetail string `json:"cancel_detail"`
		} `json:"skipped"`
		FillsObserved []struct {
			Symbol string  `json:"symbol"`
			Qty    float64 `json:"qty"`
			Price  float64 `json:"price"`
		} `json:"fills_observed"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return
	}
	// Empty arrays = nothing to record. Quiet when the tick
	// produced no signal-bearing activity (closed-market,
	// no-approvals fast path, etc.).
	if len(r.Placed) == 0 && len(r.Skipped) == 0 && len(r.FillsObserved) == 0 {
		return
	}

	stamp := time.Now().UTC().Format("2006-01-02 15:04 UTC")
	var sb strings.Builder
	sb.WriteString("# Trading activity ")
	sb.WriteString(stamp)
	sb.WriteString("\n\n")

	if len(r.FillsObserved) > 0 {
		sb.WriteString("## Fills observed\n")
		for _, f := range r.FillsObserved {
			fmt.Fprintf(&sb, "- %s: %.4f @ $%.2f\n", f.Symbol, f.Qty, f.Price)
		}
		sb.WriteString("\n")
	}
	if len(r.Placed) > 0 {
		sb.WriteString("## Orders placed\n")
		for _, p := range r.Placed {
			fmt.Fprintf(&sb, "- %s: status=%s broker_id=%s\n", p.Symbol, p.Status, p.BrokerOrderID)
		}
		sb.WriteString("\n")
	}
	if len(r.Skipped) > 0 {
		sb.WriteString("## Skipped / cancelled\n")
		for _, s := range r.Skipped {
			line := fmt.Sprintf("- %s: %s", s.Symbol, s.Reason)
			if s.Detail != "" {
				line += " (" + s.Detail + ")"
			}
			if s.CancelReason != "" {
				line += " · cancel_reason=" + s.CancelReason
				if s.CancelDetail != "" {
					line += " (" + s.CancelDetail + ")"
				}
			}
			sb.WriteString(line)
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("Source: executor step `")
	sb.WriteString(execution.ID)
	sb.WriteString("`. Strategist's next-tick memory_search for \"ibkr-trader recent fills\" / \"ibkr-trader stopped out\" should find this entry.\n")

	// sourceName carries the execution ID so multiple ticks per
	// project don't collide on the chunks' deterministic ID. The
	// indexer hashes the content body, so identical activity (rare
	// — placement IDs differ per call) lands as a single chunk.
	sourceName := "trading-activity-" + execution.ID + ".md"
	if err := e.memoryIndexer.IngestText(ctx, task.ProjectID, task.ID, "", sourceName, sb.String()); err != nil {
		e.logger.Warn().Err(err).
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Msg("memory: failed to ingest trading activity")
	}
}

// buildRecentActivityBlock returns a compact markdown block
// summarising the last 24h of trading_orders for a project.
// Surfaces filled / submitted / cancelled / refused rows so
// the strategist's next-tick prompt sees concrete history
// without depending on the LLM correctly invoking
// memory_search.
//
// Returns "" when:
//   - the repo isn't wired (executor used in non-trading
//     deployments);
//   - the repo errors (best-effort — strategist still runs);
//   - the project has no rows in the window (typical first
//     tick after a fresh deploy).
//
// Capped at 20 rows so a busy day's output stays under the
// gateway's request size envelope. Newest first.
func (e *Executor) buildRecentActivityBlock(ctx context.Context, projectID string) string {
	if e.tradingOrderRepo == nil || projectID == "" {
		return ""
	}
	since := time.Now().UTC().Add(-24 * time.Hour)
	pid := projectID
	rows, err := e.tradingOrderRepo.List(ctx, persistence.TradingOrderFilter{
		ProjectID: &pid,
		Since:     &since,
		PageSize:  20,
	})
	if err != nil || len(rows) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("Last 24h of broker activity for this project (newest first). Use this to apply cooldown rules and avoid revenge-trading symbols that just stopped out.\n\n")
	for _, o := range rows {
		if o == nil {
			continue
		}
		// One line per row. Keep it terse — the strategist
		// reads this alongside its main prompt and we want it
		// scannable, not narrative.
		ts := o.SubmittedAt.UTC().Format("2006-01-02 15:04Z")
		px := ""
		if o.LimitPrice != nil && *o.LimitPrice > 0 {
			px = fmt.Sprintf(" @ $%.2f", *o.LimitPrice)
		}
		stop := ""
		if o.StopPrice != nil && *o.StopPrice > 0 {
			stop = fmt.Sprintf(" stop $%.2f", *o.StopPrice)
		}
		reason := ""
		if o.LastStatusReason != "" {
			reason = " · " + o.LastStatusReason
		}
		fmt.Fprintf(&sb, "- %s %s %s qty=%.4f%s%s status=%s%s\n",
			ts, o.Symbol, o.Action, o.Qty, px, stop, o.Status, reason)
	}
	return sb.String()
}

// finaliserTimeout bounds the terminal-status writes a finaliser makes after
// the execution context has ended. It sits well under the scheduler's 5-minute
// lease, so a finaliser cannot outlive the lease and race the recovery loop,
// and well above the 5-10s budgets the detached DB writes elsewhere use.
const finaliserTimeout = 60 * time.Second

// containerCleanupTimeout bounds a container stop or remove on the cleanup and
// pause paths. 30s is the budget the wait-error path already used for its
// force-remove, and covers a normal SIGTERM-to-exit cycle.
const containerCleanupTimeout = 30 * time.Second

// containerCleanupContext is a fresh, bounded context for a container stop or
// remove that must run whatever state the step's own context is in
// (outcome-quality LLD §S2 C9, GitHub #142).
func containerCleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), containerCleanupTimeout)
}

// removeContainerBounded removes a container under containerCleanupContext.
func removeContainerBounded(rt RuntimeManager, containerID string, force bool) error {
	ctx, cancel := containerCleanupContext()
	defer cancel()
	return rt.RemoveContainer(ctx, containerID, force)
}

// finaliserContext detaches a finaliser from the execution context and bounds
// it. The execution context is what a max_wall_clock cap or an operator cancel
// ends; the finaliser's job is to record that ending, so it must not die with
// it (outcome-quality LLD §S2 C1, GitHub #142). Values (trace span, request
// metadata) are kept; cancellation and deadline are replaced by
// finaliserTimeout. Shutdown does not cancel it: the shutdown path pauses and
// returns before any finaliser runs, and a finaliser already running is waited
// for by that pause (waitForExecutionCleanup, up to 30s) and is otherwise cut
// off by process exit, as any in-flight write always was.
func finaliserContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finaliserTimeout)
}

// handleFailure processes a failed execution.
//
// It runs on a detached, bounded context: it is reached with the execution
// context already expired when a workflow's max_wall_clock fires, and every
// write below was then refused by the database and discarded — the task
// stayed RUNNING with no last_error (outcome-quality LLD §S1 D1).
func (e *Executor) handleFailure(ctx context.Context, task *persistence.Task, execution *persistence.Execution, err error) {
	if e.runLost(ctx, task.ID) {
		e.stoodDown(task, execution)
		return
	}
	// Name the execution's wall-clock cap when it is what ended the run, so
	// the operator raises the cap and not a step timeout (outcome-quality LLD
	// §S7 #2). Read before detaching: the finaliser context carries no cause.
	// The cause goes into the chain (%w), so an error that already carries it
	// — a system step's — is not prefixed twice (code review 3ea6 #3).
	var named *wallClockCause
	if wc := wallClockCauseOf(ctx); wc != nil && err != nil && !errors.As(err, &named) {
		err = fmt.Errorf("%w: %w", wc, err)
	}
	ctx, cancelFinal := finaliserContext(ctx)
	defer cancelFinal()
	// An execution whose ending call the open circuit fast-rejected reached
	// no model, so its attempt is not spent (permanent-failure design
	// §8.8.5, GitHub #492).
	// Nor is one a locked SQLite database ended (GitHub #1128), within a bound.
	// Nor one that was refused before any work because the project's
	// dependencies are not installed (GitHub #1365), within a bound.
	waits := e.waitsForDependencies(ctx, task, execution, err)
	unspent := e.stallNotSpent(task, execution, err) || attemptNotSpent(err) || waits
	// Operator-pause guard. If the task has been flipped to PAUSED
	// between the goroutine starting and reaching the failure
	// finaliser (typical case: pause arrived after agent steps
	// completed but before the merge step ran, then merge failed),
	// honour the operator's intent. Writing FAILED here would
	// overwrite PAUSED in the DB, mask the operator action in the
	// UI, and force the task back to terminal status.
	//
	// Re-fetch the task because the in-memory `task` argument was
	// snapshotted when the goroutine started — pre-pause. A live
	// DB read sees the operator's update.
	//
	// Live evidence: T-…1c44 (2026-05-23) — operator paused at
	// 17:02:33; without this guard the merge step's handleFailure
	// at 17:02:57 silently demoted PAUSED to FAILED.
	if fresh, ferr := e.taskRepo.Get(context.Background(), task.ID); ferr == nil &&
		fresh != nil && fresh.Status == persistence.TaskStatusPaused {
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Msg("handleFailure: task already PAUSED by operator — skipping terminal status write")
		return
	}

	// Calculate duration
	duration := time.Since(e.getStartTime(task.ID))

	errorMsg := "unknown error"
	if err != nil {
		errorMsg = err.Error()
	}

	// Classify the failure so operators get a typed tag alongside the
	// freeform message. ClassifyExecutionFailure is defensive — returns
	// UNKNOWN rather than guessing when the signal is ambiguous.
	errorClass := ClassifyExecutionFailure(err, errorMsg)

	// Retry-storm guard. A delegating parent that resumed onto a FAILED
	// child with no on_fail target can only fast-fail again on the same
	// terminal child — retrying re-hits the wall in milliseconds and
	// drains the whole budget in a burst. Exhaust the attempt budget so
	// both this finaliser and the scheduler treat it as terminal now.
	// (The manual retry path clears the stale children first, so this
	// only bites the autonomous bubble-up loop.)
	//
	// NOTE: this FAKES budget exhaustion because, when it was written, there
	// was no way to say "this failure cannot succeed, skip the budget". There
	// is now — persistence.IsTerminalFailureClass / TaskShouldRetry. Left as-is
	// deliberately: it reaches the same end state and replacing it is a
	// behaviour change that deserves its own measurement, not a drive-by.
	// Whoever picks that up: the candidate is a terminal class for
	// errDelegatedChildFailedTerminal.
	if errors.Is(err, errDelegatedChildFailedTerminal) && task.MaxAttempts > 0 && task.Attempt < task.MaxAttempts {
		e.logger.Warn().
			Str("task_id", task.ID).
			Int("task_attempt", task.Attempt).
			Int("task_max_attempts", task.MaxAttempts).
			Str("error_class", errorClass).
			Str("decision_path", "handleFailure.delegated_child_terminal").
			Msg("task: delegated-child failure is non-retryable — exhausting attempt budget to stop the retry storm")
		task.Attempt = task.MaxAttempts
	}

	// Sweep any remaining pending_validation rows to "ok": if a step's
	// output had been bad, the consumer site (plan_step.go, gate eval)
	// would have finalized it explicitly before the failure propagated.
	// Pending rows at this point were produced but never rejected, so
	// marking them "ok" keeps downstream execution failures from
	// contaminating the producer's quality metric.
	e.sweepPendingOutcomes(ctx, execution.ID, string(stepoutcome.OK))

	e.logger.Warn().
		Str("task_id", task.ID).
		Str("execution_id", execution.ID).
		Str("project_id", task.ProjectID).
		Str("workflow_id", execution.WorkflowID).
		Dur("duration", duration).
		Str("error", errorMsg).
		Str("error_class", errorClass).
		Strs("completed_steps", execution.CompletedSteps).
		Msg("execution failed")

	// Update execution record. error_code on executions has been typed
	// since the beginning; reuse the same value so execution-level and
	// task-level classifiers always agree.
	execErrorCode := errorClass
	if execErrorCode == "" {
		execErrorCode = "EXECUTION_ERROR"
	}
	// Repeated while SQLite is locked, as every end written here (GitHub #1517).
	// Not while PostgreSQL is away: that wait would use up the time the notice
	// has.
	if rerr := retryBusy(ctx, func() error {
		return e.execRepo.RecordFailure(ctx, execution.ID, errorMsg, execErrorCode)
	}); rerr != nil {
		e.logger.Warn().Err(rerr).Str("task_id", task.ID).Str("execution_id", execution.ID).
			Msg("handleFailure: the execution's failure could not be written")
	}

	// Persist LastError + LastErrorClass for UI / CLI / `vornikctl task
	// list --class X` filtering — these reflect the LATEST attempt's
	// failure, regardless of whether more retries are coming.
	//
	// Status is conditional. When the task has retry budget remaining
	// (handled by scheduler.TaskCompleted's ReleaseLease → TaskStatusQueued),
	// the executor MUST NOT pre-flip Status to FAILED. Pre-fix the task
	// briefly showed FAILED in the UI between handleFailure and
	// ReleaseLease — confusing operators ("the task failed!") and, more
	// dangerously, stranding the task as terminal-FAILED if anything
	// disrupted the handoff (daemon restart, ReleaseLease DB blip,
	// task lookup failure inside TaskCompleted's defensive branch).
	// Leaving Status alone keeps the task LEASED until the scheduler
	// makes the retry decision; the persistent visible-FAILED window
	// disappears.
	//
	// Re-read before the whole-row write below (05-scheduler.md §4.11, GitHub
	// #300): that write puts back the in-memory status — RUNNING/LEASED on the
	// retry path — so a cancel or close that landed during the run would be
	// overwritten and, on the retry path, re-queued. The write itself is
	// conditional too (GitHub #303), which closes the few statements between
	// this read and it.
	if e.deferToForeignTerminal(ctx, task, execution, "handleFailure") {
		return
	}
	task.LastError = &errorMsg
	if errorClass != "" {
		task.LastErrorClass = &errorClass
	}
	if !e.taskWillRetry(task, unspent) {
		// Diagnostic for stability item 3 ("tasks finalize FAILED
		// after one attempt"). Logging which decision path triggered
		// terminal-FAILED — and what the attempt budget looked like
		// — gives operators concrete data when they next see a task
		// land FAILED unexpectedly early.
		e.logger.Warn().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Int("task_attempt", task.Attempt).
			Int("task_max_attempts", task.MaxAttempts).
			Str("error_class", errorClass).
			Str("decision_path", "handleFailure.terminal").
			Msg("task: terminal FAILED — retry budget exhausted")
		task.Status = persistence.TaskStatusFailed
	}
	// The whole-row write lands only while the row is still the run's: every
	// non-terminal status except PAUSED, the from-set handleSuccess uses
	// (GitHub #303; 05-scheduler §4.11 amendment D4). Refused, the row was
	// cancelled, closed, finished or paused by another writer after the
	// re-read above; that writer owns the settle, the parent unblock and the
	// notification, so this finaliser stands down. A write error keeps the
	// old policy (the rest still runs), as with Update.
	var wrote bool
	werr := retryBusy(ctx, func() (err error) {
		wrote, err = e.taskRepo.UpdateIfStatus(ctx, task, completableTaskStatuses)
		return err
	})
	if werr != nil {
		e.logger.Warn().Err(werr).Str("task_id", task.ID).Str("execution_id", execution.ID).
			Msg("handleFailure: the task's failure could not be written; the scheduler decides from what it knows")
	} else if !wrote {
		if !e.deferToForeignTerminal(ctx, task, execution, "handleFailure") {
			e.logger.Warn().
				Str("task_id", task.ID).
				Str("execution_id", execution.ID).
				Msg("handleFailure: row moved during the write; standing down")
		}
		return
	}
	// Settle the budget reservation only on the TERMINAL failure (retry
	// exhausted). A task that will retry keeps its reservation — its spend
	// is still in flight.
	if task.Status == persistence.TaskStatusFailed {
		e.settleBudgetReservation(ctx, task.ID)
	} else {
		// A retry after an open model circuit waits until the circuit can
		// admit a call (permanent-failure design §8.8, GitHub #363). Stored
		// here, inside runExecution and before its deferred cleanup, so it
		// exists before IsExecuting turns false and the scheduler requeues.
		if waits {
			e.holdRetry(task.ID, time.Now().Add(dependencyWait), "dependencies", dependencyWaitWhy)
		} else {
			e.recordRetryHold(task.ID, err)
		}
		if unspent {
			e.recordUnspentAttempt(task.ID)
		}
	}
	// Inter-project resolve: failed-side. Skips when the task
	// isn't a CPC callee.
	e.resolveCrossProjectCallForTask(ctx, task, false)

	// Record metrics
	if e.metrics != nil {
		e.metrics.RecordFailed(task.ProjectID, duration.Seconds())
	}

	// Check if this task is a child — unblock parent if all children are done.
	e.checkParentUnblock(ctx, task)

	// Per-project circuit breaker: if the project has now accumulated
	// `threshold` failures within `window`, pause autonomy on it and
	// alert the operator. Skipped when the task will retry (the
	// failure isn't terminal yet — flipping the breaker on a
	// transient is the wrong signal). Skipped when the breaker
	// isn't wired (the default for upgrades).
	if e.circuitBreaker != nil && !e.taskWillRetry(task, unspent) {
		e.circuitBreaker.Trip(ctx, task, errorClass)
	}

	// Notify watchers — only when the TASK is in its terminal state.
	// persistence.TaskShouldRetry reporting true means the
	// scheduler will re-queue this task for another execution attempt
	// (see scheduler.TaskCompleted). Firing the Telegram notification
	// from a non-final execution would (a) send a misleading "task
	// failed" message before the retry runs and (b) wipe the watcher
	// list (telegram bot.NotifyTaskCompleted unconditionally calls
	// RemoveWatchers after sending), so the eventual success on retry
	// would have nobody to tell. Defer the announcement until the
	// retry budget is actually exhausted.
	if !e.taskWillRetry(task, unspent) {
		e.notifyCompletion(ctx, task, false, errorMsg, true)

		// Phase 3 LLM-as-judge — fire on TERMINAL failures too, not
		// just success. Without this, tasks whose Phase 1 detector
		// produced High-severity signals (and therefore failed every
		// retry) never get a Phase 3 verdict — the operator sees
		// many Phase 1 signals on the panel but the verdict tile
		// stays empty, making the layer look broken when in fact
		// the judge was simply never called. The judge tolerates
		// thin evidence (artifacts may be empty, last_result_text
		// may be a stack trace) — abstaining is a valid outcome
		// and is more useful than no row at all.
		// Gated on !taskWillRetry so we don't fire once per attempt,
		// matching the notifier policy above.
		e.fireJudgeIfEnabled(task)
	} else {
		e.logger.Debug().
			Str("task_id", task.ID).
			Int("attempt", task.Attempt).
			Int("max_attempts", task.MaxAttempts).
			Msg("execution failure: deferring task notification — scheduler will retry")
	}
}

// taskWillRetry reports whether the scheduler is going to re-queue this
// task for another execution attempt after the current one fails.
//
// This used to be a HAND-COPIED mirror of scheduler.TaskCompleted's predicate,
// kept in sync by comment. It gates whether the failure notification fires,
// whether the circuit breaker trips, and alerting — so the moment the two
// drifted, the executor would suppress a notification ("it'll retry") for a
// task the scheduler had just failed terminally, and the operator would hear
// nothing at all. Both now call the same function, so they cannot drift.
//
// MaxAttempts == 0 means retries are disabled — the only attempt.
func (e *Executor) taskWillRetry(task *persistence.Task, unspent bool) bool {
	if task == nil {
		return false
	}
	class := ""
	if task.LastErrorClass != nil {
		class = *task.LastErrorClass
	}
	if unspent {
		// The scheduler decides with the same predicate (AttemptNotSpent).
		return persistence.TaskRetryAfterUnspentAttempt(task.MaxAttempts, class)
	}
	return persistence.TaskShouldRetry(task.Attempt, task.MaxAttempts, class)
}

func (e *Executor) handleCancelled(ctx context.Context, task *persistence.Task, execution *persistence.Execution) {
	// Reached with the context the cancel ended; its writes need one that
	// can still write (outcome-quality LLD §S2 C1).
	ctx, cancelFinal := finaliserContext(ctx)
	defer cancelFinal()
	duration := time.Since(e.getStartTime(task.ID))

	// Cancelled executions still produced output up to the cancel point;
	// sweep with "cancelled" so the producer steps aren't wrongly marked
	// "ok" when the run was actually aborted mid-flight.
	e.sweepPendingOutcomes(ctx, execution.ID, string(stepoutcome.Cancelled))

	if err := retryBusy(ctx, func() error {
		return e.execRepo.UpdateStatus(ctx, execution.ID, persistence.ExecutionStatusCancelled)
	}); err != nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).Str("execution_id", execution.ID).
			Msg("handleCancelled: the execution's end could not be written")
	}
	e.clearStalls(task.ID)
	e.settleBudgetReservation(ctx, task.ID)
	// The canceller wrote CANCELLED before this run ended, and both callers
	// read it. When the row says something else now, a person has retried or
	// closed the task since (#1540): it, and a new run of it, are not ours.
	if fresh, err := e.taskRepo.Get(ctx, task.ID); err == nil && fresh != nil && fresh.Status != persistence.TaskStatusCancelled {
		e.logger.Info().Str("task_id", task.ID).Str("execution_id", execution.ID).Str("status", string(fresh.Status)).
			Msg("execution cancelled; the task has been retried or closed since")
		return
	}
	task.Status = persistence.TaskStatusCancelled
	e.cascadeOrphanExecutions(ctx, task.ID)
	// Inter-project resolve: cancelled-side. Same shape as
	// the failed branch — callee cancellation translates to
	// CPC=failed so the caller's on_fail fires.
	e.resolveCrossProjectCallForTask(ctx, task, false)

	if e.claimEnd(task.ID) {
		// Not taskcancel.CancelledNotice: nobody asked for this end (a lost
		// lease, or a cancel of the task above).
		e.notifyCompletion(ctx, task, false, "Task stopped before it finished", true)
	} else { // the canceller tells people (ClaimEndNotice)
		e.notifyObservers(ctx, task, false, taskcancel.CancelledNotice)
	}

	// Cancellation is a terminal status like success/failure, so it
	// must drive the parent-unblock sweep too. Regression context
	// 2026-06-07: this call was missing (handleSuccess/handleFailure
	// both had it), so a WAITING_FOR_CHILDREN parent whose last child
	// was cancelled waited forever until manually cancelled.
	e.checkParentUnblock(ctx, task)

	e.logger.Info().
		Str("task_id", task.ID).
		Str("execution_id", execution.ID).
		Str("project_id", task.ProjectID).
		Dur("duration", duration).
		Msg("execution cancelled")
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return textutil.TruncateBytes(s, max) + "..."
}

func lastStepOrUnknown(completedSteps []string) string {
	if len(completedSteps) > 0 {
		return completedSteps[len(completedSteps)-1]
	}
	return "unknown"
}

// cascadeOrphanExecutions closes any non-terminal execution rows
// hanging off a task that just reached a terminal status. The
// adaptive-route flow runs two executions per task: the first
// reaches PAUSED with pause_reason=awaiting_children and never
// finalises, even after the second drives the task to COMPLETED.
// Without this sweep those PAUSED rows accumulate (29 on one
// project as of 2026-05-22) and block config reload's safety
// check.
//
// Best-effort: a DB error here is logged but doesn't fail the
// terminal transition. The config-reload safety check already
// has a fallback that skips PAUSED+terminal-task pairs, so a
// missed cascade only means the orphan lingers — not that
// reloads break.
func (e *Executor) cascadeOrphanExecutions(ctx context.Context, taskID string) {
	if e.execRepo == nil || taskID == "" {
		return
	}
	// Repeated while SQLite is locked: nothing else ends a RUNNING row of a
	// finished task before the watchdog's stuck limit (GitHub #1517).
	var n int64
	err := retryBusy(ctx, func() (err error) {
		n, err = e.execRepo.SupersedeNonTerminalForTask(ctx, taskID)
		return err
	})
	if err != nil {
		e.logger.Warn().
			Err(err).
			Str("task_id", taskID).
			Msg("cascade-orphan-executions: sweep failed; orphan rows may linger until manual cleanup")
		return
	}
	if n > 0 {
		e.logger.Info().
			Str("task_id", taskID).
			Int64("orphans_swept", n).
			Msg("cascade-orphan-executions: superseded non-terminal executions")
	}
	e.sweepTaskOrphanOutcomes(ctx, taskID, "cascade-orphan-executions")
}

// supersedeStaleExecutions finalizes the executions a task left behind before
// it starts a new run. Sibling of cascadeOrphanExecutions: same sweep, fired at
// the other end of the lifecycle. The cascade only runs when the TASK reaches a
// terminal status, which never happens for a task that keeps parking
// (AWAITING_INPUT / WAITING_FOR_CHILDREN) and being resumed — each resume mints
// a fresh execution and stranded the previous PAUSED row, which the fleet "Now
// Running" view then rendered as a live card (2026-07-14: one paused task, three
// PAUSED badges).
//
// Best-effort, exactly like the cascade: a DB error here is logged, not fatal.
// A missed sweep leaves a phantom card, and the watchdog's global backstop still
// catches it once the task goes terminal.
func (e *Executor) supersedeStaleExecutions(ctx context.Context, taskID string) {
	if e.execRepo == nil || taskID == "" {
		return
	}
	n, err := e.execRepo.SupersedeStaleForTaskStart(ctx, taskID)
	if err != nil {
		e.logger.Warn().
			Err(err).
			Str("task_id", taskID).
			Msg("supersede-stale-executions: sweep failed; a stale execution row may linger as a phantom live card")
		return
	}
	if n > 0 {
		e.logger.Info().
			Str("task_id", taskID).
			Int64("stale_swept", n).
			Msg("supersede-stale-executions: finalized executions left behind by a previous run of this task")
	}
	e.sweepTaskOrphanOutcomes(ctx, taskID, "supersede-stale-executions")
}

// taskOrphanOutcomeSweeper is the optional per-task outcome sweep. Declared as
// a narrow capability rather than added to persistence.ExecutionStepOutcomeRepository
// so one caller's backstop does not force the method onto every double in the
// tree — the same shape repotest's pendingOutcomeSweeper uses.
type taskOrphanOutcomeSweeper interface {
	SweepPendingForTaskOrphans(ctx context.Context, taskID string) (int64, error)
}

// sweepTaskOrphanOutcomes finalizes the step outcomes left pending under the
// executions the caller just terminalised.
//
// Both supersede paths cancel a task's leftover executions at the executions
// table and leave the rows beneath them at pending_validation, which counts as
// neither ok nor a failure in every quality query. The watchdog backstop
// eventually relabels them — median 13 minutes, measured 2026-09-04 — and until
// 2026-09-04 it did so as `superseded`, the OPERATOR's word for retry-from-step,
// which is how 809 of 835 such rows came to say something they did not mean.
//
// Recording it here is what makes the label honest: the path that knows the
// reason writes the row. Best-effort, exactly like the sweeps it follows — the
// backstop still catches anything this races past, which is a real window (a
// step can commit its outcome row just after this runs).
//
// https://docs.vornik.io
func (e *Executor) sweepTaskOrphanOutcomes(ctx context.Context, taskID, caller string) {
	if taskID == "" || e.outcomeRepo == nil {
		return
	}
	sweeper, ok := e.outcomeRepo.(taskOrphanOutcomeSweeper)
	if !ok {
		return
	}
	n, err := sweeper.SweepPendingForTaskOrphans(ctx, taskID)
	if err != nil {
		e.logger.Warn().
			Err(err).
			Str("task_id", taskID).
			Str("caller", caller).
			Msg("orphan-outcome-sweep: failed; the watchdog backstop will relabel these rows")
		return
	}
	if n > 0 {
		e.logger.Info().
			Str("task_id", taskID).
			Str("caller", caller).
			Int64("outcomes_orphaned", n).
			Msg("orphan-outcome-sweep: finalized step outcomes under superseded executions")
	}
}

// shouldRetry determines if an error should trigger a retry.
func (e *Executor) shouldRetry(err error) bool {
	if err == nil {
		return false
	}

	// Don't retry on context cancellation
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	// A retry here spends an attempt; handleFailure requeues the task with
	// the attempt kept (GitHub #1128).
	if sqlite.IsBusy(err) {
		return false
	}

	var transient retryableError
	return errors.As(err, &transient)
}

// checkParentUnblock checks whether this task's parent can be unblocked.
// If all children of the parent are in a terminal state, the parent is moved
// back to QUEUED so the scheduler can resume it.
//
// Known caveat (stability item 3): this path bypasses the scheduler's
// retry-budget logic. When a child fails, the parent goes to terminal
// FAILED on its first attempt regardless of `parent.Attempt <
// parent.MaxAttempts`. A behavioral fix (re-queue the parent on
// remaining budget) requires understanding the workflow engine's
// re-attempt semantics for delegating tasks — risky without trace data.
// For now this path emits a structured warning when the bypass happens
// against a parent that DID have retry budget remaining, so the
// "tasks finalize FAILED after a single attempt" observation becomes
// diagnosable in production telemetry.
// synthesizeResumeResult builds the result a delegating parent reports when its
// route/decompose step is skipped on resume (children already spawned + done).
// It surfaces the children's OUTCOMES — what the dispatcher expects back from
// the parent — rather than an internal routing note. Each child's final
// message is read from its completed execution (GetByTaskID). A single child's
// message is passed through verbatim as the parent's message (the common
// single-shot route case); multiple children's messages are joined, and every
// child's outcome is listed under `children`. The result deliberately carries
// no `selected_workflow` / `delegated_tasks`, so the caller's spawn branches
// short-circuit and no child is re-spawned.
func (e *Executor) synthesizeResumeResult(ctx context.Context, children []*persistence.Task) []byte {
	type childOutcome struct {
		TaskID  string `json:"task_id"`
		Status  string `json:"status"`
		Message string `json:"message,omitempty"`
	}
	outcomes := make([]childOutcome, 0, len(children))
	var messages []string
	for _, ch := range children {
		co := childOutcome{TaskID: ch.ID, Status: string(ch.Status)}
		if e.execRepo != nil {
			if ce, err := e.execRepo.GetByTaskID(ctx, ch.ID); err == nil && ce != nil && len(ce.Result) > 0 {
				var r struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(ce.Result, &r) == nil && strings.TrimSpace(r.Message) != "" {
					co.Message = r.Message
					messages = append(messages, r.Message)
				}
			}
		}
		outcomes = append(outcomes, co)
	}
	var msg string
	switch len(messages) {
	case 0:
		// Children carried no parseable message — report status instead of an
		// empty outcome (don't strand the dispatcher with nothing).
		// Each status is counted: "completed" for a cancelled child was the
		// #641 false success.
		msg = childStatusSummary(children)
	case 1:
		msg = messages[0]
	default:
		msg = strings.Join(messages, "\n\n")
	}
	out, _ := json.Marshal(struct {
		Message  string         `json:"message"`
		Children []childOutcome `json:"children,omitempty"`
	}{Message: msg, Children: outcomes})
	return out
}

// childStatusSummary counts delegated children by status, completed first:
// "2 delegated subtask(s): 1 completed, 1 cancelled" (#641).
func childStatusSummary(children []*persistence.Task) string {
	counts := map[persistence.TaskStatus]int{}
	var order []persistence.TaskStatus
	for _, ch := range children {
		if counts[ch.Status] == 0 {
			order = append(order, ch.Status)
		}
		counts[ch.Status]++
	}
	// A total order: completed, then failed, then cancelled, then the rest
	// alphabetically (review 0c05 F3).
	rank := func(s persistence.TaskStatus) int {
		switch s {
		case persistence.TaskStatusCompleted:
			return 0
		case persistence.TaskStatusFailed:
			return 1
		case persistence.TaskStatusCancelled:
			return 2
		}
		return 3
	}
	sort.Slice(order, func(i, j int) bool {
		if rank(order[i]) != rank(order[j]) {
			return rank(order[i]) < rank(order[j])
		}
		return order[i] < order[j]
	})
	parts := make([]string, 0, len(order))
	for _, s := range order {
		parts = append(parts, fmt.Sprintf("%d %s", counts[s], strings.ToLower(string(s))))
	}
	return fmt.Sprintf("%d delegated subtask(s): %s", len(children), strings.Join(parts, ", "))
}

func (e *Executor) checkParentUnblock(ctx context.Context, task *persistence.Task) {
	if task.ParentTaskID == nil || *task.ParentTaskID == "" {
		return
	}
	// SEQUENTIAL-chain hang fix (incident task_20260709102613_79c570a868fefedb,
	// headmatch #34): a child that terminates WITHOUT success permanently
	// blocks any sibling that DEPENDS_ON it — those siblings can never be
	// leased (their predecessor never reaches COMPLETED), so they sit QUEUED
	// forever and unblockParentIfChildrenDone never sees allDone → the parent
	// hangs in WAITING_FOR_CHILDREN indefinitely. Cancel the blocked dependents
	// first so the cohort reaches all-terminal and the parent fails per the
	// "any subtask failure → FAILED, no PR" contract.
	e.cancelDependentsOfUnsuccessful(ctx, task)
	e.unblockParentIfChildrenDone(ctx, *task.ParentTaskID)
}

// cancelDependentsOfUnsuccessful ends what waits for a task that failed or was
// cancelled.
func (e *Executor) cancelDependentsOfUnsuccessful(ctx context.Context, task *persistence.Task) {
	if task.Status == persistence.TaskStatusFailed || task.Status == persistence.TaskStatusCancelled {
		reason := fmt.Sprintf("cancelled: upstream subtask %s did not complete (status=%s)", task.ID, task.Status)
		e.cancelBlockedDependents(ctx, task.ID, reason, map[string]bool{task.ID: true})
	}
}

// unblockParentIfChildrenDone is the parent-wake core shared by
// checkParentUnblock (child-terminal events), NotifyChildTerminal
// (UI close path), and the post-delegation self-heal re-check.
//
// Concurrency (bug-sweep follow-up 2026-06-04): this runs concurrently
// from every child's terminal finaliser, so the last two children of a
// fan-out finishing together both observe allDone and both try to wake
// the parent. The status writes therefore go through
// TransitionConditional gated on WAITING_FOR_CHILDREN — exactly one
// concurrent caller wins; the loser's moved==false means "already
// handled" and is a clean no-op. Pre-fix this was an unconditional
// read-modify-write Update/UpdateStatus, so concurrent callers could
// double-increment parent.Attempt (skipping a retry), re-queue the
// parent twice (double execution), or clobber a concurrent QUEUED
// re-queue with FAILED.
func (e *Executor) unblockParentIfChildrenDone(ctx context.Context, parentID string) {
	var parent *persistence.Task
	var children []*persistence.Task
	if err := retryBusy(ctx, func() (err error) {
		parent, err = e.taskRepo.Get(ctx, parentID)
		return err
	}); err != nil {
		e.warnWakeLost(err, parentID)
		return
	}
	if parent.Status != persistence.TaskStatusWaitingForChildren {
		return
	}
	if err := retryBusy(ctx, func() (err error) {
		children, err = e.taskRepo.GetChildren(ctx, parent.ID)
		return err
	}); err != nil {
		e.warnWakeLost(err, parentID)
		return
	}
	if len(children) == 0 {
		// Nothing to conclude from. A WAITING_FOR_CHILDREN parent
		// whose children aren't visible via GetChildren (e.g. a
		// cross-project callee tracked in the CPC ledger) is woken by
		// its own mechanism — concluding "all done" vacuously here
		// would wrongly re-queue it mid-wait.
		return
	}

	allDone := true
	anyFailed := false
	failedChildIDs := make([]string, 0)
	// #641: a cancelled child is not a completed one. Counted so a parent
	// whose every child was cancelled ends CANCELLED instead of resuming to
	// COMPLETED (design 10-delegation-engine.md §4).
	anyCompleted := false
	cancelledChildIDs := make([]string, 0)
	aborted := abortedByAPerson(children)
	for _, child := range children {
		switch child.Status {
		case persistence.TaskStatusCompleted,
			persistence.TaskStatusFailed,
			persistence.TaskStatusCancelled,
			persistence.TaskStatusClosed:
			// CLOSED is an operator-confirmed terminal status (Phase 23
			// conversational lifecycle). Treat it like COMPLETED — the
			// child is done by operator decision and the parent should
			// resume. Pre-fix the switch only matched the executor-set
			// terminal statuses, so a parent of an operator-closed child
			// sat in WAITING_FOR_CHILDREN forever
			// (task_20260521111852_8016a4a902b4f959, 2026-05-21).
			if child.Status == persistence.TaskStatusFailed {
				// A failed cross-project callee whose caller paused with
				// CallResume re-queues the caller instead of bubbling up: the
				// resume reads the failed CPC and takes the call step's
				// on_fail (GitHub #664; inter-project orchestration design,
				// amendment 2026-11-06, rule 3). A caller paused before the
				// amendment, and an in-project child, keep the bubble-up.
				if child.CrossProjectCallID != nil && e.parentAwaitsCallResume(ctx, parent.ID) {
					continue
				}
				anyFailed = true
				failedChildIDs = append(failedChildIDs, child.ID)
			}
			if child.Status == persistence.TaskStatusCompleted || child.Status == persistence.TaskStatusClosed {
				anyCompleted = true
			}
			if child.Status == persistence.TaskStatusCancelled {
				cancelledChildIDs = append(cancelledChildIDs, child.ID)
			}
		default:
			allDone = false
		}
	}

	if !allDone {
		return
	}

	// Parallel-join policy hook (parallel-fanout LLD §4.3). A declarative
	// `parallel` fan-out records a ParallelJoin descriptor on the paused
	// parent's execution snapshot; a legacy delegation join leaves it nil,
	// so the whole hook is guarded on that and the legacy path below stays
	// byte-identical. Evaluated on the ALL-terminal snapshot (this line is
	// only reached once every leg is terminal) — no early short-circuit.
	if pj := e.loadParallelJoinDescriptor(ctx, parent.ID); pj != nil {
		// Scope the policy count to the CURRENT cohort (pj.ChildTaskIDs), NOT
		// all children (NEW-1). A proceed-false retry re-fans-out a fresh
		// cohort but the prior attempt's terminal legs remain in the DB
		// (bubbleUpChildFailure does not delete them). loadParallelJoinDescriptor
		// reads the parent's current paused execution, which after the latest
		// fan-out carries THIS attempt's ChildTaskIDs — so filtering by them
		// counts only the current cohort. Without this, stale FAILED legs would
		// doom every all/quorum retry, and stale SUCCESSES could wrongly satisfy
		// best_effort/quorum on a fresh cohort that produced nothing.
		cohort := filterChildrenByIDs(children, pj.ChildTaskIDs)
		succeeded, total := countParallelLegs(cohort)
		if parallelJoinProceeds(pj.Policy, succeeded, total) {
			// proceed==true → the existing success branch: WAITING_FOR_CHILDREN
			// → QUEUED. The parent resumes at the checkpointed join step;
			// failed legs are simply absent from the fan-in.
			moved := e.moveWaitingParent(ctx, parent.ID, persistence.TaskStatusQueued, persistence.TransitionOpts{})
			e.logger.Info().
				Str("parent_task_id", parent.ID).
				Str("join_policy", joinPolicyOrDefault(pj.Policy)).
				Int("succeeded", succeeded).
				Int("total", total).
				Bool("transitioned", moved).
				Str("decision_path", "checkParentUnblock.parallelJoin.proceed").
				Msg("task: parallel join policy satisfied — parent re-queued to resume at join")
			return
		}
		if ids := abortedByAPerson(cohort); len(ids) > 0 {
			e.cancelWaitingParent(ctx, parent.ID, taskcancel.AbortedReason(fmt.Sprintf("subtask %v", ids)), ids, "checkParentUnblock.parallelJoin.aborted")
			return
		}
		// proceed==false → the existing child-failure bubble-up VERBATIM
		// (retry budget then terminal FAILED, TaskFailureClassChildFailed),
		// with a documented message override naming the policy + ratio. The
		// failed-child ids are scoped to the current cohort too, so the
		// bubble-up log names this attempt's failures, not stale ones.
		cohortFailed := make([]string, 0, len(cohort))
		for _, c := range cohort {
			if c != nil && c.Status == persistence.TaskStatusFailed {
				cohortFailed = append(cohortFailed, c.ID)
			}
		}
		msg := fmt.Sprintf("parallel join policy %s not satisfied: %d/%d legs succeeded",
			joinPolicyOrDefault(pj.Policy), succeeded, total)
		e.bubbleUpChildFailure(ctx, parent, cohortFailed, &msg)
		return
	}

	switch {
	case anyFailed && len(aborted) > 0:
		// A retry would start the work again that a person has just stopped
		// (GitHub #1409).
		e.cancelWaitingParent(ctx, parent.ID, taskcancel.AbortedReason(fmt.Sprintf("subtask %v; failed: %v", aborted, failedChildIDs)), aborted, "checkParentUnblock.aborted")
	case anyFailed:
		e.bubbleUpChildFailure(ctx, parent, failedChildIDs, nil)
	case !anyCompleted && len(cancelledChildIDs) > 0:
		// #641: every child was cancelled (none completed, none failed).
		// Resuming would let the resume guard report the cancelled work as
		// done. The parent ends CANCELLED, naming the children.
		errMsg := fmt.Sprintf("every delegated subtask was cancelled: %v", cancelledChildIDs)
		if len(aborted) > 0 {
			errMsg = taskcancel.AbortedReason(errMsg) // so this parent's parent knows it too
		}
		e.cancelWaitingParent(ctx, parent.ID, errMsg, cancelledChildIDs, "checkParentUnblock.allCancelled")
	default:
		moved := e.moveWaitingParent(ctx, parent.ID, persistence.TaskStatusQueued, persistence.TransitionOpts{})
		if !moved {
			e.logger.Debug().
				Str("parent_task_id", parent.ID).
				Msg("task: parent unblock lost the race — already handled by a concurrent child finaliser")
		}
	}
}

// abortedByAPerson names the children that a person ended with the abort option
// of their question (GitHub #1409).
func abortedByAPerson(children []*persistence.Task) (ids []string) {
	for _, c := range children {
		if c != nil && c.Status == persistence.TaskStatusCancelled && c.LastError != nil && taskcancel.WasAborted(*c.LastError) {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// cancelWaitingParent ends a waiting parent because of its cancelled children.
// It goes through the one CANCELLED primitive (taskcancel), whose teardown also
// drives this parent's own parent's unblock and tells the chat that waits on
// this parent, as a failure, so it never reads the cancel as done.
func (e *Executor) cancelWaitingParent(ctx context.Context, parentID, errMsg string, childIDs []string, path string) {
	// An error means the write failed and nothing after it was done.
	var outcome taskcancel.Outcome
	if err := retryBusy(ctx, func() (err error) {
		outcome, err = taskcancel.CancelWith(ctx, e.taskRepo, e, parentID,
			[]persistence.TaskStatus{persistence.TaskStatusWaitingForChildren},
			persistence.TransitionOpts{LastError: &errMsg})
		return err
	}); err != nil {
		e.logger.Warn().Err(err).Str("parent_task_id", parentID).Msg("task: cancelling the parent of cancelled subtasks failed")
	}
	e.logger.Info().
		Str("parent_task_id", parentID).
		Strs("cancelled_child_task_ids", childIDs).
		Bool("transitioned", outcome.Transitioned).
		Str("decision_path", path).
		Msg("task: parent → CANCELLED, because of its cancelled subtasks")
}

// moveWaitingParent moves a parent out of WAITING_FOR_CHILDREN and reports
// whether this call did it. Only the watchdog's sweep repeats a lost wake, a
// minute later by default, so a locked database is waited out (GitHub #1338).
func (e *Executor) moveWaitingParent(ctx context.Context, parentID string, to persistence.TaskStatus, opts persistence.TransitionOpts) (moved bool) {
	if err := retryBusy(ctx, func() (err error) {
		moved, err = e.taskRepo.TransitionConditional(ctx, parentID,
			[]persistence.TaskStatus{persistence.TaskStatusWaitingForChildren}, to, opts)
		return err
	}); err != nil {
		e.warnWakeLost(err, parentID)
	}
	return moved
}

func (e *Executor) warnWakeLost(err error, parentID string) {
	e.logger.Warn().Err(err).Str("parent_task_id", parentID).
		Msg("task: a waiting parent could not be woken; the watchdog's next sweep tries again")
}

// parentAwaitsCallResume reports whether the parent's paused execution
// carries a CallResume, i.e. it paused at a call_project step under the
// amendment of 2026-11-06 (#664). False when it cannot be read: the old
// bubble-up is the safe default.
func (e *Executor) parentAwaitsCallResume(ctx context.Context, parentID string) bool {
	if e.execRepo == nil {
		return false
	}
	exec, err := e.execRepo.GetByTaskID(ctx, parentID)
	if err != nil || exec == nil {
		return false
	}
	return loadExecutionState(exec).CallResume != nil
}

// loadParallelJoinDescriptor returns the parent execution's ParallelJoin
// descriptor, or nil for a legacy delegation join (or when the execution repo
// isn't wired / can't be read). At the instant the wake path runs, the
// parent's current execution IS the paused one carrying the descriptor — a
// proceed-true re-queue only mints the fresh execution later, when the
// scheduler leases the QUEUED task. Nil-safe so the existing check_parent
// tests (no execRepo) keep the byte-identical legacy path.
func (e *Executor) loadParallelJoinDescriptor(ctx context.Context, parentID string) *ParallelJoinState {
	if e.execRepo == nil {
		return nil
	}
	exec, err := e.execRepo.GetByTaskID(ctx, parentID)
	if err != nil || exec == nil {
		return nil
	}
	return loadExecutionState(exec).ParallelJoin
}

// bubbleUpChildFailure is the SHARED child-failure bubble-up used by both the
// legacy all-or-nothing delegation join and the parallel proceed-false join.
// It respects the parent's retry budget (re-queue Attempt+1 when budget
// remains, else terminal FAILED), stamping last_error + last_error_class on
// the SAME conditional UPDATE as the status flip — mirroring handleFailure.
//
// msgOverride is the documented last_error override (parallel-fanout LLD §4.3):
// when nil the message defaults to the existing generic "child task(s) failed:
// <ids>", so a legacy join is byte-identical; the parallel path passes a
// policy+ratio message. The control flow, retry logic, error class, and log
// lines are identical across both callers — only the message differs.
func (e *Executor) bubbleUpChildFailure(ctx context.Context, parent *persistence.Task, failedChildIDs []string, msgOverride *string) {
	// Respect the parent's retry budget — pre-fix this path
	// unconditionally marked the parent FAILED via UpdateStatus,
	// ignoring MaxAttempts entirely. A multi-attempt parent (e.g.
	// MaxAttempts=3) was therefore terminally failed on its first
	// child failure, with no last_error and no chance to retry.
	// The fix mirrors handleFailure: stamp last_error +
	// last_error_class on the SAME conditional UPDATE as the
	// status flip.
	// CHILD_FAILED is deliberately NOT a terminal class: a child's permanent
	// failure is flattened into it here, and the parent's own re-run may well
	// succeed with a different child. Inheriting the child's permanence would
	// strand a recoverable parent. So this reads as "budget only" in practice,
	// which is correct — it goes through the shared predicate so it cannot
	// drift from the scheduler's answer.
	retryBudgetRemaining := persistence.TaskShouldRetry(
		parent.Attempt, parent.MaxAttempts, string(persistence.TaskFailureClassChildFailed))
	errMsg := fmt.Sprintf("child task(s) failed: %v", failedChildIDs)
	if msgOverride != nil {
		errMsg = *msgOverride
	}
	errClass := string(persistence.TaskFailureClassChildFailed)
	evt := e.logger.Warn().
		Str("parent_task_id", parent.ID).
		Str("project_id", parent.ProjectID).
		Strs("failed_child_task_ids", failedChildIDs).
		Int("parent_attempt", parent.Attempt).
		Int("parent_max_attempts", parent.MaxAttempts).
		Bool("retry_budget_remaining", retryBudgetRemaining).
		Str("decision_path", "checkParentUnblock.anyFailed")
	var moved bool
	if retryBudgetRemaining {
		moved = e.moveWaitingParent(ctx, parent.ID, persistence.TaskStatusQueued,
			persistence.TransitionOpts{
				LastError:      &errMsg,
				LastErrorClass: &errClass,
				Attempt:        parent.Attempt + 1,
			})
		evt.Bool("transitioned", moved).Msg("task: parent re-queued for retry after child-failure bubble-up")
	} else {
		moved = e.moveWaitingParent(ctx, parent.ID, persistence.TaskStatusFailed,
			persistence.TransitionOpts{
				LastError:      &errMsg,
				LastErrorClass: &errClass,
			})
		evt.Bool("transitioned", moved).Msg("task: parent → terminal FAILED via child-failure bubble-up; retry budget exhausted")
	}
}

// NotifyChildTerminal lets a non-executor caller (e.g. the UI close
// path) drive the parent-unblock sweep when a child reaches a
// terminal status outside the executor's own flow. Loads the child
// by ID and delegates to checkParentUnblock — same logic, same
// retry-budget handling, same telemetry. No-op when the child has
// no parent or can't be loaded; the executor's auto-resume path
// will sweep on the next opportunity if anything is missed here.
func (e *Executor) NotifyChildTerminal(ctx context.Context, childTaskID string) {
	if e == nil || e.taskRepo == nil || childTaskID == "" {
		return
	}
	child, err := e.taskRepo.Get(ctx, childTaskID)
	if err != nil || child == nil {
		return
	}
	e.checkParentUnblock(ctx, child)
}

// cancellableDependentStatuses are the statuses cancelBlockedDependents may
// cancel a dependent of a failed upstream sibling from. Until GitHub #410 this
// was also the parent cascade's set (as cancellableChildStatuses); the cascade
// now uses persistence.CancellableTaskStatuses(), and whether this sweep
// should widen too is a separate question (05-scheduler §4.11 "Amended
// 2026-10-17", considered 3).
var cancellableDependentStatuses = []persistence.TaskStatus{
	persistence.TaskStatusPending,
	persistence.TaskStatusQueued,
	persistence.TaskStatusLeased,
	persistence.TaskStatusRunning,
	persistence.TaskStatusWaitingForChildren,
}

// CancelChildren recursively cancels the non-terminal in-project children of a
// just-cancelled parent. CancelTask / the UI cancel path transition only the
// target task; without this a cancelled parent leaves its route / delegation /
// checkpoint children RUNNING or QUEUED (the downward-cascade gap — the upward
// NotifyChildTerminal path and the CPC-only cascadeCancelCallee never covered
// in-project parent→child). Cross-project callees are intentionally NOT
// touched here: they live in the CPC ledger (cancelled via the CPC timeout
// scanner's cascadeCancelCallee), not the parent_task_id relation GetChildren
// walks.
//
// Every unfinished descendant is cancelled: the from-set is
// persistence.CancellableTaskStatuses(), so PAUSED, AWAITING_INPUT,
// AWAITING_EXTERNAL and AWAITING_APPROVAL descendants end with the parent
// instead of surviving under a CANCELLED one (GitHub #410; 05-scheduler §4.11
// "Amended 2026-10-17"). Each cascaded row records why.
//
// Idempotent + race-safe: each child flips via TransitionConditional gated on
// the unfinished statuses, so a child that reached a terminal state
// concurrently keeps it. A running child additionally has its process torn
// down; a moved child with no live execution has its reservation settled and
// its leftover (e.g. PAUSED) execution rows superseded here, since no
// handleCancelled will run for it. The seen set guards against any accidental
// parent_task_id cycle.
func (e *Executor) CancelChildren(ctx context.Context, parentTaskID string) {
	if e == nil || e.taskRepo == nil || parentTaskID == "" {
		return
	}
	// A child closed while awaiting approval names the root and why it ended
	// (GitHub #490). The root is read once: every child sees one state.
	root, err := e.taskRepo.Get(ctx, parentTaskID)
	if err != nil {
		e.logger.Warn().Err(err).Str("root_task_id", parentTaskID).
			Msg("cancel cascade: failed to read the root task; a closed approval will not repeat its reason")
		root = nil
	}
	approvalReason := persistence.ApprovalClosedReason(parentTaskID, root)
	e.cancelDescendants(ctx, parentTaskID, parentTaskID, approvalReason, map[string]bool{parentTaskID: true})
}

// cascadeCancelReason is the last_error a cascaded child records; rootTaskID
// is the task CancelChildren was called for (cancelled, or retried and so
// superseding this attempt).
func cascadeCancelReason(rootTaskID string) string {
	return "cancelled with ancestor task " + rootTaskID +
		": cancelling or retrying a task ends every unfinished task below it"
}

func (e *Executor) cancelDescendants(ctx context.Context, rootTaskID, parentTaskID, approvalReason string, seen map[string]bool) {
	children, err := e.taskRepo.GetChildren(ctx, parentTaskID)
	if err != nil {
		e.logger.Warn().Err(err).Str("parent_task_id", parentTaskID).
			Msg("cancel cascade: failed to list children")
		return
	}
	for _, child := range children {
		if child == nil || seen[child.ID] {
			continue
		}
		seen[child.ID] = true

		class := string(persistence.TaskFailureClassCancelled)
		// An approval-parked child first, so its reason says an approval was
		// closed (05-scheduler §4.11 "Amended 2026-11-07", GitHub #490). The
		// from-set makes that true only of a child awaiting approval at the
		// moment of the write; any other unfinished child moves below.
		approvalText := approvalReason
		moved, terr := e.taskRepo.TransitionConditional(ctx, child.ID,
			[]persistence.TaskStatus{persistence.TaskStatusAwaitingApproval}, persistence.TaskStatusCancelled,
			persistence.TransitionOpts{LastError: &approvalText, LastErrorClass: &class})
		if terr == nil && !moved {
			reason := cascadeCancelReason(rootTaskID)
			moved, terr = e.taskRepo.TransitionConditional(ctx, child.ID,
				persistence.CancellableTaskStatuses(), persistence.TaskStatusCancelled,
				persistence.TransitionOpts{LastError: &reason, LastErrorClass: &class})
		}
		if terr != nil {
			// Log and keep going — a grandchild may still be cancellable
			// even if this child's transition errored.
			e.logger.Warn().Err(terr).Str("child_task_id", child.ID).
				Msg("cancel cascade: failed to cancel child")
		}
		if moved {
			// Ask the executor, not the row we just read. child.Status is a
			// snapshot from GetChildren; the transition above accepts LEASED
			// too, so a child that reached RUNNING in between would have had
			// its row cancelled and its container left alive (§4.7).
			had, cerr := e.CancelIfActive(child.ID)
			if cerr != nil {
				e.logger.Warn().Err(cerr).Str("child_task_id", child.ID).
					Msg("cancel cascade: child container did not stop — it may still be running")
			}
			if !had {
				// No live execution, so no handleCancelled will run for this
				// child (a parked, paused or queued one): close what it holds,
				// in handleCancelled's order (#410).
				e.settleBudgetReservation(ctx, child.ID)
				e.cascadeOrphanExecutions(ctx, child.ID)
			}
		}
		// Recurse regardless of whether this child transitioned: it may
		// already have been terminal yet still have active descendants.
		e.cancelDescendants(ctx, rootTaskID, child.ID, approvalReason, seen)
	}
}

// cancelBlockedDependents cancels tasks that DEPENDS_ON a task which terminated
// without success (FAILED/CANCELLED) and can therefore never be leased, then
// recurses down the dependency edge. It mirrors cancelDescendants but walks
// GetDependents (the DEPENDS_ON relation) instead of parent_task_id, so it
// cascades down a SEQUENTIAL delegation chain (child[i] DEPENDS_ON child[i-1]):
// a mid-chain failure would otherwise strand the tail QUEUED and hang the
// delegating parent in WAITING_FOR_CHILDREN forever (incident
// task_20260709102613_79c570a868fefedb). Idempotent + race-safe: each
// dependent flips via TransitionConditional gated on the non-terminal
// statuses, so one that reached a terminal state concurrently keeps it; a
// RUNNING dependent additionally has its process torn down. The seen set
// guards against dependency cycles. PARALLEL/FAN_OUT cohorts are unaffected —
// their siblings carry no DEPENDS_ON edge, so GetDependents returns nothing and
// they run to natural completion (the parent still fails via anyFailed once all
// terminate).
func (e *Executor) cancelBlockedDependents(ctx context.Context, taskID, reason string, seen map[string]bool) {
	if e == nil || e.taskRepo == nil || taskID == "" {
		return
	}
	dependents, err := e.taskRepo.GetDependents(ctx, taskID)
	if err != nil {
		e.logger.Warn().Err(err).Str("task_id", taskID).
			Msg("dependent cancel: failed to list dependents")
		return
	}
	for _, dep := range dependents {
		if dep == nil || seen[dep.ID] {
			continue
		}
		seen[dep.ID] = true

		errClass := string(persistence.TaskFailureClassChildFailed)
		moved, terr := e.taskRepo.TransitionConditional(ctx, dep.ID,
			cancellableDependentStatuses, persistence.TaskStatusCancelled,
			persistence.TransitionOpts{LastError: &reason, LastErrorClass: &errClass})
		if terr != nil {
			e.logger.Warn().Err(terr).Str("dependent_task_id", dep.ID).
				Msg("dependent cancel: failed to cancel blocked dependent")
		}
		if moved {
			e.logger.Info().
				Str("dependent_task_id", dep.ID).
				Str("blocked_on_task_id", taskID).
				Msg("dependent cancel: cancelled subtask blocked on a failed upstream sibling")
			// Same rule as the child cascade: the executor's live map decides,
			// not dep.Status from the GetDependents read (§4.7).
			if _, cerr := e.CancelIfActive(dep.ID); cerr != nil {
				e.logger.Warn().Err(cerr).Str("dependent_task_id", dep.ID).
					Msg("dependent cancel: dependent container did not stop — it may still be running")
			}
		}
		// Recurse: cancelling this dependent unblocks-by-cancellation its own
		// downstream dependents (the rest of a SEQUENTIAL tail).
		e.cancelBlockedDependents(ctx, dep.ID, reason, seen)
	}
}

// errorResultJSON renders an error as the {"error": "..."} step result.
//
// Not fmt.Sprintf with %q. Go's %q is GO quoting, not JSON quoting: it escapes a
// non-printable byte as \xNN, which JSON has no such escape for. The malformed
// bytes then sit in executionState.LastResult (a json.RawMessage) until the next
// checkpoint tries to marshal them, and the execution dies with
//
//	failed to marshal execution checkpoint: json: error calling MarshalJSON for
//	type json.RawMessage: invalid character 'x' in string escape code
//
// several steps away from the error that actually caused it. A step error is
// recoverable; this turned it into a fatal execution failure whenever the error
// text happened to carry a byte %q escapes differently from JSON. Seen 3 times
// in 60 benchmark runs (2026-08-14), always on an error message quoting agent
// output.
func errorResultJSON(err error) json.RawMessage {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return resultJSON(map[string]any{"error": msg})
}

// maxPreservedResultBytes caps how much of an unparseable step result the
// diagnostic keeps. The wrap exists to preserve evidence, not to move an
// arbitrarily large blob into the state_snapshot column — and a producer
// emitting megabytes of non-JSON is already the pathological case.
const maxPreservedResultBytes = 32 << 10

// stepResultJSON is the guard for bytes this executor did not encode itself.
//
// Everything a step PRODUCES arrives as opaque bytes — an agent's result.json, a
// plan step's output, a system handler's envelope — and the pass-through
// assignments used to store them into a json.RawMessage verbatim. Nothing
// between the producer and the snapshot column asked whether they were JSON, so
// invalid bytes did not fail where they were produced. They failed at the NEXT
// checkpoint, killing the whole execution several steps away:
//
//	failed to marshal execution checkpoint: json: error calling MarshalJSON for
//	type json.RawMessage: invalid character '[' in string escape code
//
// 70aafb58 fixed this for step ERROR text (see errorResultJSON) and left the
// pass-throughs alone. Measured from journald 2026-08-22, which retains back to
// 2026-08-21 19:45: 7 executions across 6 tasks killed in that 36-hour window,
// every one the agent benchmark's dev-pipeline dying on the checkpoint written
// straight after its `review` step, always on `[` — an agent result.json
// carrying a backslash-bracket. A floor rather than a total; the journal rotates.
// So the question is asked once, here, and again at the store — see
// sanitizeCheckpointBytes.
//
// The producer's text is PRESERVED rather than replaced by a bare error: those
// bytes are the only evidence of what the step actually said, and a diagnostic
// that throws the evidence away just relocates the debugging problem.
//
// Empty stays empty. Empty bytes marshal as null and callers already guard on
// len(), so wrapping them would invent a defect where there is none.
func stepResultJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	if json.Valid(raw) {
		// Copied: callers store this into long-lived state, and the source is
		// usually a buffer the step machinery reuses.
		return append(json.RawMessage(nil), raw...)
	}

	text, truncated := string(raw), false
	if len(text) > maxPreservedResultBytes {
		// Cutting mid-rune is fine — json.Marshal replaces the broken tail with
		// U+FFFD, which is still valid JSON and still readable.
		text, truncated = text[:maxPreservedResultBytes], true
	}
	return resultJSON(map[string]any{
		"error": "step result was not valid JSON and was stored as text so the " +
			"checkpoint could be written; the raw output is under \"raw\"",
		"raw":           text,
		"raw_truncated": truncated,
	})
}

// resultJSON marshals a step result, falling back to a valid diagnostic rather
// than storing bytes that cannot round-trip.
//
// The fallback matters more than it looks: the caller stores the result into a
// json.RawMessage and moves on, so invalid bytes do not fail HERE — they fail at
// the next checkpoint, taking the whole execution with them. Returning something
// valid keeps the blast radius at "this step's result is a diagnostic".
func resultJSON(fields map[string]any) json.RawMessage {
	b, err := json.Marshal(fields)
	if err != nil {
		return json.RawMessage(`{"error":"step result could not be encoded"}`)
	}
	return b
}

// completableTaskStatuses is the from-set of handleSuccess's conditional
// COMPLETED write: every non-terminal status except PAUSED, which is the
// operator's and is honoured by the pause branch (05-scheduler.md §4.11).
var completableTaskStatuses = []persistence.TaskStatus{
	persistence.TaskStatusQueued,
	persistence.TaskStatusLeased,
	persistence.TaskStatusRunning,
	persistence.TaskStatusPending,
	persistence.TaskStatusWaitingForChildren,
	persistence.TaskStatusAwaitingInput,
	persistence.TaskStatusAwaitingExternal,
	persistence.TaskStatusAwaitingApproval,
}

// deferToForeignTerminal re-reads the task row at a finaliser and reports
// whether the finaliser must stand down because another writer already owns
// the row's outcome (05-scheduler.md §4.11 "The finaliser guard", GitHub
// #300). CANCELLED is finalised as a cancel; CLOSED, FAILED or COMPLETED
// written elsewhere is left as it is, with the execution marked CANCELLED;
// PAUSED is the operator's and is left alone. A read error or a live status
// returns false and the finaliser proceeds as before.
func (e *Executor) deferToForeignTerminal(ctx context.Context, task *persistence.Task, execution *persistence.Execution, site string) bool {
	fresh, err := e.taskRepo.Get(context.WithoutCancel(ctx), task.ID)
	if err != nil || fresh == nil {
		return false
	}
	switch fresh.Status {
	case persistence.TaskStatusCancelled:
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("site", site).
			Msg("finaliser: task was cancelled during the run — recording the cancel, not this outcome")
		// Detached like the other sub-case's write: the finaliser must
		// complete whatever happened to the context that ran the steps.
		e.handleCancelled(context.WithoutCancel(ctx), task, execution)
		return true
	case persistence.TaskStatusClosed, persistence.TaskStatusFailed, persistence.TaskStatusCompleted:
		e.logger.Warn().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("site", site).
			Str("status", string(fresh.Status)).
			Msg("finaliser: task reached a terminal status outside this execution — leaving the row as it stands")
		// Conditional: the writer that finished the task may have recorded
		// this execution too — the watchdog writes it FAILED
		// (STUCK_EXECUTION) — and that record stands (05-scheduler §4.12 C4).
		_, _ = e.execRepo.TransitionStatusConditional(context.WithoutCancel(ctx), execution.ID,
			liveExecutionStatuses, persistence.ExecutionStatusCancelled)
		return true
	case persistence.TaskStatusPaused:
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("site", site).
			Msg("finaliser: task already PAUSED by operator — skipping terminal status write")
		return true
	}
	return false
}

// errTaskTerminal stops a workflow whose task row another writer moved to
// COMPLETED, FAILED or CLOSED mid-run. runExecution then marks the execution
// CANCELLED and leaves the task row to the writer that set it.
var errTaskTerminal = errors.New("task reached a terminal status outside this execution")

// taskTerminalBeforeStep re-reads the task row before the workflow loop
// dispatches its next step (or terminal), and reports whether the run must
// stop. A cancel that only flipped the row — a path that did not tear the
// execution down — must not let the executor go on starting containers,
// spending model budget and calling connected APIs (GitHub #300, 2026-10-08:
// a cancelled task's `recommend` step was dispatched three minutes after the
// cancel). Design: 05-scheduler.md §4.11 "The step guard".
//
// Inside this loop every terminal status was written by someone else: the
// executor writes RUNNING before the loop, a park (hand-off, children wait,
// pause) ends the goroutine before another iteration, and the conversational
// COMPLETED resting state is written after the loop returns.
//
// CANCELLED returns an error wrapping context.Canceled, which runExecution's
// existing cancelled branch finalises through handleCancelled. COMPLETED,
// FAILED and CLOSED return errTaskTerminal. A read error proceeds (fail
// open): the guard is the second line, and a DB blip must not stop every
// running workflow.
func (e *Executor) taskTerminalBeforeStep(ctx context.Context, task *persistence.Task, execution *persistence.Execution, stepID string) (bool, error) {
	if e.taskRepo == nil || task == nil {
		return false, nil
	}
	fresh, err := e.taskRepo.Get(ctx, task.ID)
	if err != nil || fresh == nil {
		e.logger.Debug().Err(err).Str("task_id", task.ID).
			Msg("workflow: step guard could not read the task row — proceeding")
		return false, nil
	}
	if e.lostBy(fresh) {
		return true, fmt.Errorf("task %s before step %s: %w", task.ID, stepID, errRunLost)
	}
	switch fresh.Status {
	case persistence.TaskStatusCancelled:
		e.logger.Warn().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("step", stepID).
			Msg("workflow: task was cancelled; not dispatching the next step")
		return true, fmt.Errorf("task %s cancelled before step %s: %w", task.ID, stepID, context.Canceled)
	case persistence.TaskStatusCompleted, persistence.TaskStatusFailed, persistence.TaskStatusClosed:
		e.logger.Warn().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Str("step", stepID).
			Str("status", string(fresh.Status)).
			Msg("workflow: task reached a terminal status outside this execution; not dispatching the next step")
		return true, fmt.Errorf("task %s is %s before step %s: %w", task.ID, fresh.Status, stepID, errTaskTerminal)
	}
	return false, nil
}

// taggedOutputs copies a step's harvested outputs tagged class="output", the
// form every later step receives (#918). plan's entries are not mutated.
func taggedOutputs(outs []map[string]string) []map[string]string {
	tagged := make([]map[string]string, 0, len(outs))
	for _, out := range outs {
		m := make(map[string]string, len(out)+1)
		for k, v := range out {
			m[k] = v
		}
		m["class"] = "output"
		tagged = append(tagged, m)
	}
	return tagged
}
