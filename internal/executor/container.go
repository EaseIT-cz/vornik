package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"vornik.io/vornik/internal/projectdeps"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/counterfactual"
	"vornik.io/vornik/internal/hallucination"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pipeline"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/safepath"
	"vornik.io/vornik/internal/stepoutcome"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/toolbudget"
	"vornik.io/vornik/internal/verifier"
)

// warmPoolStaticKeyWarnOnce deduplicates the "warm-pool role runs on static
// key" WARN log to one emission per (project, role) per process lifetime.
// Key format: projectID + "/" + roleName.
var warmPoolStaticKeyWarnOnce sync.Map

// shouldWarnWarmStaticKey returns true the first time it is called for a given
// (project, role) pair within the process lifetime, false on every subsequent
// call. It is the warn-dedup gate for the "warm-pool role runs on static key"
// log line; extracted so unit tests can exercise the package-level map directly.
func shouldWarnWarmStaticKey(project, role string) bool {
	key := project + "/" + role
	_, alreadyWarned := warmPoolStaticKeyWarnOnce.LoadOrStore(key, struct{}{})
	return !alreadyWarned
}

type retryableError struct {
	err error
}

func (e retryableError) Error() string {
	return e.err.Error()
}

func (e retryableError) Unwrap() error {
	return e.err
}

// containerNotStartedError marks a step failure that happened before the
// step's container ran: a dependency-mount refusal or any startContainer
// error (image pull, missing image, mount, OCI). The model was never asked
// anything, so the agent breaker must not count it either way
// (agent-llm-health-breaker LLD §4, 2026-10-12 row; GitHub #309). Error()
// is the wrapped text unchanged, so step-outcome classification and the
// retry ladder see exactly what they saw before.
type containerNotStartedError struct {
	err error
	// runtimeStart: the container runtime failed to start the container
	// (startContainer's error), as opposed to a dependency-mount refusal,
	// which is configuration. Classified RUNTIME_ERROR from the type
	// (permanent-failure design §10.2 K3).
	runtimeStart bool
}

func (e *containerNotStartedError) Error() string { return e.err.Error() }
func (e *containerNotStartedError) Unwrap() error { return e.err }

// isContainerNotStarted reports whether err ended its step before the
// container ran.
func isContainerNotStarted(err error) bool {
	var ns *containerNotStartedError
	return errors.As(err, &ns)
}

func markRetryable(err error) error {
	if err == nil {
		return nil
	}
	return retryableError{err: err}
}

// injectCostEnv writes per-million-token input/output prices into the env
// map so the agent container can log per-iteration cost hints. A nil
// pricing table or a model absent from the table writes "0" — the agent
// side treats zeros as "no cost data" and skips the dollar component of
// its log line. The model argument is whatever the container will report
// as VORNIK_LLM_MODEL (role override, envVar, or global default).
func injectCostEnv(env map[string]string, table *pricing.Table, model string) {
	if env == nil || table == nil || model == "" {
		return
	}
	entry, _ := table.Lookup(model)
	env["VORNIK_LLM_COST_INPUT_PER_M"] = strconv.FormatFloat(entry.InputUSDPerMillion, 'f', -1, 64)
	env["VORNIK_LLM_COST_OUTPUT_PER_M"] = strconv.FormatFloat(entry.OutputUSDPerMillion, 'f', -1, 64)
}

// injectBudgetEnv hands the agent a snapshot of the project's remaining
// USD envelope so the in-container tool loop can self-throttle before
// the next LLM call would breach the cap. Pairs with the per-million
// price env vars from injectCostEnv: the agent multiplies its running
// token usage by the prices, compares the projected next-call cost to
// the smaller of (daily, monthly) remaining, and bails with the
// budget_tripwire outcome if the next call wouldn't fit.
//
// Snapshot semantics: budget is read once per step, not per LLM call.
// A long step can over-shoot by one call's worth — that's the
// deliberate trade-off for keeping the agent loop free of daemon
// round-trips. The post-task tripwire/dispatch gate (budget.Check on
// task creation) catches anything the per-step snapshot missed.
//
// Skips silently when:
//   - env or project is nil (defensive — no-op if caller misuses it)
//   - the project has no hard caps configured (Budget caps default to 0,
//     which budget.Check treats as "uncapped" — agent has nothing to
//     compare against, so we leave the env vars unset)
//   - usageRepo is nil (no spend data; can't compute remaining)
//   - budget.Check errors (logged by caller; agent treats absent env
//     vars as "no budget enforcement", same as the uncapped case)
//
// Both *_REMAINING_USD vars are written together when caps exist on
// both periods, so the agent sees the tighter envelope. A value of 0
// means "exhausted" — the agent should bail before the very next call.
func injectBudgetEnv(ctx context.Context, env map[string]string, usageRepo budget.Repo, project *registry.Project, now time.Time) (budget.Decision, error) {
	if env == nil || project == nil || usageRepo == nil {
		return budget.Decision{}, nil
	}
	b := project.Budget
	if b.DailyHardUSD == 0 && b.MonthlyHardUSD == 0 {
		// No hard caps. Soft caps don't gate the agent — they're a
		// notification trigger only. Leave env clean so the agent
		// short-circuits its in-loop check.
		return budget.Decision{}, nil
	}

	decision, err := budget.Check(ctx, usageRepo, project, now)
	if err != nil {
		return decision, err
	}
	if b.DailyHardUSD > 0 {
		remaining := b.DailyHardUSD - decision.DailyUSD
		if remaining < 0 {
			remaining = 0
		}
		env["VORNIK_BUDGET_DAILY_REMAINING_USD"] = strconv.FormatFloat(remaining, 'f', 4, 64)
	}
	if b.MonthlyHardUSD > 0 {
		remaining := b.MonthlyHardUSD - decision.MonthlyUSD
		if remaining < 0 {
			remaining = 0
		}
		env["VORNIK_BUDGET_MONTHLY_REMAINING_USD"] = strconv.FormatFloat(remaining, 'f', 4, 64)
	}
	return decision, nil
}

func (e *Executor) effectiveRoleModel(roleConfig *registry.SwarmRole) string {
	if roleConfig == nil {
		return ""
	}
	if roleConfig.Model != "" {
		return roleConfig.Model
	}
	if roleConfig.Runtime.EnvVars != nil && roleConfig.Runtime.EnvVars["VORNIK_LLM_MODEL"] != "" {
		return roleConfig.Runtime.EnvVars["VORNIK_LLM_MODEL"]
	}
	if e != nil && e.config.AgentLLMEnv != nil {
		return e.config.AgentLLMEnv["VORNIK_LLM_MODEL"]
	}
	return ""
}

// effectiveRoleModelForTask is effectiveRoleModel with one extra
// precedence step: a counterfactual-replay task may carry a model
// override in its payload (Phase C v1's
// context.counterfactual.{role_model_override,model_override_all_roles}).
// Overrides win over the role's config so `vornikctl blackbox replay
// --variable model --value X` actually runs the new task with X.
//
// Tasks without a counterfactual block see no behaviour change —
// ExtractPayloadOverrides returns the zero value and ResolveModel
// returns empty, falling through to the native resolution.
func (e *Executor) effectiveRoleModelForTask(task *persistence.Task, roleConfig *registry.SwarmRole) string {
	if task != nil {
		// Operator-forced override (the "retry on fallback model"
		// action / steer keyword) wins, and unlike the counterfactual
		// block below it does NOT flag the task as a replay — the run
		// is real and its side effects must fire.
		if override := operatorModelOverride(task.Payload, roleConfig.Name); override != "" {
			return override
		}
		// An `attempts` branch runs every agent step on its model (#606).
		if m := taskModel(task.Payload); m != "" {
			return m
		}
		if override := e.counterfactualFor(task).ResolveModel(roleConfig.Name); override != "" {
			return override
		}
	}
	return e.effectiveRoleModel(roleConfig)
}

// refineAgentFailureOutcome recovers the agent's own diagnosis from a failed
// step's error text, so the ledger records WHY the container exited rather
// than only that it did.
//
// WHY THIS EXISTS. The agent diagnoses itself precisely — entrypoint.sh names
// the looping tool and repeat count, the cap path names the cap, the overflow
// path names the window — and all of it was being discarded. The 2026-08-16
// long-horizon arm produced 73 failed steps, every one recorded as
// failed/container_non_zero_exit, and the outcomes `degenerate_loop` and
// `iteration_exhausted` had NEVER been written anywhere in the bench DB.
//
// The handling was not missing. The defer's degenerate-loop arm is an
// `else if degenerateLoopDetail != ""` that requires err == nil — its comment
// reads "Container exit was clean but the tool loop got stuck". But the guard
// ends `write_result "FAILED" … ; return 1`, so the container always exits
// non-zero, err != nil, and the first branch consumes the case. The else-if is
// unreachable for the failure it names. This refinement therefore sits INSIDE
// the err != nil path rather than beside it.
//
// MATCH THE SPECIFIC PHRASE, IN PRECEDENCE ORDER. Bare keywords do not work
// here, for two independent reasons:
//
//   - error_detail has the container log appended, and those lines contain
//     "context_size=…". A `context` keyword match therefore captures
//     iteration-cap failures as context overflows. That artefact is what made
//     an earlier analysis report "iteration cap: zero rows" when the true
//     figure was 4.
//   - The degenerate-loop message DISCUSSES the context window in prose
//     ("Context was only 11% full … so this is NOT context exhaustion"), so it
//     must be matched before any context rule.
//
// Matching is case-insensitive deliberately: this function only picks a label,
// so tolerating a capitalisation change is free. classifyShapeFailure is the
// opposite case — it routes the corrective retry, matches case-sensitively,
// and its message contract is pinned by test (incident T-1089). Do not
// harmonise the two.
//
// Unrecognised text returns today's values, so this is purely additive.
// refineAgentFailureOutcomeErr is refineAgentFailureOutcome with the TYPED
// checks that need the error itself rather than its rendered message.
//
// Callers that hold an error use this one. The string form stays for the
// message-only paths and for the ordered arms below, which are pinned by test.
func refineAgentFailureOutcomeErr(err error) (stepoutcome.Outcome, string) {
	if err == nil {
		return stepoutcome.Failed, stepoutcome.ClassUnclassified
	}
	// A circuit-open fast-reject, recognised from the TYPED predicate the retry
	// ladder already trusts to change control flow — never by prefix-matching
	// error_detail. A condition the daemon GENERATES is not recovered by
	// parsing the sentence the daemon wrote about it.
	//
	// chat.IsModelUnhealthyFailure covers both routes: the typed
	// chat.ModelUnhealthyError from in-daemon callers, and the agent-emitted
	// "MODEL_UNHEALTHY" marker that arrives via the chat proxy's 503 in
	// result.json.
	if chat.IsModelUnhealthyFailure(err) {
		return stepoutcome.Failed, stepoutcome.ClassModelUnhealthy
	}
	// A claim verifier's refusal carries its class on the type. The pipeline
	// returns these errors intact (claimed_files and role_claims are not in
	// stepOutcomeExitTier), so the type survives to here; a string arm for the
	// same phrases is deliberately NOT added — see claimRefusal.
	var refusal *claimRefusal
	if errors.As(err, &refusal) {
		return refusal.outcome(), refusal.class
	}
	// The agent's mount preflight failed: it returns a dedicated exit code
	// before it runs anything, because the cause (Permission denied on its own
	// mounts) exists only in the log, and that log also says "LLM call failed"
	// — read as text it would be misfiled. The code is the signal.
	// Unclassified-step-outcome design §11; after the two arms above, pinned.
	if code := containerExitCodeFromError(err); code != nil && *code == stepoutcome.AgentExitMountUnusable {
		return stepoutcome.Failed, stepoutcome.ClassAgentMountUnusable
	}
	// The step ended before its container ran (a task-input write, a
	// dependency mount, a start error): read from the type, so the ledger
	// row says so and the bench's provenance check can tell it from a step
	// that ran without an image identity (GitHub #924).
	if isContainerNotStarted(err) {
		return stepoutcome.Failed, stepoutcome.ClassContainerStartFailed
	}
	return refineAgentFailureOutcome(errorBeforeLogTail(err.Error()))
}

func refineAgentFailureOutcome(detail string) (stepoutcome.Outcome, string) {
	lowered := strings.ToLower(detail)
	switch {
	case strings.Contains(lowered, "plausibility violation"):
		return stepoutcome.SchemaViolation, stepoutcome.ClassPlausibilityViolation
	case strings.Contains(lowered, "degenerate loop"):
		return stepoutcome.DegenerateLoop, stepoutcome.ClassDegenerateLoop
	case strings.Contains(lowered, "tool iteration limit"):
		return stepoutcome.IterationExhausted, stepoutcome.ClassIterationCap
	case strings.Contains(lowered, "context window"):
		// Reached only after the degenerate-loop case above has claimed the
		// messages that merely mention the window.
		return stepoutcome.Failed, stepoutcome.ClassContextOverflow

	// --- wave-2 arms. APPENDED, never interleaved: the four arms above are
	// ordered against two documented misreadings and that ordering is pinned
	// by test. A message matching both an old and a new arm takes the old one,
	// which is correct — the old arms are the more specific reading (a
	// provider error that mentions the context window IS a context overflow).
	case strings.Contains(lowered, "llm call failed"):
		return stepoutcome.Failed, stepoutcome.ClassLLMCallFailed
	case strings.Contains(lowered, "missing prerequisite"):
		return stepoutcome.Failed, stepoutcome.ClassMissingPrerequisite
	// `signal: killed` BEFORE `podman wait failed`: the killed rows are a
	// strict subset of the wait rows (the literal contains both), so the
	// generic arm would otherwise swallow every kill.
	case strings.Contains(lowered, "signal: killed"):
		return stepoutcome.Failed, stepoutcome.ClassContainerKilled
	case strings.Contains(lowered, "podman wait failed"):
		return stepoutcome.Failed, stepoutcome.ClassContainerWaitFailed
	case strings.Contains(lowered, "failed to start container"),
		strings.Contains(lowered, "podman run failed"):
		return stepoutcome.Failed, stepoutcome.ClassContainerStartFailed
	// Appended after wave 2 (2026-10-03): the agent's "Output cap: …" failure
	// (LLD 09 §8.4). Its message is worded to match none of the arms above.
	case strings.Contains(lowered, "output cap"):
		return stepoutcome.Failed, stepoutcome.ClassOutputCap

	default:
		return stepoutcome.Failed, stepoutcome.ClassUnclassified
	}
}

// agentStops is the stop the agent recorded in result.json (agentOutcome),
// parsed before the step-outcome pipeline runs. At most one is set in
// practice; the order below is the one the recorder has always used.
type agentStops struct {
	tripwire, iterationCap, promptBudget string
}

// agentStopOutcome returns the outcome and class of the agent's recorded stop:
// the project budget tripwire (it bailed before the next call would breach
// the envelope), the tool-iteration cap, or the per-step prompt-token budget.
func agentStopOutcome(s agentStops) (stepoutcome.Outcome, string, bool) {
	switch {
	case s.tripwire != "":
		return stepoutcome.BudgetTripwire, stepoutcome.ClassBudgetTripwire, true
	case s.iterationCap != "":
		return stepoutcome.IterationExhausted, stepoutcome.ClassIterationCap, true
	case s.promptBudget != "":
		return stepoutcome.PromptTokenBudget, stepoutcome.ClassPromptTokenBudget, true
	}
	return "", "", false
}

// detail is the recorded stop's own text, in agentStopOutcome's order.
func (s agentStops) detail() string {
	switch {
	case s.tripwire != "":
		return s.tripwire
	case s.iterationCap != "":
		return s.iterationCap
	}
	return s.promptBudget
}

// failedStepOutcome classifies a step that failed with err. It covers the
// four fixed arms (timeout, cancelled, schema_violation, parse_error) exactly
// as before; the agent's recorded stop is consulted only in the fifth, when
// the refiner cannot name the failure. The hallucination override is applied
// by the caller afterwards and still wins, and with the outcome kept at
// failed the pair stays consistent.
//
// Unclassified-step-outcome design §12 (2026-09-24): when the refiner cannot
// name the failure but the agent recorded a stop — it ran out of its
// prompt-token budget, tool iterations or cost envelope before writing its
// declared output — the stop IS the cause. It is read from the typed field
// the agent wrote, never from the refusal's sentence. A failure the refiner
// does name keeps that name; a budget stop does not explain it.
func failedStepOutcome(ctx context.Context, err error, stops agentStops) (string, string) {
	switch classifyStepOutcome(ctx, err) {
	case "timeout":
		// A named cause outranks the wall clock; see timeoutOutcomeAndClass.
		outcome, class := timeoutOutcomeAndClass(err)
		// Of the two clocks, the execution's cap is not the step's timeout:
		// its remedy is the opposite one, so it gets its own class
		// (outcome-quality LLD §S7 #2). ctx is the execution context the cap
		// was armed on (executeAgentStep's), so its cause is visible here.
		if class == stepoutcome.ClassContextTimeout && wallClockCauseOf(ctx) != nil {
			class = stepoutcome.ClassWallClockExceeded
		}
		return outcome, class
	case "cancelled":
		return string(stepoutcome.Cancelled), stepoutcome.ClassContextCancelled
	case "schema_violation":
		return string(stepoutcome.SchemaViolation), stepoutcome.ClassVerifyFailed
	case "parse_error":
		return string(stepoutcome.ParseError), stepoutcome.ClassVerifyFailed
	}
	// The agent names its own cause in result.json, and that text reaches us
	// in err. Recover it rather than recording only "the container exited
	// non-zero" — the whole 2026-08-16 long-horizon arm was one
	// indistinguishable bucket because this was thrown away.
	refinedOutcome, refinedClass := refineAgentFailureOutcomeErr(err)
	if refinedClass == stepoutcome.ClassUnclassified {
		// The OUTCOME stays failed: the step did fail. Only the class names the
		// stop. On the success branch the stop's own outcome literal means
		// "stopped early but produced output and the workflow continues";
		// reusing it here would give one literal two meanings (review 1a18 F1).
		if _, c, ok := agentStopOutcome(stops); ok {
			return string(stepoutcome.Failed), c
		}
	}
	return string(refinedOutcome), refinedClass
}

// failedStepRecord is everything the outcome recorder writes for a step that
// failed with err: the classification, then the hallucination override, then
// the detail. One function so the precedence — a named refiner class or fixed
// arm, then the hallucination override, then the agent's recorded stop, then
// unclassified — is testable as a whole (unclassified-step-outcome design §12,
// review cbb7 F1).
//
// Hallucination-driven failures get a distinct class so the dashboard groups
// them apart from generic failures. The detector populates hallucinationDetail
// in tandem with err, so this fires only when it chose to fail the step; it
// wins over every arm, and it changes the CLASS only — the outcome is the
// classification's, so the pair stays consistent.
func failedStepRecord(ctx context.Context, err error, stops agentStops, hallucinationDetail string) (outcome, class, detail string) {
	outcome, class = failedStepOutcome(ctx, err, stops)
	detail = err.Error()
	if hallucinationDetail != "" {
		class = stepoutcome.ClassHallucinated
		detail = hallucinationDetail
	}
	return outcome, class, detail
}

