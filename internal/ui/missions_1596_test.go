package ui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// The operator answered a question and saw neither the answer nor that it had
// arrived; the answered question stayed at the end as "Its last notice", so the
// next day they answered it again (GitHub #1596, production, 2026-12-28).
func TestMissions1596_AnAnswerShowsAtOnceAndIsMarked(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, "Which bed first?")
	page := g.get(missionPath(m))
	rec := g.post(m, "say", url.Values{"text": {"The <b>roses</b>."}, "question": {hidden(t, page, "question")}})
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())

	page = g.get(missionPath(m))
	require.Contains(t, page, "The &lt;b&gt;roses&lt;/b&gt;.")
	require.Equal(t, 1, strings.Count(page, `data-mark="waiting"`))
	require.Contains(t, page, "Sent, not read yet")

	// The next turn reads it, as internal/missions does.
	at := g.now.Add(time.Minute)
	turn, err := g.repo.ClaimDue(t.Context(), at, at.Add(time.Minute))
	require.NoError(t, err)
	evs, err := g.repo.PendingEvents(t.Context(), m.ID)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.NoError(t, g.repo.Append(t.Context(), m.ID, turn.TurnNo, []persistence.MissionMessage{{Kind: persistence.MissionMessageOperator,
		Content: "The operator wrote at " + evs[0].CreatedAt.Format(time.RFC3339) + ":\n" + evs[0].Text, CreatedAt: at}}, []int64{evs[0].ID}))
	later := at.Add(time.Hour)
	require.NoError(t, g.repo.EndTurn(t.Context(), m.ID, turn.TurnNo, persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &later}))

	page = g.get(missionPath(m))
	require.Equal(t, 1, strings.Count(page, "The &lt;b&gt;roses&lt;/b&gt;."))
	require.NotContains(t, page, `data-mark="waiting"`)
	require.Contains(t, page, "Read by the mission")
	require.NotContains(t, page, "The operator wrote at", "the line is for the model; the page has the time already")
	require.NotContains(t, page, "Its last notice", "the question is answered")

	// What nobody will read any more does not wait.
	require.Equal(t, http.StatusSeeOther, g.post(m, "say", url.Values{"text": {"And the beans."}, "question": {"-"}}).Code)
	require.Equal(t, http.StatusSeeOther, g.post(m, "stop", nil).Code)
	page = g.get(missionPath(m))
	require.Contains(t, page, "Not read: the mission had ended")
}
