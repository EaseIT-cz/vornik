package ui

// GitHub #1295 (missions design 10.18): the page that follows and steers
// missions. The tests run the console's router over the real missions service
// on SQLite; the service's loop does not run.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

type missionRig struct {
	t    *testing.T
	srv  *Server
	repo persistence.MissionRepository
	db   *sqlite.DB
	svc  *missions.Service
	now  time.Time
	n    int
}

func newMissionRig(t *testing.T, opts ...ServerOption) *missionRig {
	t.Helper()
	db := sqlitetest.Memory(t)
	g := &missionRig{t: t, db: db, repo: sqlite.NewMissionRepository(db.DB), now: time.Now().UTC().Add(-time.Minute).Truncate(time.Second)}
	g.svc = missions.New(missions.Deps{
		Missions: g.repo, Tasks: sqlite.NewTaskRepository(db.DB),
		Project:    func(id string) *registry.Project { return &registry.Project{ID: id} },
		Scrub:      func(s string) string { return s },
		ModelKnown: func(m string) bool { return m == "local-model" },
		Window:     func(string) int { return 100_000 },
		Log:        zerolog.Nop(),
	})
	g.srv = NewServer(append([]ServerOption{WithMissions(g.svc), WithTaskRepository(sqlite.NewTaskRepository(db.DB)),
		WithExecutionRepository(sqlite.NewExecutionRepository(db.DB))}, opts...)...)
	return g
}

func (g *missionRig) mission(project, charter string, change func(*persistence.Mission)) *persistence.Mission {
	g.t.Helper()
	g.n++
	m := &persistence.Mission{ID: fmt.Sprintf("msn_%d", g.n), ProjectID: project, Charter: charter, Status: persistence.MissionActive,
		DailyTokenLimit: 1_000_000, NotifyNeeds: true, CreatedBy: "user:u1", CreatedAt: g.now.Add(time.Duration(g.n) * time.Second), UpdatedAt: g.now}
	if change != nil {
		change(m)
	}
	require.NoError(g.t, g.repo.Create(g.t.Context(), m))
	return m
}

// asks makes the mission wait with a question, as a turn does.
func (g *missionRig) asks(m *persistence.Mission, question string, msgs ...persistence.MissionMessage) {
	g.t.Helper()
	require.NoError(g.t, g.repo.AddOperatorMessage(g.t.Context(), m.ID, "wake up", g.now))
	turn, err := g.repo.ClaimDue(g.t.Context(), g.now, g.now.Add(time.Minute))
	require.NoError(g.t, err)
	require.Equal(g.t, m.ID, turn.ID)
	evs, err := g.repo.PendingEvents(g.t.Context(), m.ID)
	require.NoError(g.t, err)
	var ids []int64
	for _, e := range evs {
		ids = append(ids, e.ID)
	}
	require.NoError(g.t, g.repo.Append(g.t.Context(), m.ID, turn.TurnNo, append([]persistence.MissionMessage{
		{Kind: persistence.MissionMessageOperator, Content: "wake up", CreatedAt: g.now}}, msgs...), ids))
	require.NoError(g.t, g.repo.EndTurn(g.t.Context(), m.ID, turn.TurnNo, persistence.MissionTurnEnd{
		Status: persistence.MissionWaitingOperator, Notice: question}))
}

