package missions

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/taintlineage"
)

// GitHub #1300, found on 2026-12-24 on the first live draft (#1299): title, text
// and commit message said nothing about the change. The description has to be
// there too when the draft was held and allowed, where no agent runs again.
func TestMissionIssue_TheDraftSaysWhatTheTaskWrote(t *testing.T) {
	for name, mode := range map[string]taintlineage.Mode{"at once": taintlineage.ModeAdvisory, "after a hold": taintlineage.ModeEnforce} {
		t.Run(name, func(t *testing.T) {
			w := newForgeWorld(t)
			w.mode = mode
			w.rt.results["coder"] = `{"status":"COMPLETED","message":"m","change_request":{"title":"fix: a new seal","text":"The seal was worn. Closes #1."}}`
			m := w.start(StartParams{})
			w.model.then(onIssue(7))
			w.scan()
			task := w.only(m.ID)
			var held *executor.HeldChange
			if mode == taintlineage.ModeEnforce {
				w.parkedWith(task.ID)
				run, err := sqlite.NewExecutionRepository(w.db.DB).GetByTaskID(w.ctx, task.ID)
				require.NoError(t, err)
				held = executor.HeldChangeOf(run)
				require.NotNil(t, held)
				w.allow(task.ID)
			}
			w.waitStatus(task.ID, persistence.TaskStatusCompleted)
			require.Len(t, w.drafts(), 1)
			d := w.drafts()[0]
			require.Equal(t, "fix: a new seal", d.Title)
			if held != nil { // GitHub #1295: what is approved is what is sent
				require.Equal(t, d.Title, held.Title)
				require.NotEmpty(t, held.Text)
				require.True(t, strings.HasPrefix(d.Body, held.Text), "only the AI notice may follow: %s", d.Body)
			}
			require.Contains(t, d.Body, "Refs #7.")
			require.Contains(t, d.Body, "The seal was worn. Closes # 1.")
			require.Equal(t, "fix: a new seal\n\nRefs #7", git(t, w.remote, "log", "-1", "--format=%B", d.Head))
		})
	}
}
