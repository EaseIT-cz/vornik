package ui

// GitHub #1379 (missions design 10.31): every setting of a mission is on its
// page, or the page says who changes it and where.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

const forge1379 = "forge:\n  provider: github\n  issues:\n    repos: [acme/shed]\n    writes_without_approval: true\n    max_comments_per_run: 3\n    open_change_requests: true\n"

// newControlRig is a garden that may call "desk" and has issue repositories.
// "attic" accepts nobody.
func newControlRig(t *testing.T, yaml string, d MissionDaemon) *lineRig {
	t.Helper()
	l := newLineRig(t, gardenYAML, WithMissionDaemon(d))
	base := "swarmId: test-swarm\ndefaultWorkflowId: test-wf\n"
	for id, text := range map[string]string{"desk": "acceptCallsFrom: [garden]\n", "attic": ""} {
		require.NoError(t, os.WriteFile(filepath.Join(l.dir, "projects", id+".yaml"), []byte("projectId: "+id+"\n"+base+text), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(l.dir, "projects", "garden.yaml"), []byte(yaml), 0o600)) // may name desk
	require.NoError(t, l.reg.Load(l.dir))
	return l
}

func someModels(context.Context) []MissionModel {
	return []MissionModel{{ID: "local-model", Priced: true, In: 0.1, Out: 0.25, SelfHosted: true}, {ID: "paid-m", Priced: true, In: 3, Out: 15}, {ID: "plain-m"}}
}

// A setting that is added later must be offered on the page, or be excused here
// with a reason. The three structs and the actions are read from the code.
func TestMissionControl1379_EverySettingIsOffered(t *testing.T) {
	offered := map[string]string{ // setting: what stands on the page for it
		"missions.workflows":             `name="workflow"`,
		"missions.call_projects":         `name="call"`,
		"missions.max_open_tasks":        `name="max_open"`,
		"missions.max_draft_rounds":      `name="max_rounds"`,
		"taint_lineage.mode":             `name="mode"`,
		"taint_lineage.judge_model":      `name="judge_model"`,
		"taint_lineage.include_subtasks": `name="subtasks"`,
		"edit.charter":                   `name="charter"`,
		"edit.model":                     `name="model"`,
		"edit.daily_token_limit":         `name="daily_tokens_m"`,
		"edit.report_mode":               `name="reports"`,
		"edit.notify":                    `name="needs_you"`,
		"action.say":                     `/say"`,
		"action.pause":                   `/pause"`,
		"action.resume":                  `/resume"`,
		"action.stop":                    `/stop"`,
		"action.edit":                    `/edit"`,
	}
	excused := map[string]string{
		"action.untaint": "vouches for text that the page does not show; the page names the command (design 10.31)",
	}

	var settings []string
	fields := func(prefix, tag string, v any) {
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			if name, _, _ := strings.Cut(typ.Field(i).Tag.Get(tag), ","); name != "-" {
				settings = append(settings, prefix+name)
			}
		}
	}
	fields("missions.", "yaml", registry.ProjectMissions{})
	fields("taint_lineage.", "yaml", registry.ProjectTaintLineage{})
	fields("edit.", "json", persistence.MissionEdit{})
	settings = append(settings, missionActions(t)...)
	require.Greater(t, len(settings), 15, "the settings were read")

	l := newControlRig(t, gardenYAML+forge1379, MissionDaemon{Models: someModels})
	page := l.page(l.mission("garden", "Water the garden.", nil)) +
		l.page(l.mission("garden", "Rest.", func(m *persistence.Mission) { m.Status = persistence.MissionPaused }))
	seen := map[string]bool{}
	for _, name := range settings {
		seen[name] = true
		control, reason := offered[name], excused[name]
		if control == "" && reason == "" {
			t.Errorf("%s: nobody can change it in mission control. Offer it on the page (design 10.31) or excuse it here with a reason", name)
			continue
		}
		if control != "" {
			assert.Contains(t, page, control, name)
		}
	}
	for name := range offered {
		assert.True(t, seen[name], "%s does not exist any more", name)
	}
	for name := range excused {
		assert.True(t, seen[name], "%s does not exist any more", name)
	}
}