// timeoutOutcomeAndClass decides the (outcome, errClass) pair for a step whose
// wall clock ran out.
//
// A deadline says WHEN a step died, not WHY. A step can hit its timeout while
// failing for a cause the agent named in result.json — a degenerate loop that
// spins until the deadline being the common shape — and that cause is the more
// useful of the two facts.
//
// It is also the actionable one. persistence.TimeoutStepOutcomes is documented
// as "the degraded outcomes that mean TRUNCATION — the only ones a timeout raise
// can address", so filing a degenerate loop under timeout tells that machinery
// the remedy is more wall clock, which just buys the loop longer to spin. The
// label selects a remediation, so a wrong label selects a wrong one.
//
// A genuine timeout — nothing named — keeps the timeout pair, because that is
// the one case a timeout raise legitimately addresses. refineAgentFailureOutcome
// signals "nothing recognised" with the ClassUnclassified
// fallback, which is what makes this distinguishable.
func timeoutOutcomeAndClass(err error) (string, string) {
	if refined, refinedClass := refineAgentFailureOutcomeErr(err); refinedClass != stepoutcome.ClassUnclassified {
		return string(refined), refinedClass
	}
	return string(stepoutcome.Timeout), stepoutcome.ClassContextTimeout
}

// classifyStepOutcome maps an agent step's (ctx, err) to the outcome label
// used by vornik_executor_agent_step_outcomes_total. Context cancellation
// wins over err — a cancelled run that incidentally also returns an error
// is still "cancelled", not "failed".
func classifyStepOutcome(ctx context.Context, err error) string {
	if ctx != nil {
		switch ctx.Err() {
		case context.Canceled:
			return "cancelled"
		case context.DeadlineExceeded:
			return "timeout"
		}
	}
	if err == nil {
		return "success"
	}
	// Strip the container-log tail before matching: this switch keys on the bare
	// word "timeout", which an agent log contains routinely (`curl: (28)
	// operation timeout`), so a step that merely exited non-zero would be
	// recorded as a timeout. See containerLogDelimiter.
	msg := errorBeforeLogTail(err.Error())
	if strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "timed out") || strings.Contains(msg, "timeout") {
		return "timeout"
	}
	// Distinguish shape failures from generic step failures so the
	// schema-compliance dashboards can attribute "missing required
	// keys" vs "JSON malformed" to a specific model. Pre-fix every
	// such error landed in the "failed" bucket and was invisible.
	// The string predicates mirror the error-message contracts in
	// container.go (schema violation:) and plan_step.go (could not
	// parse plan from / invalid JSON), keeping the classifier
	// independent of the producer's error-wrapping choices.
	if strings.Contains(msg, "schema violation:") || strings.Contains(msg, "is missing required keys") {
		return "schema_violation"
	}
	if strings.Contains(msg, "could not parse plan from") || strings.Contains(msg, "invalid JSON") || strings.Contains(msg, "invalid character") {
		return "parse_error"
	}
	return "failed"
}