func (g *missionRig) task(m *persistence.Mission, prompt string, status persistence.TaskStatus, exec *persistence.Execution) *persistence.Task {
	g.t.Helper()
	g.n++
	payload, err := json.Marshal(map[string]any{"context": map[string]string{"prompt": prompt}})
	require.NoError(g.t, err)
	task := &persistence.Task{ID: fmt.Sprintf("task_%d", g.n), ProjectID: m.ProjectID, Status: persistence.TaskStatusQueued, MissionID: &m.ID,
		CreationSource: persistence.TaskCreationSourceAutonomous, Payload: payload, CreatedAt: g.now, UpdatedAt: g.now}
	require.NoError(g.t, sqlite.NewTaskRepository(g.db.DB).Create(g.t.Context(), task))
	_, err = g.db.Exec(`UPDATE tasks SET status = ? WHERE id = ?`, string(status), task.ID)
	require.NoError(g.t, err)
	if exec != nil {
		exec.ID, exec.TaskID, exec.ProjectID, exec.WorkflowID = "exec_"+task.ID, task.ID, m.ProjectID, "w"
		exec.CreatedAt, exec.UpdatedAt = g.now, g.now
		require.NoError(g.t, sqlite.NewExecutionRepository(g.db.DB).Create(g.t.Context(), exec))
	}
	return task
}

