package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1377: the operator switches each type of a mission's messages on its
// page. Each switch is one form that names where it goes to.
func TestMissionSwitches1377_OnThePage(t *testing.T) {
	g := newMissionRig(t)
	g.svc.Channel = func() string { return "telegram" }
	reaches := true
	g.svc.Reaches = func(string) bool { return reaches }
	m := g.mission("garden", "Water the garden.", nil)
	settings := missionPath(m) + "?tab=rules"
	page := g.get(settings)
	part := stageOf(t, page, "ml-tells")
	require.Contains(t, part, "Messages go to Telegram.")
	for id, on := range map[string]string{"sw-needs_you": "true", "sw-reports": "false", "sw-job_results": "false", "sw-status": "false"} {
		require.Contains(t, stageOf(t, page, id), `role="switch"`)
		require.Contains(t, stageOf(t, page, id), `aria-checked="`+on+`"`, id)
	}
	require.NotContains(t, part, "sw-when-each", "the choice of time belongs to reports that are on")
	require.NotContains(t, stageOf(t, page, "ml-held"), "Its questions are not sent")
	fingerprint := g.stored(m).Fingerprint()

	was := hiddenIn(t, page, "sw-needs_you")
	rec := g.post(m, "edit", url.Values{"was": {was}, "needs_you": {"off"}})
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	require.Equal(t, missionHref(m.ProjectID, m.ID)+"?tab=rules&done=switches#ml-tells", rec.Header().Get("Location"))
	require.False(t, g.stored(m).NotifyNeeds)
	require.Equal(t, fingerprint, g.stored(m).Fingerprint(), "the forms beside it stay good")
	page = g.get(missionPath(m) + "?tab=rules&done=switches")
	require.Contains(t, stageOf(t, page, "ml-tells"), "Saved.")
	require.Contains(t, stageOf(t, page, "ml-tells"), "its questions stand only in the console")
	require.Contains(t, stageOf(t, page, "ml-held"), "Its questions are not sent to you.")

	// An old page does not write over a newer choice, and shows the newer one.
	rec = g.post(m, "edit", url.Values{"was": {was}, "status": {"on"}})
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, stageOf(t, rec.Body.String(), "ml-tells"), `role="alert"`)
	require.Contains(t, stageOf(t, rec.Body.String(), "sw-needs_you"), `aria-checked="false"`)
	require.False(t, g.stored(m).NotifyStatus)
	rec = g.post(m, "edit", url.Values{"was": {g.stored(m).SwitchMark()}, "status": {"maybe"}})
	require.Equal(t, http.StatusBadRequest, rec.Code)

	for _, step := range []url.Values{{"status": {"on"}}, {"job_results": {"on"}}, {"reports": {"each"}}, {"reports": {"daily"}}} {
		step.Set("was", g.stored(m).SwitchMark())
		require.Equal(t, http.StatusSeeOther, g.post(m, "edit", step).Code, step)
	}
	got := g.stored(m)
	require.True(t, got.NotifyStatus && got.NotifyJobs)
	require.Equal(t, persistence.MissionReportsDaily, got.ReportMode)
	page = g.get(settings)
	require.Contains(t, stageOf(t, page, "sw-when-daily"), `aria-pressed="true"`)

	reaches = false
	require.Contains(t, stageOf(t, g.get(settings), "ml-tells"), "No channel is set up for this project")
}

// The switches have the page's permission and refuse another site's form.
func TestMissionSwitches1377_OnlyTheOperator(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	form := url.Values{"needs_you": {"off"}}
	path := missionPath(m) + "/edit"
	nobody := keysSessionBackend{role: auth.RoleUser, uid: "u-member", projects: []string{"garden"}}
	require.GreaterOrEqual(t, g.do(http.MethodPost, path, &nobody, form, "same-origin").Code, 400)
	require.GreaterOrEqual(t, g.do(http.MethodPost, path, nil, form, "cross-site").Code, 400)
	require.True(t, g.stored(m).NotifyNeeds)
}

// The list of missions saves a switch with the same function (#1379).
func TestMissionSwitches1377_SaveByID(t *testing.T) {
	g := newMissionRig(t)
	m := g.mission("garden", "Water the garden.", nil)
	off := false
	r := httptest.NewRequest(http.MethodPost, "/missions", nil)
	require.NoError(t, g.srv.saveMissionSwitches(r, m.ProjectID, m.ID, persistence.MissionEdit{Notify: persistence.MissionNotify{NeedsYou: &off}}))
	require.False(t, g.stored(m).NotifyNeeds)
	require.ErrorIs(t, g.srv.saveMissionSwitches(r, m.ProjectID, m.ID, persistence.MissionEdit{}), missions.ErrInvalid)
}

