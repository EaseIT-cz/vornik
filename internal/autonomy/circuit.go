package autonomy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// The failure circuit of autonomous work (design 11, amendment 2026-12-27,
// GitHub #1553). It is computed from the project's recent tasks alone, so a
// restart neither opens nor closes it.

const (
	defaultPollInterval = 5 * time.Minute
	// circuitMinWait is the shortest time without a new task before a trial.
	circuitMinWait = 6 * time.Hour
	circuitWindow  = 12
)

// CircuitOpen is the circuit for other makers of autonomous tasks (missions,
// GitHub #1230): it says why no more should start, judged on the project's
// most recent tasks.
func CircuitOpen(project *registry.Project, tasks []*persistence.Task, now time.Time) (reason string, open bool) {
	reason, _, open = autonomyCircuitOpen(project, tasks, now)
	return reason, open
}

// circuitWait is how long an open circuit waits for a trial: 6 hours, or two
// poll intervals when that is longer.
func circuitWait(project *registry.Project) time.Duration {
	interval := defaultPollInterval
	if project != nil {
		if d, err := time.ParseDuration(project.Autonomy.PollInterval); err == nil && d > 0 {
			interval = d
		}
	}
	return max(circuitMinWait, 2*interval)
}

// autonomyCircuitOpen says whether new autonomous tasks are stopped, why, and
// since when. Too many failures open it. Once nothing has ended for
// circuitWait, one trial task may start; when it completes, what ended before
// it no longer counts.
func autonomyCircuitOpen(project *registry.Project, tasks []*persistence.Task, now time.Time) (reason string, since time.Time, open bool) {
	var ended []autonomyTaskSummary
	var live *autonomyTaskSummary
	bare := 0
	for _, task := range tasks {
		summary := summarizeAutonomyTask(task)
		if summary.source != persistence.TaskCreationSourceAutonomous {
			continue
		}
		switch summary.status {
		case persistence.TaskStatusCompleted, persistence.TaskStatusFailed:
			ended = append(ended, summary)
		case persistence.TaskStatusCancelled:
			// Only a cancel with a recorded cause, e.g. an approval timeout,
			// counts. A bare operator cancel is dropped before the window is
			// cut (#369 Q15b, decision B; outcome-quality Amendment
			// 2026-11-18, item 2).
			if strings.TrimSpace(summary.lastError) == "" {
				bare++
				continue
			}
			ended = append(ended, summary)
		case persistence.TaskStatusClosed:
		default:
			live = &summary
		}
	}
	slices.SortStableFunc(ended, func(a, b autonomyTaskSummary) int { return b.endedAt.Compare(a.endedAt) })
	wait := circuitWait(project)
	for i := 0; i+1 < len(ended); i++ {
		if ended[i].status == persistence.TaskStatusCompleted && ended[i].createdAt.Sub(ended[i+1].endedAt) >= wait {
			ended = ended[:i+1] // a trial that completed
			break
		}
	}
	failed, cancelled, completed, open := circuitCounts(ended)
	if !open {
		return "", time.Time{}, false
	}
	trialAt := ended[0].endedAt.Add(wait)
	next := "one trial task may start after " + trialAt.UTC().Format("2006-01-02 15:04 UTC")
	if !now.Before(trialAt) {
		if live == nil {
			return "", time.Time{}, false
		}
		next = fmt.Sprintf("one trial task may start when task %s (%s) has ended", live.id, live.status)
	}
	for rest := ended; ; rest = rest[1:] {
		if _, _, _, still := circuitCounts(rest); !still {
			break
		}
		since = rest[0].endedAt
	}
	// The reason reports failed and caused cancels apart, and the bare
	// cancels left out, so an operator can tell failing work from work they
	// stopped (§S7 #15, #369 Q15b).
	return fmt.Sprintf("recent autonomous completion ratio too low (%d failed, %d cancelled with a cause, %d completed; %d bare operator cancels left out); %s",
		failed, cancelled, completed, bare, next), since, true
}

// circuitCounts counts the newest circuitWindow of ended and says whether they
// open the circuit.
func circuitCounts(ended []autonomyTaskSummary) (failed, cancelled, completed int, open bool) {
	if len(ended) > circuitWindow {
		ended = ended[:circuitWindow]
	}
	for _, task := range ended {
		switch task.status {
		case persistence.TaskStatusCompleted:
			completed++
		case persistence.TaskStatusFailed:
			failed++
		case persistence.TaskStatusCancelled:
			cancelled++
		}
	}
	failures := failed + cancelled
	return failed, cancelled, completed, len(ended) >= 8 && failures >= 6 && failures > completed*2
}

// logCircuitOpen warns once per opening: the evaluation rows say whether a
// tick already met this one.
func (m *Manager) logCircuitOpen(ctx context.Context, projectID, reason string, since time.Time) {
	event := m.logger.Warn()
	if m.evalRepo != nil {
		if told, err := m.latestEvaluation(ctx, projectID, persistence.AutonomyOutcomeCircuitOpen); err == nil && told != nil && !told.CreatedAt.Before(since) {
			event = m.logger.Debug()
		}
	}
	event.Str("project", projectID).Str("reason", reason).Time("since", since).
		Msg("autonomy: too many tasks failed; no new autonomous task starts in this project")
}