func (g *missionRig) do(method, path string, b *keysSessionBackend, form url.Values, site string) *httptest.ResponseRecorder {
	g.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Sec-Fetch-Site", site)
	if b == nil {
		b = &admin794
	}
	req = sessionContext1295(g.t, req, *b)
	rec := httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// sessionContext1295 gives req the identity the auth middleware gives a
// session, without its own CSRF check: the page's check is under test.
func sessionContext1295(t *testing.T, req *http.Request, b keysSessionBackend) *http.Request {
	t.Helper()
	return req.WithContext(sessionReq(t, b).Context())
}

func (g *missionRig) get(path string) string {
	g.t.Helper()
	rec := g.do(http.MethodGet, path, nil, nil, "same-origin")
	require.Equal(g.t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

func (g *missionRig) post(m *persistence.Mission, action string, form url.Values) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do(http.MethodPost, missionPath(m)+"/"+action, nil, form, "same-origin")
}

func missionPath(m *persistence.Mission) string { return "/missions/" + m.ProjectID + "/" + m.ID }

func (g *missionRig) stored(m *persistence.Mission) *persistence.Mission {
	g.t.Helper()
	got, err := g.repo.Get(g.t.Context(), m.ID)
	require.NoError(g.t, err)
	return got
}

// hidden reads a hidden form value of the page, as a browser would send it.
func hidden(t *testing.T, page, name string) string {
	t.Helper()
	m := regexp.MustCompile(`<input type="hidden" name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page)
	require.NotNil(t, m, "no hidden %q on the page", name)
	return m[1]
}

func TestMissions1295_ListPutsTheWaitingFirst(t *testing.T) {
	g := newMissionRig(t)
	waits := g.mission("garden", "Water the garden.", nil)
	g.asks(waits, "Which bed first?")
	stopped := g.mission("garden", "Paint the fence.", func(m *persistence.Mission) { m.Status = persistence.MissionStopped })
	works := g.mission("kitchen", "Bake the bread.", nil)
	g.task(works, "Knead the dough", persistence.TaskStatusRunning, nil)
	usage := sqlite.NewTaskLLMUsageRepository(g.db.DB)
	require.NoError(t, usage.Record(t.Context(), &persistence.TaskLLMUsage{ID: "u1", ProjectID: "garden", SessionID: &waits.ID, StepID: "s", Role: "r",
		Model: "m", Source: "dispatcher", PromptTokens: 250_000, CostUSD: 1.25, CostSource: persistence.CostSourceProvider, RecordedAt: time.Now()}))

	page := g.get("/missions")
	at := func(s string) int {
		i := strings.Index(page, s)
		require.GreaterOrEqual(t, i, 0, "%q is not on the page", s)
		return i
	}
	assert.Less(t, at("Water the garden."), at("Bake the bread."), "the mission that waits comes first, though it is older")
	assert.Less(t, at("Bake the bread."), at("Paint the fence."), "a stopped mission comes last")
	for _, s := range []string{"Waiting for you", "Which bed first?", "Working", "1 job in flight", "Stopped", "250.0k", "1.00M", "$1.25",
		`href="/ui/missions/garden/` + waits.ID + `"`, `href="/ui/missions/kitchen/` + works.ID + `"`, `href="/ui/missions/garden/` + stopped.ID + `"`} {
		assert.Contains(t, page, s)
	}
	assert.NotContains(t, page, "WAITING_OPERATOR", "status words are plain language")
}

func TestMissions1295_OneMission(t *testing.T) {
	g := newMissionRig(t, WithWriteDecisions(fakeWriteDecisions{{Answer: "deny", Surface: "forge", Reason: "not asked for", Action: "open a pull request", Model: "judge-m", TaskID: "task_x"}}))
	m := g.mission("garden", "Water the garden.", nil)
	step, started := "dig", g.now.Add(-time.Minute)
	open := g.task(m, "Dig the hole", persistence.TaskStatusRunning, &persistence.Execution{Status: persistence.ExecutionStatusRunning, CurrentStepID: &step, StartedAt: &started})
	done := g.task(m, "Plant the tree", persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted,
		Result:           []byte(`{"message":"The tree stands."}`),
		WorkflowSnapshot: []byte(`{"Steps":{"publish":{"Type":"system","Handler":"forge.open_change_request"}}}`),
		StateSnapshot:    []byte(`{"stepResults":{"publish":{"cr_url":"https://forge.example/pr/7","state":"opened"}}}`)})
	why := "the spade broke"
	g.task(m, "Cut the hedge", persistence.TaskStatusFailed, &persistence.Execution{Status: persistence.ExecutionStatusFailed, ErrorMessage: &why})
	usage := sqlite.NewTaskLLMUsageRepository(g.db.DB)
	for i, u := range []persistence.TaskLLMUsage{{TaskID: &done.ID, CostUSD: 2.5, CostSource: persistence.CostSourceProvider},
		{SessionID: &m.ID, CostUSD: 7.75, CostSource: persistence.CostSourceNotional, PromptTokens: 300}} {
		u.ID, u.ProjectID, u.StepID, u.Role, u.Model, u.Source, u.RecordedAt = fmt.Sprintf("u%d", i), "garden", "s", "r", "m", "dispatcher", time.Now()
		require.NoError(t, usage.Record(t.Context(), &u))
	}
	g.asks(m, "This question may repeat text from an outside source.\n\nWhich bed first?",
		persistence.MissionMessage{Kind: persistence.MissionMessageAssistant, Content: "I looked at the beds.", CreatedAt: g.now})

	page := g.get(missionPath(m))
	assert.NotContains(t, page, "$0.00000")
	for _, s := range []string{
		"Water the garden.", "Waiting for you",
		"This question may repeat text from an outside source.", "Which bed first?",
		"Dig the hole", "/jobs/" + open.ID + "/watch", "dig",
		"Plant the tree", "The tree stands.", "/ui/tasks/" + done.ID, "$2.50", `href="https://forge.example/pr/7"`,
		"Cut the hedge", "the spade broke",
		"$7.75", "Refused", "not asked for", "open a pull request",
		"I looked at the beds.",
	} {
		assert.Contains(t, page, s)
	}
	assert.Equal(t, 1, strings.Count(page, "Which bed first?"), "the question stands once, over the box that answers it")
	assert.Contains(t, stageOf(t, page, "ml-held"), "The mission asks you something")
	assert.Regexp(t, `<form[^>]*action="/ui/missions/garden/`+m.ID+`/stop"[^>]*data-confirm="[^"]*final`, page)
	assert.NotContains(t, page, "WAITING_OPERATOR")
}

// Each action reaches the stored state REST reaches (the same Service.Act).
func TestMissions1295_Actions(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, "Which bed first?")
	page := g.get(missionPath(m))
	rec := g.post(m, "say", url.Values{"text": {"The roses.\r\nThen the beans."}, "question": {hidden(t, page, "question")}})
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	assert.True(t, strings.HasPrefix(rec.Header().Get("Location"), "/ui"+missionPath(m)))
	evs, err := g.repo.PendingEvents(t.Context(), m.ID)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	assert.Equal(t, "The roses.\nThen the beans.", evs[0].Text)
	page = g.get(missionPath(m))
	assert.Contains(t, page, "Got your answer")
	assert.NotContains(t, page, "Waiting for you")

	for _, step := range []struct {
		action string
		want   persistence.MissionStatus
	}{{"pause", persistence.MissionPaused}, {"resume", persistence.MissionActive}, {"stop", persistence.MissionStopped}} {
		rec = g.post(m, step.action, nil)
		require.Equal(t, http.StatusSeeOther, rec.Code, "%s: %s", step.action, rec.Body.String())
		assert.Equal(t, step.want, g.stored(m).Status, step.action)
	}
	rec = g.post(m, "say", url.Values{"text": {"hello?"}})
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "stopping is final")
	assert.Equal(t, http.StatusNotFound, g.post(m, "untaint", nil).Code, "clearing sources stays on the command line")
}

func TestMissions1295_EditIsAuditedAndGuarded(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water\nthe garden.", nil)
	page := g.get(missionPath(m))
	was := hidden(t, page, "was")
	form := func(charter, model, limit string) url.Values {
		return url.Values{"charter": {charter}, "model": {model}, "daily_tokens_m": {limit}, "confirm": {"1"}, "was": {was}}
	}
	rec := g.post(m, "edit", form("Water\r\nthe garden.", "", "1"))
	require.Equal(t, http.StatusBadRequest, rec.Code, "a browser's line ends are not a change")
	assert.Contains(t, rec.Body.String(), "nothing to change")

	rec = g.post(m, "edit", form("Water\r\nthe garden.", "local-model", "2"))
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	got := g.stored(m)
	assert.Equal(t, "Water\nthe garden.", got.Charter)
	assert.Equal(t, "local-model", got.Model)
	assert.EqualValues(t, 2_000_000, got.DailyTokenLimit)
	audit := func() []*persistence.AdminAuditEntry {
		rows, err := sqlite.NewAdminAuditRepository(g.db.DB).List(t.Context(), persistence.AdminAuditFilter{Action: "mission.edit", PageSize: 10})
		require.NoError(t, err)
		return rows
	}
	rows := audit()
	require.Len(t, rows, 1)
	assert.Equal(t, "ui", rows[0].Source)
	assert.NotEmpty(t, rows[0].Principal)
	assert.NotContains(t, rows[0].After, "charter", "only what changed is recorded")
	assert.NotContains(t, rows[0].After, was)

	// The same form again: its values are from before the first edit.
	rec = g.post(m, "edit", form("My long new charter", "", "1"))
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "somebody changed the mission")
	assert.Contains(t, rec.Body.String(), "My long new charter", "what the operator wrote is kept")
	assert.Equal(t, "Water\nthe garden.", g.stored(m).Charter)
	assert.Len(t, audit(), 1)

	rec = g.post(m, "edit", url.Values{"charter": {"x"}, "model": {"local-model"}, "daily_tokens_m": {"many"}, "was": {got.Fingerprint()}})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "Water\nthe garden.", g.stored(m).Charter)
}

func TestMissions1295_AnAnswerToAnOlderQuestionIsNotSent(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, "Shall I cut the hedge?")
	old := hidden(t, g.get(missionPath(m)), "question")
	g.asks(m, "Shall I sell the garden?")
	rec := g.post(m, "say", url.Values{"text": {"yes, do it"}, "question": {old}})
	require.Equal(t, http.StatusConflict, rec.Code)
	for _, s := range []string{"your answer was not sent", "Shall I sell the garden?", "yes, do it"} {
		assert.Contains(t, rec.Body.String(), s)
	}
	evs, err := g.repo.PendingEvents(t.Context(), m.ID)
	require.NoError(t, err)
	assert.Empty(t, evs)
}

// The refreshed part of an open page says that the question moved on.
func TestMissions1295_RefreshSaysTheQuestionChanged(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	page := g.get(missionPath(m))
	poll := regexp.MustCompile(`hx-get="/ui(/missions/[^"]+)"`).FindStringSubmatch(page)
	require.NotNil(t, poll)
	assert.NotContains(t, g.get(poll[1]), "data-moved-on")
	g.asks(m, "Which bed first?")
	assert.Contains(t, g.get(poll[1]), "data-moved-on")
}