// missionActions reads the Action… constants of the missions service.
func missionActions(t *testing.T) (names []string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../missions/operator.go", nil, 0)
	require.NoError(t, err)
	for _, d := range file.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			for i, id := range v.Names {
				if strings.HasPrefix(id.Name, "Action") {
					names = append(names, "action."+strings.Trim(v.Values[i].(*ast.BasicLit).Value, `"`))
				}
			}
		}
	}
	return names
}

func TestMissionControl1379_TheProjectSettingsAreSaved(t *testing.T) {
	const on = "missions:\n  max_draft_rounds: 5\n  call_projects: [desk]\n"
	may := func(more url.Values) url.Values {
		form := url.Values{"workflow": {"test-wf"}, "drafts": {"on"}}
		for k, v := range more {
			form[k] = v
		}
		return form
	}
	subtasks := strings.Replace(gardenYAML, "mode: enforce", "mode: enforce\n  include_subtasks: true", 1)
	for name, tc := range map[string]struct {
		yaml, stage string
		form        url.Values
		means, has  string // means "": no second look
	}{
		"more rounds":           {gardenYAML, "may", may(url.Values{"max_rounds": {"4"}}), "4 rounds", "max_draft_rounds: 4"},
		"fewer rounds":          {gardenYAML, "may", may(url.Values{"max_rounds": {"1"}}), "", "max_draft_rounds: 1"},
		"one more project":      {gardenYAML, "may", may(url.Values{"max_rounds": {"3"}, "call": {"desk"}}), "the project desk", "desk"},
		"no project any more":   {gardenYAML + on, "may", may(url.Values{"max_rounds": {"5"}}), "", "call_projects: []"},
		"count what subs read":  {gardenYAML, "decides", url.Values{"mode": {"enforce"}, "subtasks": {"on"}}, "", "include_subtasks: true"},
		"forget what subs read": {subtasks, "decides", url.Values{"mode": {"enforce"}}, "only a subtask", "include_subtasks: false"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newControlRig(t, tc.yaml+forge1379, MissionDaemon{})
			m := l.mission("garden", "Water the garden.", nil)
			before, was := l.yaml(), wasOf(t, l.page(m), tc.stage)
			rec := l.rule(m, tc.stage, was, tc.form)
			if tc.means != "" {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), tc.means)
				assert.Equal(t, before, l.yaml(), "nothing is written before the confirmation")
				tc.form.Set("confirm", "1")
				rec = l.rule(m, tc.stage, was, tc.form)
			}
			require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
			assert.Contains(t, l.yaml(), tc.has)
			assert.Contains(t, l.yaml(), "# who waters what", "comments stay")
			assert.Len(t, l.audits(), 1)
			tc.form.Set("confirm", "1")
			assert.Equal(t, http.StatusConflict, l.rule(m, tc.stage, was, tc.form).Code, "the form is from before that change")
		})
	}
}

func TestMissionControl1379_WhatIsRefused(t *testing.T) {
	l := newControlRig(t, gardenYAML+forge1379, MissionDaemon{})
	m := l.mission("garden", "Water the garden.", nil)
	page, before := l.page(m), l.yaml()
	assert.Contains(t, page, `name="call" value="desk"`)
	assert.NotContains(t, page, `value="attic"`, "it accepts no calls")
	for name, form := range map[string]url.Values{
		"no rounds":                      {"max_rounds": {"0"}},
		"eleven rounds":                  {"max_rounds": {"11"}},
		"words":                          {"max_rounds": {"many"}},
		"a project that accepts no call": {"max_rounds": {"3"}, "call": {"attic"}},
		"a project nobody knows":         {"max_rounds": {"3"}, "call": {"../x"}},
		"itself":                         {"max_rounds": {"3"}, "call": {"garden"}},
		"nothing changed":                {"max_rounds": {"3"}},
	} {
		form.Set("workflow", "test-wf")
		form.Set("drafts", "on")
		form.Set("confirm", "1")
		rec := l.rule(m, "may", wasOf(t, page, "may"), form)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name)
		if form.Has("call") { // the form's own check, before the file's validation
			assert.Contains(t, rec.Body.String(), "no project of that name accepts calls from this one", name)
		}
		assert.Equal(t, before, l.yaml(), name)
	}
	assert.Empty(t, l.audits())

	// Without repositories there is no draft to work on, and a form without
	// the number leaves the stored one alone.
	plain := newControlRig(t, gardenYAML+"missions:\n  max_draft_rounds: 7\n  max_open_tasks: 2\n", MissionDaemon{})
	m = plain.mission("garden", "Water the garden.", nil)
	page = plain.page(m)
	assert.NotContains(t, page, `name="max_rounds"`)
	require.Equal(t, http.StatusSeeOther, plain.rule(m, "may", wasOf(t, page, "may"), url.Values{"workflow": {"test-wf"}, "call": {"desk"}, "confirm": {"1"}}).Code)
	assert.Contains(t, plain.yaml(), "max_draft_rounds: 7")
}

