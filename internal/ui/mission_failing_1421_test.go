package ui

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

const modelHost1421 = "model.internal:8080"

// failing makes a turn of the mission fail because its model is gone.
func (g *missionRig) failing(m *persistence.Mission, next time.Time) {
	g.t.Helper()
	require.NoError(g.t, g.repo.AddOperatorMessage(g.t.Context(), m.ID, "wake up", g.now))
	turn, err := g.repo.ClaimDue(g.t.Context(), g.now, g.now.Add(time.Minute))
	require.NoError(g.t, err)
	require.Equal(g.t, m.ID, turn.ID)
	evs, err := g.repo.PendingEvents(g.t.Context(), m.ID)
	require.NoError(g.t, err)
	require.NoError(g.t, g.repo.Append(g.t.Context(), m.ID, turn.TurnNo, []persistence.MissionMessage{
		{Kind: persistence.MissionMessageOperator, Content: "wake up", CreatedAt: g.now}}, []int64{evs[0].ID}))
	require.NoError(g.t, g.repo.EndTurn(g.t.Context(), m.ID, turn.TurnNo, persistence.MissionTurnEnd{Status: persistence.MissionActive,
		NextWakeAt: &next, NotBefore: &next, FailedTurns: 2, Notice: persistence.MissionModelSilent + "\n\nMore: Last error: Post http://" + modelHost1421 + ": connection refused"}))
}

// GitHub #1421, production, 2026-12-26: the first page showed a mission as
// working while its model was gone, and its failed job said nothing about it.
func TestMissionFailing1421_EveryPageSaysSo(t *testing.T) {
	g := newMissionRig(t)
	WithActivity(sqlite.NewActivityRepository(g.db.DB))(g.srv)
	m := g.mission("garden", "Water the garden.", nil)
	next := time.Now().UTC().Add(30 * time.Minute).Truncate(time.Second)
	g.failing(m, next)
	g.task(m, "Fill the can", persistence.TaskStatusRunning, nil)
	again := "It tries again at " + persistence.MissionClock(next) + "."

	for _, path := range []string{"/", "/missions", missionPath(m)} {
		page := g.get(path)
		assert.Contains(t, page, "Its model does not answer", path)
		assert.Contains(t, page, again+" 1 job in flight.", path)
		assert.NotContains(t, page, ">Working<", path)
		if path != missionPath(m) {
			assert.NotContains(t, page, modelHost1421, path)
		} else {
			assert.Contains(t, page, modelHost1421, "the page for administrators has the cause")
		}
	}
	assert.Contains(t, g.get("/"), "Mission held up", "the feed")
	member := g.do(http.MethodGet, missionPath(m), &member754, nil, "same-origin")
	assert.NotEqual(t, http.StatusOK, member.Code)
	assert.NotContains(t, member.Body.String(), modelHost1421)

	rec := g.post(m, "say", url.Values{"text": {"carry on"}})
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	assert.Nil(t, g.stored(m).NotBefore)
	page := g.get(rec.Header().Get("Location")[len("/ui"):])
	assert.Contains(t, page, "Sent. The mission tries again now. If that fails too, your message is kept, and it reads it at its next try.")
	assert.Contains(t, page, "Its model did not answer")
}

func TestMissionFailing1421_AMessageThatWaits(t *testing.T) {
	g := newMissionRig(t)
	later := time.Now().Add(time.Hour)
	for want, change := range map[string]func(*persistence.Mission){
		"Sent. The mission reads it within seconds.":                                                nil,
		"Sent. The mission is paused. It reads this when you resume it.":                            func(m *persistence.Mission) { m.Status = persistence.MissionPaused },
		"Sent. The mission sleeps at a limit. Your message is kept, and it reads it when it wakes.": func(m *persistence.Mission) { m.NotBefore = &later },
	} {
		m := g.mission("garden", "Water the garden.", nil)
		if change != nil {
			change(m)
			g.exec250(`UPDATE missions SET status = ?, not_before = ? WHERE id = ?`, string(m.Status), sqliteTimePtr1421(m.NotBefore), m.ID)
		}
		rec := g.post(m, "say", url.Values{"text": {"hello"}})
		require.Equal(t, http.StatusSeeOther, rec.Code)
		assert.Contains(t, g.get(rec.Header().Get("Location")[len("/ui"):]), want)
	}
	assert.Contains(t, g.get("/missions?done=say-nonsense"), "Not done.")
}

func sqliteTimePtr1421(at *time.Time) any {
	if at == nil {
		return nil
	}
	return persistence.SQLiteTime(*at)
}

func TestMissionFailing1421_TheFailedJobSaysWhoDealsWithIt(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	onIssue := func(prompt string, status persistence.TaskStatus, class string, at time.Time) *persistence.Task {
		t.Helper()
		task := g.task(m, prompt, status, nil)
		payload, err := json.Marshal(map[string]any{"context": map[string]any{"prompt": prompt, "forge_job": map[string]any{"repo": "o/r", "number": 7}}})
		require.NoError(t, err)
		g.exec250(`UPDATE tasks SET payload = ?, last_error_class = NULLIF(?, ''), created_at = ? WHERE id = ?`, string(payload), class, persistence.SQLiteTime(at), task.ID)
		return task
	}
	first := onIssue("Fix the tap", persistence.TaskStatusFailed, persistence.TaskFailureClassDependenciesMissing, g.now.Add(-time.Hour))
	const words = "The project&#39;s dependencies are not installed. Run this on Vornik&#39;s host: vornikctl deps install garden. The mission then starts the work again by itself, or at once when you write to it."
	link := `<a class="underline" href="/ui` + missionPath(m) + `">Open the mission</a>`
	for _, path := range []string{"/", "/inbox"} {
		page := g.get(path)
		assert.Contains(t, page, words+" "+link, path)
		for _, way := range []string{"Help me fix this", ">Retry<", ">Dismiss<"} {
			assert.Contains(t, page, way, path)
		}
	}
	member := g.do(http.MethodGet, "/inbox", &member754, nil, "same-origin").Body.String()
	assert.NotContains(t, member, "Open the mission", "only for those who may open it")

	other := g.task(m, "Cut the hedge", persistence.TaskStatusFailed, nil)
	page := g.get("/inbox")
	assert.Contains(t, page, "The mission this job belongs to deals with it: it reads what went wrong and decides what comes next.")

	second := onIssue("Fix the tap", persistence.TaskStatusRunning, "", g.now)
	page = g.get("/inbox")
	assert.NotContains(t, page, "inbox-item-"+first.ID, "job "+second.ID+" does the same work")
	assert.Contains(t, page, "inbox-item-"+other.ID)

	_, err := g.repo.Stop(t.Context(), m.ID, g.now)
	require.NoError(t, err)
	page = g.get("/inbox")
	assert.Contains(t, page, "inbox-item-"+first.ID, "an ended mission deals with nothing")
	assert.NotContains(t, page, "Open the mission")
}
