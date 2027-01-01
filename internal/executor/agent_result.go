package executor

import (
	"context"
	"encoding/json"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/stepoutcome"
)

// agentResult is what the daemon learned from a step's result.json.
type agentResult struct {
	// Raw is what the agent wrote; Redacted is what may be stored or passed
	// on. Raw is only for reads that return structure or numbers.
	Raw, Redacted []byte
	// LoopDetail is set when the tool audit shows a repeated-call loop.
	LoopDetail string
	Taint      taintStamp
	// Stops is the early stop the agent recorded, if any.
	Stops agentStops
	// Failure is why the step failed by the agent's own report or by the
	// secrets checkpoint's block mode; "" when neither applies. FailureStop is
	// the recorded stop that is that failure's cause.
	Failure, FailureStop string
}

// recordAgentResult turns a step's result.json into its record: secrets
// checkpoint, kept result, tool audit, usage, test verdict, and what the agent
// said about its own end.
//
// VALIDATE BEFORE REDACT. Redaction is a raw byte-span replacement
// (secrets.Redact) with no JSON awareness: a span covering a quoted token's
// quotes leaves a bare token where a string belongs and the payload stops
// parsing. Every structural read then fails at once —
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
//	Raw — reads whose output is structure or numbers, never persisted content:
//	  validateRequiredOutputKeys (returns key NAMES from the role config),
//	  recordLLMUsageFromResult (integers only), and persistToolAuditFromResult
//	  (each entry is independently redacted by the auditredact repository
//	  decorator before it is stored).
//
//	Redacted — anything whose parsed value is persisted or forwarded. Above all
//	  the agent's own `message`, which becomes the step's error, reaches the
//	  executions table, the dashboard, Telegram, and downstream prompts. That
//	  must never be built from the raw bytes.
func (e *Executor) recordAgentResult(ctx context.Context, task *persistence.Task, execution *persistence.Execution, stepID, role, model string, raw []byte, stamp *agentBudgetStamp) agentResult {
	res := agentResult{Raw: raw}

	// Secret-leak scan on the agent's primary output channel. The default
	// action (Redact) puts a typed marker in place of each finding before the
	// bytes go anywhere: the executions table, artifacts, the dashboard,
	// Telegram. Detect logs without modifying. Block fails the step with
	// SECRET_LEAK while the redacted body is still kept.
	var leakErr error
	res.Redacted, leakErr = e.scanResultForSecrets(ctx, task, execution, stepID, raw)

	// Audit and usage are kept regardless of how the step ended.
	if len(raw) > 0 {
		toolCount, loopDetail, stepTaint := e.persistToolAuditFromResult(ctx, task, execution, stepID, raw)
		if toolCount > 0 {
			stamp.ToolCallsUsed = &toolCount
		}
		res.LoopDetail = loopDetail
		res.Taint = e.taintStampFromStep(stepTaint)
		e.recordLLMUsageFromResult(ctx, task, execution, stepID, role, model, raw)
		stamp.TestVerdict = testVerdictFromResult(raw) // GitHub #954
	} else {
		e.logger.Warn().Str("execution_id", execution.ID).Str("step", stepID).
			Msg("audit: result.json is empty or missing — no audit entries")
	}
	// After the audit, which captures the values a tool issued for the person.
	res.Redacted = e.maskCarriedCredentials(ctx, task, res.Redacted)
	// The boundary file on the way out — the redacted form, and whole even
	// when it will not parse: that is the case where keeping it has value.
	stamp.StepIO.Result = res.Redacted

	res.readAgentReport()
	// A block-mode leak outranks the agent's own report, a success included.
	// The classifier maps the "secret_leak:" prefix to SECRET_LEAK.
	if leakErr != nil {
		res.Failure, res.FailureStop = leakErr.Error(), ""
	}
	return res
}

// readAgentReport reads status and agentOutcome from the redacted bytes.
func (r *agentResult) readAgentReport() {
	var report struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if len(r.Redacted) == 0 || json.Unmarshal(r.Redacted, &report) != nil {
		return
	}
	outcome, detail := agentQualityOutcome(r.Redacted)
	if report.Status == "FAILED" {
		r.Failure = "agent reported FAILED status: " + report.Message
		r.FailureStop = outcome
		if r.FailureStop == "" {
			r.FailureStop = agentDiagnosticStop(r.Redacted)
		}
	}
	// A clean exit (status=COMPLETED) after the agent chose to stop early. The
	// workflow takes no failure transition, except at the project's money, but
	// the quality row must say so instead of being swept to OK.
	orDefault := func(fallback string) string {
		if detail != "" {
			return detail
		}
		return fallback
	}
	switch outcome {
	case string(stepoutcome.BudgetTripwire):
		r.Stops.tripwire = orDefault("agent self-aborted on budget tripwire (no detail provided)")
		// The agent stops here only while its work needs another call, so the
		// step is not done. Counted as done, the task ended COMPLETED without
		// its work, and the next step went on from it (2026-12-26).
		if r.Failure == "" {
			r.Failure = budgetStopLead(outcome) + ": the step stopped before its work was done (" + r.Stops.tripwire + ")"
			r.FailureStop = outcome
		}
	case string(stepoutcome.PromptTokenBudget):
		r.Stops.promptBudget = orDefault("agent self-finalized on prompt-token budget (no detail provided)")
	case string(stepoutcome.IterationExhausted):
		// 14 of 47 failed steps in the 2026-08-16 ctx32k arm were iteration
		// caps, every one sitting exactly at its budget, and before this they
		// produced nothing judgeable.
		r.Stops.iterationCap = orDefault("agent self-finalized on the tool iteration cap (no detail provided)")
	case string(stepoutcome.DegenerateLoop):
		// The audit scan sees only repeats next to each other. An agent that was
		// stopped while it read in circles says so itself (LLD 09 §8.2d, #1358).
		if r.LoopDetail == "" {
			r.LoopDetail = orDefault("agent stopped in a degenerate loop (no detail provided)")
		}
	}
}

// agentContractError checks the result against the step's output contract: the
// role's required keys and the enum values of the schema the model was handed
// (D6; that schema is nil on a recovery hop, and the required-keys half does
// not depend on it). It returns the refusal ("" when met) and the agent's own
// stop when that is why the result was cut short, so the task class comes from
// the stop (GitHub #984).
//
// It reads the raw bytes: the message holds key names from the role's config
// and no payload content. On the redacted form it reported every required key
// missing whenever redaction broke the JSON, which is pinned by
// TestValidateRequiredOutputKeys_rawPassesWhereRedactedFails.
func (e *Executor) agentContractError(raw []byte, role string, contractRole *registry.SwarmRole, opts *agentInputOpts) (msg, stop string) {
	if len(raw) == 0 {
		return "", ""
	}
	required, effective := outputContract(contractRole.RequiredOutputKeys, opts)
	msg = e.checkOutputContract(raw, role, required, effective)
	if msg == "" {
		return "", ""
	}
	return requiredKeysContractError(msg, raw)
}