// The daemon's own switch wins: the page says so and a form cannot write the
// opposite, or anything, into the project's file.
func TestMissionControl1379_TheDaemonsSubtaskSwitch(t *testing.T) {
	l := newControlRig(t, gardenYAML, MissionDaemon{IncludeSubtasks: true})
	m := l.mission("garden", "Water the garden.", nil)
	page := l.page(m)
	assert.Regexp(t, `name="subtasks" checked disabled`, page)
	assert.Contains(t, page, "a project cannot switch it off")
	before := l.yaml()
	rec := l.rule(m, "decides", wasOf(t, page, "decides"), url.Values{"mode": {"enforce"}, "subtasks": {"on"}, "confirm": {"1"}})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "nothing to change")
	assert.Equal(t, before, l.yaml())
}

func TestMissionControl1379_TheModelIsChosen(t *testing.T) {
	l := newControlRig(t, gardenYAML, MissionDaemon{ChatModel: "chat-m", Models: someModels})
	m := l.mission("garden", "Water the garden.", nil)
	page := l.page(m)
	for _, s := range []string{"The model chat uses: chat-m", "local-model: $0.1 in, $0.25 out, self-hosted", "paid-m: $3 in, $15 out", "plain-m: no price set", "Another name"} {
		assert.Contains(t, page, s)
	}
	edit := func(pick, own string) *httptest.ResponseRecorder {
		return l.as(http.MethodPost, missionPath(m)+"/edit", url.Values{"charter": {"Water the garden."}, "model_pick": {pick}, "model": {own}, "was": {l.stored(m).Fingerprint()}})
	}
	require.Equal(t, http.StatusSeeOther, edit("local-model", "left over").Code)
	assert.Equal(t, "local-model", l.stored(m).Model, "the choice counts, not the hidden field")
	assert.Regexp(t, `<option value="local-model" selected`, l.page(m))
	require.Equal(t, http.StatusSeeOther, edit("", "left over").Code)
	assert.Empty(t, l.stored(m).Model)
	rec := edit("?", "typo-m")
	assert.Equal(t, http.StatusBadRequest, rec.Code, "a free name is checked as before")
	assert.Contains(t, rec.Body.String(), `value="typo-m"`, "and kept")
	assert.Regexp(t, `<option value="\?" selected`, rec.Body.String())

	// The second model.
	was := wasOf(t, l.page(m), "decides")
	rec = l.rule(m, "decides", was, url.Values{"mode": {"judge"}, "judge_model_pick": {""}, "judge_model": {""}})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "name the second model")
	require.Equal(t, http.StatusSeeOther, l.rule(m, "decides", was, url.Values{"mode": {"judge"}, "judge_model_pick": {"paid-m"}, "confirm": {"1"}}).Code)
	assert.Contains(t, l.yaml(), `judge_model: "paid-m"`)

	// The start form has the same choice.
	g := newStartRig(t)
	WithMissionDaemon(MissionDaemon{Models: someModels})(g.srv)
	assert.Contains(t, g.get("/missions/new?project=p1&from=own"), "paid-m: $3 in, $15 out")
	start := url.Values{"project": {"p1"}, "from": {"own"}, "do": {"start"}, "charter": {"Weed."}, "daily_tokens_m": {"1"}, "model_pick": {"local-model"}, "model": {""}}
	rec = g.do(http.MethodPost, "/missions/new", nil, start, "same-origin")
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	all := g.all(t)
	require.Len(t, all, 1)
	assert.Equal(t, "local-model", all[0].Model)
}

