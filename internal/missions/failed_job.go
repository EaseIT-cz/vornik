package missions

import (
	"context"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// A mission's failed job in the operator's queue (GitHub #1421; design 10.33).

// FailedJob is a failed task of a mission that has not ended.
type FailedJob struct {
	Mission *persistence.Mission
	// Again: the same work goes on in a later task (goesOnIn). The failed one
	// asks nobody any more.
	Again bool
	// Words say who deals with the failure and what that waits for.
	Words string
}

// maxLaterTasks bounds the newest tasks of a mission that are looked through.
const maxLaterTasks = 200

// FailedJobs returns, by the id of the task, those of the given tasks that
// failed below a mission that has not ended. It costs two reads for each such
// mission. A mission that cannot be read is logged and left out: its jobs then
// ask as every failed task does.
func (s *Service) FailedJobs(ctx context.Context, tasks []*persistence.Task) map[string]FailedJob {
	byMission := map[string][]*persistence.Task{}
	for _, t := range tasks {
		if t.Status == persistence.TaskStatusFailed && t.MissionID != nil {
			byMission[*t.MissionID] = append(byMission[*t.MissionID], t)
		}
	}
	out := map[string]FailedJob{}
	for id, failed := range byMission {
		m, err := s.Missions.Get(ctx, id)
		if err == nil && m.Status == persistence.MissionStopped {
			continue
		}
		var all []*persistence.Task
		if err == nil {
			all, err = s.Tasks.List(ctx, persistence.TaskFilter{MissionID: &id, PageSize: maxLaterTasks})
		}
		if err != nil {
			s.Log.Warn().Err(err).Str("mission_id", id).Msg("missions: a mission's failed jobs are shown without what the mission does about them")
			continue
		}
		for _, t := range failed {
			out[t.ID] = FailedJob{Mission: m, Again: slices.ContainsFunc(all, func(later *persistence.Task) bool { return goesOnIn(t, later) }),
				Words: failedJobWords(m, t, s.Now())}
		}
	}
	return out
}

// goesOnIn reports whether later is the same work as the failed task.
func goesOnIn(failed, later *persistence.Task) bool {
	if later.Status == persistence.TaskStatusCancelled {
		return false
	}
	if later.IdempotencyKey != nil && *later.IdempotencyKey == persistence.ContinuationKeyPrefix+failed.ID {
		return true
	}
	if !later.CreatedAt.After(failed.CreatedAt) {
		return false
	}
	was, is := issuesOf(failed), issuesOf(later)
	if len(was) == 0 && len(is) == 0 {
		// Without an issue nothing names the work. A job that never ran for want
		// of its dependencies is done by the next start of its workflow. Its last
		// write stands for its end (the reads leave FailedAt out): a later write
		// only keeps it in the queue.
		return lacksDependencies(failed) && later.CreatedAt.After(failed.UpdatedAt) && sameText(failed.WorkflowID, later.WorkflowID)
	}
	return slices.ContainsFunc(was, func(issue string) bool { return slices.Contains(is, issue) })
}

func sameText(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }

func failedJobWords(m *persistence.Mission, t *persistence.Task, now time.Time) string {
	state := m.State(now)
	needs := ""
	if lacksDependencies(t) {
		needs = "The project's dependencies are not installed. " + installThem(m.ProjectID)
	}
	switch state.Kind {
	case persistence.MissionStatePaused:
		return strings.TrimSpace(needs + " This is a job of a mission, and the mission is paused: it deals with this when you resume it.")
	case persistence.MissionStateAsks:
		return strings.TrimSpace(needs + " This is a job of a mission, and the mission waits for your answer: it deals with this after that.")
	}
	words := "The mission this job belongs to deals with it: it reads what went wrong and decides what comes next."
	if needs != "" {
		words = needs + " " + thenAgain
	}
	switch state.Kind {
	case persistence.MissionStateFailing:
		words += " The mission itself is held up now. " + state.Failing
	case persistence.MissionStateLimit:
		words = strings.Replace(words, thenAgain, "The mission then starts the work again by itself.", 1) // a message does not wake it
		words += " The mission sleeps at a limit until " + persistence.MissionClock(*state.Until) + "."
	}
	return words
}

func lacksDependencies(t *persistence.Task) bool {
	return t.Status == persistence.TaskStatusFailed && t.LastErrorClass != nil && *t.LastErrorClass == persistence.TaskFailureClassDependenciesMissing
}

func installThem(projectID string) string {
	return "Run this on Vornik's host: vornikctl deps install " + projectID + "."
}

const thenAgain = "The mission then starts the work again by itself, or at once when you write to it."

// What a mission does with a message that it cannot read within seconds.
const (
	saidFailing = "The mission tries again now. If that fails too, your message is kept, and it reads it at its next try."
	saidPaused  = "The mission is paused. It reads this when you resume it."
	saidLimit   = "The mission sleeps at a limit. Your message is kept, and it reads it when it wakes."
)

// SaidNote says when a mission reads a message that was just sent to it, ""
// when nothing holds it back.
func SaidNote(m *persistence.Mission, now time.Time) string {
	return SaidNotes[m.State(now).Kind]
}

// SaidNotes are the texts of SaidNote by what the mission does.
var SaidNotes = map[persistence.MissionStateKind]string{persistence.MissionStateFailing: saidFailing,
	persistence.MissionStatePaused: saidPaused, persistence.MissionStateLimit: saidLimit}