// Every audience gets from the page and its actions what REST gives it.
func TestMissions1295_WhoMay(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, "Which bed first?")
	member := keysSessionBackend{role: auth.RoleUser, uid: "u-member", projects: []string{"garden"}}
	for _, tc := range []struct {
		name string
		who  func(*http.Request) *http.Request
		want int
	}{
		{"administrator", func(r *http.Request) *http.Request { return sessionContext1295(t, r, admin794) }, http.StatusOK},
		{"project's user", func(r *http.Request) *http.Request { return sessionContext1295(t, r, member) }, http.StatusNotFound},
		{"instance owner", func(r *http.Request) *http.Request { return sessionContext1295(t, r, owner754) }, http.StatusForbidden},
		{"agent's key", func(r *http.Request) *http.Request { return agentKeyContext1295(t, r) }, http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "/missions", nil)
		assert.Equal(t, tc.want, statusOf(api.MissionAccess(tc.who(req), nil)), "%s: the rule", tc.name)
		for _, path := range []string{"/missions", missionPath(m)} {
			rec := httptest.NewRecorder()
			g.srv.Handler().ServeHTTP(rec, tc.who(httptest.NewRequest(http.MethodGet, path, nil)))
			assert.Equal(t, tc.want, rec.Code, "%s: GET %s", tc.name, path)
			if tc.want != http.StatusOK {
				assert.NotContains(t, rec.Body.String(), "Which bed", tc.name)
			}
		}
		rec := httptest.NewRecorder()
		g.srv.Inbox(rec, tc.who(httptest.NewRequest(http.MethodGet, "/inbox", nil)))
		assert.Equal(t, tc.want == http.StatusOK, strings.Contains(rec.Body.String(), "Which bed first?"), "%s: the inbox", tc.name)
		if tc.want == http.StatusOK {
			continue
		}
		for _, action := range []string{"say", "pause", "resume", "stop", "edit"} {
			req := httptest.NewRequest(http.MethodPost, missionPath(m)+"/"+action, strings.NewReader("text=x&charter=x"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec := httptest.NewRecorder()
			g.srv.Handler().ServeHTTP(rec, tc.who(req))
			assert.Equal(t, tc.want, rec.Code, "%s: %s", tc.name, action)
		}
	}
	// Another site cannot act with the administrator's session.
	for _, action := range []string{"say", "pause", "stop", "edit"} {
		rec := g.do(http.MethodPost, missionPath(m)+"/"+action, nil, url.Values{"text": {"x"}, "charter": {"x"}}, "cross-site")
		assert.Equal(t, http.StatusForbidden, rec.Code, action)
	}
	// A mission is reached only through its own project.
	foreign := "/missions/kitchen/" + m.ID
	assert.Equal(t, http.StatusNotFound, g.do(http.MethodGet, foreign, nil, nil, "same-origin").Code)
	assert.Equal(t, http.StatusNotFound, g.do(http.MethodPost, foreign+"/stop", nil, nil, "same-origin").Code)
	got := g.stored(m)
	assert.Equal(t, persistence.MissionWaitingOperator, got.Status)
	assert.Equal(t, "Water the garden.", got.Charter)
}

// agentKey1295 is the key a task's container holds, scoped to the project.
type agentKey1295 struct{}

func (agentKey1295) LookupActiveByHash(context.Context, string) (*persistence.APIKey, error) {
	return &persistence.APIKey{ID: "k", ProjectID: "garden", Name: persistence.TaskKeyNamePrefix + "1"}, nil
}

func agentKeyContext1295(t *testing.T, req *http.Request) *http.Request {
	t.Helper()
	key, err := apikey.Generate("garden")
	require.NoError(t, err)
	// The middleware already refuses this key on every page (#467), so it is
	// taken from a route it may use, to see that the page's own check holds.
	probe := httptest.NewRequest(http.MethodPost, "/api/v1/internal/llm-usage", nil)
	probe.Header.Set("Authorization", "Bearer "+key)
	var got *http.Request
	api.AuthMiddleware(api.AuthConfig{Enabled: true, APIKeyLookup: agentKey1295{}})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r
	})).ServeHTTP(httptest.NewRecorder(), probe)
	require.NotNil(t, got, "the middleware refused the key")
	require.True(t, api.IsAgentKey(got.Context()), "the fixture is an agent's key")
	return req.WithContext(got.Context())
}

