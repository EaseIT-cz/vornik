package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/registry"
)

// missionTeam1345 is a registry whose one swarm (of projects without a swarm
// id) can run the workflow research.
func missionTeam1345() *registry.Registry {
	reg := registry.New()
	registry.SeedSwarmsForTest(reg, map[string]*registry.Swarm{"": {Roles: []registry.SwarmRole{{Name: "researcher"}}}})
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{"research": {ID: "research",
		Steps: map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "researcher"}}}})
	return reg
}

// GitHub #1345: the starting points are listed with what the project lacks, and
// a filled one is a charter that has started nothing.
func TestMissionStarters1345_ListAndFill(t *testing.T) {
	h, repo := missionHarness(t)
	code, body := h.do(t, http.MethodGet, missionsPath+"/starters", adminKey466, "")
	require.Equal(t, http.StatusOK, code, body)
	var list missions.StarterList
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Starters, 6)
	require.Equal(t, "watch-topic", list.Starters[0].ID)
	require.Equal(t, []string{"research"}, list.Starters[0].Workflows)
	require.NotEmpty(t, list.Starters[0].Needs, "no web tool is connected")

	code, body = h.do(t, http.MethodPost, missionsPath+"/starters/watch-topic", adminKey466, `{"answers":{"topic":"The river.","sources":"https://a.example"}}`)
	require.Equal(t, http.StatusOK, code, body)
	var filled missions.StarterCharter
	require.NoError(t, json.Unmarshal([]byte(body), &filled))
	assert.Contains(t, filled.Charter, "The river.")
	assert.Positive(t, filled.DailyTokens)
	rows, err := repo.List(t.Context(), "alpha")
	require.NoError(t, err)
	require.Empty(t, rows)

	code, body = h.do(t, http.MethodPost, missionsPath+"/starters/watch-topic", adminKey466, `{"answers":{}}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body, "still to answer")
	code, _ = h.do(t, http.MethodDelete, missionsPath+"/starters/watch-topic", adminKey466, "")
	require.Equal(t, http.StatusMethodNotAllowed, code)
}