// executeAgentStep runs a single agent step inside a container.
func (e *Executor) executeAgentStep(ctx context.Context, task *persistence.Task, execution *persistence.Execution, plan *executionPlan, stepID string, step registry.WorkflowStep, timeout time.Duration, opts *agentInputOpts) (_ string, _ []byte, err error) {
	// Record the per-step outcome on return so the effective-cost view
	// has an attempts-vs-successes signal per role+model. effectiveModel
	// is populated after role assignment; pre-assignment failures keep an
	// empty model label.
	//
	// degenerateLoopDetail is populated by persistToolAuditFromResult
	// during the step body when the audit scan spots 3+ consecutive
	// identical tool calls. When non-empty on a successful step, the
	// defer writes degenerate_loop instead of pending_validation so the
	// quality signal doesn't get lost to an overzealous "ok" finalize
	// from the consumer.
	var roleConfig *registry.SwarmRole
	effectiveModel := ""
	var degenerateLoopDetail string
	// budgetTripwireDetail mirrors degenerateLoopDetail — populated by
	// the result.json parser below when the agent self-aborted to stay
	// within the project's remaining budget envelope. The defer reads
	// it to override pending_validation with budget_tripwire so the
	// quality view doesn't credit a tripwire bail as a clean step.
	var budgetTripwireDetail string
	// promptTokenBudgetDetail is the prompt-token analogue of the
	// dollar budget tripwire: clean agent exit, but not an unconstrained
	// OK because the wrapper forced a tool-free finalization answer.
	var promptTokenBudgetDetail string
	// iterationCapDetail is the tool-budget analogue of the two above: the
	// agent exhausted its tool-call cap, produced a real answer on a forced
	// tool-free turn, and exited cleanly. The workflow must not take a failure
	// transition, but the quality row must not read ok either.
	var iterationCapDetail string
	// agentStamp carries the migration-106 budget columns stamped on the
	// outcome row for agent steps only. Populated from the resolved budget
	// (resolveRoleToolBudget) and the tool-audit count (persistToolAuditFromResult);
	// left zero so the three columns stay NULL for non-agent paths.
	var agentStamp agentBudgetStamp
	if plan != nil && plan.workflow != nil {
		agentStamp.WorkflowID = plan.workflow.ID // migration 266, GitHub #954
	}
	// taintStamp carries the migration-137 taint-lineage columns stamped on the
	// outcome row for agent steps only. Populated from persistToolAuditFromResult's
	// StepTaint classification at both the warm and ephemeral call sites; left
	// zero (untainted) if no tool audit was produced. The defer reads it so the
	// columns land regardless of whether the step succeeded or failed.
	var taintStampVal taintStamp
	// hallucinationSignalsBlob is set by the post-step detector hook
	// later in this function. Captured into the closure so the defer
	// can pass it to the outcome row regardless of whether the step
	// succeeded, failed verification, or hallucinated. Stored as raw
	// bytes (already JSON-marshalled) to keep the persistence layer
	// hallucination-package-free.
	var hallucinationSignalsBlob []byte
	// hallucinationDetail is the human-readable reason persisted on
	// the outcome row when High signals fail the step. Without it,
	// the row would just say "agent claimed N file(s) but verification
	// failed: ..." even though the actual failure was an unsupported
	// URL/ID claim — the operator's dashboard needs to distinguish.
	var hallucinationDetail string
	stepStartedAt := time.Now()
	var inFlight *stepoutcome.InFlightStep
	defer func() {
		// Persist the richer outcome taxonomy. Success path writes
		// pending_validation (or degenerate_loop when the detector
		// fired). Failure paths write the terminal outcome directly.
		// recordStepOutcome emits the Prometheus event for terminal
		// outcomes (through RecordFinalOutcome, the counters' only
		// emitter) — nothing is emitted here, because that would
		// double-count once finalizePendingOutcome fires on the consumer
		// side.
		outcome := string(stepoutcome.PendingValidation)
		errClass := ""
		errDetail := ""
		stops := agentStops{tripwire: budgetTripwireDetail, iterationCap: iterationCapDetail, promptBudget: promptTokenBudgetDetail}
		if err != nil {
			outcome, errClass, errDetail = failedStepRecord(ctx, err, stops, hallucinationDetail)
			// Carry the recorded class on the returned error so the retry
			// ladder decides on the class this row records, not a second
			// classification (T-0d3c; step-retry design §9 D9.1). Error()
			// is unchanged.
			err = withStepClass(err, errClass)
		} else if degenerateLoopDetail != "" {
			// Container exit was clean but the tool loop got stuck in a
			// repeated call pattern. Quality failure of the step itself —
			// not attributed to an upstream producer.
			outcome = string(stepoutcome.DegenerateLoop)
			errClass = stepoutcome.ClassDegenerateLoop
			errDetail = degenerateLoopDetail
		} else if o, c, ok := agentStopOutcome(stops); ok {
			// The agent stopped early on its own ceiling — a cost budget
			// tripwire, the tool-iteration cap, or the prompt-token budget —
			// with a clean exit, so the workflow does not take on_fail; but
			// the quality signal must not count it as an unconstrained OK.
			outcome, errClass, errDetail = string(o), c, stops.detail()
		}
		durMS := time.Since(stepStartedAt).Milliseconds()
		// Carry the container's exit status onto the row. nil when the step
		// did not fail in a container, which stays NULL rather than claiming
		// a clean exit — see migration 169 and containerExitCodeFromError.
		agentStamp.ContainerExitCode = containerExitCodeFromError(err)
		e.recordStepOutcomeWithSignalsAndBudget(ctx, task, execution, stepID, step.Role, effectiveModel, outcome, errClass, errDetail, nil, &durMS, hallucinationSignalsBlob, agentStamp, taintStampVal)
		e.clearInFlightStep(execution, inFlight)
	}()
	// The step the watchdog would record if this one hangs (§S8.8). Set
	// again once the model is resolved, below.
	inFlight = e.noteInFlightStep(execution, stepID, step.Role, "", stepStartedAt)

	// Used by verifyClaimedModifications as the mtime floor: any file the
	// agent claims to have modified must have an mtime >= stepStart (minus
	// a 1s slack for sub-second FS precision). Captured before anything
	// else so the check is strict.
	stepStart := time.Now()

	// Pre-sample git HEAD so the deception verifier downstream can
	// compare claimed files_changed against the real diff count. Empty
	// when the project isn't a git repo or the worktree path isn't
	// resolved yet — verifyRoleClaims falls through gracefully on either.
	// Plan-step path samples its own pre/post HEAD pair separately;
	// this is the regular-agent-step counterpart for dev-pipeline et al.
	preStepHEAD := ""
	if plan != nil && plan.worktreeDir != "" {
		preStepHEAD = gitHEAD(ctx, plan.worktreeDir)
	}

	// effectiveProjectDir is the host path that corresponds to
	// /app/workspace/project/ inside the container. Worktree mode
	// points at the per-task worktree; non-worktree fallback points
	// at the project's persistent workspace root. persistArtifacts
	// walks <effectiveProjectDir>/artifacts/out to capture deliverables
	// the writer dropped into the project tree (the previous
	// `workspaceDir/project/...` path was a no-op because the bind
	// mount only exists inside the container's namespace).
	effectiveProjectDir := ""
	if plan != nil {
		effectiveProjectDir = plan.worktreeDir
	}
	if effectiveProjectDir == "" && e.config.ProjectWorkspacePath != "" && task.ProjectID != "" {
		effectiveProjectDir = filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	}

	// Snapshot the project-persisted artifact tree BEFORE the
	// agent runs so persistArtifacts can tell "this file's bytes
	// changed during the step" from "this file was inherited from
	// the previous task's worktree merge and just got its mtime
	// touched by git checkout". The mtime gate alone misses the
	// latter — see SnapshotArtifactDir doc for the incident
	// reproduction.
	preStepArtifactSnapshot := e.SnapshotArtifactDir(filepath.Join(effectiveProjectDir, "artifacts", "out"))

	tempRoot, err := os.MkdirTemp("", "vornik-exec-*")
	if err != nil {
		return "", nil, fmt.Errorf("failed to create execution workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempRoot) }()

	inputDir := filepath.Join(tempRoot, "input")
	outputDir := filepath.Join(tempRoot, "output")
	workspaceDir := filepath.Join(tempRoot, "workspace")
	for _, dir := range []string{inputDir, outputDir, workspaceDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", nil, fmt.Errorf("failed to create execution directory %s: %w", dir, err)
		}
	}

	// Stage input artifacts from the previous step into the workspace.
	if opts != nil && len(opts.InputArtifacts) > 0 {
		allowedRoots := allowedStagingRoots(e.config.ProjectWorkspacePath, task.ProjectID, e.config.ArtifactStoragePath)
		if stageErr := e.stageInputArtifacts(workspaceDir, opts.InputArtifacts, allowedRoots); stageErr != nil {
			e.logger.Warn().Err(stageErr).
				Str("execution_id", execution.ID).
				Msg("artifact staging: could not prepare workspace staging dirs")
		}
	}
	// A broker workflow's declared documents (broker design §18.3), staged
	// after the hand-off artifacts so a same-named upstream file cannot
	// replace the document. A value its declaration no longer admits fails
	// the step rather than being staged.
	if err := stageBrokerDocuments(workspaceDir, task, plan.workflow); err != nil {
		return "", nil, err
	}
	// Snapshot the upstream OUTPUT files after staging and before the agent
	// runs. persistArtifacts uses the workspace:-prefixed fingerprints to
	// distinguish unchanged handoff inputs from files this step created or
	// revised. Without this, every downstream step re-registered all upstream
	// files, producing lists such as 31 rows for 9 physical deliverables.
	for name, hash := range e.SnapshotArtifactDir(filepath.Join(workspaceDir, "artifacts", "out")) {
		preStepArtifactSnapshot["workspace:"+name] = hash
	}

	swarmID := ""
	if plan.swarm != nil {
		swarmID = plan.swarm.ID
	}
	if opts == nil {
		opts = &agentInputOpts{}
	}
	if opts.ProjectTimezone == "" && plan.project != nil {
		opts.ProjectTimezone = plan.project.Budget.Timezone
	}
	// Mirror the step's output-file contract into the payload. Set HERE, on the
	// one path that also enforces it below, so the two cannot drift: an agent
	// told about a glob is always told about the same glob the daemon will
	// check.
	if opts.RequireOutputGlob == "" {
		opts.RequireOutputGlob = step.RequireOutputGlob
	}
	// Same reasoning for the role's plausibility rules: set HERE, on the one
	// path that also EVALUATES them below, so an agent told about a rule is
	// always told about the rule the daemon will actually apply.
	//
	// Resolved locally rather than read from the outer roleConfig: that
	// variable is not assigned until well AFTER buildAgentInput has already
	// run, so reading it here yields nil and the rules never reach the
	// payload. The first version of this did exactly that, guarded by a
	// `roleConfig != nil` check that turned the mistake into a silent no-op —
	// the agent kept being failed for rules it was never shown, and the
	// in-container nudge never fired once across a whole benchmark arm.
	if len(opts.PlausibilityRules) == 0 && !opts.RouteContract && plan != nil && plan.swarm != nil {
		if rc, rcErr := findSwarmRole(plan.swarm, step.Role); rcErr == nil && rc != nil {
			opts.PlausibilityRules = rc.PlausibilityRules
		}
	}
	// Layer 1 of the context-discovery hardening: pre-load the
	// project's canonical context files (PROJECT_CONTEXT.md +
	// USER_GUIDANCE.md) so the agent doesn't burn tool calls
	// walking the workspace to find them. effectiveProjectDir is
	// the project workspace root the executor mounts into the
	// container at /app/workspace, so its .autonomy/ tree is the
	// same one the agent would scan post-load.
	//
	// Skipped for the recovery step path — its agentInputOpts
	// re-creation in plan_step.go's adaptive workflow already
	// uses the prior opts; we only fill in if not already set
	// (empty CanonicalContext is the zero value, and a non-empty
	// one only lands here via a prior caller).
	if opts.CanonicalContext.Empty() && effectiveProjectDir != "" {
		opts.CanonicalContext = resolveCanonicalContext(effectiveProjectDir)
		if e.metrics != nil && !opts.CanonicalContext.Empty() {
			e.metrics.RecordCanonicalContextLoaded(task.ProjectID, opts.CanonicalContext.Source)
			for _, f := range opts.CanonicalContext.Truncated {
				e.metrics.RecordCanonicalContextTruncated(task.ProjectID, f)
			}
		}
	}
	// Stash the resolved source on the executor so the step-
	// outcome recorder can stamp execution_step_outcomes.
	// context_source without re-walking the workspace. Cleared
	// when the execution terminates.
	if opts.CanonicalContext.Source != "" {
		e.contextSourceByExecution.Store(execution.ID, opts.CanonicalContext.Source)
	}
	// Pre-load approved knowledge skills for this role, same guard as
	// CanonicalContext so an adaptive re-spawn reusing prior opts
	// doesn't double-load.
	if len(opts.Skills) == 0 {
		opts.Skills = e.resolveSkillIndex(ctx, task.ProjectID, step.Role)
	}
	// Tool-budget guidance is injected only when the grant tool exists for this
	// deployment AND this role may actually call it. The second half was missing:
	// the block told every role to call a tool most of them were forbidden, and
	// they obediently tried (§12.6a of the agent-quality design).
	opts.ToolGrantAvailable = e.toolGrantsWired && RoleMayGrantTools(plan.swarm, step.Role)
	// Set on the same one path, for the same reason: the attached-files block
	// must not name document tools this step's role cannot call (§4.2a).
	if plan != nil {
		canOpenExtractions, _ := extractionAccess(plan.swarm, step.Role)
		opts.RoleCannotOpenExtractions = !canOpenExtractions
	}
	// Workspace-git guidance is injected only when the project really is a
	// worktree — exactly the predicate startContainer uses to decide whether to
	// bind-mount the main .git read-only, so the block can never describe a
	// deployment it does not apply to.
	opts.WorktreeGitReadOnly = plan != nil && projectRootFromWorktree(plan.worktreeDir) != ""
	// Advisory guidance blocks the operator switched off for this swarm or
	// this role (LLD 09 §13.3.1; per role since GitHub #633). Read fresh from the plan's swarm on every step rather than
	// cached on the executor, so a config reload takes effect on the next step
	// like every other swarm field. Invariant blocks are unaffected — neither
	// the config loader nor the composition seam will suppress one.
	if plan.swarm != nil {
		opts.SuppressedGuidanceBlocks = plan.swarm.SuppressedGuidanceBlocksFor(step.Role)
	}
	// Tell the agent its REAL budget. Hardcoding 30m here made the runtime
	// contract's timeoutSeconds a number that was usually wrong.
	if opts != nil {
		opts.StepTimeout = timeout
	}
	// The workflow's declared task inputs (GitHub #1219, design 09 §15); each
	// missing key and each cut is logged so an operator sees it.
	if opts != nil && len(plan.workflow.ContextInputs) > 0 {
		var notes []string
		opts.TaskInputs, opts.TaskInputsCarried, notes = renderTaskInputs(task.Payload, plan.workflow.ContextInputs)
		// Logged once, at the entry step: every step renders the same block
		// (code review 1189 F5). Notes carry key names, never values.
		if stepID == plan.workflow.Entrypoint {
			for _, n := range notes {
				e.logger.Info().Str("task_id", task.ID).Str("step", stepID).Msg(n)
			}
		}
	}
	input := buildAgentInput(task, execution.ID, plan.workflow.ID, swarmID, stepID, step.Role, step.Prompt, opts)
	// The boundary file on the way in, kept for the outcome row (step-I/O
	// persistence design §3); redacted at the store's seam, never here.
	agentStamp.StepIO.Input = input
	// 0o600 — task.json holds the step prompt + any inline
	// secrets / credentials passed from project config.
	if err := os.WriteFile(filepath.Join(inputDir, "task.json"), input, 0o600); err != nil {
		// Before the container: the model was never asked (GitHub #924).
		return "", nil, &containerNotStartedError{err: fmt.Errorf("failed to write task input: %w", err)}
	}

	// No mcp.json: agent MCP goes only through the daemon (mcp-bridge
	// relays to /api/v1/projects/{id}/mcp/*, where the approval rows and the
	// read gates live). The local-subprocess fallback that wrote the
	// project's servers, credentials expanded, into the container was
	// removed (GitHub #498; agent-administered design §6.5, Amendment
	// 2026-10-21 (#498)).

	roleConfig, err = findSwarmRole(plan.swarm, step.Role)
	if err != nil {
		return "", nil, err
	}
	effectiveModel = e.effectiveRoleModelForTask(task, roleConfig)
	inFlight = e.noteInFlightStep(execution, stepID, step.Role, effectiveModel, stepStartedAt)
	// An agent role's model, checked before every attempt (agent-administered
	// design §18.6 item 2, round 2 F2, review a125): the EFFECTIVE model, so a
	// payload override is judged too, against the live route now. A role the
	// agent gave no model, with no override, runs on the operator's global
	// model and is not the namespace's reach (round 3 F6).
	if err := e.checkModelReach(ctx, task.ProjectID, roleConfig, effectiveModel); err != nil {
		return "", nil, err
	}
	if err := e.checkManagedCatalogue(roleConfig, effectiveModel); err != nil {
		return "", nil, err
	}
	// A warm container keeps the model it first started with, whatever the
	// check above judged, so an agent role never uses the warm pool (review
	// 20261003-2ed0 B3): it runs on a copy whose policy is ephemeral.
	if p := stepRuntimePolicy(task.ProjectID, roleConfig.RuntimePolicy); p != roleConfig.RuntimePolicy {
		rc := *roleConfig
		rc.RuntimePolicy = p
		roleConfig = &rc
	}
	// The output contract this step is held to: the role's, unless the router
	// contract replaces it (the adaptive route step).
	contractRole := roleContractFor(roleConfig, opts)

	// Agent-LLM health gate (LLD 2026-07-12-agent-llm-health-breaker): a
	// per-model circuit breaker fed by agent-container call outcomes. When
	// the model's circuit is OPEN, fast-reject WITHOUT starting a container
	// — the returned *chat.ModelUnhealthyError flows through
	// isModelUnhealthyFailure (skip the infra ladder) and
	// isModelShapedFailure (trigger the role's modelFallback), so a sick
	// primary flips to the fallback in seconds, not tens of minutes (the
	// 2026-07-12 ~12-container-starts incident). The Record defer (LIFO,
	// runs before the outcome defer) folds this step's outcome into the
	// breaker on return: success/failure via chat.IsUpstreamInfraError,
	// abstain on a chat-breaker MODEL_UNHEALTHY reject (topology-2
	// isolation). Nil registry = passthrough.
	var agentHealthProbe bool
	if e.agentHealth != nil {
		permitted, probe, reject := e.agentHealth.Gate(effectiveModel)
		if !permitted {
			return "", nil, reject
		}
		agentHealthProbe = probe
		defer func() {
			// A step whose container never started did not reach the
			// model: abstain, as for a chat-breaker reject (#309).
			if isContainerNotStarted(err) {
				return
			}
			e.agentHealth.Record(effectiveModel, agentHealthProbe, err)
		}()
	}

	// Warm path: reuse a warm container if the role policy allows it.
	// Falls back to ephemeral container if the warm pool is exhausted.
	isReplay := counterfactual.ExtractPayload(task.Payload).IsReplay
	// GitHub #953: a warm role's running container keeps its static tool
	// budget, so a step's maxToolIterations cannot reach it (also when the
	// warm pool is exhausted and the step falls through to an ephemeral spawn:
	// stepToolBudget keeps warm roles static, as resolveRoleToolBudget does).
	if roleConfig.RuntimePolicy == "warm" && step.MaxToolIterations > 0 {
		e.logger.Warn().Str("execution_id", execution.ID).Str("step", stepID).Str("role", step.Role).
			Int("max_tool_iterations", step.MaxToolIterations).
			Msg("tool_budget: the step's maxToolIterations is ignored: a warm role keeps its static budget")
	}
	if roleConfig.RuntimePolicy == "warm" && e.warmPool != nil && !isReplay {
		cid, result, werr := e.executeWarmAgentStep(ctx, task, execution, plan, stepID, roleConfig, input, workspaceDir, timeout, stepStart, preStepArtifactSnapshot)
		if werr == nil {
			agentStamp.AgentImageID = e.observeAgentImageID(ctx, cid)
			// The one deliberate exception to mirroring the ephemeral path:
			// the memory peak is NOT stamped. memory.peak never decreases, so
			// in a reused container it spans every task the container ran
			// (agent container memory limits design §2.3a). A warm-policy
			// step whose pool was exhausted falls through to the ephemeral
			// path below and records its own.
			e.logger.Debug().Str("execution_id", execution.ID).Str("step", stepID).
				Msg("memory peak suppressed: a warm container's peak spans the tasks it has run")
			// Mirror the ephemeral path's post-exit persistence: tool
			// audit log, LLM usage (cost+tokens), and the degenerate-
			// loop detector. Without these, warm-pool runs were absent
			// from task_llm_usage — which inflated ModelEffectiveCostUSD
			// because the success counter got incremented by the defer
			// while their cost was never summed into entry.costUSD.
			if len(result) > 0 {
				var toolCount int
				var stepTaint taintlineage.StepTaint
				toolCount, degenerateLoopDetail, stepTaint = e.persistToolAuditFromResult(ctx, task, execution, stepID, result)
				if toolCount > 0 {
					agentStamp.ToolCallsUsed = &toolCount
				}
				taintStampVal = e.taintStampFromStep(stepTaint)
				e.recordLLMUsageFromResult(ctx, task, execution, stepID, step.Role, effectiveModel, result)
				agentStamp.TestVerdict = testVerdictFromResult(result) // GitHub #954
			}
			// Output-shape contract applies to warm runs too; missing
			// required keys downgrade the apparent success into an
			// INVALID_OUTPUT failure the gate evaluator can trust.
			// D6: the enum check joins the required-keys check here rather
			// than forming a second validation tier beside it. opts carries
			// the schema this step's model was actually handed.
			if len(result) > 0 {
				required, effective := outputContract(contractRole.RequiredOutputKeys, opts)
				if msg := e.checkOutputContract(result, step.Role, required, effective); msg != "" {
					return "", nil, fmt.Errorf("%s", msg)
				}
			}
			return cid, result, nil
		}
		// Warm pool unavailable — fall through to ephemeral container.
	}

	// Crash-recovery re-attach (sandbox idempotency): if this step has an
	// in-flight container recorded from a prior run that died on an UNCLEAN
	// daemon crash (a clean shutdown drains the container in pauseWithReason,
	// so this only fires after a kill/OOM/panic), ADOPT that container instead
	// of re-spawning — re-running the step would duplicate its side effects.
	// Any doubt (no record / container gone / inspect error) falls back to a
	// fresh run below, so normal execution is byte-identical.
	var containerID string
	if reID, reOut, reAttached := e.reattachInFlightContainer(ctx, execution, stepID); reAttached {
		containerID = reID
		outputDir = reOut // adopt the original run's output dir to read its result.json
	} else {
		// Mint the per-task API key here — in the same stack frame as the
		// defer — so that a startContainer failure still triggers revoke.
		// Previously the mint lived inside startContainer, meaning a failure
		// after minting would leak the key until its 48-hour expiry.
		// extraEnv carries the minted VORNIK_API_KEY override into startContainer
		// where it is merged last (after all other env building), ensuring it
		// wins over the static AgentLLMEnv value.
		extraEnv := make(map[string]string)
		// Dynamic per-role tool budget: scale the role's static
		// VORNIK_MAX_TOOL_ITERATIONS by the planner's complexity tier when
		// tool_budget is enabled. Ephemeral path only — warm roles return
		// above before extraEnv exists, so they run on their static budget
		// (LLD §8). Autonomy/delegation/checkpoint tasks are held to the
		// tighter autonomy ceiling; only operator-initiated tasks get the
		// full factor.
		budgetTier := ""
		if opts != nil {
			budgetTier = opts.ComplexityTier
		}
		// Slice-4 active budget consumer: on the absent-verdict path, when the
		// gate is on and the budget resolver is wired, look up the learned tier
		// for this (project, role) pair. An explicit planner verdict always wins
		// — we only fill the gap when budgetTier is empty (LLD §7).
		// Nil resolver means "no learned tier" (Community path, or EE not yet
		// wired) — falls back to the default budget, no panic.
		if budgetTier == "" && e.instinctToolBudget && e.instinctBudgetResolver != nil {
			// minConf is an intentional v1 constant (== instinct active_confidence
			// default), NOT a config knob — LLD §7 defers per-knob config to "if a
			// need appears" (the deadDays-style YAGNI call). Promote to
			// instinct.consumers.tool_budget_min_confidence only when tuning is
			// actually needed. (Companion review 2026-06-21, finding 7.)
			const minConf = 0.6
			if ltr, ok := e.instinctBudgetResolver.LearnedTier(ctx, task.ProjectID, step.Role, minConf); ok {
				budgetTier = ltr.Tier
				e.logger.Debug().
					Str("execution_id", execution.ID).
					Str("role", step.Role).
					Str("learned_tier", budgetTier).
					Str("instinct_id", ltr.InstinctID).
					Msg("tool_budget: instinct active consumer supplied learned tier (absent-verdict path)")
				// Record the application row — best-effort; errors are logged
				// but never block the step. Result is "ignored" at apply time;
				// the feedback loop can grade it later when enabled (LLD §7).
				e.recordLearnedBudgetApplication(ctx, task, execution, stepID, ltr.InstinctID)
			}
		}
		// Stamp the tier on the outcome row for every ephemeral agent step,
		// regardless of whether the tool-budget feature is enabled (LLD §4).
		// When a learned tier was applied, stamp it so the extractor mines it.
		agentStamp.ComplexityTier = budgetTier
		// Item 5 (2026-07-18): resolve the ORIGIN creation source through the
		// checkpoint chain so an operator task keeps operator budget headroom on
		// a checkpoint-retry (not the tighter autonomy cap). Coupled with the
		// step-timeout twin in workflow.go via the same helper.
		autonomousTask := e.budgetAutonomous(ctx, task)
		// GitHub #951: the task's starting commit, so the tester can check the
		// task kept the public API it started with. Not applicable without a
		// worktree; a git failure is logged, since the check would otherwise
		// vanish for this run without a trace.
		if plan != nil && plan.worktreeDir != "" {
			if base, berr := taskBaseCommit(ctx, projectRootFromWorktree(plan.worktreeDir), task.ID); berr != nil {
				e.logger.Warn().Err(berr).Str("execution_id", execution.ID).Str("step", stepID).
					Msg("task base commit: not computed; the tester's API check is skipped for this step")
			} else if base != "" {
				extraEnv["VORNIK_TASK_BASE_COMMIT"] = base
			}
		}
		if eff, inject := stepToolBudget(step.MaxToolIterations, roleConfig, toolbudget.Tier(budgetTier),
			autonomousTask, e.config.ToolBudget); inject {
			extraEnv["VORNIK_MAX_TOOL_ITERATIONS"] = strconv.Itoa(eff)
			e.metrics.RecordToolBudgetResolved(step.Role, budgetTier)
			e.logger.Debug().
				Str("execution_id", execution.ID).
				Str("role", step.Role).
				Str("tier", budgetTier).
				Int("base", roleToolBudgetBase(roleConfig)).
				Int("effective", eff).
				Bool("autonomous", autonomousTask).
				Msg("tool_budget: scaled VORNIK_MAX_TOOL_ITERATIONS")
			// Stamp the resolved effective budget on the outcome row so the
			// budget-instinct extractor can mine over/under-provisioning as
			// a pure function over outcome rows (migration 106, LLD §4).
			agentStamp.EffectiveToolBudget = &eff
		}
		// Couple the per-call LLM timeout to THIS step's effective
		// wall-clock so a single LLM call can never outlive the step that
		// contains it (the 2026-06-18 IBKR "podman wait timed out"
		// incident: the agent's 300s/call default exceeded review_risk's
		// 240s step, so one slow upstream call outlived the step and the
		// container was killed mid-call). This per-step override wins over
		// the static global agent_llm.timeout in AgentLLMEnv because
		// extraEnv is merged last. Safe by construction for every workflow,
		// regardless of config.
		var llmCeiling time.Duration
		if e.config.AgentLLMEnv != nil {
			if s := e.config.AgentLLMEnv["VORNIK_LLM_TIMEOUT"]; s != "" {
				if n, convErr := strconv.Atoi(s); convErr == nil && n > 0 {
					llmCeiling = time.Duration(n) * time.Second
				}
			}
		}
		if llmTO := perCallTimeoutForStep(timeout, llmCeiling); llmTO > 0 {
			extraEnv["VORNIK_LLM_TIMEOUT"] = strconv.Itoa(int(llmTO.Seconds()))
			if timeout > 0 && llmCeiling >= timeout {
				// Tier-1 loud guard: the operator's global ceiling would
				// itself have outlived this step. The coupling clamped it,
				// but surface the misconfiguration so it gets fixed.
				e.logger.Warn().
					Str("execution_id", execution.ID).
					Str("role", step.Role).
					Dur("agent_llm_timeout", llmCeiling).
					Dur("step_timeout", timeout).
					Dur("clamped_to", llmTO).
					Msg("agent_llm.timeout >= step timeout: a single LLM call could outlive the step; clamped per-step. Lower agent_llm.timeout below the smallest step timeout.")
			}
		}
		// Same invariant for run_shell: the agent enforces VORNIK_SHELL_TIMEOUT
		// via `timeout "$SHELL_TIMEOUT"` (entrypoint.sh), defaulting to 300s
		// and never injected by the daemon — so one shell command could
		// outlive any step <300s, the latent sibling of the LLM bug above.
		// Couple it per-step below the step budget too.
		if shellTO := perCallTimeoutForStep(timeout, defaultAgentShellTimeout); shellTO > 0 {
			extraEnv["VORNIK_SHELL_TIMEOUT"] = strconv.Itoa(int(shellTO.Seconds()))
		}
		// A decide step calls no model and runs branch-written code: no key
		// (collaborative-steps design §2.2, #606); startContainer scrubs the
		// rest of its environment.
		if opts != nil && opts.Decide != nil {
			extraEnv[decideModeEnv] = decideModeValue
		}
		minted, keyErr := false, error(nil)
		if opts == nil || opts.Decide == nil {
			minted, keyErr = e.injectPerTaskKey(ctx, task.ProjectID, task.ID, extraEnv)
		}
		if keyErr != nil {
			// GitHub #352: never start an agent on the static (possibly
			// upstream) credential. Retried like any infrastructure error.
			return "", nil, keyErr
		}
		if minted {
			// Register revoke immediately after a successful mint so the
			// defer fires on both success and failure paths of startContainer
			// and everything that follows.
			defer e.revokeTaskKey(task.ID)
		} else if isReplay {
			// Replay side-effect enforcement binds provenance to the
			// per-task key. Falling back to a shared static key would let a
			// replay omit/spoof X-Task-ID and reach real MCP side effects.
			return "", nil, fmt.Errorf("counterfactual replay requires a per-task API key")
		}
		// GitHub outbound token — ephemeral path (the dev-swarm default, incl.
		// github-classifier). Mirrors the warm path; shared helper so they can't
		// drift (incident 2026-06-13: only the warm path was wired, so ephemeral
		// agents hit "gh: not logged into any GitHub hosts").
		e.injectGitHubToken(ctx, extraEnv, plan.project)
		// Dependency mounts are resolved HERE, not inside startContainer, so a
		// refusal (not installed, installed for another image) fails the step
		// without being marked retryable: retrying cannot install anything.
		depMounts, depErr := e.dependencyMounts(task, plan, roleConfig.Runtime.Image)
		if depErr != nil {
			return "", nil, &containerNotStartedError{err: fmt.Errorf("project dependencies: %w", depErr)}
		}
		containerID, err = e.startContainer(ctx, task, execution.ID, roleConfig.Runtime.Image, step.Role, inputDir, outputDir, workspaceDir, roleConfig, plan.worktreeDir, timeout, extraEnv, depMounts)
		if err != nil {
			return "", nil, markRetryable(&containerNotStartedError{err: fmt.Errorf("failed to start container: %w", err), runtimeStart: true})
		}
		// Record the in-flight container so a daemon crash before this step's
		// result is processed can re-attach to it on recovery instead of
		// re-running the step (which would duplicate side effects). Cleared
		// implicitly when the workflow loop's next saveCheckpoint overwrites
		// the snapshot from its in-memory state (which carries no in-flight).
		e.markStepInFlight(ctx, execution, stepID, containerID, tempRoot)
	}
	agentStamp.AgentImageID = e.observeAgentImageID(ctx, containerID)

	exitCode, err := e.waitForCompletion(ctx, containerID, timeout)
	if err != nil {
		// Cleanup must run on a context that survives parent
		// cancellation. Same ctx that just returned ctx.Err() will
		// make exec.CommandContext fail immediately on
		// `podman stop` / `podman rm`, so the container keeps running
		// while the deferred os.RemoveAll(tempRoot) at function exit
		// rm-rf's the bind-mounted workspace under it. The agent then
		// observes /app/workspace/* vanishing mid-iteration and
		// either crashes ("INVALID_JSON" from a 0-byte request) or
		// writes an emergency result.json into a non-existent dir.
		// Use force-remove on a fresh background context so the rm
		// is synchronous and the mount is released before the defer
		// fires.
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = e.runtime.RemoveContainer(cleanupCtx, containerID, true)
		cleanupCancel()
		return "", nil, markRetryable(agentWaitError(ctx, stepID, err))
	}
	// Always persist artifacts, even on failure — the step's
	// {step}-response.md contains diagnostic output. stepStart +
	// preStepArtifactSnapshot together gate the project-persisted
	// tree walk so stale artifacts from prior tasks aren't
	// re-registered as this step's. The snapshot is the
	// load-bearing half (mtime is unreliable across worktree
	// checkouts); stepStart is kept as a cheap pre-filter.
	stepOutputs, _ := e.persistArtifacts(persistence.WithArtifactStep(ctx, stepID), execution.ID, task.ProjectID, task.ID, workspaceDir, effectiveProjectDir, stepStart, preStepArtifactSnapshot)
	// Hand the harvested store-backed outputs to the workflow loop so
	// the next step's ephemeral container can re-stage them (task e9a5).
	plan.stepOutputArtifacts = stepOutputs

	// The step's first model input, if the container wrote it (step-prompt
	// persistence design §3). Present or absent, never an error: an image
	// predating the contract writes no file. Read here, beside result.json,
	// from the same output mount and under the same trust boundary; persisted
	// when the outcome row is recorded.
	agentStamp.StepPrompt = readStepPromptFile(filepath.Join(outputDir, stepPromptFileName), &e.logger, execution.ID, stepID)

	// Read result.json once — used for both audit and status checks.
	resultPath := filepath.Join(outputDir, "result.json")
	resultBytes, readErr := os.ReadFile(resultPath)
	e.logger.Debug().
		Str("execution_id", execution.ID).
		Str("step", stepID).
		Int("exit_code", exitCode).
		Int("result_bytes", len(resultBytes)).
		Err(readErr).
		Msg("audit: read result.json")

	// Secret-leak scan on the agent's primary output channel.
	// Default action (Redact) substitutes findings with a typed
	// marker before the bytes go anywhere downstream — persisted
	// to the executions table, copied to artifacts, surfaced in
	// the dashboard, forwarded to Telegram. The original file on
	// disk is left intact (the worktree is ephemeral) so an
	// operator debugging a failed run can still see what the
	// agent actually produced. Detect-mode (operator override)
	// logs without modifying. Block-mode (Phase 2) returns a
	// sentinel error so the step fails with SECRET_LEAK class
	// while the redacted body still flows through audit.
	// VALIDATE BEFORE REDACT. rawResultBytes is what the agent actually wrote;
	// resultBytes is the redacted form. The split exists because redaction is a
	// raw byte-span replacement (secrets.Redact) with no JSON awareness: a span
	// covering a quoted token's quotes leaves a bare token where a string belongs
	// and the payload stops parsing. Every structural read then fails at once —
	// validateRequiredOutputKeys reports EVERY required key as missing because
	// normalizedResultPayload errored, and the usage/tool-audit parsers give up
	// too, landing tool_calls_used NULL.
	//
	// Measured 2026-08-20: all 10 of 10 schema violations in bench arm 7 had a
	// result_json redaction recorded (historically 120 of 180). The control makes
	// it causal rather than correlated — 6 of 9 PASSING rungs were also redacted,
	// so redaction is fatal only when the splice lands where it breaks the JSON.
	// The trigger is ordinary agent output: case ids, commit SHAs, generated
	// identifiers. The failure was reported as the model's, on a metric named
	// model_schema_violation_rate.
	//
	// WHICH BYTES GO WHERE, and why this costs no confidentiality:
	//
	//   rawResultBytes — reads whose output is structure or numbers, never
	//     persisted content: validateRequiredOutputKeys (returns key NAMES from
	//     the role config), recordLLMUsageFromResult (integers only), and
	//     persistToolAuditFromResult (each entry is independently redacted by
	//     the auditredact repository decorator before it is stored).
	//
	//   resultBytes — anything whose parsed value is persisted or forwarded.
	//     Above all the agent's own `message`, which becomes agentError, reaches
	//     the executions table, the dashboard, Telegram, and downstream prompts.
	//     That must never be built from the raw bytes.
	//
	// Redaction is unchanged: same detector, same action resolution, same audit
	// rows. Only the reads that cannot leak are moved ahead of it.
	rawResultBytes := resultBytes
	var secretLeakErr error
	resultBytes, secretLeakErr = e.scanResultForSecrets(ctx, task, execution, stepID, resultBytes)
	// The boundary file on the way out — the redacted form, and whole even
	// when it will not parse: that is the case where keeping it has value.
	agentStamp.StepIO.Result = resultBytes

	// Persist tool audit entries regardless of exit code. The degenerate-
	// loop detail is captured into a closure variable that the defer
	// reads — see the defer at the top of this function.
	// rawResultBytes here, not resultBytes: both of these parse structure that
	// redaction can destroy, and neither persists unredacted content. Tool-audit
	// entries are redacted individually at the repository seam before
	// storage, and the usage reader takes integers only. Parsing the redacted
	// form is what nulled tool_calls_used on every corrupted result.
	if len(rawResultBytes) > 0 {
		var toolCount int
		var stepTaint taintlineage.StepTaint
		toolCount, degenerateLoopDetail, stepTaint = e.persistToolAuditFromResult(ctx, task, execution, stepID, rawResultBytes)
		if toolCount > 0 {
			agentStamp.ToolCallsUsed = &toolCount
		}
		taintStampVal = e.taintStampFromStep(stepTaint)
		e.recordLLMUsageFromResult(ctx, task, execution, stepID, step.Role, effectiveModel, rawResultBytes)
		e.stampMemoryPeak(&agentStamp, rawResultBytes, step.Role, execution.ID, stepID)
		agentStamp.TestVerdict = testVerdictFromResult(rawResultBytes)
	} else {
		e.logger.Warn().Str("execution_id", execution.ID).Str("step", stepID).
			Msg("audit: result.json is empty or missing — no audit entries")
	}

	// Trust result.json status field over exit code.
	var agentError string
	// agentCrashed: the agent reported nothing and the container exited
	// non-zero (the exit-code fallback below). Classified RUNTIME_ERROR from
	// the type, never from the log tail (permanent-failure design §9.2 M3).
	agentCrashed := false
	// agentStop: the agent-recorded stop that IS this failure's cause, carried
	// on the error so the task class comes from it (permanent-failure design
	// §10). Set only below, on the two paths where that holds.
	agentStop := ""
	// Block-mode secret-leak takes precedence over the agent's own
	// COMPLETED/FAILED self-report: even a successful task whose
	// output contained credentials must surface as a SECRET_LEAK
	// failure so operators see it. The classifier matches the
	// "secret_leak:" prefix to TaskFailureClassSecretLeak.
	if secretLeakErr != nil {
		agentError = secretLeakErr.Error()
	}
	if len(resultBytes) > 0 {
		var resultStatus struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		}
		agentOutcome, agentOutcomeDetail := agentQualityOutcome(resultBytes)
		if json.Unmarshal(resultBytes, &resultStatus) == nil {
			if agentError == "" && resultStatus.Status == "FAILED" {
				agentError = "agent reported FAILED status: " + resultStatus.Message
				agentStop = agentOutcome
				if agentStop == "" {
					agentStop = agentDiagnosticStop(resultBytes)
				}
			}
			// Agent-emitted outcome override. Clean exit
			// (status=COMPLETED), but the agent chose to stop early for
			// a budget guard and the per-step quality row needs to
			// reflect that instead of being terminal-swept to OK.
			switch agentOutcome {
			case string(stepoutcome.BudgetTripwire):
				budgetTripwireDetail = agentOutcomeDetail
				if budgetTripwireDetail == "" {
					budgetTripwireDetail = "agent self-aborted on budget tripwire (no detail provided)"
				}
			case string(stepoutcome.PromptTokenBudget):
				promptTokenBudgetDetail = agentOutcomeDetail
				if promptTokenBudgetDetail == "" {
					promptTokenBudgetDetail = "agent self-finalized on prompt-token budget (no detail provided)"
				}
			case string(stepoutcome.IterationExhausted):
				// The agent hit its tool-call cap and answered on a forced
				// tool-free turn rather than dying with no output at all.
				// Clean exit so the workflow does not take a failure
				// transition, but the quality row must still record the
				// exhaustion — 14 of 47 failed steps in the 2026-08-16 ctx32k
				// arm were iteration caps, every one sitting exactly at its
				// budget, and before this they produced nothing judgeable.
				iterationCapDetail = agentOutcomeDetail
				if iterationCapDetail == "" {
					iterationCapDetail = "agent self-finalized on the tool iteration cap (no detail provided)"
				}
			}
		}
	}

	// Fall back to exit code if status wasn't explicitly FAILED but code is non-zero.
	if agentError == "" && exitCode != 0 {
		agentError = fmt.Sprintf("container exited with code %d", exitCode)
		if len(resultBytes) > 0 {
			agentError = string(resultBytes)
		} else {
			agentCrashed = true
		}
	}

	// Output-shape contract: if the role declares requiredOutputKeys,
	// enforce them before treating the step as successful. Malformed
	// output ("status": undefined, missing "approved") has historically
	// slipped past gates and produced "completed with empty fields"
	// task records. Fail loud here instead, with a message the
	// failure classifier maps to INVALID_OUTPUT so S2 dashboards and
	// retry policy see the correct class.
	// rawResultBytes: this is a STRUCTURAL check on what the agent wrote, and its
	// output is the list of key names from the role's own config — no payload
	// content is persisted by it. Running it on the redacted form made it report
	// every required key missing whenever redaction broke the JSON, which is the
	// misattribution documented at the scan above and pinned by
	// TestValidateRequiredOutputKeys_rawPassesWhereRedactedFails.
	if agentError == "" && len(rawResultBytes) > 0 {
		// D6: enum enforcement joins this check. The enum half walks
		// opts.EffectiveSchema — the schema the model was handed, which for a
		// pinned_case_validation verifier carries the producer's ids and is
		// nil on a recovery hop; the required-keys half is unaffected by it.
		required, effective := outputContract(contractRole.RequiredOutputKeys, opts)
		if msg := e.checkOutputContract(rawResultBytes, step.Role, required, effective); msg != "" {
			// A result the agent cut short on its own stop (a budget tripwire,
			// the iteration cap) leads with that cause and carries it, so the
			// task class comes from the stop (GitHub #984).
			var stop string
			agentError, stop = requiredKeysContractError(msg, rawResultBytes)
			if stop != "" { // never erase a stop recorded earlier (review 6bfb F1)
				agentStop = stop
			}
		}
	}

	// The step-outcome point (pipeline_points.go): eight participants in the
	// order the design pins, run only when no earlier check already failed
	// the step — exactly as each of them used to test agentError first.
	// PostStepHEAD is sampled here, before the chain, rather than between
	// the claimed-files and role-claims checks as it used to be; nothing
	// between the two points touches the worktree. plan is non-nil on this
	// path (it was dereferenced when the artifacts were harvested above).
	postStepHEAD := ""
	if plan.worktreeDir != "" {
		postStepHEAD = gitHEAD(ctx, plan.worktreeDir)
	}
	so := &StepOutcome{
		Task: task, Execution: execution, Step: &step, StepID: stepID, RoleConfig: contractRole,
		ResultBytes: resultBytes, RawResultBytes: rawResultBytes,
		WorkspaceDir: workspaceDir, ProjectDir: effectiveProjectDir, StepStart: stepStart,
		PreStepHEAD: preStepHEAD, PostStepHEAD: postStepHEAD,
	}
	var verdict pipeline.Verdict
	if agentError == "" {
		verdict = e.stepOutcomePoint().Run(ctx, so)
		hallucinationSignalsBlob = so.HallucinationSignals
		hallucinationDetail = so.HallucinationDetail
		resultBytes = so.ResultBytes
		if verdict.Refused && stepOutcomeExitTier[verdict.Participant] {
			agentError = verdict.Reason
			agentStop = so.CauseStop
		}
	}

	if agentError != "" {
		if logs, logErr := e.runtime.Logs(ctx, containerID, containerLogTailLines); logErr == nil && logs != "" {
			// Container logs frequently include shell output that
			// echoes env vars or curl auth headers — scan + redact
			// at read time so the failed-task UI doesn't display
			// the secret. The actual container log isn't modified;
			// only the bytes we surface to the operator.
			logs = string(e.scanContainerLogsForSecrets(ctx, execution, stepID, []byte(logs)))
			agentError += containerLogSection(logs)
		}
		if rmErr := removeContainerBounded(e.runtime, containerID, true); rmErr != nil {
			e.logger.Warn().Err(rmErr).Str("container_id", containerID).Msg("failed to remove container after agent failure")
		}
		if agentCrashed {
			return "", nil, newContainerCrashError(exitCode, agentError)
		}
		exitErr := newContainerExitError(exitCode, agentError)
		exitErr.agentStop = agentStop
		return "", nil, exitErr
	}

	if verdict.Refused {
		if rmErr := removeContainerBounded(e.runtime, containerID, true); rmErr != nil {
			e.logger.Warn().Err(rmErr).Str("container_id", containerID).Msg(stepOutcomeRemoveMsg[verdict.Participant])
		}
		return "", nil, so.Err
	}

	// Clean up the container immediately — we've read result.json and
	// persisted artifacts. Leaving it running leaks resources across
	// multi-step workflows (prior steps' containers were never removed).
	_ = removeContainerBounded(e.runtime, containerID, false)

	return containerID, resultBytes, nil
}