func statusOf(refusal int) int {
	if refusal == 0 {
		return http.StatusOK
	}
	return refusal
}

// What a mission, a task or a judge wrote is text: no markup, no link, and the
// draft address only from the daemon's own step.
func TestMissions1295_OutsideTextStaysText(t *testing.T) {
	const evil = `<img src=x onerror=alert(1)> [click](https://evil.example/md) https://evil.example/plain`
	g := newMissionRig(t, WithWriteDecisions(fakeWriteDecisions{{Answer: evil, Surface: evil, Reason: evil, Action: evil, Model: evil, TaskID: "t"}}))
	m := g.mission("garden", evil, func(m *persistence.Mission) { m.Model = evil })
	for snapshot, state := range map[string]string{
		`{"Steps":{"p":{"Type":"agent","Handler":"forge.open_change_request"}}}`:   `"https://evil.example/agent"`,
		`{"Steps":{"p":{"Type":"system","Handler":"rag.index"}}}`:                  `"https://evil.example/other"`,
		`{"Steps":{"p":{"Type":"system","Handler":"forge.open_change_request"}}}`:  `"javascript:alert(1)"`,
		`{"Steps": {"p":{"Type":"system","Handler":"forge.open_change_request"}}}`: `"https://user:pw@evil.example/userinfo"`,
	} {
		raw, err := json.Marshal(map[string]string{"message": evil})
		require.NoError(t, err)
		g.task(m, evil, persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted, Result: raw,
			WorkflowSnapshot: []byte(snapshot), StateSnapshot: []byte(`{"stepResults":{"p":{"cr_url":` + state + `,"state":"opened"}}}`)})
	}
	g.task(m, evil, persistence.TaskStatusRunning, &persistence.Execution{Status: persistence.ExecutionStatusRunning, CurrentStepID: new(evil)})
	g.asks(m, evil, persistence.MissionMessage{Kind: persistence.MissionMessageTool, Content: evil, CreatedAt: g.now})
	for _, path := range []string{"/missions", missionPath(m), "/inbox"} {
		page := g.get(path)
		assert.NotContains(t, page, "<img src=x", path)
		assert.NotRegexp(t, `(href|src|action|hx-get)="[^"]*(evil\.example|javascript:)`, page, path)
		assert.Contains(t, page, "&lt;img src=x", "%s: the text itself is shown", path)
	}
}