func TestMissionSwitches1377_StartForm(t *testing.T) {
	g := newStartRig(t)
	ask := g.get("/missions/new?project=p1&from=watch-topic")
	require.Contains(t, ask, "What it finds is not sent to you, because reports start switched off.")
	require.NotContains(t, g.get("/missions/new?project=p1&from=compare-options"), "reports start switched off")
	own := g.get("/missions/new?project=p1&from=own")
	require.Regexp(t, `name="needs_you" value="on" checked`, own)
	require.NotRegexp(t, `name="(reports|job_results|status)" value="[a-z]+" checked`, own)

	start := func(more url.Values) *persistence.Mission {
		form := url.Values{"project": {"p1"}, "from": {"own"}, "do": {"start"}, "charter": {"x"}, "daily_tokens_m": {"1"}}
		for k, v := range more {
			form[k] = v
		}
		before := g.all(t)
		rec := g.do(http.MethodPost, "/missions/new", nil, form, "same-origin")
		require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
		for _, m := range g.all(t) {
			if len(before) == 0 || m.ID != before[0].ID {
				return m
			}
		}
		return nil
	}
	m := start(nil)
	require.True(t, m.NotifyNeeds, "a form without the switches starts with the defaults")
	m = start(url.Values{"switches": {"1"}, "reports": {"each"}, "job_results": {"on"}})
	require.False(t, m.NotifyNeeds)
	require.True(t, m.NotifyJobs)
	require.False(t, m.NotifyStatus)
	require.Equal(t, persistence.MissionReportsEach, m.ReportMode)
}

// In a browser: a click on a switch saves it in place. The drawer stays open,
// the keyboard stays on the switch, and what was typed beside it stays typed.
// MISSION_SHOTS names a directory for screenshots of the made-up data.
func TestMissionSwitches1377_InABrowser(t *testing.T) {
	chrome := findHeadlessChrome(t)
	g := newStartRig(t)
	g.svc.Channel = func() string { return "telegram" }
	m := g.mission("p1", "Fix the bugs labelled good-first-bug, one after the other.", nil)
	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	})))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	js := func(expr string) string {
		t.Helper()
		var out string
		require.NoError(t, page.eval(`String(`+expr+`)`, &out))
		return out
	}
	settings := ts.URL + "/ui" + missionPath(m) + "?tab=rules"
	page.navigate(t, settings)
	js(`(() => { document.querySelector('.ml-settings textarea, dialog textarea').value = 'half a charter'; document.querySelector('#sw-reports').focus(); document.querySelector('#sw-reports').click(); })()`)
	page.waitFor(t, func() bool { return js(`!!document.querySelector('#sw-when-each')`) == "true" })
	require.Equal(t, persistence.MissionReportsEach, g.stored(m).ReportMode)
	require.Equal(t, "true", js(`document.querySelector('#sw-reports').getAttribute('aria-checked')`))
	require.Equal(t, "true", js(`document.querySelector('#ml-settings').matches(':modal')`))
	require.Equal(t, "half a charter", js(`document.querySelector('.ml-settings textarea, dialog textarea').value`))
	require.Equal(t, "sw-reports", js(`document.activeElement.id`))

	// Somebody else changes a switch meanwhile: the click is refused, and the
	// page shows why and what holds now.
	on := true
	require.NoError(t, g.srv.saveMissionSwitches(httptest.NewRequest(http.MethodPost, "/", nil), "p1", m.ID,
		persistence.MissionEdit{Notify: persistence.MissionNotify{JobResults: &on}}))
	js(`document.querySelector('#sw-status').click()`)
	page.waitFor(t, func() bool { return js(`!!document.querySelector('#ml-tells [role=alert]')`) == "true" })
	require.False(t, g.stored(m).NotifyStatus)
	require.Equal(t, "true", js(`document.querySelector('#sw-job_results').getAttribute('aria-checked')`))

	for _, screen := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1366, 900, false}, {"phone", 390, 844, true}} {
		require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride",
			map[string]any{"width": screen.w, "height": screen.h, "deviceScaleFactor": 1, "mobile": screen.mobile}, nil))
		for name, u := range map[string]string{"switches": settings, "switches-start": ts.URL + "/ui/missions/new?project=p1&from=own"} {
			page.navigate(t, u)
			var fit phoneFit
			page.evalJSON(t, phoneFitJS, &fit)
			require.LessOrEqual(t, fit.SW, fit.VW+1, "%s %s is wider than its screen: %+v", name, screen.name, fit.Widest)
			least := map[bool]string{true: "43.5", false: "31.5"}[screen.mobile]
			require.Equal(t, "", js(strings.ReplaceAll(missionSmallJS, "LEAST", least)), name)
			js(`(document.querySelector('#ml-tells') || document.querySelector('fieldset')).scrollIntoView({block: 'center'})`)
			for _, theme := range []string{"light", "dark"} {
				js(`document.documentElement.dataset.theme = '` + theme + `'`)
				time.Sleep(200 * time.Millisecond) // colour transitions, for the picture only
				page.shot(t, name+"-"+screen.name+"-"+theme)
			}
		}
	}
}