// observeAgentImageID reads the immutable image identity from the container
// that actually runs the step. Configured tags are mutable intent and are
// deliberately rejected as provenance.
func (e *Executor) observeAgentImageID(ctx context.Context, containerID string) string {
	if e == nil || e.runtime == nil || containerID == "" {
		return ""
	}
	container, err := e.runtime.InspectContainer(ctx, containerID)
	if err != nil || container == nil {
		return ""
	}
	imageID := strings.TrimSpace(container.Image)

	// PODMAN RETURNS A BARE 64-HEX ID, not a "sha256:"-prefixed one — verified
	// on podman 5.8.4, 2026-08-29. Requiring the prefix therefore discarded a
	// good id on EVERY container: a full 30-task arm produced 162 outcome rows
	// with no image id, every arm key was PARTIAL, and `bench agent rollup`
	// refused to merge a completed run. The provenance axis had never worked.
	//
	// Both forms are accepted and normalised to the prefixed one, because the
	// stored value is compared across runs and two spellings of the same id
	// would read as two different images.
	imageID = strings.TrimPrefix(imageID, "sha256:")
	if !isHexImageID(imageID) {
		// A tag ("ghcr.io/...:bench") is mutable intent, not provenance, and a
		// short hex string is not an id. Neither is evidence.
		return ""
	}
	return "sha256:" + imageID
}

// isHexImageID reports whether s is a full-length hex container image id.
//
// Length is checked, not just the alphabet: "abc123" is hex and is not an image
// id, and padding or accepting it would invent provenance from a fragment.
func isHexImageID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// extractProseFromResult pulls model-authored prose out of an
// agent's result.json, ignoring structured fields that carry
// nested tool-call serialisations (which cause false-positive
// hallucination signals when scanned naively). Concatenates
// every recognised string-valued prose field plus the entries
// of any output_text / final_text array. Returns an empty
// string when the JSON doesn't parse or contains no
// prose-bearing field — caller treats that as "nothing to
// scan", not "everything to scan", so a malformed result.json
// degrades to no-op rather than to an unbounded noise burst.
func extractProseFromResult(resultBytes []byte) string {
	if len(resultBytes) == 0 {
		return ""
	}
	var p map[string]any
	if err := json.Unmarshal(resultBytes, &p); err != nil {
		return ""
	}
	// Every key here is a known model-authored prose field. The
	// list errs on the side of inclusion: a field this code
	// hasn't seen yet won't be scanned, which means it can't
	// produce false positives but also means a future role with
	// a novel field name is invisible to the detector. That
	// trade-off favours precision over recall in the v1 detector.
	proseKeys := []string{
		"message", "summary", "output", "final_answer",
		"final_text", "answer", "response", "explanation",
		"notes", "reasoning",
	}
	var b strings.Builder
	for _, k := range proseKeys {
		if v, ok := p[k]; ok {
			appendString(&b, v)
		}
	}
	return b.String()
}

// appendString writes v into b when v is a string, or
// recursively writes string entries when v is an array of
// strings. Other types are skipped — we don't unmarshal
// arbitrary nested values because that's exactly the trap that
// produced v1's tool-history false positives.
func appendString(b *strings.Builder, v any) {
	switch s := v.(type) {
	case string:
		if s != "" {
			b.WriteString(s)
			b.WriteString("\n")
		}
	case []any:
		for _, e := range s {
			if str, ok := e.(string); ok && str != "" {
				b.WriteString(str)
				b.WriteString("\n")
			}
		}
	}
}

// extractTaskType pulls the task type out of the payload JSON.
// Tasks store their operator-meaningful type ("research",
// "feature", "bug-fix") inside the payload's "taskType" field
// rather than as a top-level column on the row, so this scans
// for it. Returns "" when the payload is missing/unparseable —
// verifiers with WhenTaskType filters skip the row in that case.
func extractTaskType(task *persistence.Task) string {
	if task == nil || len(task.Payload) == 0 {
		return ""
	}
	var p map[string]any
	if err := json.Unmarshal(task.Payload, &p); err != nil {
		return ""
	}
	if t, ok := p["taskType"].(string); ok {
		return t
	}
	return ""
}

// runVerifiers loads the project's Phase 2 verifier list and
// runs each applicable one against the step's actual output.
// Returns nil on pass (no verifiers configured, or all passed),
// and a multi-violation error on fail. The error message lists
// every violation so the operator's retry message has the full
// picture, not just the first failure.
//
// projectDir is the absolute host path to the task's project workspace
// root (effectiveProjectDir from the call site — worktree path or
// ProjectWorkspacePath/<projectID>). Passed through to verifier.Input so
// file-backed verifiers like cv_claims_grounded can read workspace files
// (e.g. .autonomy/RESUME.md) without inline duplication. Empty string is
// safe: verifiers that need it will abstain when it is absent.
// filterTradingFloor applies the scorecard_floor SOFT-DROP to an agent step's
// result (design 2026-07-25-scorecard-floor-soft-drop): floor-failing OPEN
// proposals are dropped so a no-qualifying-candidate tick NO_ACTIONs instead of
// hard-failing the step; integrity violations (protected-symbol close, unknown
// action, unparseable proposal) return an error that fails the step. Self-gated:
// a no-op for non-trading projects (no watchlist) or when the floor flags are
// off, and — via FilterTradingProposals — for step outputs with no proposals[]
// (risk-officer/executor steps), so it can run on every agent step safely.
func (e *Executor) filterTradingFloor(task *persistence.Task, resultBytes []byte) ([]byte, error) {
	if e.workflows == nil {
		return resultBytes, nil
	}
	proj, ok := e.workflows.(interface {
		GetProject(string) *registry.Project
	})
	if !ok {
		return resultBytes, nil
	}
	p := proj.GetProject(task.ProjectID)
	if p == nil || len(p.Trading.Watchlist) == 0 {
		return resultBytes, nil
	}
	fc := &verifier.TradingFloorConfig{
		ScorecardEnabled:   p.Trading.Scorecard.Enabled,
		RegimeEnabled:      p.Trading.Regime.Enabled,
		MinEntryTotal:      p.Trading.Scorecard.MinEntryTotal,
		BlockLongInRiskOff: p.Trading.Regime.BlockLongInRiskOff,
		BlockLongAtScore:   p.Trading.Regime.LongBlockScore(),
		StaleBehavior:      p.Trading.Regime.StaleBehavior,
		MinComponentCount:  p.Trading.Regime.MinComponentCount,
		ProtectedSymbols:   p.Trading.ProtectedSymbols,
	}
	return verifier.FilterTradingProposals(resultBytes, fc)
}