// Nobody answers with a list: the field is the text field of before.
func TestMissionControl1379_NoListOfModels(t *testing.T) {
	l := newControlRig(t, gardenYAML, MissionDaemon{Models: func(context.Context) []MissionModel { return nil }})
	page := l.page(l.mission("garden", "Water the garden.", func(m *persistence.Mission) { m.Model = "local-model" }))
	assert.NotContains(t, page, "model_pick")
	assert.Contains(t, page, `name="model" type="text" value="local-model"`)
}

func TestMissionControl1379_PauseAndResumeInTheList(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	assert.Contains(t, g.get("/missions"), `action="/ui`+missionPath(m)+`/pause"`)
	rec := g.post(m, "pause", url.Values{"from": {"list"}})
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/ui/missions?done=pause", rec.Header().Get("Location"), "back to the list")
	assert.Equal(t, persistence.MissionPaused, g.stored(m).Status)
	page := g.get("/missions?done=pause")
	assert.Contains(t, page, `action="/ui`+missionPath(m)+`/resume"`)
	assert.NotContains(t, page, `action="/ui`+missionPath(m)+`/pause"`)
	assert.Contains(t, page, "Paused.")
	require.Equal(t, http.StatusSeeOther, g.post(m, "resume", url.Values{"from": {"list"}}).Code)
	assert.Equal(t, persistence.MissionActive, g.stored(m).Status)

	// "from" is one fixed word, never an address.
	rec = g.post(m, "pause", url.Values{"from": {"https://evil.example"}})
	assert.True(t, strings.HasPrefix(rec.Header().Get("Location"), "/ui"+missionPath(m)))
}

// Mute in the list switches every message off, Unmute only the questions on.
func TestMissionControl1379_MuteInTheList(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", func(m *persistence.Mission) {
		m.NotifyNeeds, m.NotifyJobs, m.ReportMode = true, true, persistence.MissionReportsEach
	})
	mute := stageOf(t, g.get("/missions"), "missions-list")
	require.Contains(t, mute, `id="mute-`+m.ID+`"`)
	require.NotContains(t, mute, `id="unmute-`)
	form := url.Values{"from": {"list"}, "needs_you": {"off"}, "reports": {"none"}, "job_results": {"off"}, "status": {"off"}}
	for name, v := range form {
		require.Contains(t, mute, `name="`+name+`" value="`+v[0]+`"`, "the button sends it")
	}
	rec := g.post(m, "edit", form)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/ui/missions?done=muted", rec.Header().Get("Location"))
	require.True(t, silent(g.stored(m)))
	page := g.get("/missions?done=muted")
	require.Contains(t, page, "also not its questions")
	require.Contains(t, page, `id="unmute-`+m.ID+`" name="needs_you" value="on"`)

	rec = g.post(m, "edit", url.Values{"from": {"list"}, "needs_you": {"on"}})
	require.Equal(t, "/ui/missions?done=unmuted", rec.Header().Get("Location"))
	got := g.stored(m)
	require.True(t, got.NotifyNeeds)
	require.False(t, got.NotifyJobs || got.NotifyStatus || got.ReportMode != persistence.MissionReportsNone, "the rest stays off")
}