func TestMissions1295_InboxOnceUntilAnswered(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	count := func() (int, string) {
		data := g.srv.inboxData(sessionContext1295(t, httptest.NewRequest(http.MethodGet, "/inbox", nil), admin794), true)
		return data.Count, g.get("/inbox")
	}
	n, _ := count()
	require.Zero(t, n)
	g.asks(m, "Which bed first?")
	n, page := count()
	assert.Equal(t, 1, n)
	assert.Equal(t, 1, strings.Count(page, "Which bed first?"))
	assert.Contains(t, page, `href="/ui`+missionPath(m)+`"`)
	assert.NotContains(t, page, "All clear")
	home := g.get("/")
	assert.Contains(t, home, "1 mission waiting for your answer")
	require.NoError(t, g.svc.Say(t.Context(), m.ID, "The roses."))
	n, page = count()
	assert.Zero(t, n, "answered, though the mission has not read it yet")
	assert.NotContains(t, page, "Which bed first?")
}

func TestMissions1295_Off(t *testing.T) {
	srv := NewServer()
	operator := func(r *http.Request) *http.Request { return sessionContext1295(t, r, admin794) }
	do := func(method, path string, who func(*http.Request) *http.Request) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, who(req))
		return rec
	}
	for _, path := range []string{"/missions", "/missions/p/m"} {
		rec := do(http.MethodGet, path, operator)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), "missions.enabled")
		assert.NotContains(t, rec.Body.String(), `href="/ui/missions"`, "no menu entry")
	}
	assert.Equal(t, http.StatusServiceUnavailable, do(http.MethodPost, "/missions/p/m/stop", operator).Code)
	member := func(r *http.Request) *http.Request { return sessionContext1295(t, r, member754) }
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/missions", member).Code)
	// On: the entry is in the menu and on the Manage page.
	g := newMissionRig(t)
	assert.Contains(t, g.get("/missions"), `href="/ui/missions"`)
	rec := httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/manage", nil)))
	assert.Contains(t, rec.Body.String(), `data-manage-card="missions"`)
	assert.NotContains(t, g.do(http.MethodGet, "/manage", &member754, nil, "same-origin").Body.String(), `data-manage-card="missions"`)
}

