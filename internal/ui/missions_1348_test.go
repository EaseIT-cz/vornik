package ui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1348: what a mission reported stands under its jobs and in the
// conversation, as text, and the operator chooses how it reaches them.
func TestMissions1348_Reports(t *testing.T) {
	g := newMissionRig(t)
	reaches := false
	g.svc.Reaches = func(string) bool { return reaches }
	m := g.mission("garden", "Water the garden.", func(m *persistence.Mission) { m.ReportMode = persistence.MissionReportsEach })
	assert.Contains(t, stageOf(t, g.get(missionPath(m)), "ml-reports"), "Nothing reported yet.")

	turn, err := g.repo.ClaimDue(t.Context(), time.Now(), time.Now().Add(time.Minute))
	if err != nil { // no wake time: the operator wakes it
		require.NoError(t, g.repo.AddOperatorMessage(t.Context(), m.ID, "wake up", g.now))
		turn, err = g.repo.ClaimDue(t.Context(), time.Now(), time.Now().Add(time.Minute))
	}
	require.NoError(t, err)
	require.NoError(t, g.repo.Append(t.Context(), m.ID, turn.TurnNo, []persistence.MissionMessage{{
		Kind: persistence.MissionMessageAssistant, Content: "I looked.", CreatedAt: g.now,
		ToolCalls: `[{"id":"a","type":"function","function":{"name":"report_to_operator","arguments":"{\"text\":\"x\"}"}},` +
			`{"id":"b","type":"function","function":{"name":"report_to_operator","arguments":"{\"text\":\"refused\"}"}}]`}}, nil))
	for i, body := range []string{"The roses need <b>water</b>, see https://a.example.", "Two.", "Three.", "Four."} {
		_, err := g.repo.AddReport(t.Context(), turn.TurnNo, persistence.MissionReport{MissionID: m.ID, Hash: body, Body: body,
			Outside: i == 0, MessageSeq: int64(1 + 10*i), CreatedAt: g.now}, 10)
		require.NoError(t, err)
	}

	page := g.get(missionPath(m))
	list := stageOf(t, page, "ml-reports")
	assert.Contains(t, list, "The roses need &lt;b&gt;water&lt;/b&gt;, see https://a.example.")
	assert.NotContains(t, list, "<a ", "no link out of a mission's words")
	assert.Contains(t, list, missions.ReportWarning)
	assert.Contains(t, list, "1 older report")
	assert.Less(t, strings.Index(list, "Four."), strings.Index(list, "Two."), "the newest first")
	assert.Contains(t, list, "No channel brings you")
	says := stageOf(t, page, "ml-says")
	assert.Contains(t, says, "The mission reported")
	assert.Contains(t, says, "The roses need")
	assert.Equal(t, 1, strings.Count(says, "report_to_operator"), "a refused report is only a tool it used")
	reaches = true
	assert.NotContains(t, g.get(missionPath(m)), "No channel brings you")

	was := hiddenIn(t, g.get(missionPath(m)+"?tab=rules"), "sw-when-daily")
	rec := g.post(m, "edit", url.Values{"was": {was}, "reports": {"none"}})
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	assert.Equal(t, persistence.MissionReportsNone, g.stored(m).ReportMode)
	assert.Contains(t, stageOf(t, g.get(missionPath(m)), "ml-reports"), "They are not sent to you.")
	evs, err := g.repo.PendingEvents(t.Context(), m.ID)
	require.NoError(t, err)
	for _, e := range evs {
		assert.Equal(t, "wake up", e.Text, "the mission is not told")
	}
	rec = g.post(m, "edit", url.Values{"was": {was}, "reports": {"daily"}})
	assert.Equal(t, http.StatusConflict, rec.Code, "an old page does not write over a newer choice")
	rec = g.post(m, "edit", url.Values{"was": {g.stored(m).SwitchMark()}, "reports": {"hourly"}})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// hiddenIn is the "was" of the form that holds the control with this id.
func hiddenIn(t *testing.T, page, id string) string {
	t.Helper()
	at := strings.Index(page, `id="`+id+`"`)
	require.Positive(t, at, "no control %s", id)
	return hidden(t, page[strings.LastIndex(page[:at], "<form"):], "was")
}
