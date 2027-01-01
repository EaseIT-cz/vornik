package executor

import (
	"sync"
	"time"

	"vornik.io/vornik/internal/forge"
)

// retryHolds carries, per task, the time before which a retry of a failed
// attempt cannot succeed because the model circuit that rejected it is still
// open (permanent-failure design §8.8 D2, GitHub #363), the project's
// dependencies are not installed (GitHub #1365), or the forge asked to wait
// (GitHub #1381). handleFailure writes
// it; the scheduler's taskFailed collects it through RetryNotBefore before
// it requeues the task. It lives only in memory, as the breaker does.
type retryHolds struct {
	mu sync.Mutex
	at map[string]retryHold
	// unspent marks a failed attempt the circuit fast-rejected, so it spent
	// no budget (GitHub #492); the value is when it was stored, for pruning.
	unspent map[string]time.Time
	// stalls counts a task's attempts in a row that a locked SQLite database
	// ended (stallNotSpent, GitHub #1128).
	stalls map[string]int
}

type retryHold struct {
	notBefore time.Time // on the breaker's clock
	why       string    // why the retry cannot succeed before; stored with the task's error
	stored    time.Time // on the wall clock, for pruning
}

// retryHoldMaxAge prunes an entry the scheduler never collected. However long
// the hold itself is, it is collected within one dispatch watch tick of being
// stored, so ten minutes is far past any real use.
const retryHoldMaxAge = 10 * time.Minute

// recordRetryHold stores the hold for a failed attempt that will retry, when
// err is a MODEL_UNHEALTHY reject (agenthealth.Registry.NextAdmission) or a
// forge's rate limit (GitHub #1381).
// Entries older than retryHoldMaxAge are pruned on every store, so one the
// scheduler never collects cannot accumulate.
func (e *Executor) recordRetryHold(taskID string, err error) {
	if at, basis, ok := e.agentHealth.NextAdmission(err); ok {
		e.holdRetry(taskID, at, basis, "the model's circuit cannot admit a call before then")
	} else if until, limited := forge.AsRateLimited(err); limited {
		e.holdRetry(taskID, until, "forge", "the forge takes no call before then (rate limit)")
	}
}

// holdRetry stores a hold until at. basis names it in the log.
func (e *Executor) holdRetry(taskID string, at time.Time, basis, why string) {
	now := time.Now()
	e.retryHold.mu.Lock()
	if e.retryHold.at == nil {
		e.retryHold.at = make(map[string]retryHold)
	}
	for id, h := range e.retryHold.at {
		if now.Sub(h.stored) > retryHoldMaxAge {
			delete(e.retryHold.at, id)
		}
	}
	e.retryHold.at[taskID] = retryHold{notBefore: at, why: why, stored: now}
	e.retryHold.mu.Unlock()
	e.logger.Info().Str("task_id", taskID).Time("not_before", at).Str("basis", basis).
		Msg("retry hold: the retry of the failed attempt waits")
}

// RetryNotBefore returns and forgets the hold recorded for taskID. A miss is
// (zero, "", false): no hold. Implements scheduler.RetryHoldSource.
func (e *Executor) RetryNotBefore(taskID string) (time.Time, string, bool) {
	e.retryHold.mu.Lock()
	defer e.retryHold.mu.Unlock()
	h, ok := e.retryHold.at[taskID]
	delete(e.retryHold.at, taskID)
	return h.notBefore, h.why, ok
}

// recordUnspentAttempt marks taskID's failed attempt as not spent: its model
// call was fast-rejected by an open circuit (permanent-failure design §8.8.5,
// GitHub #492). Stored beside the hold, pruned the same way.
func (e *Executor) recordUnspentAttempt(taskID string) {
	now := time.Now()
	e.retryHold.mu.Lock()
	defer e.retryHold.mu.Unlock()
	if e.retryHold.unspent == nil {
		e.retryHold.unspent = make(map[string]time.Time)
	}
	for id, at := range e.retryHold.unspent {
		if now.Sub(at) > retryHoldMaxAge {
			delete(e.retryHold.unspent, id)
		}
	}
	e.retryHold.unspent[taskID] = now
}

// AttemptNotSpent reports and forgets whether taskID's failed attempt was not
// spent. Implements scheduler.UnspentAttemptSource.
func (e *Executor) AttemptNotSpent(taskID string) bool {
	e.retryHold.mu.Lock()
	defer e.retryHold.mu.Unlock()
	_, ok := e.retryHold.unspent[taskID]
	delete(e.retryHold.unspent, taskID)
	return ok
}