// In a browser: the list and the inbox fit a phone (the mission's own page:
// TestMissionLine1295_InABrowser). MISSION_SHOTS names a directory for
// screenshots of the made-up data.
func TestMissions1295_InABrowser(t *testing.T) {
	chrome := findHeadlessChrome(t)
	g := newMissionRig(t, WithWriteDecisions(fakeWriteDecisions{
		{Answer: "allow", Surface: "forge", Action: "forge.open_change_request\nbranch: fix/date-format", Reason: "The charter asks for draft pull requests.", Model: "judge-model", Tokens: 2100, TaskID: "task_a", CreatedAt: time.Now().Add(-time.Hour)},
		{Answer: "deny", Surface: "mcp", Action: "tracker.close_issue {\"number\": 412}", Reason: "Nobody asked the mission to close issues.", Model: "judge-model", Tokens: 1800, TaskID: "task_b", CreatedAt: time.Now().Add(-3 * time.Hour)}}))
	g.demo()
	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	})))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	size := func(w, h int, mobile bool) {
		require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": mobile}, nil))
	}
	shows := func(name string) { // an error page would fit any phone
		t.Helper()
		var text string
		require.NoError(t, page.eval(`document.querySelector('main').innerText`, &text))
		require.Contains(t, text, "Issue 405 needs a change", name)
	}
	size(1280, 900, false)
	for name, u := range map[string]string{"list": ts.URL + "/ui/missions", "inbox": ts.URL + "/ui/inbox"} {
		page.navigate(t, u)
		shows(name)
		page.shot(t, name+"-desktop")
	}
	size(390, 844, true)
	for name, u := range map[string]string{"list": ts.URL + "/ui/missions", "inbox": ts.URL + "/ui/inbox"} {
		page.navigate(t, u)
		shows(name)
		var fit phoneFit
		page.evalJSON(t, phoneFitJS, &fit)
		assert.LessOrEqual(t, fit.SW, fit.VW+1, "%s is wider than the phone: %+v", name, fit.Widest)
		page.shot(t, name+"-phone")
	}
}