func TestMissionControl1379_StartANewOneFromAnEndedOne(t *testing.T) {
	g := newStartRig(t)
	old := g.mission("p1", "Watch <b>the river</b>.\nEvery day.", func(m *persistence.Mission) {
		m.Status, m.Model, m.DailyTokenLimit = persistence.MissionStopped, "local-model", 2_500_000
		m.NotifyJobs, m.ReportMode = true, persistence.MissionReportsDaily
	})
	link := `href="/ui/missions/new?like=` + old.ID + `&amp;project=p1"`
	assert.Contains(t, g.get("/missions"), link)
	assert.Contains(t, g.get(missionPath(old)), link)

	page := g.get("/missions/new?project=p1&like=" + old.ID)
	for _, s := range []string{"Watch &lt;b&gt;the river&lt;/b&gt;.\nEvery day.", `value="2.5"`, `value="local-model"`, "Start the mission"} {
		assert.Contains(t, page, s)
	}
	assert.Len(t, g.all(t), 1, "nothing starts by itself")
	assert.Contains(t, page, `name="job_results" value="on" checked`, "its switches come along")
	assert.Contains(t, page, `name="reports" value="daily" checked`)
	assert.NotContains(t, page, `name="status" value="on" checked`)

	rec := g.do(http.MethodGet, "/missions/new?project=p2&like="+old.ID, nil, nil, "same-origin")
	assert.Equal(t, http.StatusNotFound, rec.Code, "a mission is read through its own project")
	assert.NotContains(t, rec.Body.String(), "river")

	// Its project is gone: the text is kept for another one.
	gone := g.mission("sold", "Mow the lawn.", func(m *persistence.Mission) { m.Status = persistence.MissionStopped })
	page = g.get("/missions/new?project=sold&like=" + gone.ID)
	assert.Contains(t, page, "Mow the lawn.")
	assert.Contains(t, page, "no active project &#34;sold&#34;")
	assert.Contains(t, page, `<select id="project" name="project"`)
	assert.Contains(t, page, `href="/ui/projects/new"`)

	// A form for a project that is gone starts nothing in another one.
	rec = g.do(http.MethodPost, "/missions/new", nil, url.Values{"project": {"sold"}, "from": {"own"}, "do": {"start"}, "charter": {"x"}, "daily_tokens_m": {"1"}}, "same-origin")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Len(t, g.all(t), 2)
}

func TestMissionControl1379_ToANewProjectAndBack(t *testing.T) {
	g := newStartRig(t)
	assert.Contains(t, g.get("/missions/new?project=p1"), `href="/ui/projects/new"`)
	back := `href="/ui/missions/new?project=my-helper"`
	for _, may := range []bool{true, false} {
		data := ProjectsNewData{CreatedProjectID: "my-helper", CreatedSlug: "s", StartMission: may}
		var b strings.Builder
		require.NoError(t, g.srv.templates.ExecuteTemplate(&b, "projects_new_success.html", data))
		assert.Equal(t, may, strings.Contains(b.String(), back))
		b.Reset()
		require.NoError(t, g.srv.templates.ExecuteTemplate(&b, "project_setup.html", ProjectSetupData{ProjectID: "my-helper", StartMission: may}))
		assert.Equal(t, may, strings.Contains(b.String(), back))
	}
	member := keysSessionBackend{role: auth.RoleUser, uid: "u-member", projects: []string{"p1"}}
	assert.False(t, g.srv.mayUseMissions(sessionContext1295(t, httptest.NewRequest(http.MethodGet, "/projects/p1/setup", nil), member)))
	assert.True(t, g.srv.mayUseMissions(sessionContext1295(t, httptest.NewRequest(http.MethodGet, "/projects/p1/setup", nil), admin794)))
	assert.False(t, NewServer().mayUseMissions(sessionContext1295(t, httptest.NewRequest(http.MethodGet, "/", nil), admin794)), "missions are off")
}

func TestMissionControl1379_WhereMessagesGo(t *testing.T) {
	for name, tc := range map[string]struct {
		channel string
		to      []string
		want    string
	}{
		"people":     {"telegram", []string{"701", "702"}, "Telegram: 701, 702"},
		"nobody":     {"slack", nil, "Slack, but nobody can be reached there for this project"},
		"no channel": {"", nil, "Nowhere"},
	} {
		l := newControlRig(t, gardenYAML, MissionDaemon{Messages: func(_ context.Context, id string) (string, []string) {
			assert.Equal(t, "garden", id)
			return tc.channel, tc.to
		}})
		page := l.page(l.mission("garden", "Water the garden.", nil))
		part := stageOf(t, page, "ml-daemon")
		for _, s := range []string{tc.want, "steering_operator_alert", "missions.enabled", "restart"} {
			assert.Contains(t, part, s, name)
		}
		assert.NotContains(t, part, "<form", name)
		assert.NotContains(t, part, "<input", name)
	}
}

