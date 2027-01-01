package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"vornik.io/vornik/internal/counterfactual"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1076 (autonomy black box design, amendment 2026-12-11): a
// counterfactual replay never acts on the world. The MCP gate already holds
// a replay's tool calls; this file holds everything else a running task
// does outside its own record.

// ClassReplaySideEffectRefused is the error class of a step a replay may not
// run.
const ClassReplaySideEffectRefused = "replay_side_effect_refused"

// errReplayRefused marks a refusal, so the system step's classifier can name
// its class.
var errReplayRefused = errors.New(ClassReplaySideEffectRefused)

// replaySafeHandlers are the system handlers that only read or compute
// inside the execution; a replay may run them. Any other handler, including
// one registered later, is refused in a replay.
var replaySafeHandlers = map[string]bool{
	"context.gather":          true,
	"text.readability":        true,
	"grooming.check_ledger":   true, // GitHub #1113: reads the run's own artifacts
	"grooming.publish_report": true, // GitHub #1336: reads and stores the run's own artifacts
	"grooming.next_page":      true, // GitHub #1239: reads the run's own artifacts and audit rows
	"forge.fetch_ci":          true,
	"forge.fetch_diff":        true,
}

// isReplayTask reports whether the task is a counterfactual replay. It reads
// the raw block, so a block a submitter forged also restricts its own task
// (fail-safe; #1073 decides only whether overrides apply).
func isReplayTask(task *persistence.Task) bool {
	return task != nil && counterfactual.ExtractPayload(task.Payload).IsReplay
}

// refuseInReplay returns the error a refused step fails with, and counts it.
func (e *Executor) refuseInReplay(task *persistence.Task, kind, what string) error {
	e.countReplayRefused(kind)
	e.logger.Info().Str("task_id", task.ID).Str("kind", kind).Str("what", what).
		Msg("replay: refused an action outside the replay")
	return fmt.Errorf("%w: a counterfactual replay may not run %s %s", errReplayRefused, kind, what)
}

func (e *Executor) countReplayRefused(kind string) {
	if e.metrics != nil && e.metrics.ReplaySideEffectRefusedTotal != nil {
		e.metrics.ReplaySideEffectRefusedTotal.WithLabelValues(kind).Inc()
	}
}

// refusingHandler stands in for a system handler a replay may not run.
type refusingHandler struct {
	e    *Executor
	task *persistence.Task
	name string
}

func (h refusingHandler) Name() string { return h.name }
func (h refusingHandler) Execute(context.Context, SystemStepInput) (SystemStepResult, error) {
	return SystemStepResult{}, h.e.refuseInReplay(h.task, "system", h.name)
}

// inheritReplay makes a child of a replay a replay too: it copies the
// parent's counterfactual block into the child's payload, and the parent's
// goal origin when the parent's block is trusted (#1073), so the child is
// held by every replay guard and the replay's overrides apply to it. A child
// of an ordinary task is left as it is.
//
// A child whose payload, or whose payload's context, is not a JSON object is
// refused (GitHub #1108 item 10): no reader could parse a wrapped copy, and
// refusing creates nothing, so it still fails closed.
func inheritReplay(parent, child *persistence.Task) error {
	if !isReplayTask(parent) || child == nil {
		return nil
	}
	// Fail closed (review 7b8b): a block that cannot be copied still makes
	// the child a replay, with an empty block (no overrides, every guard).
	block := json.RawMessage(`{}`)
	var pm struct {
		Context map[string]json.RawMessage `json:"context"`
	}
	if json.Unmarshal(parent.Payload, &pm) == nil && len(pm.Context["counterfactual"]) > 0 {
		block = pm.Context["counterfactual"]
	}
	cm := map[string]json.RawMessage{}
	if len(child.Payload) > 0 && json.Unmarshal(child.Payload, &cm) != nil {
		return fmt.Errorf("%w: a child of a counterfactual replay has a payload that is not a JSON object", errReplayRefused)
	}
	ctxm := map[string]json.RawMessage{}
	if raw := cm["context"]; len(raw) > 0 && json.Unmarshal(raw, &ctxm) != nil {
		return fmt.Errorf("%w: a child of a counterfactual replay has a payload context that is not a JSON object", errReplayRefused)
	}
	ctxm["counterfactual"] = block
	b, err := json.Marshal(ctxm)
	if err != nil {
		return fmt.Errorf("%w: encode the child's context: %v", errReplayRefused, err)
	}
	cm["context"] = b
	payload, err := json.Marshal(cm)
	if err != nil {
		return fmt.Errorf("%w: encode the child's payload: %v", errReplayRefused, err)
	}
	child.Payload = payload
	if !counterfactual.ForTask(parent.Payload, parent.GoalOrigin).Untrusted {
		child.GoalOrigin = parent.GoalOrigin
	}
	return nil
}
