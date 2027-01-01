package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1348: the choice how reports reach the operator, and the reports, over REST.
func TestMissionReports1348(t *testing.T) {
	h, repo := missionHarness(t)
	code, body := h.do(t, http.MethodPost, missionsPath, adminKey466, `{"charter":"Water the garden.","reports":"hourly"}`)
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "each, daily, none")
	code, body = h.do(t, http.MethodPost, missionsPath, adminKey466, `{"charter":"Water the garden.","reports":"daily"}`)
	require.Equal(t, http.StatusCreated, code, body)
	var m MissionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &m))
	require.Equal(t, "daily", m.Reports)
	code, body = h.do(t, http.MethodPost, missionsPath+"/"+m.ID+"/edit", adminKey466, `{"reports":"each"}`)
	require.Equal(t, http.StatusOK, code, body)

	turn, err := repo.ClaimDue(t.Context(), time.Now(), time.Now().Add(time.Minute))
	require.NoError(t, err)
	_, err = repo.AddReport(t.Context(), turn.TurnNo, persistence.MissionReport{MissionID: m.ID, Hash: "h", Body: "The roses need water.",
		Outside: true, MessageSeq: 1, CreatedAt: time.Now()}, 10)
	require.NoError(t, err)
	code, body = h.do(t, http.MethodGet, missionsPath+"/"+m.ID, adminKey466, "")
	require.Equal(t, http.StatusOK, code, body)
	var d MissionDetailJSON
	require.NoError(t, json.Unmarshal([]byte(body), &d))
	require.Equal(t, "each", d.Reports)
	require.Len(t, d.ReportList, 1)
	require.Equal(t, "The roses need water.", d.ReportList[0].Text)
	require.True(t, d.ReportList[0].Outside)
	require.Equal(t, "waiting", d.ReportList[0].Delivery)
	require.False(t, d.Unreached, "a daemon that says nothing of channels is taken to have one")
}

// GitHub #1361: the answer says when no channel brings the reports.
func TestMissionReports1361_NoChannelIsSaid(t *testing.T) {
	require.True(t, missionDetailJSON(&missions.Detail{Mission: &persistence.Mission{ID: "m1"}, Unreached: true}).Unreached)
}