// Who may not change the settings sees no control for them, and the server
// refuses each new form. An agent's key is what a model could hold.
func TestMissionControl1379_WhoMay(t *testing.T) {
	l := newControlRig(t, gardenYAML+forge1379, MissionDaemon{Models: someModels, Messages: func(context.Context, string) (string, []string) { return "telegram", []string{"701"} }})
	m := l.mission("garden", "Water the garden.", nil)
	ended := l.mission("garden", "Mow the lawn.", func(m *persistence.Mission) { m.Status = persistence.MissionStopped })
	page, before := l.page(m), l.yaml()
	forms := map[string]url.Values{
		"rounds and projects": {"stage": {"may"}, "was": {wasOf(t, page, "may")}, "workflow": {"test-wf"}, "drafts": {"on"}, "max_rounds": {"9"}, "call": {"desk"}, "confirm": {"1"}},
		"subtasks":            {"stage": {"decides"}, "was": {wasOf(t, page, "decides")}, "mode": {"enforce"}, "subtasks": {"on"}, "confirm": {"1"}},
	}
	member := keysSessionBackend{role: auth.RoleUser, uid: "u-member", projects: []string{"garden"}}
	for _, tc := range []struct {
		name, site string
		who        func(*http.Request) *http.Request
		want       int
	}{
		{"project's user", "same-origin", func(r *http.Request) *http.Request { return sessionContext1295(t, r, member) }, http.StatusNotFound},
		{"instance owner", "same-origin", func(r *http.Request) *http.Request { return sessionContext1295(t, r, owner754) }, http.StatusForbidden},
		{"agent's key", "same-origin", func(r *http.Request) *http.Request { return agentKeyContext1295(t, r) }, http.StatusForbidden},
		{"another site", "cross-site", func(r *http.Request) *http.Request { return sessionContext1295(t, r, admin794) }, http.StatusForbidden},
	} {
		send := func(method, path string, form url.Values) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			if method == http.MethodPost {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			req.Header.Set("Sec-Fetch-Site", tc.site)
			rec := httptest.NewRecorder()
			l.srv.Handler().ServeHTTP(rec, tc.who(req))
			return rec
		}
		for name, form := range forms {
			assert.Equal(t, tc.want, send(http.MethodPost, missionPath(m)+"/rules", form).Code, "%s: %s", tc.name, name)
		}
		assert.Equal(t, tc.want, send(http.MethodPost, missionPath(m)+"/pause", url.Values{"from": {"list"}}).Code, tc.name)
		assert.Equal(t, tc.want, send(http.MethodPost, missionPath(m)+"/edit", url.Values{"charter": {"Dig."}, "model_pick": {"local-model"}, "was": {l.stored(m).Fingerprint()}}).Code, tc.name)
		assert.Equal(t, tc.want, send(http.MethodPost, "/missions/new", url.Values{"project": {"garden"}, "from": {"own"}, "do": {"start"}, "charter": {"Dig."}, "daily_tokens_m": {"1"}, "model_pick": {"local-model"}}).Code, tc.name)
		if tc.site == "cross-site" {
			continue
		}
		for _, path := range []string{missionPath(m) + "?tab=rules", "/missions", "/missions/new?project=garden&like=" + ended.ID} {
			rec := send(http.MethodGet, path, nil)
			assert.Equal(t, tc.want, rec.Code, "%s: %s", tc.name, path)
			for _, s := range []string{"<form method", "701", "Mow the lawn"} {
				assert.NotContains(t, rec.Body.String(), s, "%s: %s", tc.name, path)
			}
		}
	}

	// Operator access without the admin mark: the page, without the forms.
	rec := l.do(http.MethodGet, missionPath(m)+"?tab=rules", &admin794, nil, "same-origin")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), `/rules"`)
	assert.Contains(t, rec.Body.String(), "takes an administrator who may change configuration")
	for name, form := range forms {
		assert.Equal(t, http.StatusForbidden, l.do(http.MethodPost, missionPath(m)+"/rules", &admin794, form, "same-origin").Code, name)
	}
	assert.Equal(t, before, l.yaml())
	assert.Equal(t, persistence.MissionActive, l.stored(m).Status)
	assert.Equal(t, "Water the garden.", l.stored(m).Charter)
	assert.Empty(t, l.stored(m).Model)
	assert.Len(t, l.all(t), 2, "nothing was started")
	assert.Empty(t, l.audits())
}
