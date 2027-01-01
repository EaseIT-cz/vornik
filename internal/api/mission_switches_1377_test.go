package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1377: the switches for a mission's messages over REST. A left-out
// switch keeps its value; a new mission sends only what needs the operator.
func TestMissionSwitches1377(t *testing.T) {
	h, _ := missionHarness(t)
	read := func(body string) (m MissionJSON) {
		require.NoError(t, json.Unmarshal([]byte(body), &m))
		return m
	}
	code, body := h.do(t, http.MethodPost, missionsPath, adminKey466, `{"charter":"Water the garden."}`)
	require.Equal(t, http.StatusCreated, code, body)
	m := read(body)
	require.Equal(t, "none", m.Reports)
	require.Equal(t, []bool{true, false, false}, []bool{*m.Notify.NeedsYou, *m.Notify.JobResults, *m.Notify.Status})

	one := missionsPath + "/" + m.ID
	code, body = h.do(t, http.MethodPost, one+"/edit", adminKey466, `{"notify":{"needsYou":false,"status":true}}`)
	require.Equal(t, http.StatusOK, code, body)
	_, body = h.do(t, http.MethodGet, one, adminKey466, "")
	m = read(body)
	require.Equal(t, []bool{false, false, true}, []bool{*m.Notify.NeedsYou, *m.Notify.JobResults, *m.Notify.Status})

	code, body = h.do(t, http.MethodPost, one+"/edit", adminKey466, `{"notify":{"needs_you":false}}`)
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = h.do(t, http.MethodPost, one+"/edit", adminKey466, `{"notify":{}}`)
	require.Equal(t, http.StatusBadRequest, code, body)

	code, body = h.do(t, http.MethodPost, missionsPath, adminKey466, `{"charter":"Water.","notify":{"needsYou":false,"jobResults":true}}`)
	require.Equal(t, http.StatusCreated, code, body)
	m = read(body)
	require.Equal(t, []bool{false, true, false}, []bool{*m.Notify.NeedsYou, *m.Notify.JobResults, *m.Notify.Status})
}