func (e *Executor) runVerifiers(ctx context.Context, task *persistence.Task, execution *persistence.Execution, stepID string, resultBytes []byte, projectDir string) error {
	if e.workflows == nil {
		return nil
	}
	proj, ok := e.workflows.(interface {
		GetProject(string) *registry.Project
	})
	if !ok {
		return nil
	}
	p := proj.GetProject(task.ProjectID)
	if p == nil || len(p.Verifiers) == 0 {
		return nil
	}

	cfgs, skipped := verifier.ConfigsFromMaps(p.Verifiers)
	if skipped > 0 {
		e.logger.Warn().
			Str("project", task.ProjectID).
			Int("skipped", skipped).
			Msg("verifier: dropped malformed config entries")
	}
	if len(cfgs) == 0 {
		return nil
	}

	in := e.buildVerifierInput(ctx, task, execution, stepID, resultBytes, projectDir, p)

	violations := verifier.RunAll(ctx, cfgs, in)
	if len(violations) == 0 {
		return nil
	}

	// Partition by severity. Warn-tier violations surface in the
	// log but don't abort the step — they're advisory signals that
	// let the operator see a problem (e.g. a single scraper block
	// in a 30-fetch research run) without burning a retry on what
	// the rest of the workflow can absorb. Fail-tier is the
	// historical zero-tolerance behaviour.
	var (
		failMsgs    []string
		warnMsgs    []string
		hasTerminal bool
		blockedURLs []verifier.BlockedURL
	)
	for _, v := range violations {
		if v.Severity == verifier.SeverityWarn {
			warnMsgs = append(warnMsgs, v.Error())
			continue
		}
		failMsgs = append(failMsgs, v.Error())
		if v.Terminal {
			hasTerminal = true
		}
		// Aggregate permanent blocks across all failing verifiers so
		// the recovery step sees the full picture in one slice.
		// Transient blocks are intentionally dropped — they're
		// retried via the normal Terminal=true path.
		for _, b := range v.BlockedURLs {
			if b.Permanent {
				blockedURLs = append(blockedURLs, b)
			}
		}
	}
	if len(warnMsgs) > 0 {
		e.logger.Warn().
			Str("execution_id", execution.ID).
			Str("step", stepID).
			Int("warnings", len(warnMsgs)).
			Strs("details", warnMsgs).
			Msg("verifier: advisory violation(s) — step continues")
		// Persist warn-tier violations as a separate outcome row so
		// the soak panel + post-mortem can surface "step passed but
		// had N warnings" without operators having to grep journald.
		// Companion row, not a replacement for the producer's own
		// outcome — the unique index on (execution_id, step_id) only
		// guards pending_validation rows, so verifier_warn can coexist.
		e.recordWarnViolationsOutcome(ctx, task, execution, stepID, warnMsgs)
	}
	if len(failMsgs) == 0 {
		return nil
	}
	// Backstop: if any violation flagged a missing-pattern artifact,
	// write a stub artifact carrying the audit summary so the next
	// adaptive-routing iteration (or the post-mortem) sees what
	// actually happened. The stub doesn't change THIS iteration's
	// verdict — the step still fails — but it closes the "agent
	// silently dropped the file" gap that costs operators triage
	// time. Idempotent: a stub already on disk is skipped.
	e.writeBackstopArtifacts(ctx, task, execution, stepID, cfgs, in, violations)

	e.logger.Warn().
		Str("execution_id", execution.ID).
		Str("step", stepID).
		Bool("terminal", hasTerminal).
		Int("violations", len(failMsgs)).
		Int("permanent_blocks", len(blockedURLs)).
		Strs("details", failMsgs).
		Msg("verifier: blocking step on outcome-verifier violation(s)")
	return joinVerifierErrorsWithBlocks(failMsgs, hasTerminal, blockedURLs)
}

// buildVerifierInput assembles the verifier.Input snapshot for a single step.
// Extracted from runVerifiers to keep that function's cognitive complexity
// within the project's gocognit limit. Best-effort: DB errors leave the
// relevant slices nil (verifiers fall through rather than block on infra
// flakiness).
func (e *Executor) buildVerifierInput(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	stepID string,
	resultBytes []byte,
	projectDir string,
	p *registry.Project,
) verifier.Input {
	in := verifier.Input{
		ResultJSON:     resultBytes,
		TaskType:       extractTaskType(task),
		StepID:         stepID,
		CreationSource: string(task.CreationSource),
		ProjectDir:     projectDir,
	}
	// Trading projects expose their watchlist to the verifier
	// engine so the proposals_match_watchlist verifier can reject
	// strategist hallucinations (model invents a ticker not on the
	// watchlist). Nil/empty for non-trading projects, which makes
	// the verifier a clean no-op there.
	if len(p.Trading.Watchlist) > 0 {
		in.WatchlistAllowList = p.Trading.Watchlist
		// Deterministic SMA(50) for any long-open proposals, so the
		// entry_gate_consistent verifier can re-check the trend floor
		// the strategist's prose claimed but may have fabricated
		// (2026-06-12 NVDA whipsaw). No-op (nil) when there are no
		// open proposals, which is the common case per tick.
		in.EntryGateIndicators = e.entryGateIndicators(ctx, p, resultBytes)
		// Project the scorecard/regime entry-floor config so the
		// scorecard_floor verifier can enforce the code-side floor on
		// OPEN proposals and refuse EXIT-class actions on protected
		// symbols. Inert unless both gate flags are enabled (soak gate).
		in.TradingFloor = &verifier.TradingFloorConfig{
			ScorecardEnabled:   p.Trading.Scorecard.Enabled,
			RegimeEnabled:      p.Trading.Regime.Enabled,
			MinEntryTotal:      p.Trading.Scorecard.MinEntryTotal,
			BlockLongInRiskOff: p.Trading.Regime.BlockLongInRiskOff,
			BlockLongAtScore:   p.Trading.Regime.LongBlockScore(),
			StaleBehavior:      p.Trading.Regime.StaleBehavior,
			MinComponentCount:  p.Trading.Regime.MinComponentCount,
			ProtectedSymbols:   p.Trading.ProtectedSymbols,
		}
	}
	if e.auditRepo != nil && execution.ID != "" {
		execID := execution.ID
		// Step-scoping the audit (2026-05-26): without filter.StepID,
		// the recover step inherits the failed research step's audit
		// rows and re-fails the same verifier with the same numbers
		// (the "lead planning failed: 4/18 fetch(es) blocked" pattern
		// observed on T-87bf). Each step's verifier must only see
		// THAT step's tool calls.
		filter := persistence.ToolAuditFilter{
			ExecutionID: &execID,
			PageSize:    500,
		}
		if stepID != "" {
			sid := stepID
			filter.StepID = &sid
		}
		entries, err := e.auditRepo.List(ctx, filter)
		if err != nil {
			e.logger.Warn().Err(err).Str("execution_id", execID).Str("step", stepID).Msg("verifier: tool_audit fetch failed; running with empty audit")
		} else {
			in.AuditEntries = entries
		}
	}
	if e.artifactRepo != nil && task.ID != "" {
		tID := task.ID
		arts, err := e.artifactRepo.List(ctx, persistence.ArtifactFilter{
			TaskID:   &tID,
			PageSize: 100,
		})
		if err != nil {
			e.logger.Warn().Err(err).Str("task_id", tID).Msg("verifier: artifact fetch failed; running with empty list")
		} else {
			in.Artifacts = arts
		}
	}
	return in
}

// joinVerifierErrors builds the step-failure error for runVerifiers.
// Pulled out as a pure function so the terminal-wrap decision is
// trivially testable without a real executor + verifier stack.
//
// When any violation is terminal, the joined error is wrapped in a
// TerminalVerifierError so workflow.go can detect it via errors.As
// and skip the step.OnFail retry without parsing the message. The
// human-readable surface (used by log lines and the post-mortem
// trail) is identical either way; only the type changes.
func joinVerifierErrors(failMsgs []string, hasTerminal bool) error {
	return joinVerifierErrorsWithBlocks(failMsgs, hasTerminal, nil)
}

// joinVerifierErrorsWithBlocks is the BlockedURL-aware variant. When
// the violations carry permanent-block URLs and Terminal=false, the
// returned error wraps in *RecoverableVerifierError so the executor's
// on_fail path can extract the URLs and forward them to the recovery
// step (typically a lead checkpoint proposing alternative sources).
// Empty blockedURLs falls through to the plain joinVerifierErrors
// behaviour.
func joinVerifierErrorsWithBlocks(failMsgs []string, hasTerminal bool, blockedURLs []verifier.BlockedURL) error {
	if len(failMsgs) == 0 {
		return nil
	}
	joined := fmt.Errorf("phase-2 verifier(s) failed: %s", strings.Join(failMsgs, "; "))
	if hasTerminal {
		return &TerminalVerifierError{Err: joined}
	}
	if len(blockedURLs) > 0 {
		return &RecoverableVerifierError{Err: joined, BlockedURLs: blockedURLs}
	}
	return joined
}

// RecoverableVerifierError marks a verifier failure that the
// executor's on_fail path can route to a recovery step instead of
// just failing the task. The BlockedURLs slice carries the permanent
// blocks (auth_required, captcha, paywall) so the recovery step's
// lead role can propose alternatives via a `decision` checkpoint
// without a separate audit-replay pass.
//
// The wrapping is parallel to TerminalVerifierError; the two are
// mutually exclusive at the joinVerifierErrors call site (Terminal
// short-circuits before this wrapping). Workflow.go uses errors.As
// to distinguish.
type RecoverableVerifierError struct {
	Err         error
	BlockedURLs []verifier.BlockedURL
}

func (e *RecoverableVerifierError) Error() string {
	if e == nil || e.Err == nil {
		return "recoverable verifier failure"
	}
	return e.Err.Error()
}

