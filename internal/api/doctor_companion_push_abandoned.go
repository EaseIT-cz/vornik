package api

import (
	"context"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/httpx/urlhost"

	"vornik.io/vornik/internal/persistence"
)

// Doctor check companion_push_abandoned (GitHub #1149; broker push design,
// amendment 2026-12-17).

// abandonedPushNamed is how many abandoned pushes the check names.
const abandonedPushNamed = 20

// SetAbandonedPushes wires the companion_push_abandoned check. Nil leaves it
// SKIPPED (companion push is off).
func (h *DoctorHandlers) SetAbandonedPushes(l persistence.AbandonedPushLister) {
	h.abandonedPushes = l
}

// checkCompanionPushAbandoned names the pushes the pusher gave up on after 10
// failed passes. Read-only. It names the target's host only: a URL may carry
// a secret in its path or query.
func (h *DoctorHandlers) checkCompanionPushAbandoned(ctx context.Context) DoctorCheck {
	const name = "companion_push_abandoned"
	if h.abandonedPushes == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "companion push is not wired"}
	}
	rows, total, err := h.abandonedPushes.AbandonedPushes(ctx, abandonedPushNamed)
	if err != nil {
		return DoctorCheck{Name: name, Status: "ERROR", Message: "list abandoned pushes: " + err.Error()}
	}
	if total == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: "no abandoned companion pushes"}
	}
	items := make([]string, 0, len(rows))
	for _, r := range rows {
		what := "task " + r.TaskID
		if r.ActionID != "" {
			what = fmt.Sprintf("action %s (task %s)", r.ActionID, r.TaskID)
		}
		host := urlhost.Of(r.URL)
		if host == "" {
			host = "?"
		}
		items = append(items, fmt.Sprintf("%s: %s not delivered to %s", what, strings.TrimPrefix(r.Name, persistence.PushAbandonedPrefix), host))
	}
	return DoctorCheck{Name: name, Status: "WARNING", Items: items, Message: fmt.Sprintf(
		"%d pushes abandoned after 10 failed passes (%d named). The client still reads each state with status. "+
			"To recover: fix the receiver (address, allowed_cidrs, its availability); the next state of each task is pushed again, "+
			"and retention deletes these rows once no push can use them (at the earliest 7 days after the target was registered)", total, len(rows))}
}
