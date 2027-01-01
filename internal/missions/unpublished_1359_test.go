package missions

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

const (
	fit    = `{"status":"COMPLETED","message":"fixed","triage":{"fit":true}}`
	notFit = `{"status":"COMPLETED","message":"the defect is no longer present","triage":{"fit":false}}`
)

// endOf runs the mission's turn for the task's end and returns what the daemon
// itself said there: the event without what is marked as the task's own text.
func (w *forgeWorld) endOf(m *persistence.Mission, id string) string {
	w.t.Helper()
	w.waitStatus(id, persistence.TaskStatusCompleted)
	w.scan()
	_, event, found := strings.Cut(w.transcript(m.ID), "task "+id+" is now COMPLETED.")
	require.True(w.t, found, "the mission did not hear of the end")
	event, _, _ = strings.Cut(event, "<untrusted_content")
	return event
}

// GitHub #1359, production, 2026-12-25 (task_20261225053025_97c6c11db47a918e): an
// attempt made the fix and ran out of tool calls before the publishing step. The
// next one read that fix, answered "no longer present", and the task ended
// COMPLETED. Nobody was told that the fix was there and unpublished.
func TestMissionIssue_AnEndWithoutADraftNamesTheKeptWork(t *testing.T) {
	w := newForgeWorld(t)
	runs := 0
	w.rt.work["coder"] = func(tree string) {
		if runs++; runs > 1 {
			w.rt.results["coder"] = notFit
			return
		}
		write(t, tree, "tap.txt", "tight")
		w.rt.results["coder"] = `{"status":"FAILED","message":"Tool iteration limit (100) reached"}`
	}
	m := w.start(StartParams{})
	w.model.then(onIssueWith("triaged", 7))
	w.scan()
	task := w.tasksOf(m.ID)[0]
	end := w.endOf(m, task.ID)
	require.Greater(t, runs, 1)
	require.Empty(t, w.drafts())
	require.Contains(t, end, "published nothing")
	require.Contains(t, end, "1 commit that origin/main does not have")
	require.Contains(t, end, "refs/vornik/mission/"+task.ID)
	require.Equal(t, "tight", git(t, w.clone, "show", "refs/vornik/mission/"+task.ID+":tap.txt"), "the work must be where the note says")

	w.model.then(call("get_task_status", map[string]any{"task_id": task.ID}))
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "how did it end?"))
	w.scan()
	require.Equal(t, 2, strings.Count(w.transcript(m.ID), "1 commit that origin/main does not have"), "get_task_status must say it too")
}

func TestMissionIssue_NoNoteOnKeptWorkWhen(t *testing.T) {
	for name, tc := range map[string]struct {
		result string
		work   bool
		drafts int
	}{
		"the job published":           {fit, true, 1},
		"the job made nothing":        {notFit, false, 0},
		"it had nothing to be opened": {fit, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := newForgeWorld(t)
			w.rt.results["coder"] = tc.result
			w.rt.work["coder"] = func(tree string) {
				if tc.work {
					write(t, tree, "tap.txt", filepath.Base(tree))
				}
			}
			m := w.start(StartParams{})
			w.model.then(onIssueWith("triaged", 7))
			w.scan()
			end := w.endOf(m, w.only(m.ID).ID)
			require.Len(t, w.drafts(), tc.drafts)
			require.NotContains(t, end, "published nothing")
			// GitHub #1368, production, 2026-12-25: the mission asked its operator
			// about a draft "without an address", which the run had recorded.
			require.Equal(t, tc.drafts > 0, strings.Contains(end, "It opened the draft https://"), end)
		})
	}
}

// A round starts at the draft's commits, which main lacks. They are published.
func TestMissionDraft_ARoundWithoutChangesHasNoUnpublishedWork(t *testing.T) {
	w := newDraftWorld(t)
	w.gh.comment("Is this right?")
	w.rt.work = nil
	require.NotContains(t, w.endOf(w.mission, w.round().ID), "published nothing")
}