func (e *RecoverableVerifierError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// TerminalVerifierError marks a verifier failure that the adaptive
// routing loop must not retry. workflow.go checks `errors.As` on this
// type and exits the loop with the wrapped error instead of routing
// to step.OnFail. See verifier.Violation.Terminal for the per-impl
// signal that bubbles up.
type TerminalVerifierError struct {
	Err error
}

func (e *TerminalVerifierError) Error() string {
	if e == nil || e.Err == nil {
		return "terminal verifier failure"
	}
	return e.Err.Error()
}

func (e *TerminalVerifierError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// recordWarnViolationsOutcome writes one execution_step_outcomes row
// of outcome=verifier_warn carrying the joined warn-tier verifier
// messages. Best-effort: a nil outcomeRepo or DB error is logged but
// never aborts the verifier flow — warn violations are advisory and
// must not block the step. Pulled out into its own helper so the
// runVerifiers path stays a thin orchestrator and the persistence
// shape is unit-testable without standing up the full executor.
func (e *Executor) recordWarnViolationsOutcome(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	stepID string,
	warnMsgs []string,
) {
	if e == nil || e.outcomeRepo == nil || len(warnMsgs) == 0 {
		return
	}
	if task == nil || execution == nil {
		return
	}
	detail := strings.Join(warnMsgs, "; ")
	row := &persistence.ExecutionStepOutcome{
		ID:          persistence.GenerateID("outc"),
		ProjectID:   task.ProjectID,
		TaskID:      task.ID,
		ExecutionID: execution.ID,
		StepID:      stepID,
		Outcome:     string(stepoutcome.VerifierWarn),
		ErrorClass:  "verifier_warn",
		ErrorDetail: truncateDetailPreservingEnds(detail, 2000),
		RecordedAt:  time.Now().UTC(),
	}
	finalized := time.Now().UTC()
	row.FinalizedAt = &finalized
	if e.watchdogOwnsStepRows(ctx, execution.ID, stepID, row.Outcome, row.ErrorClass) {
		return
	}
	if err := e.recordOutcomeRow(ctx, row); err != nil {
		e.logger.Warn().Err(err).
			Str("execution_id", execution.ID).
			Str("step", stepID).
			Int("warn_count", len(warnMsgs)).
			Msg("verifier_warn outcome: persist failed (advisory; step continues)")
	}
}

// isTerminalVerifierError reports whether err is (or wraps) a
// TerminalVerifierError. Tiny helper so workflow.go's "skip on_fail"
// branch reads as one boolean check and so the predicate is unit-
// testable without standing up the workflow loop.
func isTerminalVerifierError(err error) bool {
	if err == nil {
		return false
	}
	var t *TerminalVerifierError
	return errors.As(err, &t)
}

// runHallucinationDetector builds a step-scoped grounding context,
// runs the detector against the agent's result.json prose, and
// returns the marshalled signals + an error iff the detector
// chose to fail the step. The error string is what surfaces in
// the agent_step retry loop, so it deliberately mentions the
// claim type that tripped — operators reading retry warnings
// shouldn't have to open the UI to know what went wrong.
//
// Three return values:
//   - signalBlob: JSON-marshalled []Signal, persisted on the row
//     regardless of pass/fail so the UI can show ALL findings
//     (including warn-only ones that didn't block).
//   - hallucDetail: human-readable detail string for the outcome
//     row's error_detail, only set when the detector blocks.
//   - blockErr: non-nil iff signals contained High severity. The
//     caller wraps this and returns it so the existing retry
//     plumbing kicks in.
func (e *Executor) runHallucinationDetector(ctx context.Context, task *persistence.Task, execution *persistence.Execution, stepID string, resultBytes []byte) ([]byte, string, error) {
	if e.hallucinationDetector == nil || len(resultBytes) == 0 {
		return nil, "", nil
	}
	// Pull the agent's prose fields out of result.json. Scanning
	// raw JSON bytes was the v1 approach but produced massive
	// false-positive bursts: small models routinely embed a
	// stringified dump of their tool-call history inside their
	// own response prose, which means the result.json contains
	// double-escaped tool inputs/outputs. The URLs in those
	// nested dumps come out JSON-escaped (`https://x.com\\`)
	// while the audit holds them un-escaped, so the membership
	// check fails on every URL the agent ever fetched. Scoping
	// to declared prose fields (message / summary / output /
	// final_answer) leaves the actual model-authored narrative
	// while ignoring the embedded tool-history noise. If no
	// recognised field exists, we degrade to no-op rather than
	// risk the v1 noise.
	text := extractProseFromResult(resultBytes)
	if text == "" {
		// A skipped scan stores no signals, which reads as clean, so it is
		// counted by its reason: the result did not unmarshal as a JSON
		// object (extractProseFromResult's own parse), or it parsed with no
		// prose. The stored blob stays nil (GitHub #369,
		// outcome-quality-design §S8.11 row 16b).
		reason := hallucination.ScanSkippedNoProse
		var probe map[string]any
		if json.Unmarshal(resultBytes, &probe) != nil {
			reason = hallucination.ScanSkippedUnparseable
		}
		e.hallucinationMetrics.ObserveScanSkipped(task.ProjectID, reason)
		e.logger.Debug().
			Str("task_id", task.ID).
			Str("project_id", task.ProjectID).
			Str("step", stepID).
			Str("reason", reason).
			Msg("hallucination: detector scan skipped; no signals recorded")
		return nil, "", nil
	}

	gc, err := hallucination.BuildForStep(ctx, e.auditRepo, e.artifactRepo, execution.ID, task.ID)
	if err != nil {
		// Best-effort: log and run the detector on whatever
		// partial context loaded. False-positive risk on a partial
		// context is bounded — every rule no-ops when its
		// grounding source is empty.
		e.logger.Warn().
			Err(err).
			Str("execution_id", execution.ID).
			Str("step", stepID).
			Msg("hallucination: grounding-context build failed; running detector on partial context")
	}
	signals := e.hallucinationDetector.Scan(text, gc)
	e.hallucinationMetrics.ObserveSignals(task.ProjectID, signals)
	if len(signals) == 0 {
		return nil, "", nil
	}

	signalBlob, mErr := json.Marshal(signals)
	if mErr != nil {
		// Marshalling can't realistically fail here (Signal is
		// pure JSON-safe primitives) — log and proceed with no
		// blob so the outcome row still records the failure.
		e.logger.Warn().Err(mErr).Msg("hallucination: failed to marshal signals; persisting without blob")
		signalBlob = nil
	}

	if !e.hallucinationDetector.ShouldBlock(signals) {
		// Warn-level only: persist signals, don't block the step.
		e.logger.Info().
			Str("execution_id", execution.ID).
			Str("step", stepID).
			Int("signals", len(signals)).
			Str("highest_severity", string(hallucination.HighestSeverity(signals))).
			Msg("hallucination: warn-level signals recorded")
		return signalBlob, "", nil
	}

	// High severity: the step is failing. Build a one-line
	// summary for the error_detail column.
	var topClaims []string
	for _, s := range signals {
		if !s.Severity.Block() {
			continue
		}
		topClaims = append(topClaims, fmt.Sprintf("%s=%q", s.ClaimType, s.ClaimValue))
		if len(topClaims) >= 5 {
			break
		}
	}
	detail := fmt.Sprintf("hallucination detector found %d unsupported claim(s): %s", len(signals), strings.Join(topClaims, ", "))
	e.logger.Warn().
		Str("execution_id", execution.ID).
		Str("step", stepID).
		Int("signals", len(signals)).
		Strs("top_claims", topClaims).
		Msg("hallucination: blocking step on high-severity signal")
	return signalBlob, detail, errors.New(detail)
}

// errWarmIneligible sends a step to the ephemeral path.
var errWarmIneligible = errors.New("warm pool: step is not eligible for a pre-started container")

// executeWarmAgentStep runs a task on a warm container from the pool.
func (e *Executor) executeWarmAgentStep(ctx context.Context, task *persistence.Task, execution *persistence.Execution, plan *executionPlan, stepID string, roleConfig *registry.SwarmRole, inputData []byte, workspaceDir string, timeout time.Duration, stepStart time.Time, preStepArtifactSnapshot ArtifactDirSnapshot) (string, []byte, error) {
	// A warm container is started before its task, so it cannot carry the
	// project's dependency mounts: a project that declares dependencies runs
	// its warm roles on the ephemeral path (dependency provisioning §8.2).
	// The caller falls through to the ephemeral container on any error.
	if planDeclaresDependencies(plan) {
		return "", nil, errWarmIneligible
	}
	key := runtime.PoolKey{
		ProjectID: task.ProjectID,
		Role:      roleConfig.Name,
		Image:     roleConfig.Runtime.Image,
		// Per-role network policy keys the pool so a daemon-only warm
		// container is never reused for a host role (Step B).
		Network: runtime.NetworkMode(roleConfig.Runtime.Network),
	}

	// Build per-role env overrides so warm containers get the correct model and limits.
	roleEnv := make(map[string]string, len(roleConfig.Runtime.EnvVars)+5)
	for k, v := range roleConfig.Runtime.EnvVars {
		roleEnv[k] = v
	}
	// Project-scoped named secrets (per-secret allowlist) — warm path mirror.
	for k, v := range e.namedSecretEnv(task.ProjectID) {
		roleEnv[k] = v
	}

	applyMemorySearchPolicyEnv(roleEnv, roleConfig)

	// Warm containers are keyed per (project, role, image), so the project
	// ID is stable for the container's lifetime. Inject it here so the agent
	// can call project-scoped endpoints like /api/v1/projects/{id}/mcp/*;
	// without it, mcp-bridge fails with "VORNIK_API_URL is set but
	// VORNIK_PROJECT_ID is empty" on every warm task.
	if task.ProjectID != "" {
		roleEnv["VORNIK_PROJECT_ID"] = task.ProjectID
	}
	if task.ID != "" {
		roleEnv["VORNIK_TASK_ID"] = task.ID
	}
	if execution != nil && execution.ID != "" {
		roleEnv["VORNIK_EXECUTION_ID"] = execution.ID
	}
	// Creation-source + user-context-path stamps. These let role
	// systemPrompts in the swarm config branch deterministically:
	// USER tasks read .autonomy/USER_GUIDANCE.md (or whatever the
	// project's autonomy.userContextFilePath points at); autonomy /
	// delegation / checkpoint tasks read the existing
	// PROJECT_CONTEXT.md path. Without this split a USER request
	// like "Ingest this CV" gets squeezed through the autonomy
	// procedure and the agent fabricates compliance with a
	// procedure that doesn't apply.
	if task.CreationSource != "" {
		roleEnv["VORNIK_TASK_CREATION_SOURCE"] = string(task.CreationSource)
	}
	if task.CreationSource == persistence.TaskCreationSourceUser && plan.project != nil {
		if userCtx := plan.project.ResolveUserContextFilePath(); userCtx != "" {
			roleEnv["VORNIK_USER_CONTEXT_PATH"] = userCtx
		}
	}
	// Least-privilege GitHub outbound (warm path): mint a short-lived (~1h)
	// installation token and inject GH_TOKEN/GITHUB_TOKEN when the project
	// wires `github` credentials. Shared with the ephemeral path via the same
	// helper so the two can't drift. Inert for projects without `github` set.
	e.injectGitHubToken(ctx, roleEnv, plan.project)
	// Effective model: operator override > counterfactual > role.model > role
	// envVars > global (effectiveRoleModelForTask — same as the ephemeral path
	// and the metrics path, so launch + recorded model can't drift). Subsumes
	// the role.model default AND the counterfactual replay override
	// (`vornikctl blackbox replay --variable model`), and adds the operator
	// override (Fallback-model button / model:fallback hint / recovery
	// model_fallback action) that was previously dropped on this path (2026-06-20).
	if m := e.effectiveRoleModelForTask(task, roleConfig); m != "" {
		roleEnv["VORNIK_LLM_MODEL"] = m
	}
	// Apply model-specific limits for the effective model (role override, envVars, or global).
	// For warm containers the base env already has global defaults baked in; roleEnv carries
	// only the delta, so fall back to the global model when nothing overrides it here.
	effectiveModel := roleEnv["VORNIK_LLM_MODEL"]
	if effectiveModel == "" {
		effectiveModel = e.config.AgentLLMEnv["VORNIK_LLM_MODEL"]
	}
	// One implementation for both launch paths, so the warm path cannot
	// drift from the ephemeral one (slice 1 code review of GitHub #869).
	e.applyTokenLimits(roleEnv, effectiveModel, task, roleConfig)
	injectCostEnv(roleEnv, e.pricing, effectiveModel)
	if _, err := injectBudgetEnv(ctx, roleEnv, e.llmUsageRepo, plan.project, time.Now().UTC()); err != nil {
		// Budget snapshot failed (e.g. transient DB error). The agent
		// will see no VORNIK_BUDGET_*_REMAINING_USD env vars and treat
		// the step as unbounded — same shape as a project with no
		// caps configured. Log so an operator can correlate; don't
		// block the step on it.
		e.logger.Warn().
			Err(err).
			Str("project_id", task.ProjectID).
			Str("step_id", stepID).
			Msg("budget snapshot failed — agent will run without remaining-budget hints")
	}

	entry := e.warmPool.Acquire(key)
	if entry == nil {
		// Cold start of a warm container — this is the ONLY point the
		// container's env is baked, so the scoped credential must be
		// injected here (re-keying on Acquire reuse would require
		// restarting the container, defeating the pool). Finding B1(b):
		// warm-pool containers previously baked the UNSCOPED static
		// agent key for both daemon callbacks and the LLM proxy. Pools
		// are keyed per (project, role, image), so a PROJECT-scoped key
		// is stable for the container's lifetime and closes the
		// cross-project escalation (a prompt-injected warm agent can no
		// longer replay an all-access credential against other
		// projects, incl. broker place_order). Residual reported to the
		// orchestrator: warm-path callers are project-scoped, not
		// task-scoped, so B3's per-task audit binding does not constrain
		// them. On mint failure the warm start is REFUSED (GitHub #352,
		// 2026-10-12; the static key is never baked in). Only a nil minter
		// (no key repository) reaches the !ok branch below.
		ok, keyErr := e.injectWarmProjectKey(ctx, task.ProjectID, roleConfig.Name, roleEnv)
		if keyErr != nil {
			// GitHub #352: a warm container is never started on the static key.
			return "", nil, keyErr
		}
		if !ok {
			if e.apiKeyMinter != nil && shouldWarnWarmStaticKey(task.ProjectID, roleConfig.Name) {
				e.logger.Warn().
					Str("project", task.ProjectID).
					Str("role", roleConfig.Name).
					Str("task_id", task.ID).
					Msg("warm-pool role runs on the static agent key; project-scoped key mint unavailable")
			}
		}
		var err error
		entry, err = e.warmPool.StartWarm(ctx, key, roleEnv)
		if err != nil {
			// Fallback: start a new ephemeral container
			return "", nil, markRetryable(fmt.Errorf("warm pool unavailable: %w", err))
		}
	}

	// Mirror staged input artifacts from the per-step temp workspace into
	// the warm container's persistent workspace. The staging block in
	// executeAgentStep writes into workspaceDir/artifacts/in/, which is
	// the temp dir that ONLY ephemeral containers mount — warm containers
	// have a separate entry.WorkspaceDir bound at /app/workspace, so
	// without this copy the agent sees an empty artifacts/in even though
	// task.json points at /app/workspace/artifacts/in/<file>. Also clear
	// any stale entries from the previous task on this warm container.
	stagedInDir := filepath.Join(workspaceDir, "artifacts", "in")
	warmInDir := filepath.Join(entry.WorkspaceDir, "artifacts", "in")
	_ = os.RemoveAll(warmInDir)
	// 0o600: staged input artifacts can be operator-private; a broker
	// document stays read-only (broker design §18.7 F6).
	if err := mirrorStagedInputs(stagedInDir, warmInDir, func(werr error, dst string) {
		e.logger.Warn().Err(werr).Str("dst", dst).Msg("warm: failed to mirror staged input artifact")
	}); err != nil {
		e.warmPool.Release(entry, false)
		return "", nil, markRetryable(fmt.Errorf("failed to create warm artifacts/in: %w", err))
	}

	if err := e.warmPool.InjectTask(entry, inputData); err != nil {
		e.warmPool.Release(entry, false)
		return "", nil, markRetryable(fmt.Errorf("failed to inject task into warm container: %w", err))
	}

	resultBytes, err := e.warmPool.WaitForTaskDone(ctx, entry, timeout)
	if err != nil {
		e.warmPool.Release(entry, false)
		return "", nil, markRetryable(fmt.Errorf("warm container task failed: %w", err))
	}

	// Persist artifacts from the warm container's workspace.
	// Release as UNHEALTHY on persistArtifacts failure so the
	// container is torn down rather than recycled — the workspace
	// still contains the previous task's artifacts/result.json,
	// and a healthy-release would leak that into the next task's
	// Acquire (dirty workspace, wrong inputs).
	warmEffectiveProjectDir := ""
	if plan != nil {
		warmEffectiveProjectDir = plan.worktreeDir
	}
	if warmEffectiveProjectDir == "" && e.config.ProjectWorkspacePath != "" && task.ProjectID != "" {
		warmEffectiveProjectDir = filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	}
	// Pre-step snapshot was taken in the outer scope before the
	// warm container ran — same scope as stepStart. The snapshot
	// is the load-bearing half (mtime alone is unreliable under
	// per-task git worktrees) so the warm path must thread it
	// through too — without this every warm-pool task would re-
	// register every leftover under the project-persisted
	// artifacts tree as ITS deliverable.
	stepOutputs, err := e.persistArtifacts(persistence.WithArtifactStep(ctx, stepID), execution.ID, task.ProjectID, task.ID, entry.WorkspaceDir, warmEffectiveProjectDir, stepStart, preStepArtifactSnapshot)
	if err != nil {
		e.warmPool.Release(entry, false)
		return "", nil, err
	}
	// Hand the harvested store-backed outputs to the workflow loop so
	// the next step's ephemeral container can re-stage them (task e9a5).
	if plan != nil {
		plan.stepOutputArtifacts = stepOutputs
	}

	e.warmPool.Release(entry, true)
	return entry.ContainerID, resultBytes, nil
}

// startContainer creates and starts a container for the task with tracing.
// projectDirOverride, when non-empty, is mounted as the project directory instead
// of the default path derived from ProjectWorkspacePath — used for worktree isolation.
// extraEnv, when non-nil, is merged into envVars after all other env building so
// caller-supplied values (e.g. the minted per-task VORNIK_API_KEY) win over defaults.
func (e *Executor) startContainer(ctx context.Context, task *persistence.Task, executionID, image, role, inputDir, outputDir, workspaceDir string, roleConfig *registry.SwarmRole, projectDirOverride string, timeout time.Duration, extraEnv map[string]string, depMounts []projectdeps.Mount) (string, error) {
	envVars := e.agentEnv(ctx, task, executionID, roleConfig, extraEnv)

	// The project directory mounted into the container is the task's
	// worktree and nothing else. There is no shared mode (process-spawn law
	// S6-D1): runExecution gives every task with a project a worktree or fails
	// it WORKSPACE_UNAVAILABLE, so an empty override means the task has no
	// project workspace and gets no /app/workspace/project mount. The project
	// root, .git and all, is never mounted read-write.
	projectDir := ""
	if projectRootFromWorktree(projectDirOverride) != "" {
		projectDir = projectDirOverride
	}

	modelSource := "global"
	if roleConfig.Model != "" {
		modelSource = "role"
	} else if roleConfig.Runtime.EnvVars["VORNIK_LLM_MODEL"] != "" {
		modelSource = "envVars"
	}
	e.logger.Info().
		Str("task_id", task.ID).
		Str("image", image).
		Str("role", role).
		Str("llm_model", envVars["VORNIK_LLM_MODEL"]).
		Str("model_source", modelSource).
		Msg("starting container")

	// When ProjectDir points inside an .worktrees/ subdirectory, the
	// worktree's .git file holds an absolute path back to the main
	// project's .git. Expose that path to the container so git commands
	// inside the worktree resolve correctly. See ContainerConfig.ProjectGitDir.
	var projectGitDir string
	if projectDir != "" {
		if root := projectRootFromWorktree(projectDir); root != "" {
			projectGitDir = filepath.Join(root, ".git")
		}
	}

	// A decide step's container gets an allowlisted environment only (#606).
	if envVars[decideModeEnv] == decideModeValue {
		envVars = decideEnv(envVars)
	}

	// Build container config
	config := &runtime.ContainerConfig{
		Image:          image,
		ProjectID:      task.ProjectID,
		Role:           role,
		TaskID:         task.ID,
		EnvVars:        envVars,
		InputDir:       inputDir,
		OutputDir:      outputDir,
		WorkspaceDir:   workspaceDir,
		ProjectDir:     projectDir,
		ProjectGitDir:  projectGitDir,
		TimeoutSeconds: int(timeout.Seconds()),
		// Per-role network policy (mitigation plan §7.1 step A). Empty
		// preserves the permissive default; roles opt into stricter
		// modes via runtime.network in their swarm config.
		Network: runtime.NetworkMode(roleConfig.Runtime.Network),
		// Read-only project dependency trees (dependency provisioning §8.2).
		DependencyMounts: depMounts,
	}

	// Start the container - runtime will handle its own tracing
	containerID, err := e.runtime.StartContainer(ctx, config)
	if err != nil {
		return "", fmt.Errorf("failed to start container: %w", err)
	}

	return containerID, nil
}

// perTaskKeyError is the refusal raised when an agent container cannot be
// given its scoped credential (GitHub #352, 18-security-and-tenancy.md update
// 2026-10-12). It is an infrastructure failure: classed RUNTIME_ERROR, wrapped
// as not-started and retryable by the caller.
type perTaskKeyError struct{ err error }

func (e *perTaskKeyError) Error() string {
	return "agent credential unavailable: " + e.err.Error() + "; the step was not started"
}
func (e *perTaskKeyError) Unwrap() error        { return e.err }
func (e *perTaskKeyError) FailureClass() string { return persistence.TaskFailureClassRuntimeError }

// refuseAgentCredential blanks both agent key variables in the override env
// (so no later merge with the static AgentLLMEnv can restore the static key)
// and returns the classed, not-started, retryable refusal.
func refuseAgentCredential(envVars map[string]string, cause error) error {
	envVars["VORNIK_API_KEY"] = ""
	envVars["VORNIK_LLM_API_KEY"] = ""
	return markRetryable(&containerNotStartedError{err: &perTaskKeyError{err: cause}})
}

// injectPerTaskKey mints a scoped per-task API key and overwrites both
// VORNIK_API_KEY and VORNIK_LLM_API_KEY in envVars. Returns true when a
// fresh key was minted so the caller can register a paired revokeTaskKey
// defer.
//
// Fail CLOSED (GitHub #352, 2026-10-12; supersedes "availability beats key
// freshness"): with a minter wired, a mint error, an empty minted key or a
// task without a project returns an error, and both key variables are
// blanked. The static key it used to leave in place falls back to
// chat.api_key, the upstream provider credential, when agent_llm.api_key is
// unset. A nil minter (no key repository: unit tests, legacy static-only
// wiring) returns (false, nil): there is no per-task key to inject.
//
// Finding B1(a): VORNIK_LLM_API_KEY is the credential the agent
// entrypoint presents to the daemon's chat-completions proxy
// (agent_llm.endpoint IS the daemon). It previously carried the
// UNSCOPED static agent key, so a prompt-injected agent could read
// $VORNIK_LLM_API_KEY from its own env and replay it as an all-access
// credential for cross-project writes and mcp/tools/call (incl. broker
// place_order). Overwriting it with the same project-scoped per-task key
// leaves NO unscoped credential inside the container. The chat proxy
// accepts a project-scoped key for the agent's own project
// (chat_proxy.go → requestAllowsProject), so this is safe.
func (e *Executor) injectPerTaskKey(ctx context.Context, projectID, taskID string, envVars map[string]string) (bool, error) {
	if e.apiKeyMinter == nil {
		return false, nil
	}
	if projectID == "" {
		return false, refuseAgentCredential(envVars, fmt.Errorf("task %s has no project to scope a per-task key to", taskID))
	}
	raw, err := e.apiKeyMinter.MintTaskKey(ctx, projectID, taskID)
	if err == nil && raw == "" {
		err = errors.New("minter returned an empty key")
	}
	if err != nil {
		e.logger.Warn().Err(err).Str("task_id", taskID).
			Msg("per-task key mint failed; refusing the step start (no static-key fallback)")
		return false, refuseAgentCredential(envVars, fmt.Errorf("per-task key mint failed: %w", err))
	}
	envVars["VORNIK_API_KEY"] = raw
	envVars["VORNIK_LLM_API_KEY"] = raw
	return true, nil
}

// warmProjectKeyMinter is an OPTIONAL capability on top of APIKeyMinter
// (Finding B1(b)). Warm-pool containers are baked once and reused across
// tasks, so a per-TASK key would go stale on reuse; instead they get a
// PROJECT-scoped key. Pools are already keyed per (project, role, image),
// so a project-scoped key is stable for the container's lifetime and
// closes the HIGH-severity cross-project escalation that the unscoped
// static key opened. The interface is defined here (not in executor.go)
// and discovered via type assertion so dev/sqlite minters that only
// implement APIKeyMinter keep working unchanged.
type warmProjectKeyMinter interface {
	// MintProjectScopedKey returns a RAW project-scoped key for the
	// warm pool's (projectID, role). The implementation persists only
	// the hash. role is advisory provenance only — scope is the
	// project.
	MintProjectScopedKey(ctx context.Context, projectID, role string) (string, error)
}

// injectWarmProjectKey mints a project-scoped key for a warm-pool
// container and overwrites VORNIK_API_KEY + VORNIK_LLM_API_KEY in the
// warm roleEnv (Finding B1(b)). Returns true when a fresh scoped key was
// injected.
//
// Fail CLOSED like injectPerTaskKey (GitHub #352, 2026-10-12): with a minter
// wired, an empty project, a minter without the project-key capability, a
// mint error or an empty key returns an error and blanks both key variables,
// so a warm container never starts on the static key. A nil minter returns
// (false, nil).
func (e *Executor) injectWarmProjectKey(ctx context.Context, projectID, role string, roleEnv map[string]string) (bool, error) {
	if e.apiKeyMinter == nil {
		return false, nil
	}
	if projectID == "" {
		return false, refuseAgentCredential(roleEnv, fmt.Errorf("warm role %s has no project to scope a key to", role))
	}
	pm, ok := e.apiKeyMinter.(warmProjectKeyMinter)
	if !ok {
		return false, refuseAgentCredential(roleEnv, errors.New("the key minter cannot mint a project-scoped warm-pool key"))
	}
	raw, err := pm.MintProjectScopedKey(ctx, projectID, role)
	if err == nil && raw == "" {
		err = errors.New("minter returned an empty key")
	}
	if err != nil {
		e.logger.Warn().Err(err).Str("project", projectID).Str("role", role).
			Msg("warm-pool project-scoped key mint failed; refusing the warm start (no static-key fallback)")
		return false, refuseAgentCredential(roleEnv, fmt.Errorf("warm-pool key mint failed: %w", err))
	}
	roleEnv["VORNIK_API_KEY"] = raw
	roleEnv["VORNIK_LLM_API_KEY"] = raw
	return true, nil
}

// revokeTaskKey revokes the per-task key for taskID. It is safe to call
// with a nil minter (no-op). Runs on a fresh background context with a
// 10-second timeout so a cancelled parent context (e.g. task timeout)
// still triggers cleanup.
func (e *Executor) revokeTaskKey(taskID string) {
	if e.apiKeyMinter == nil {
		return
	}
	revokeCtx, revokeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer revokeCancel()
	if rErr := e.apiKeyMinter.RevokeTaskKey(revokeCtx, taskID); rErr != nil {
		e.logger.Warn().Err(rErr).Str("task_id", taskID).
			Msg("per-task key revoke failed; key will expire via expires_at")
	}
}

// waitForCompletion waits for the container to finish.
func (e *Executor) waitForCompletion(ctx context.Context, containerID string, timeout time.Duration) (int, error) {
	// The step's own budget carries its cause, so the error can say which
	// deadline fired (GitHub #837): this one, or the execution's wall clock.
	waitCtx, cancel := context.WithTimeoutCause(ctx, timeout, &agentStepBudget{d: timeout})
	defer cancel()

	exit, err := e.runtime.WaitForExit(waitCtx, containerID, timeout)
	if err != nil {
		// WaitForExit arms its own timer of the same length, which can fire
		// before this one records its cause (review 47eb F1). A deadline
		// while the caller's context is still live is the step's budget
		// either way; the caller's own deadline (the wall clock) or a
		// cancel leaves ctx done and keeps its own text.
		var budget *agentStepBudget
		if errors.As(context.Cause(waitCtx), &budget) ||
			(errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil) {
			return exit, &agentStepBudgetError{d: timeout, err: err}
		}
	}
	return exit, err
}

// agentStepBudget is the cause of an agent step's own wait deadline.
type agentStepBudget struct{ d time.Duration }

func (b *agentStepBudget) Error() string {
	return fmt.Sprintf("the step's %s time budget ran out", b.d)
}

// agentStepBudgetError marks a wait that ended on the step's own budget.
type agentStepBudgetError struct {
	d   time.Duration
	err error
}

func (e *agentStepBudgetError) Error() string { return e.err.Error() }
func (e *agentStepBudgetError) Unwrap() error { return e.err }

// agentWaitError is the error an agent step's failed container wait reports
// (GitHub #837, outcome-quality design amendment 2026-11-20). It names the
// deadline that fired; the chain keeps context.DeadlineExceeded, so the step
// and task classes do not move.
func agentWaitError(ctx context.Context, stepID string, err error) error {
	var budget *agentStepBudgetError
	if errors.As(err, &budget) {
		return fmt.Errorf("step %s ran out of its %s time budget (the container was stopped): %w", stepID, budget.d, err)
	}
	if wc := wallClockCauseOf(ctx); wc != nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("step %s was stopped because %s (the container was stopped): %w", stepID, wc, err)
	}
	return fmt.Errorf("failed waiting for container: %w", err)
}

// allowedStagingRoots returns the host paths the artifact-staging code
// will accept as legitimate sources. Since GitHub #351 (2026-10-12,
// 15-artifact-store.md §13) they are the TASK'S PROJECT's subtrees only:
//
//   - <artifactStoragePath>/<projectID> — the project's stored inputs and
//     outputs (layout <store>/<project>/inputs/... and
//     <store>/<project>/<execution>/...). Load-bearing for retry survival.
//   - <projectWorkspacePath>/<projectID>/uploads/ — legacy Telegram upload
//     landing inside the project workspace.
//
// os.TempDir() and the whole store root are no longer roots: they admitted
// every project's artifacts and every live execution's temp workspace. An
// empty or unclean project id yields no roots, so nothing stages.
//
// stageInputArtifacts materialises the supplied artifacts into the
// step's EPHEMERAL workspace and rewrites each art["path"] to the
// container-relative path the role will read from. Routing depends on
// the artifact's class:
//
//   - class=="output" — a prior step's product handed forward via the
//     artifact store (task e9a5). Staged into <workspaceDir>/artifacts/
//     out/<name>, the directory roles read their inputs from in a
//     multi-step STATIC workflow. art["path"] is rewritten to
//     /app/workspace/artifacts/out/<safeName>.
//   - otherwise — a task upload (Telegram attachment, snapshotted
//     input). Existing contract: staged into <workspaceDir>/artifacts/
//     in/<name>, rewritten to /app/workspace/artifacts/in/<safeName>.
//
// Security is unchanged: srcPath (preferring "sourcePath", falling back
// to the agent-written "path") must resolve under allowedRoots via
// resolveStagingSrc — the durable store path passes because the store
// root is allowed, while an agent's raw container path is rejected.
// Names are sanitised with safepath.CleanFileName and targets joined
// with safepath.JoinUnder; files are written 0o600 (inputs may be
// operator-private). Returns an error only if a staging directory can't
// be created; individual unstageable artifacts are skipped (logged),
// preserving the pre-extraction best-effort behaviour.
func (e *Executor) stageInputArtifacts(workspaceDir string, arts []map[string]string, allowedRoots []string) error {
	artifactsInDir := filepath.Join(workspaceDir, "artifacts", "in")
	artifactsOutDir := filepath.Join(workspaceDir, "artifacts", "out")
	for _, art := range arts {
		srcPath := art["sourcePath"]
		if srcPath == "" {
			srcPath = art["path"] // agent writes "path", not "sourcePath"
		}
		name := art["name"]
		if srcPath == "" || name == "" {
			continue
		}
		// Security: only stage files from a small allowlist of host
		// paths. Artifact paths come from agent-controlled result.json
		// and could otherwise reference arbitrary host files (e.g.
		// /etc/passwd). resolveStagingSrc handles the dangerous bits
		// (absolute resolution before the allowed-roots gate, symlink
		// containment) and returns the canonical path the rest of the
		// staging code reads from.
		absSrc, ok := resolveStagingSrc(srcPath, allowedRoots)
		if !ok {
			e.logger.Warn().
				Str("src_path", srcPath).
				Strs("allowed_roots", allowedRoots).
				Msg("artifact staging: rejecting path outside allowed roots")
			continue
		}
		safeName, err := safepath.CleanFileName(name)
		if err != nil {
			continue
		}
		data, readErr := os.ReadFile(absSrc)
		if readErr != nil {
			continue
		}

		// Route by class: prior-step outputs go where roles read their
		// upstream products (artifacts/out/); task uploads keep the
		// legacy artifacts/in/ destination.
		var destDir, containerPrefix string
		if art["class"] == "output" {
			destDir = artifactsOutDir
			containerPrefix = "/app/workspace/artifacts/out/"
		} else {
			destDir = artifactsInDir
			containerPrefix = "/app/workspace/artifacts/in/"
		}
		if mkErr := os.MkdirAll(destDir, 0o755); mkErr != nil {
			return fmt.Errorf("create staging dir %s: %w", destDir, mkErr)
		}
		targetPath, joinErr := safepath.JoinUnder(destDir, safeName)
		if joinErr != nil {
			continue
		}
		// 0o600 — input artifacts can be operator-private
		// (uploaded credentials, user PII). Container reads
		// as the same UID.
		_ = os.WriteFile(targetPath, data, 0o600)
		// Rewrite path to container-relative path for task.json.
		art["path"] = containerPrefix + safeName
	}
	return nil
}

// Symlinks are resolved so a caller can't smuggle a path through a
// symlink farm.
func allowedStagingRoots(projectWorkspacePath, projectID, artifactStoragePath string) []string {
	roots := []string{}
	safeID, err := safepath.CleanPathComponent(projectID)
	if projectID == "" || err != nil || safeID != projectID {
		return roots
	}
	if artifactStoragePath != "" {
		if p, jErr := safepath.JoinUnder(artifactStoragePath, safeID); jErr == nil {
			roots = append(roots, canonicalRoot(p))
		}
	}
	if projectWorkspacePath != "" {
		if p, jErr := safepath.JoinUnder(projectWorkspacePath, safeID, "uploads"); jErr == nil {
			roots = append(roots, canonicalRoot(p))
		}
	}
	return roots
}

// canonicalRoot resolves symlinks in a root (falling back to Clean when the
// path does not exist yet) so containment compares like with like.
func canonicalRoot(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// artifactRowGetter is the row lookup task-input confinement needs. The
// executor's ArtifactRepository interface does not carry Get; the production
// repository (persistence.ArtifactRepository) does, and the assertion below
// keeps it that way.
type artifactRowGetter interface {
	Get(ctx context.Context, id string) (*persistence.Artifact, error)
}

var _ artifactRowGetter = persistence.ArtifactRepository(nil)

// confineTaskInputArtifacts keeps only the task-input entries (E1, built from
// context.inputFiles) whose path is the storage path of an artifact row named
// in the same payload's context.inputArtifactIDs AND owned by the task's
// project, and rewrites each kept entry's sourcePath to that row's path.
//
// GitHub #351 (15-artifact-store.md §13.2 C2): context.inputFiles is
// caller-written on several create surfaces (REST without inline uploads,
// companion, A2A, a chat model's input.context, copied payloads), so it is a
// selector among the project's own rows, never a read instruction. Without a
// repository that can look rows up, nothing stages (fail closed). The row's
// task is not checked: router children and forks reuse the parent's inputs
// within the project.
func (e *Executor) confineTaskInputArtifacts(ctx context.Context, task *persistence.Task, arts []map[string]string) []map[string]string {
	if len(arts) == 0 || task == nil {
		return nil
	}
	getter, ok := e.artifactRepo.(artifactRowGetter)
	if !ok || getter == nil || task.ProjectID == "" {
		e.logger.Warn().Str("task_id", task.ID).Int("dropped", len(arts)).
			Msg("input staging: no artifact row lookup available; task inputs not staged")
		return nil
	}
	var p struct {
		Context struct {
			InputArtifactIDs []string `json:"inputArtifactIDs"`
		} `json:"context"`
	}
	_ = json.Unmarshal(task.Payload, &p)
	owned := map[string]string{} // canonical path -> row storage path
	for _, id := range p.Context.InputArtifactIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		row, err := getter.Get(ctx, id)
		if err != nil || row == nil {
			continue
		}
		if row.StoragePath == "" {
			e.logger.Warn().Str("task_id", task.ID).Str("artifact_id", id).
				Msg("input staging: artifact row has no storage path; not staged")
			continue
		}
		if row.ProjectID != task.ProjectID {
			e.logger.Warn().Str("task_id", task.ID).Str("artifact_id", id).
				Str("task_project", task.ProjectID).Str("artifact_project", row.ProjectID).
				Msg("input staging: refusing another project's artifact")
			continue
		}
		owned[canonicalRoot(row.StoragePath)] = row.StoragePath
	}
	out := make([]map[string]string, 0, len(arts))
	for _, art := range arts {
		src := art["sourcePath"]
		if src == "" {
			src = art["path"] // the same fallback stageInputArtifacts applies
		}
		if src == "" {
			continue
		}
		abs, err := filepath.Abs(src)
		if err != nil {
			continue
		}
		rowPath, ok := owned[canonicalRoot(abs)]
		if !ok {
			e.logger.Warn().Str("task_id", task.ID).Str("src_path", src).
				Msg("input staging: task input names no artifact row of this project; not staged")
			continue
		}
		kept := make(map[string]string, len(art))
		for k, v := range art {
			kept[k] = v
		}
		kept["sourcePath"] = rowPath
		out = append(out, kept)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// resolveStagingSrc canonicalises an agent-supplied artifact source
// path before it reaches the allowed-roots gate, then reports whether
// the result lives beneath one of the allowed roots. Returns
// (absolutePath, true) on accept; ("", false) on any path that:
//   - cannot be resolved to absolute (rare — filepath.Abs only fails
//     when os.Getwd fails, e.g. CWD was deleted)
//   - lands outside every allowed root after symlink resolution.
//
// The pre-audit code only ran the gate when filepath.IsAbs(srcPath)
// returned true, so a relative path like "./../../etc/passwd" walked
// straight through to os.ReadFile and Go resolved it against the
// daemon's CWD. Always-absolute is the fix.
func resolveStagingSrc(srcPath string, allowedRoots []string) (string, bool) {
	if srcPath == "" {
		return "", false
	}
	absSrc, err := filepath.Abs(srcPath)
	if err != nil {
		return "", false
	}
	cleanSrc, err := filepath.EvalSymlinks(absSrc)
	if err != nil {
		cleanSrc = filepath.Clean(absSrc)
	}
	if !pathUnderAny(cleanSrc, allowedRoots) {
		return "", false
	}
	// Return the symlink-resolved path so the subsequent
	// os.ReadFile uses the same target the gate just validated.
	// Returning absSrc would re-resolve symlinks at read time —
	// a TOCTOU window where an attacker who can swap a symlink
	// between EvalSymlinks here and ReadFile at the call site
	// reads through to a different file outside any allowed
	// root. Closes that race.
	return cleanSrc, true
}

// pathUnderAny reports whether cleanPath is exactly one of the roots
// or sits beneath one. Both arguments must already be EvalSymlinks-
// resolved (or filepath.Clean-fallback) to avoid path-confusion bugs.
func pathUnderAny(cleanPath string, roots []string) bool {
	for _, r := range roots {
		if cleanPath == r {
			return true
		}
		if strings.HasPrefix(cleanPath, r+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// recordLearnedBudgetApplication appends an instinct_applications row for a
// learned-tier surfacing on the tool_budget surface (Slice 4, LLD §7). The
// row is recorded with result="ignored" at apply time; the feedback loop
// grades it later when consumers.application_feedback is enabled.
//
// Best-effort: any error is logged at Debug level and never blocks the step.
// The Prometheus counter is bumped regardless of the RecordApplication outcome
// (the surfacing happened whether or not the feedback row persisted).
func (e *Executor) recordLearnedBudgetApplication(
	ctx context.Context,
	task *persistence.Task,
	execution *persistence.Execution,
	stepID string,
	instinctID string,
) {
	if e == nil || e.instinctRepo == nil {
		return
	}
	// A replay teaches nothing: its budget comes from the instinct as in the
	// original run, but no application is recorded (GitHub #1077).
	if instinctID == "" || isReplayTask(task) {
		return
	}
	taskID := ""
	execID := ""
	if task != nil {
		taskID = task.ID
	}
	if execution != nil {
		execID = execution.ID
	}
	appErr := e.instinctRepo.RecordApplication(ctx, &persistence.InstinctApplication{
		InstinctID:  instinctID,
		TaskID:      taskID,
		Surface:     persistence.InstinctSurfaceToolBudget,
		Result:      persistence.InstinctResultIgnored,
		ExecutionID: execID,
		StepID:      stepID,
	})
	if appErr != nil {
		e.logger.Debug().Err(appErr).
			Str("instinct_id", instinctID).
			Msg("recording instinct application (tool_budget) failed; non-fatal")
	}
	// Bump the surfacing counter regardless of the RecordApplication outcome.
	// Nil-safe — an executor without a metrics sink simply doesn't emit.
	if e.instinctMetrics != nil && e.instinctMetrics.ApplicationsTotal != nil {
		e.instinctMetrics.ApplicationsTotal.WithLabelValues(
			persistence.InstinctSurfaceToolBudget, persistence.InstinctResultIgnored).Inc()
	}
}

// agentQualityOutcome extracts the AGENT's step-quality label from a
// result.json — `iteration_exhausted`, `prompt_token_budget` or
// `budget_tripwire` — and its detail.
//
// It reads `agentOutcome` first and falls back to `outcome`, which is where the
// agent wrote this label before 2026-08-19. The fallback matters because the
// daemon and the agent image are deployed separately, so a newer daemon
// routinely runs against an older image.
//
// The fallback is SAFE ONLY BECAUSE it is whitelisted to the three agent labels.
// The legacy `outcome` field is also where the LEAD emits its workflow decision
// (checkpoint / external_wait / closure_request), and reading a `checkpoint`
// here would record a lead decision as a budget bail. Sharing that one field is
// exactly the collision this split exists to end: the agent's label was
// injected after the structured merge and destroyed the lead's decision, which
// failed every recovery attempt while the response artifact looked perfect.
func agentQualityOutcome(resultBytes []byte) (outcome, detail string) {
	var parsed struct {
		AgentOutcome       string `json:"agentOutcome"`
		AgentOutcomeDetail string `json:"agentOutcomeDetail"`
		Outcome            string `json:"outcome"`
		OutcomeDetail      string `json:"outcomeDetail"`
	}
	if json.Unmarshal(resultBytes, &parsed) != nil {
		return "", ""
	}
	if parsed.AgentOutcome != "" {
		return parsed.AgentOutcome, parsed.AgentOutcomeDetail
	}
	switch parsed.Outcome {
	case string(stepoutcome.BudgetTripwire),
		string(stepoutcome.PromptTokenBudget),
		string(stepoutcome.IterationExhausted):
		return parsed.Outcome, parsed.OutcomeDetail
	}
	return "", ""
}

// agentDiagnosticStop returns the stop the agent recorded in result.json's
// diagnostics.error, when that is a stop classFromAgentStop maps: today only
// output_cap. The agent's output-cap failure writes it there and not in
// agentOutcome (entrypoint.sh write_result's fifth argument), so before this
// the recorded stop never reached the class (GitHub #980,
// permanent-failure design amendment 2026-12-03). A structured field the
// agent's runtime wrote, not message text.
func agentDiagnosticStop(resultBytes []byte) string {
	var parsed struct {
		Diagnostics struct {
			Error string `json:"error"`
		} `json:"diagnostics"`
	}
	if json.Unmarshal(resultBytes, &parsed) != nil {
		return ""
	}
	if parsed.Diagnostics.Error == stepoutcome.ClassOutputCap {
		return stepoutcome.ClassOutputCap
	}
	return ""
}

// containerLogMaxBytes bounds the container-log tail appended to a step error.
//
// 16 KiB keeps the diagnostic value — the failure is in the last few lines, and
// 16 KiB is far more than that — while bounding what can reach a downstream
// PROMPT.
const containerLogMaxBytes = 16 * 1024

// containerLogTailLines is how many lines we ask the runtime for. The BYTE cap
// above is the real bound; this only decides how deep a window we fetch before
// that cap applies.
//
// Was 50, which measurement showed was too shallow to diagnose with: the agent
// emits a preflight line and an iteration line per iteration, so any step with a
// real tool phase fills 50 lines with its own bookkeeping and pushes the
// step-end decisions out of the window. On the dev-pipeline report step
// (2026-08-20) that cost the one line needed to tell two causes apart — whether
// the tool-free schema finalization fired, or the no-tool nudge did — so a
// failing step's log tail could show 40 iterations of preamble and nothing about
// how it ended.
//
// Raising it is close to free precisely BECAUSE capContainerLog bounds bytes: a
// deeper window cannot widen the blast radius the byte cap exists to contain, it
// just stops the interesting lines being evicted before the cap ever runs.
const containerLogTailLines = 400

// containerLogSection renders the log tail appended to a step error: a header
// naming the window actually requested, and the byte-capped body.
//
// The header text and the line count used to be independent literals — the
// runtime was asked for 50 while the header said "last 50 lines" — so changing
// one silently made the other lie. Deriving the text from the constant is what
// keeps them honest.
func containerLogSection(logs string) string {
	return fmt.Sprintf("%slast %d lines) ---\n%s",
		containerLogDelimiter, containerLogTailLines, capContainerLog(logs))
}

// truncateDetailPreservingEnds bounds a step's error_detail while keeping BOTH
// ends, because the two useful parts sit at opposite ones: the daemon's own
// message at the head, and the container log's last lines at the tail — where
// the step decided what to do.
//
// A single-ended truncation cannot serve this field, and the head-keeping one
// that used to (truncateStr, s[:max]) silently defeated capContainerLog. That
// function keeps the log's TAIL on the explicit reasoning that "the failure is at
// the end. Keeping the head would discard exactly the part worth reading" — and
// then the 2000-byte head-truncation at the persistence boundary discarded it
// again. Net effect: every stored detail was the daemon's message plus the
// agent's startup and earliest iterations.
//
// Measured 2026-08-20: that is why raising containerLogTailLines from 50 to 400
// changed nothing observable. The deeper tail was fetched and appended, then cut
// off. Step-end lines — the schema finalization, the no-tool nudge, the iteration
// cap — are beyond 2000 bytes by construction and could never be stored, so a
// whole day's failures were diagnosed from evidence that structurally excluded
// the answer.
//
// Split is 60/40 head/tail: the message is short and bounded, so most of the
// budget goes to the log, but the head share must comfortably exceed the longest
// daemon message or the reader loses what the step was even failed for.
func truncateDetailPreservingEnds(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	const notice = "\n[… %d bytes elided …]\n"
	headLen := limit * 6 / 10
	tailLen := limit - headLen
	elided := len(s) - headLen - tailLen
	if headLen <= 0 || tailLen <= 0 || elided <= 0 {
		// Cap too small to split meaningfully — keep the head, which at least
		// names the failure.
		return s[:limit]
	}
	return s[:headLen] + fmt.Sprintf(notice, elided) + s[len(s)-tailLen:]
}

// containerLogDelimiter opens the log section appended to a step error.
//
// It is the boundary between what the DAEMON concluded and what the CONTAINER
// printed. Only the former is a machine contract: the retry ladder routes on
// substrings of the error ("plausibility violation", "schema violation:",
// "output contract for step"), and every one of those phrases is also printable
// by an agent — most easily by echoing the corrective hint the ladder itself
// injected on the previous attempt. Classifiers therefore cut here first, via
// errorBeforeLogTail, so diagnostics can never steer control flow.
const containerLogDelimiter = persistence.ContainerLogDelimiter

// containerExitError carries a container's exit status alongside the failure
// message, so the step-outcome row can record the code instead of leaving the
// residual bucket undiagnosable.
//
// Measured 2026-08-26: `container_non_zero_exit` was 52.3% of classified step
// failures and only 0.4% of those rows held an exit code, because the code
// reached error_detail only through the uncommon `container exited with code
// %d` fallback. The value was known here all along and simply never travelled.
//
// A typed error rather than an extra return value: the failure crosses several
// wrappers before it is recorded, and this is the shape the codebase already
// uses for the same problem — ClassifyExecutionFailure lifts a
// `FailureClass() string` off the error the same way.
//
// Error() returns the message VERBATIM. Both classifiers on this path
// (ClassifyExecutionFailure and refineAgentFailureOutcome) match on message
// text, so decorating it here would silently reclassify every container
// failure.
type containerExitError struct {
	exitCode int
	msg      string
	// crashed: the container exited non-zero and the agent reported nothing
	// (no FAILED status, no result.json), so the message is the daemon's
	// exit-code fallback. ClassifyExecutionFailure reads it as RUNTIME_ERROR
	// (permanent-failure design §9.2 M3, GitHub #353).
	crashed bool
	// agentStop is the agentOutcome the agent recorded in result.json, set
	// only where that stop IS the failure's cause: the agent reported FAILED
	// with it, or the output-file contract refused leading with it.
	// ClassifyExecutionFailure maps prompt_token_budget and output_cap to
	// their own classes from it (permanent-failure design §10).
	agentStop string
}

func newContainerExitError(exitCode int, msg string) *containerExitError {
	return &containerExitError{exitCode: exitCode, msg: msg}
}

func (e *containerExitError) Error() string { return e.msg }

// ContainerExitCode reports the container's exit status. Zero is a real value
// — a container can exit 0 and still fail the step on a verifier rejection —
// so callers must distinguish it from "no container ran", which is the absence
// of this interface, not a zero from it.
func (e *containerExitError) ContainerExitCode() int { return e.exitCode }

// containerExitCodeFromError lifts a container exit status out of an error
// chain, or nil when the error did not come from a container. nil means "no
// container ran" and is NOT interchangeable with a zero code.
func containerExitCodeFromError(err error) *int {
	if err == nil {
		return nil
	}
	var coded interface{ ContainerExitCode() int }
	if errors.As(err, &coded) {
		code := coded.ContainerExitCode()
		return &code
	}
	return nil
}

// errorBeforeLogTail returns msg with any appended container-log section
// removed, leaving only the daemon's own message.
func errorBeforeLogTail(msg string) string { return persistence.ErrorBeforeLogTail(msg) }

// capContainerLog bounds the container-log tail by BYTES, keeping the end.
//
// The append is bounded by 50 LINES, which is no bound at all: one line can be
// arbitrarily long. Measured 2026-08-19 — the recovery-probe fixture's 1s
// timeout produced a runtime error whose log tail turned the lead's recovery
// context into a crash blob; the lead then generated ~1 MB responses over ~149s,
// tripped the model-health circuit breaker, and failed 24 of 27 attempts with
// MODEL_UNHEALTHY. Two measurements were invalidated before the cause was found.
//
// This matters beyond operator display: the error string is echoed into
// context.recovery.failure_reason and becomes part of the NEXT agent's prompt.
// An unbounded blob there is a correctness problem.
//
// Keeps the TAIL because that is where the failure is, and says it truncated so
// a partial tail is not read as a whole log.
func capContainerLog(logs string) string {
	if len(logs) <= containerLogMaxBytes {
		return logs
	}
	tail := logs[len(logs)-containerLogMaxBytes:]
	// Start at a line boundary when one is close by, so the first retained line
	// is not a fragment. Bounded search: a log with no newlines keeps the raw
	// tail rather than scanning the whole string.
	if idx := strings.IndexByte(tail, '\n'); idx >= 0 && idx < 1024 {
		tail = tail[idx+1:]
	}
	return fmt.Sprintf("[... %d bytes truncated; showing the last %d bytes ...]\n%s",
		len(logs)-len(tail), len(tail), tail)
}

// projectDirFor is the project directory mounted into an agent container: the
// worktree override when there is one, else the per-project workspace.
func (e *Executor) projectDirFor(task *persistence.Task, override string) string {
	if override != "" {
		return override
	}
	if e.config.ProjectWorkspacePath != "" {
		return filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	}
	return ""
}

func planDeclaresDependencies(plan *executionPlan) bool {
	return plan != nil && plan.project != nil && len(plan.project.Dependencies) > 0
}

// dependencyMounts returns the project's installed dependency trees for this
// step's image, READ-ONLY (project dependency provisioning design §8.2): the
// daemon never installs. The lockfiles are read from the directory the
// container will mount, so the key is over the bytes the agent sees. A project
// with no manifest gets no mounts; one whose trees are not installed, or were
// installed for other images, refuses with the `vornikctl deps install`
// remedy.
func (e *Executor) dependencyMounts(task *persistence.Task, plan *executionPlan, image string) ([]projectdeps.Mount, error) {
	if !planDeclaresDependencies(plan) {
		return nil, nil
	}
	if e.config.DependencyCacheDir == "" {
		return nil, fmt.Errorf("project %s declares dependencies but no dependency cache is configured (runtime.dependency_cache_path)", task.ProjectID)
	}
	resolver := projectdeps.NewResolver(projectdeps.NewStore(e.config.DependencyCacheDir), "")
	plans := resolver.Plan(e.projectDirFor(task, plan.worktreeDir), plan.project.Dependencies)
	return resolver.Mounts(task.ProjectID, plans, image)
}

// applyTokenLimits sets the agent's token limits, in precedence order: the
// effective model's configured limits (whichever source chose the model),
// then the role's explicit overrides, then a counterfactual budget, which may
// only LOWER max_tokens (mirroring the warm-pool path).
//
// effectiveModel is passed in: the ephemeral path reads it from envVars, the
// warm path computes it (its roleEnv carries only the delta, so a global model
// is not in it). It also sets the reasoning level (GitHub #869).
func (e *Executor) applyTokenLimits(envVars map[string]string, effectiveModel string, task *persistence.Task, roleConfig *registry.SwarmRole) {
	// The cap's source and the fallback flag go to the agent so an output-cap
	// failure can name them (GitHub #1074, reasoning-control design,
	// amendment 2026-12-16). The base cap is read from the agent's base
	// environment (e.config.AgentLLMEnv), not envVars: the warm path passes
	// only the per-step delta.
	base, _ := strconv.Atoi(e.config.AgentLLMEnv["VORNIK_LLM_MAX_TOKENS"])
	maxTokens, source := AgentOutputCap(base, e.config.ModelLimits, effectiveModel, roleConfig)
	if source == capSourceModelLimits(effectiveModel) || source == CapSourceRole {
		envVars["VORNIK_LLM_MAX_TOKENS"] = strconv.Itoa(maxTokens)
	}
	if effectiveModel != "" && effectiveModel == roleConfig.ModelFallback && effectiveModel != roleConfig.Model {
		envVars["VORNIK_LLM_ROLE_FALLBACK"] = "1"
	}
	// Deferred so the counterfactual block below, which may lower the cap,
	// can rename the source before it is stamped.
	defer func() { envVars["VORNIK_LLM_MAX_TOKENS_SOURCE"] = source }()
	if effectiveModel != "" {
		if limit, ok := e.config.ModelLimits[effectiveModel]; ok && limit.ContextSize > 0 {
			envVars["VORNIK_LLM_CONTEXT_SIZE"] = strconv.Itoa(limit.ContextSize)
		}
	}
	setReasoningEnv(envVars, effectiveModel, e.config.ModelLimits, roleConfig)
	if roleConfig.ContextSize > 0 {
		envVars["VORNIK_LLM_CONTEXT_SIZE"] = strconv.Itoa(roleConfig.ContextSize)
	}
	if cfBudget := e.counterfactualFor(task).Budget; cfBudget.MaxTokens > 0 {
		current, _ := strconv.Atoi(envVars["VORNIK_LLM_MAX_TOKENS"])
		if current == 0 || cfBudget.MaxTokens < current {
			envVars["VORNIK_LLM_MAX_TOKENS"] = strconv.Itoa(cfBudget.MaxTokens)
			source = CapSourceCounterfactual
		}
	}
}

// applyProjectEnv adds the project-derived agent env: the user-context path
// for a user-created task, and a snapshot of the project's remaining budget
// for the agent's in-loop tripwire. The cold-start path resolves the project
// through the workflow resolver since startContainer doesn't carry the plan;
// a nil resolver (some test paths) skips both, as for a project with no caps.
func (e *Executor) applyProjectEnv(ctx context.Context, envVars map[string]string, task *persistence.Task, executionID string) {
	if e.workflows == nil {
		return
	}
	proj := e.workflows.GetProject(task.ProjectID)
	if proj == nil {
		return
	}
	if task.CreationSource == persistence.TaskCreationSourceUser {
		if userCtx := proj.ResolveUserContextFilePath(); userCtx != "" {
			envVars["VORNIK_USER_CONTEXT_PATH"] = userCtx
		}
	}
	if _, err := injectBudgetEnv(ctx, envVars, e.llmUsageRepo, proj, time.Now().UTC()); err != nil {
		e.logger.Warn().
			Err(err).
			Str("project_id", task.ProjectID).
			Str("execution_id", executionID).
			Msg("budget snapshot failed — agent will run without remaining-budget hints")
	}
}

// agentEnv builds an ephemeral agent container's environment: the LLM config,
// role overrides, the project's authorised secrets, the effective model and
// its token limits, task identity, project context and budget, and finally the
// caller's overrides (the minted per-task key), which win over everything.
func (e *Executor) agentEnv(ctx context.Context, task *persistence.Task, executionID string, roleConfig *registry.SwarmRole, extraEnv map[string]string) map[string]string {
	roleEnvVars := roleConfig.Runtime.EnvVars
	// Build env vars: start with LLM config, then merge role-specific overrides.
	envVars := make(map[string]string, len(e.config.AgentLLMEnv)+len(roleEnvVars)+4)
	for k, v := range e.config.AgentLLMEnv {
		envVars[k] = v
	}
	for k, v := range roleEnvVars {
		envVars[k] = v
	}
	// Project-scoped named secrets (per-secret allowlist): inject only the
	// operator-declared credentials this project is allowed to bind. Placed
	// after role envVars so an authorized secret wins over a same-named role
	// literal; the minted per-task key (extraEnv) still wins over everything.
	for k, v := range e.namedSecretEnv(task.ProjectID) {
		envVars[k] = v
	}
	// Effective model: operator override > counterfactual > role.model > role
	// envVars > global (effectiveRoleModelForTask — the SAME resolution used for
	// metrics/usage, so the launched model and the recorded model can't drift).
	// Fixes operator_model_override (Fallback-model button / model:fallback hint /
	// recovery model_fallback action) never reaching VORNIK_LLM_MODEL (2026-06-20).
	if m := e.effectiveRoleModelForTask(task, roleConfig); m != "" {
		envVars["VORNIK_LLM_MODEL"] = m
	}
	e.applyTokenLimits(envVars, envVars["VORNIK_LLM_MODEL"], task, roleConfig)
	applyMemorySearchPolicyEnv(envVars, roleConfig)
	if e.config.LogLevel != "" {
		envVars["VORNIK_LOG_LEVEL"] = e.config.LogLevel
	}
	// Per-task project scope for mcp-bridge's daemon-proxy mode. Without
	// this, the bridge can't tell which project's MCP tools to ask the
	// daemon for — the project is the security boundary here, not the
	// task. Combined with VORNIK_API_URL (set container-wide in service
	// init), this enables agent containers to use MCP tools without
	// spawning their own subprocesses.
	if task.ProjectID != "" {
		envVars["VORNIK_PROJECT_ID"] = task.ProjectID
	}
	if task.ID != "" {
		envVars["VORNIK_TASK_ID"] = task.ID
	}
	if executionID != "" {
		envVars["VORNIK_EXECUTION_ID"] = executionID
	}
	// Cold-start env-stamp for creation_source + user-context-path.
	// Mirrors the warm-path roleEnv block above so role
	// systemPrompts can branch on VORNIK_TASK_CREATION_SOURCE +
	// VORNIK_USER_CONTEXT_PATH regardless of whether the agent
	// container was spun up cold or recycled from the warm pool.
	if task.CreationSource != "" {
		envVars["VORNIK_TASK_CREATION_SOURCE"] = string(task.CreationSource)
	}
	injectCostEnv(envVars, e.pricing, envVars["VORNIK_LLM_MODEL"])
	e.applyProjectEnv(ctx, envVars, task, executionID)

	// Apply caller-supplied env overrides last so they win over every
	// default built above. The primary use is the minted per-task
	// VORNIK_API_KEY passed in from executeAgentStep where the paired
	// defer revokeTaskKey was already registered.
	for k, v := range extraEnv {
		envVars[k] = v
	}
	return envVars
}

// memoryPeakFromResult reads usage.memory_peak_bytes from a raw result.json:
// a non-negative integer, or nil when it is absent or malformed. Never
// defaulted to 0 (agent container memory limits design §2.3a).
func memoryPeakFromResult(raw []byte) *int64 {
	var r struct {
		Usage struct {
			Peak json.RawMessage `json:"memory_peak_bytes"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil
	}
	// A bare JSON integer only: a quoted "12" or a fraction is not a
	// reported peak.
	p := bytes.TrimSpace(r.Usage.Peak)
	if len(p) == 0 || p[0] < '0' || p[0] > '9' {
		return nil
	}
	v, err := strconv.ParseInt(string(p), 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

// stampMemoryPeak puts the container's reported memory peak on the step's
// outcome row. Called on the ephemeral path only (see the warm branch in
// executeAgentStep). A missing peak is logged, so a column that stays NULL
// across a deployment is distinguishable from one nobody tried to fill.
func (e *Executor) stampMemoryPeak(stamp *agentBudgetStamp, rawResult []byte, role, executionID, stepID string) {
	stamp.ContainerMemoryPeakBytes = memoryPeakFromResult(rawResult)
	if e.metrics != nil {
		e.metrics.RecordMemoryPeakReport(role, stamp.ContainerMemoryPeakBytes != nil)
	}
	if stamp.ContainerMemoryPeakBytes == nil {
		e.logger.Debug().Str("execution_id", executionID).Str("step", stepID).
			Msg("memory peak not reported: result.json has no usage.memory_peak_bytes (agent image predates it, or the cgroup read was not trusted)")
	}
}

// stepRuntimePolicy is the runtime policy a step runs with. A warm
// container's env (its model included) is baked when it first starts and
// kept on reuse, so it would run the model it started with whatever the
// model reach check judged for this step: an agent-namespace role's "warm"
// becomes "ephemeral" and always starts its own container (review
// 20261003-2ed0 B3, design §18.6 item 2).
func stepRuntimePolicy(projectID, runtimePolicy string) string {
	if _, agent := agentns.FromID(projectID); agent && runtimePolicy == "warm" {
		return "ephemeral"
	}
	return runtimePolicy
}

// memorySearchEnvKeys are the variables handle_memory_search reads for the
// role's pinned retrieval policy (#550).
var memorySearchEnvKeys = []string{"VORNIK_MEM_SCOPE", "VORNIK_MEM_STRICT", "VORNIK_MEM_AUTHORITY", "VORNIK_MEM_LIMIT"}

// applyMemorySearchPolicyEnv writes the role's memorySearch policy into a
// container's environment (design 2026-10-25-architect-expert-design.md
// §2.1 C1), and clears the keys when the role pins none, so a role's own
// envVars cannot pose as a policy. The daemon applies the policy to the
// request regardless; the env only lets the agent send it.
func applyMemorySearchPolicyEnv(env map[string]string, role *registry.SwarmRole) {
	for _, k := range memorySearchEnvKeys {
		delete(env, k)
	}
	if role == nil || role.MemorySearch == nil {
		return
	}
	p := role.MemorySearch
	if p.RepoScope != "" {
		env["VORNIK_MEM_SCOPE"] = p.RepoScope
	}
	if p.StrictScope {
		env["VORNIK_MEM_STRICT"] = "true"
	}
	if p.Authority != "" && p.Authority != registry.MemorySearchAuthorityAny {
		env["VORNIK_MEM_AUTHORITY"] = p.Authority
	}
	if p.Limit > 0 {
		env["VORNIK_MEM_LIMIT"] = strconv.Itoa(p.Limit)
	}
}

// AgentOutputCap is the output cap an agent runs under before the route's
// clamp, and the source that set it, in precedence order: the agent's own
// default, runtime.agent_llm.max_tokens (base), the model's
// model_limits.max_tokens (an entry of 0 is skipped), then the role's
// maxTokens, whatever model runs. applyTokenLimits and the doctor's
// role_output_cap check both call it, so the two cannot disagree (GitHub
// #1074). A counterfactual budget, which may only lower the cap, is applied
// by applyTokenLimits alone.
func AgentOutputCap(base int, limits map[string]ModelLimit, model string, role *registry.SwarmRole) (int, string) {
	maxTokens, source := agentDefaultMaxTokens, CapSourceAgentDefault
	if base > 0 {
		maxTokens, source = base, CapSourceAgentLLM
	}
	if limit := limits[model]; model != "" && limit.MaxTokens > 0 {
		maxTokens, source = limit.MaxTokens, capSourceModelLimits(model)
	}
	if role != nil && role.MaxTokens > 0 {
		maxTokens, source = role.MaxTokens, CapSourceRole
	}
	return maxTokens, source
}

// The cap sources AgentOutputCap and applyTokenLimits name (GitHub #1074).
// agentDefaultMaxTokens mirrors the agent's LLM_MAX_TOKENS default in
// images/vornik-agent/entrypoint.sh.
const (
	agentDefaultMaxTokens   = 8192
	CapSourceAgentDefault   = "the agent's default (8192)"
	CapSourceAgentLLM       = "runtime.agent_llm.max_tokens"
	CapSourceRole           = "the role's maxTokens"
	CapSourceCounterfactual = "a counterfactual budget"
)

func capSourceModelLimits(model string) string {
	return "runtime.agent_llm.model_limits." + model + ".max_tokens"
}

// ReasoningLevelFor is the reasoning level a role runs a model at: the
// role's, else the model's (GitHub #869). Exported for the doctor (#1074).
func ReasoningLevelFor(model string, limits map[string]ModelLimit, role *registry.SwarmRole) string {
	return reasoningLevelFor(model, limits, role)
}

// reasoningLevelFor resolves the agent's reasoning level (GitHub #869,
// reasoning control design B2): the role's, else the effective model's
// model_limits entry, else "" (nothing sent). The route's own setting, the
// third tier, applies in the provider when the request carries no level.
func reasoningLevelFor(model string, limits map[string]ModelLimit, role *registry.SwarmRole) string {
	if role != nil && role.Reasoning != "" {
		return role.Reasoning
	}
	return limits[model].Reasoning
}

// setReasoningEnv writes the resolved level as VORNIK_LLM_REASONING, which
// the agent sends as reasoning_effort. It is the one helper both the warm and
// the ephemeral launch paths call, so the two cannot drift; an unset level is
// not written at all.
func setReasoningEnv(env map[string]string, model string, limits map[string]ModelLimit, role *registry.SwarmRole) {
	if level := reasoningLevelFor(model, limits, role); level != "" {
		env["VORNIK_LLM_REASONING"] = level
	}
}
