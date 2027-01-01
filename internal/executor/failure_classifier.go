package executor

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectdeps"
)

// Three rules match a whole word, not a substring (GitHub #878): as
// substrings, "gate " matched "investigate " and "delegate ", "exec" matched
// "execution" and "executor", and "429" matched a token count such as 14290.
// Permanent-failure design, "Amendment 2026-11-23".
var (
	gateWord = regexp.MustCompile(`\bgate\s`)
	execWord = regexp.MustCompile(`\bexec\b`)
	word429  = regexp.MustCompile(`\b429\b`)
)

// ClassifyExecutionFailure maps a Go error surfaced from execution to a
// typed failure class recorded alongside the freeform message on the
// task row. Purpose: let operators group failures ("how many LLM 5xx in
// the last day?", "which projects are hitting gate failures?") without
// string-matching the log lines. The mapping is deliberately narrow —
// ambiguous errors fall to UNKNOWN rather than being guessed, because
// a wrong classification is worse than no classification when it drives
// retry policy.
//
// Call this at the executor's terminal-failure points and pass the
// returned class on ReleaseOptions.ErrorClass.
func ClassifyExecutionFailure(err error, hint string) string {
	if err == nil && hint == "" {
		return ""
	}
	var text string
	if err != nil {
		// Classify on the daemon's message, not the container-log tail appended
		// after it — otherwise a phrase the agent printed decides the error
		// class. See containerLogDelimiter.
		text = errorBeforeLogTail(err.Error())
	}
	if hint != "" {
		// Hint + message increases signal density; merge with a newline
		// because neither half should contain one and the merged body
		// is only pattern-matched below.
		//
		// The hint is cut at the log tail too. handleFailure passes the
		// error's full message as the hint, so cutting only err let the
		// 400-line tail back in: 25 of 34 MERGE_FAILED rows on prod in the
		// 30 days to 2026-10-12 were container crashes whose tail said
		// "worktree" and "fail" (GitHub #353, permanent-failure design §9.2 M2).
		text = errorBeforeLogTail(hint) + "\n" + text
	}
	lowered := strings.ToLower(text)

	// Typed classes first — an error that knows its own class is
	// authoritative and immune to message-text drift. The N4 delegation
	// guards raise *delegationGuardError, which implements this interface.
	var classed interface{ FailureClass() string }
	if errors.As(err, &classed) {
		if c := classed.FailureClass(); c != "" {
			return c
		}
	}

	// A forge that judged its own HTTP status is authoritative for the same
	// reason: permanence was decided where the status code was in hand, not
	// inferred from a rendered sentence. This is the mapping that lets a
	// GitHub 404 stop the retry ladder instead of burning the whole budget on
	// a PR that does not exist. The class constant lives in persistence and is
	// referenced here rather than duplicated into internal/forge.
	if pe, permanent := forge.AsPermanent(err); permanent {
		// Status 0: permanence decided from the payload — the job names no
		// pull request or issue. That is the workflow's fault, not the
		// target's, and gets its own class so the playbook does not send the
		// operator to check repository access (CI-outcomes design §18).
		if pe.Status == 0 {
			return persistence.TaskFailureClassForgeJobNoTarget
		}
		return persistence.TaskFailureClassForgeTargetUnavailable
	}

	if _, limited := forge.AsRateLimited(err); limited {
		return persistence.TaskFailureClassRateLimited
	}

	// Structural classes first — context cancellation / deadline are
	// the most reliable signals because they come from stdlib errors
	// rather than string munging.
	if errors.Is(err, context.DeadlineExceeded) {
		return persistence.TaskFailureClassTimeout
	}
	if errors.Is(err, context.Canceled) {
		return persistence.TaskFailureClassCancelled
	}

	// An agent container that exited non-zero without saying why is a
	// runtime failure, decided from the type the exit-code fallback raises
	// (design §9.2 M3). Its message is only "container exited with code N"
	// plus a log tail, so no text rule could tell it apart honestly.
	if isContainerCrash(err) {
		return persistence.TaskFailureClassRuntimeError
	}
	// A container the runtime did not start, and a stop the agent recorded as
	// the failure's cause, are facts the daemon held when it built the error
	// (permanent-failure design §10.2 K1–K3). Text cannot produce these.
	if c := classFromAgentStop(err); c != "" {
		return c
	}
	// Dependencies nobody installed, decided where the mount was refused
	// (GitHub #1365).
	if errors.Is(err, projectdeps.ErrNotInstalled) || errors.Is(err, projectdeps.ErrInstalledForOtherImage) {
		return persistence.TaskFailureClassDependenciesMissing
	}
	if isRuntimeStartFailure(err) {
		return persistence.TaskFailureClassRuntimeError
	}

	switch {
	// Hallucinated-placement is matched FIRST because its surrounding
	// verifier wrapper ("phase-2 verifier(s) failed: ...") also
	// contains the substring "tool" (the verifier mentions the broker
	// tool name in its detail), and we don't want the generic "tool"
	// fall-through to mask the more specific class. The needle is the
	// verifier detail's stable lead phrase, written deliberately in
	// the verifier so the classifier can lift it back out without
	// fragile string-matching against the audit-vs-claim counts.
	case containsAny(lowered, "hallucinated placement"):
		return persistence.TaskFailureClassHallucinatedPlacement
	// Secret-leak block is matched next because the message body is
	// authoritative — the executor sets it to "secret_leak: N
	// finding(s)" via ErrSecretLeakBlocked. We don't want a later
	// branch (e.g. the generic "tool" fall-through) to mask it.
	case containsAny(lowered, "secret_leak", "secret leak"):
		return persistence.TaskFailureClassSecretLeak
	// Tool-iteration cap is matched BEFORE the generic "tool" branch
	// because the agent's hardcoded message contains "Tool iteration
	// limit" — without this earlier match, every iteration-cap
	// failure would land in TOOL_ERROR and the checkpoint+continue
	// machinery would never see it.
	case containsAny(lowered, "tool iteration limit", "tool iteration cap"):
		return persistence.TaskFailureClassToolIterationLimit
	// No text rule produces MERGE_FAILED: the merge-back raises
	// *mergeBackError, which names its class above. The substring rule
	// that was here ("merge"/"worktree" + "fail"/"could not") matched
	// container crashes and container start failures whose messages name a
	// worktree path (GitHub #353, design §9.2 M1).
	case gateWord.MatchString(lowered) || containsAny(lowered, "gate_failed", "condition"):
		return persistence.TaskFailureClassGateFailed
	// Loop-cap escalation must be matched BEFORE the generic
	// schema-violation branch — its message contains "schema
	// violation" too (it's an escalation of one), but the typed
	// class is INVALID_OUTPUT_LOOP, not the per-attempt
	// INVALID_OUTPUT, so the dashboard can distinguish "one bad
	// attempt" from "stuck in a loop the watchdog killed".
	case containsAny(lowered, "shape retry loop cap hit"):
		return persistence.TaskFailureClassInvalidOutputLoop
	case containsAny(lowered, "invalid json", "parse", "unmarshal", "schema violation", "could not parse", "plausibility violation"):
		return persistence.TaskFailureClassInvalidOutput
	// The phrases the code's missing-role errors use (plan.go, autonomy,
	// dispatcher, the assistant). Not the bare word "role ": text that only
	// mentions a role, such as the output-cap message's "raise the role's
	// maxTokens", is not a missing role (GitHub #863).
	case containsAny(lowered, "not present in swarm", "not present in the project's swarm", "not in swarm", "not found in swarm", "workflow role"):
		return persistence.TaskFailureClassWorkflowRole
	case containsAny(lowered, "workflow not found", "step .* not found", "workflow configuration"):
		return persistence.TaskFailureClassWorkflowCfg
	// Agent-container failures preserve the proxy's stable MODEL_UNHEALTHY
	// marker in the task error. Keep it in the LLM failure family so task
	// diagnosis does not call a known model-circuit failure UNKNOWN.
	case containsAny(lowered, "model_unhealthy", "model unhealthy"):
		return persistence.TaskFailureClassLLMError
	// Not the bare word "upstream": the agent's missing-prerequisite message
	// names "an upstream role" (GitHub #918, design follow-up F1).
	case containsAny(lowered, "chat provider", "llm", "anthropic", "openai", "gateway", "upstream provider", "upstream model", "502 bad gateway", "503 service", "stream closed"):
		return persistence.TaskFailureClassLLMError
	case containsAny(lowered, "rate limit", "too many requests") || word429.MatchString(lowered):
		return persistence.TaskFailureClassRateLimited
	case containsAny(lowered, "budget", "spend cap", "over budget"):
		return persistence.TaskFailureClassBudgetBlocked
	case containsAny(lowered, "lease expired", "lease recovery"):
		return persistence.TaskFailureClassLeaseExpired
	case containsAny(lowered, "orphaned execution"):
		return persistence.TaskFailureClassOrphaned
	case containsAny(lowered, "tool ", "shell", "podman", "container", "runtime") || execWord.MatchString(lowered):
		return persistence.TaskFailureClassToolError
	case containsAny(lowered, "cancelled", "canceled"):
		return persistence.TaskFailureClassCancelled
	case containsAny(lowered, "timeout", "timed out", "deadline"):
		return persistence.TaskFailureClassTimeout
	}

	return persistence.TaskFailureClassUnknown
}

// containsAny returns true when any of the needles appears in hay. The
// needles are lowercased literals; hay is expected to already be
// lowercased by the caller.
func containsAny(hay string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(hay, n) {
			return true
		}
	}
	return false
}
