package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
)

// missionHarness is the real router over a real missions service, whose loop
// does not run.
func missionHarness(t *testing.T) (*harness466, persistence.MissionRepository) {
	t.Helper()
	h, repo, _ := missionHarnessDB(t)
	return h, repo
}

func missionHarnessDB(t *testing.T) (*harness466, persistence.MissionRepository, *sqlite.DB) {
	t.Helper()
	db := sqlitetest.Memory(t)
	repo := sqlite.NewMissionRepository(db.DB)
	svc := missions.New(missions.Deps{
		Missions: repo, Tasks: sqlite.NewTaskRepository(db.DB),
		Project: func(id string) *registry.Project {
			if id != "alpha" && id != "beta" {
				return nil
			}
			return &registry.Project{ID: id}
		},
		Config:     missionTeam1345(),
		Scrub:      func(s string) string { return s },
		ModelKnown: func(m string) bool { return m == "local-model" },
		Window:     func(string) int { return 100_000 },
		Log:        zerolog.Nop(),
	})
	return newHarness466With(t, []string{staticKey495}, WithMissions(svc)), repo, db
}

const missionsPath = "/api/v1/projects/alpha/missions"

// GitHub #1230: an operator starts, reads, answers, pauses, resumes and stops
// a mission over REST.
func TestMissions1230_OperatorFlow(t *testing.T) {
	h, repo := missionHarness(t)
	code, body := h.do(t, http.MethodPost, missionsPath, adminKey466, `{"charter":"Water the garden.","model":"local-model","dailyTokens":1000}`)
	require.Equal(t, http.StatusCreated, code, body)
	var m MissionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &m))
	require.Equal(t, "local-model", m.Model)
	require.EqualValues(t, 1000, m.DailyTokenLimit)
	stored, err := repo.Get(t.Context(), m.ID)
	require.NoError(t, err)
	require.NotEmpty(t, stored.CreatedBy)

	one := missionsPath + "/" + m.ID
	code, body = h.do(t, http.MethodPost, one+"/say", adminKey466, `{"text":"Start with the roses."}`)
	require.Equal(t, http.StatusOK, code, body)
	code, body = h.do(t, http.MethodGet, one, adminKey466, "")
	require.Equal(t, http.StatusOK, code, body)
	var d MissionDetailJSON
	require.NoError(t, json.Unmarshal([]byte(body), &d))
	require.Equal(t, 1, d.PendingEvents)

	for _, step := range []struct {
		action, status string
		changed        bool
	}{
		{"pause", "PAUSED", true}, {"pause", "PAUSED", false}, {"resume", "ACTIVE", true},
		{"stop", "STOPPED", true}, {"stop", "STOPPED", false},
	} {
		code, body = h.do(t, http.MethodPost, one+"/"+step.action, adminKey466, `{}`)
		require.Equal(t, http.StatusOK, code, body)
		var out struct {
			Status  string `json:"status"`
			Changed bool   `json:"changed"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &out))
		assert.Equal(t, step.status, out.Status, step.action)
		assert.Equal(t, step.changed, out.Changed, step.action)
	}
	code, body = h.do(t, http.MethodPost, one+"/say", adminKey466, `{"text":"go on"}`)
	require.Equal(t, http.StatusConflict, code, body)
	code, body = h.do(t, http.MethodGet, missionsPath, adminKey466, "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, body, m.ID)
}

func TestMissions1230_Refusals(t *testing.T) {
	h, repo := missionHarness(t)
	for name, body := range map[string]string{
		"model catalogue":   `{"charter":"x","model":"unknown-model"}`,
		"charter is empty":  `{"charter":""}`,
		"unknown field":     `{"charter":"x","autonomy":"full"}`,
		"is not valid: EOF": ``,
	} {
		code, got := h.do(t, http.MethodPost, missionsPath, adminKey466, body)
		assert.Equal(t, http.StatusBadRequest, code, got)
		assert.Contains(t, got, name)
	}
	rows, err := repo.List(t.Context(), "alpha")
	require.NoError(t, err)
	require.Empty(t, rows)

	// GitHub #1558: a typing mistake read as "this project has no missions".
	code, body := h.do(t, http.MethodGet, "/api/v1/projects/no-such/missions", adminKey466, "")
	require.Equal(t, http.StatusNotFound, code, body)

	// A mission is reached only through its own project.
	code, body = h.do(t, http.MethodPost, missionsPath, adminKey466, `{"charter":"x"}`)
	require.Equal(t, http.StatusCreated, code, body)
	var m MissionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &m))
	code, _ = h.do(t, http.MethodPost, "/api/v1/projects/beta/missions/"+m.ID+"/stop", adminKey466, `{}`)
	require.Equal(t, http.StatusNotFound, code)
	stored, err := repo.Get(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, persistence.MissionActive, stored.Status)
}

// Neither a key of the mission's own project nor an unscoped key without
// operator rights can use a missions route.
func TestMissions1230_NeedsOperatorRights(t *testing.T) {
	h, repo := missionHarness(t)
	for _, rt := range missionRoutes495() {
		code, _ := h.do(t, rt.method, rt.path, h.projectKey, rt.body)
		assert.Equal(t, http.StatusNotFound, code, "%s %s with the project's own key", rt.method, rt.path)
		code, _ = h.do(t, rt.method, rt.path, staticKey495, rt.body)
		assert.Equal(t, http.StatusForbidden, code, "%s %s with an unscoped key", rt.method, rt.path)
	}
	rows, err := repo.List(t.Context(), "alpha")
	require.NoError(t, err)
	require.Empty(t, rows)
}

// An agent's key, in every shape one is minted, is refused by name.
// missionRoutes495 is the missions' part of the census, by path.
func missionRoutes495() []route495 {
	var out []route495
	for _, rt := range operatorSurface495 {
		if strings.HasPrefix(rt.path, missionsPath) {
			out = append(out, rt)
		}
	}
	return out
}

func TestMissions1230_AgentKeyRefused(t *testing.T) {
	r := newRig467(t, persistence.TaskStatusRunning)
	for shape, key := range r.keys {
		for _, rt := range missionRoutes495() {
			path := "/api/v1/projects/" + tcProjectID + "/missions" + rt.path[len(missionsPath):]
			rec := r.do(rt.method, path, key, rt.body)
			assert.True(t, isAgentRefusal467(rec), "%s %s with a %s: %d %s", rt.method, path, shape, rec.Code, rec.Body)
		}
	}
}

// The operator sees what a mission has read, clears it, and the admin audit
// says who did and what it was (design 10.16).
func TestMissions1230_Untaint(t *testing.T) {
	h, repo, db := missionHarnessDB(t)
	audited := func() []*persistence.AdminAuditEntry {
		rows, err := sqlite.NewAdminAuditRepository(db.DB).List(t.Context(), persistence.AdminAuditFilter{Action: "mission.untaint", PageSize: 10})
		require.NoError(t, err)
		return rows
	}
	now := time.Now().UTC()
	m := &persistence.Mission{ID: "m1", ProjectID: "alpha", Charter: "c", Status: persistence.MissionActive,
		NextWakeAt: &now, DailyTokenLimit: 1000, CreatedAt: now}
	require.NoError(t, repo.Create(t.Context(), m))
	turn, err := repo.ClaimDue(t.Context(), now, now.Add(time.Minute))
	require.NoError(t, err)
	page := taintlineage.MissionSource(taintlineage.Classify([]taintlineage.ToolCall{{Tool: "web_fetch", Input: `{"url":"https://a.example/x"}`}}))
	require.NoError(t, repo.Append(t.Context(), m.ID, turn.TurnNo, []persistence.MissionMessage{
		{Kind: persistence.MissionMessageTool, Content: "x", CreatedAt: now,
			Sources: []persistence.MissionSource{page, {Hash: "broken", Sources: []byte(`{}`)}}}}, nil))

	require.NoError(t, repo.StoreSummary(t.Context(), m.ID, turn.TurnNo, "Done: one", 1))
	require.NoError(t, repo.SummaryFailed(t.Context(), m.ID, turn.TurnNo))

	one := missionsPath + "/m1"
	code, body := h.do(t, http.MethodGet, one, adminKey466, "")
	require.Equal(t, http.StatusOK, code, body)
	var d MissionDetailJSON
	require.NoError(t, json.Unmarshal([]byte(body), &d))
	require.Equal(t, []MissionSourceJSON{{Tool: "web_fetch", Ref: "https://a.example/x", Severity: "high"},
		{Tool: "(a record that cannot be read)", Severity: "unknown"}}, d.OutsideSources)
	require.EqualValues(t, 1, d.SummarizedTo)
	require.Equal(t, 1, d.SummaryFailures)

	code, body = h.do(t, http.MethodPost, one+"/untaint", adminKey466, `{}`)
	left, err := repo.Sources(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"changed":true`)
	require.Empty(t, left)
	rows := audited()
	require.Len(t, rows, 1)
	require.Equal(t, "mission.untaint", rows[0].Action)
	require.Equal(t, "m1", rows[0].Target)
	require.NotEmpty(t, rows[0].Principal)
	require.Contains(t, rows[0].Before, "https://a.example/x")

	code, body = h.do(t, http.MethodPost, one+"/untaint", adminKey466, `{}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"changed":false`)
	require.Len(t, audited(), 1, "nothing was cleared, so nothing is recorded")
}