func (p *cdpPage) shot(t *testing.T, name string) {
	t.Helper()
	dir := os.Getenv("MISSION_SHOTS")
	if dir == "" {
		return
	}
	var out struct{ Data []byte }
	require.NoError(t, p.b.call(p.session, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true}, &out))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".png"), out.Data, 0o644))
}

// demo fills the rig with made-up missions and returns the one that waits.
func (g *missionRig) demo() *persistence.Mission {
	soon := g.now.Add(3 * time.Hour)
	g.mission("docs-site", "Check every page of the handbook once a week and propose fixes for broken links.", func(m *persistence.Mission) { m.Status = persistence.MissionPaused })
	g.mission("price-watch", "Follow the price list of our three suppliers and tell me when one changes by more than 5 %.", func(m *persistence.Mission) { m.NextWakeAt = &soon })
	works := g.mission("translations", "Translate the open help texts into Czech, one draft at a time.", nil)
	g.task(works, "Translate the page about invoices", persistence.TaskStatusRunning, nil)
	g.mission("docs-site", "Collect the questions of the spring survey.", func(m *persistence.Mission) { m.Status = persistence.MissionStopped })
	m := g.mission("bug-fixing", "Fix the bugs labelled good-first-bug, one after the other.\n\nLimits:\n- open draft pull requests only\n- never change the build files\n- ask me before you touch the database code", nil)
	step, started := "write_test", g.now.Add(-4*time.Minute)
	g.task(m, "Issue 418: the export drops the last row when the file ends without a line break", persistence.TaskStatusRunning,
		&persistence.Execution{Status: persistence.ExecutionStatusRunning, CurrentStepID: &step, StartedAt: &started})
	done := g.task(m, "Issue 412: dates before 1970 show as 1 January", persistence.TaskStatusCompleted, &persistence.Execution{Status: persistence.ExecutionStatusCompleted,
		Result:           []byte(`{"message":"The formatter treated a negative timestamp as missing. It now formats it; the new test covers 1969 and 1900."}`),
		WorkflowSnapshot: []byte(`{"Steps":{"publish":{"Type":"system","Handler":"forge.open_change_request"}}}`),
		StateSnapshot:    []byte(`{"stepResults":{"publish":{"cr_url":"https://forge.example/acme/app/pull/431","state":"opened"}}}`)})
	why := "The tests need a database that this environment does not have."
	g.task(m, "Issue 405: the report page times out for large customers", persistence.TaskStatusFailed, &persistence.Execution{Status: persistence.ExecutionStatusFailed, ErrorMessage: &why})
	usage := sqlite.NewTaskLLMUsageRepository(g.db.DB)
	for i, u := range []persistence.TaskLLMUsage{{TaskID: &done.ID, CostUSD: 0.42, CostSource: persistence.CostSourceProvider, PromptTokens: 1_900_000},
		{SessionID: &m.ID, CostUSD: 3.1, CostSource: persistence.CostSourceNotional, PromptTokens: 800_000}} {
		u.ID, u.ProjectID, u.StepID, u.Role, u.Model, u.Source, u.RecordedAt = fmt.Sprintf("d%d", i), "bug-fixing", "s", "r", "m", "dispatcher", time.Now()
		require.NoError(g.t, usage.Record(context.Background(), &u))
	}
	_, err := g.db.Exec(`UPDATE missions SET daily_token_limit = 5000000 WHERE id = ?`, m.ID)
	require.NoError(g.t, err)
	g.asks(m, "This question may repeat text from an outside source.\n\nIssue 405 needs a change in the database code: a new index on the orders table. Your charter says to ask first. Shall I propose it as a draft, or skip the issue?",
		persistence.MissionMessage{Kind: persistence.MissionMessageAssistant, Content: "Issue 412 is done. I start 418 and ask about 405.", CreatedAt: g.now},
		persistence.MissionMessage{Kind: persistence.MissionMessageTool, Content: `{"task_id":"task_9","status":"QUEUED"}`, CreatedAt: g.now})
	return m
}