// An edit is checked like a start, changes only what it names and is recorded.
func TestMissions1230_Edit(t *testing.T) {
	h, repo, db := missionHarnessDB(t)
	now := time.Now().UTC()
	m := &persistence.Mission{ID: "m1", ProjectID: "alpha", Charter: "old words", Status: persistence.MissionActive,
		NextWakeAt: &now, DailyTokenLimit: 1000, CreatedAt: now}
	require.NoError(t, repo.Create(t.Context(), m))
	edit := missionsPath + "/m1/edit"
	for body, want := range map[string]string{
		`{}`: "nothing to change", `{"charter":"  "}`: "empty", `{"dailyTokens":0}`: "more than 0",
		`{"model":"no-such-model"}`: "catalogue", `{"status":"ACTIVE"}`: "unknown field",
	} {
		code, got := h.do(t, http.MethodPost, edit, adminKey466, body)
		require.Equal(t, http.StatusBadRequest, code, body)
		require.Contains(t, got, want)
	}
	code, body := h.do(t, http.MethodPost, edit, adminKey466, `{"charter":"new words","dailyTokens":15000000}`)
	require.Equal(t, http.StatusOK, code, body)
	got, err := repo.Get(t.Context(), "m1")
	require.NoError(t, err)
	require.Equal(t, "new words", got.Charter)
	require.EqualValues(t, 15_000_000, got.DailyTokenLimit)
	rows, err := sqlite.NewAdminAuditRepository(db.DB).List(t.Context(), persistence.AdminAuditFilter{Action: "mission.edit", PageSize: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "a refused edit is not recorded")
	require.Contains(t, rows[0].Before, "old words")
	require.Contains(t, rows[0].After, "new words")
}

// Off by default: the routes say so.
func TestMissions1230_Off(t *testing.T) {
	h := newHarness495(t)
	code, body := h.do(t, http.MethodGet, missionsPath, adminKey466, "")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, body, "missions.enabled")
}

// A lease that ran out means nobody runs the turn: a daemon died in it.
func TestMissions1230_ExpiredLeaseIsNotRunning(t *testing.T) {
	past, future := time.Now().Add(-time.Second), time.Now().Add(time.Minute)
	require.False(t, missionJSON(&persistence.Mission{LeaseExpiresAt: &past}).Running)
	require.True(t, missionJSON(&persistence.Mission{LeaseExpiresAt: &future}).Running)
	require.False(t, missionJSON(&persistence.Mission{}).Running)
}

// GitHub #1495, found at review: a mission started with a stored key named
// nobody, so the access report of the key's owner missed it. Such a key has to
// be on the list of admin keys to start one.
func TestMissions1495_AStoredKeyIsNamedAsTheCreator(t *testing.T) {
	h, repo := missionHarness(t)
	h.srv.adminClassKeys = config.AdminConfig{Enabled: true, AllowedKeys: []string{h.projectKey}}
	code, body := h.do(t, http.MethodPost, missionsPath, h.projectKey, `{"charter":"Water the garden.","model":"local-model","dailyTokens":1000}`)
	require.Equal(t, http.StatusCreated, code, body)
	var m MissionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &m))
	stored, err := repo.Get(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, "api_key:akey-466", stored.CreatedBy)
}
