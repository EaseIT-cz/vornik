package ui

// GitHub #250 (ui-design-refresh-design.md §25): Home's "What happened". The
// tests run the console's router over the real repositories on SQLite.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

var feed250 = regexp.MustCompile(`(?s)data-block="recent".*?</section>`)

// failedReload250 is a reloader whose last attempt failed.
type failedReload250 struct{ at time.Time }

func (failedReload250) Reload() error { return nil }
func (f failedReload250) Status() config.ReloadStatus {
	return config.ReloadStatus{LastAttempt: f.at, HasErrors: true, Errors: []string{"workflow <x> has no steps\nmore"}}
}

type feedRig struct {
	*missionRig
	mission *persistence.Mission
}

// newFeedRig stores one event of every kind, in the projects garden and assistant.
func newFeedRig(t *testing.T) feedRig {
	t.Helper()
	g := newMissionRig(t)
	WithActivity(sqlite.NewActivityRepository(g.db.DB))(g.srv)
	g.srv.configReloader = failedReload250{at: g.now}

	m := g.mission("garden", "Water the garden.", nil)
	g.asks(m, missions.OutsideWarning+"\n\nWhich <b>bed</b> first? See https://evil.example/x")
	g.report250(m, "The <i>hose</i> leaks.\nDetails.", true)
	for i := range 12 {
		g.task(m, fmt.Sprintf("Fill can %d", i), persistence.TaskStatusCompleted, nil)
	}
	g.task(&persistence.Mission{ID: m.ID, ProjectID: "garden"}, `Dig <script>alert(1)</script> https://evil.example/y`, persistence.TaskStatusFailed, nil)
	g.task250("assistant", "Sort the mail", persistence.TaskStatusCompleted, g.now)
	g.decided250("assistant", "archive_mail", "executed")
	g.exec250(`INSERT INTO agent_approval_requests (id, kind, sentence, rendered, rendered_sha256, status, created_at, expires_at, decided_at)
		VALUES ('apr_1', 'widening_change', 'Your assistant wants the bank.', '{}', 'x', 'rejected', ?, ?, ?)`, g.stamp(), g.stamp(), g.stamp())
	return feedRig{missionRig: g, mission: m}
}

func (g *missionRig) stamp() string { return persistence.SQLiteTime(g.now) }

func (g *missionRig) exec250(query string, args ...any) {
	g.t.Helper()
	_, err := g.db.Exec(query, args...)
	require.NoError(g.t, err)
}

func (g *missionRig) report250(m *persistence.Mission, body string, outside bool) {
	g.t.Helper()
	g.exec250(`INSERT INTO mission_reports (mission_id, report_hash, body, outside, message_seq, delivery, created_at) VALUES (?, ?, ?, ?, 1, 'off', ?)`,
		m.ID, body, body, outside, g.stamp())
}

func (g *missionRig) task250(project, prompt string, status persistence.TaskStatus, at time.Time) {
	g.t.Helper()
	g.n++
	id := fmt.Sprintf("task_%d", g.n)
	require.NoError(g.t, sqlite.NewTaskRepository(g.db.DB).Create(g.t.Context(), &persistence.Task{ID: id, ProjectID: project, Status: status,
		CreationSource: persistence.TaskCreationSourceUser, Payload: []byte(`{"context":{"prompt":"` + prompt + `"}}`), CreatedAt: at, UpdatedAt: at}))
}

func (g *missionRig) decided250(project, kind, status string) {
	g.t.Helper()
	g.n++
	g.exec250(`INSERT INTO broker_actions (action_id, project_id, task_id, workflow_id, action_kind, tool, args_json, args_sha256, status, created_at, expires_at, decided_at)
		VALUES (?, ?, 'task_x', 'w', ?, 't', '{}', 'x', ?, ?, ?, ?)`, fmt.Sprintf("bact_%d", g.n), project, kind, status, g.stamp(), g.stamp(), g.stamp())
}

// as renders Home for a request with this context and returns the block.
func (g *missionRig) as(ctx context.Context) string {
	g.t.Helper()
	rec := httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	require.Equal(g.t, http.StatusOK, rec.Code)
	block := feed250.FindString(rec.Body.String())
	require.NotEmpty(g.t, block, "Home has no feed")
	return block
}

func TestHomeActivity250_SaysWhatHappened(t *testing.T) {
	g := newFeedRig(t)
	feed := feed250.FindString(g.get("/"))
	link := `href="/ui` + missionPath(g.mission) + `"`

	assert.Contains(t, feed, ">12 jobs done</span>: Water the garden.")
	assert.NotContains(t, feed, "Fill can", "a burst is one line")
	assert.Equal(t, 3, strings.Count(feed, link), "the 12 jobs, the report and the question lead to the mission")
	assert.Contains(t, feed, ">Done</span>: Sort the mail")
	assert.Regexp(t, `href="/ui/tasks/task_\d+"`, feed)
	assert.Contains(t, feed, ">Approved</span>: archive mail")
	assert.Contains(t, feed, ">Refused</span>: Your assistant wants the bank.")
	assert.Contains(t, feed, ">Configuration not loaded</span>: workflow &lt;x&gt; has no steps<")
	assert.Contains(t, feed, ` ago</time>`)

	// Text from outside is text, and says where it is from.
	assert.Contains(t, feed, "The &lt;i&gt;hose&lt;/i&gt; leaks.")
	assert.Contains(t, feed, missions.ReportWarning)
	assert.Contains(t, feed, ">Mission asks</span>: Which &lt;b&gt;bed&lt;/b&gt; first? See https://evil.example/x")
	assert.Contains(t, feed, missions.OutsideWarning)
	assert.Contains(t, feed, ">Failed</span>: Dig &lt;script&gt;")
	assert.NotContains(t, feed, "<script")
	for _, m := range regexp.MustCompile(`(?:href|src|action)="([^"]*)"`).FindAllStringSubmatch(feed, -1) {
		assert.True(t, strings.HasPrefix(m[1], "/ui/"), "a link leads out of the console: %s", m[1])
	}
}

func TestHomeActivity250_WhoSeesWhat(t *testing.T) {
	g := newFeedRig(t)
	const (
		assistantJob, assistantOK = "Sort the mail", "archive mail"
		mission, report, ask      = "Water the garden", "leaks", "Which"
		phone, reload, garden     = "wants the bank", "Configuration not loaded", "garden"
	)
	keyless := api.ContextWithProjectScope(t.Context(), "*") // auth on, no project limit, no admin right
	for name, tc := range map[string]struct {
		ctx         context.Context
		sees, never []string
	}{
		"administrator": {sessionReq(t, admin794).Context(), []string{assistantJob, assistantOK, mission, report, ask, phone, reload}, nil},
		// The instance's owner has neither the missions page nor the daemon's files.
		"owner": {sessionReq(t, owner754).Context(), []string{assistantJob, assistantOK, phone, "12 jobs done"}, []string{mission, report, ask, reload, "/ui/missions"}},
		"a key limited to one project": {api.ContextWithProjectScope(t.Context(), "assistant"), []string{assistantJob, assistantOK},
			[]string{garden, mission, report, ask, phone, reload, "jobs done", "Dig"}},
		"a key limited to the mission's project": {api.ContextWithProjectScope(t.Context(), "garden"), []string{"12 jobs done", "/ui/tasks?project_id=garden", "Dig"},
			[]string{assistantJob, assistantOK, mission, report, ask, phone, reload, "/ui/missions"}},
		"a key without a limit or an admin right": {keyless, []string{assistantJob, "12 jobs done"}, []string{mission, report, ask, phone, reload, "/ui/missions"}},
	} {
		t.Run(name, func(t *testing.T) {
			g.t = t
			feed := g.as(tc.ctx)
			for _, want := range tc.sees {
				assert.Contains(t, feed, want)
			}
			for _, not := range tc.never {
				assert.NotContains(t, feed, not)
			}
		})
	}
	// A project user's Home is the inbox.
	assert.Equal(t, http.StatusFound, g.do(http.MethodGet, "/", &member754, nil, "same-origin").Code)
}

func TestHomeActivity250_EmptyAndUnread(t *testing.T) {
	g := newMissionRig(t)
	WithActivity(sqlite.NewActivityRepository(g.db.DB))(g.srv)
	feed := feed250.FindString(g.get("/"))
	assert.Contains(t, feed, "Nothing happened in the last 7 days")
	assert.Contains(t, feed, "Here you will see")

	WithActivity(brokenActivity250{sqlite.NewActivityRepository(g.db.DB)})(g.srv)
	feed = feed250.FindString(g.get("/"))
	assert.Contains(t, feed, "could not be read")
	assert.NotContains(t, feed, "Nothing happened", "unread is not empty")

	// The feed is read beside the page: a panic there must not end the daemon.
	WithActivity((*persistence.ActivityRepository)(nil))(g.srv)
	assert.Contains(t, feed250.FindString(g.get("/")), "could not be read")
}

type brokenActivity250 struct {
	*persistence.ActivityRepository
}

func (brokenActivity250) Tasks(context.Context, []string, time.Time, int) ([]persistence.ActivityTask, time.Time, error) {
	return nil, time.Time{}, errors.New("no database")
}

func TestHomeActivity250_Groups(t *testing.T) {
	noon := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	job := func(id, project string, minutesAgo int, status persistence.TaskStatus) homeEvent {
		return taskEvent(persistence.ActivityTask{ID: id, ProjectID: project, Status: status, At: noon.Add(-time.Duration(minutesAgo) * time.Minute)}, true)
	}
	done, cancelled := persistence.TaskStatusCompleted, persistence.TaskStatusCancelled
	show := func(rows []homeEvent) string {
		var out []string
		for _, e := range rows {
			out = append(out, fmt.Sprintf("%s %s %s", e.Word, e.ProjectID, e.At.Format("15:04")))
		}
		return strings.Join(out, " | ")
	}
	// Two projects take turns; 50 minutes apart is a burst, 70 is not.
	got := groupEvents([]homeEvent{job("a", "p", 0, done), job("b", "q", 10, done), job("c", "p", 50, done), job("d", "p", 100, done),
		job("e", "p", 20, cancelled), job("f", "p", 170, done)}, time.Time{})
	assert.Equal(t, "3 jobs done p 12:00 | Done q 11:50 | Cancelled p 11:40 | Done p 09:10", show(got))
	assert.Equal(t, "/ui/tasks?project_id=p&status=COMPLETED", got[0].ManyHref)
	// The list shows one state, so jobs in two states are two rows.
	got = groupEvents([]homeEvent{job("a", "p", 0, done), job("b", "p", 1, persistence.TaskStatusClosed)}, time.Time{})
	assert.Len(t, got, 2)

	// Tasks older than the cut were not read: a row that reaches it says so.
	got = groupEvents([]homeEvent{job("a", "p", 0, done), job("b", "p", 30, done), job("c", "q", 0, cancelled)}, noon.Add(-40*time.Minute))
	assert.Equal(t, "2+ jobs done p 12:00 | Cancelled q 12:00", show(got))

	var many []homeEvent
	for i := range 30 {
		many = append(many, job(fmt.Sprint(i), fmt.Sprintf("p%d", i), i, done))
	}
	got = groupEvents(many, time.Time{})
	assert.Len(t, got, activityRows)
	assert.Equal(t, "p0", got[0].ProjectID, "the newest stay")
}

func TestHomeActivity250_MissionStates(t *testing.T) {
	wake := time.Date(2026, 12, 26, 6, 30, 0, 0, time.UTC)
	e := missionEvent(persistence.ActivityMission{ID: "m", ProjectID: "p", Goal: "Water it.\nmore", Status: persistence.MissionActive,
		State: persistence.MissionState{Kind: persistence.MissionStateSleeps, Until: &wake}})
	assert.Equal(t, "Mission sleeps until 26 Dec 06:30 UTC", e.Word)
	assert.Equal(t, "Water it.", e.Text)
	e = missionEvent(persistence.ActivityMission{ID: "m", ProjectID: "p", Goal: "Water it.", Notice: "An old question?", Status: persistence.MissionStopped})
	assert.Equal(t, "Mission ended: Water it.", e.Word+": "+e.Text)
	assert.Empty(t, e.Note)
}

func TestHumanAgo_CountsOneAsOne(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{time.Second: "just now", time.Minute: "1 minute ago", 90 * time.Minute: "1 hour ago",
		5 * time.Hour: "5 hours ago", 25 * time.Hour: "1 day ago", 800 * 24 * time.Hour: "2 years ago"} {
		assert.Equal(t, want, humanAgoAt(now.Add(-d), now))
	}
}

// In a browser: the feed fits a phone in both themes. MISSION_SHOTS names a
// directory for screenshots of the made-up data.
func TestHomeActivity250_InABrowser(t *testing.T) {
	chrome := findHeadlessChrome(t)
	g := newMissionRig(t)
	WithActivity(sqlite.NewActivityRepository(g.db.DB))(g.srv)
	g.srv.configReloader = failedReload250{at: g.now.Add(-26 * time.Hour)}
	m := g.demo()
	for i := range 12 {
		g.task(m, fmt.Sprintf("Issue %d", 500+i), persistence.TaskStatusCompleted, nil)
	}
	g.report250(m, "I opened a draft pull request for issue 412. The tests pass, and the reviewer from the outside project asked for a shorter title.", true)
	g.task250("household", "Send me the list of invoices that are due this week, with the amount and the account of each one, and say which of them I can pay later", persistence.TaskStatusCompleted, g.now.Add(-2*time.Hour))
	g.task250("household", "Which of the two dentists?", persistence.TaskStatusAwaitingInput, g.now.Add(-5*time.Hour))
	g.task250("a-project-with-quite-a-long-name-for-a-phone", "Compare_an_address_without_any_space_"+strings.Repeat("abcdefghij", 6), persistence.TaskStatusFailed, g.now.Add(-7*time.Hour))
	g.decided250("household", "archive_mail", "executed")
	g.decided250("household", "send_reply", "rejected")

	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	})))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	for _, theme := range []string{"light", "dark"} {
		for name, width := range map[string]int{"desktop": 1280, "phone": 390} {
			require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 1, "mobile": width < 768}, nil))
			page.navigate(t, ts.URL+"/ui/")
			var set string
			require.NoError(t, page.eval(`localStorage['vornik:theme'] = '`+theme+`'`, &set))
			page.navigate(t, ts.URL+"/ui/")
			var rows int
			require.NoError(t, page.eval(`document.querySelectorAll('[data-block="recent"] a.v-list-row').length`, &rows))
			assert.Greater(t, rows, 8, "%s %s", name, theme)
			var fit phoneFit
			page.evalJSON(t, phoneFitJS, &fit)
			assert.LessOrEqual(t, fit.SW, fit.VW+1, "%s is wider than the screen: %+v", name, fit.Widest)
			var ages string // a long project name is cut, the age beside it is not
			require.NoError(t, page.eval(`[...document.querySelectorAll('[data-block="recent"] time')].filter(e => e.getBoundingClientRect().right > innerWidth - 16).map(e => e.parentElement.innerText).join('; ')`, &ages))
			assert.Empty(t, ages, "%s: an age is outside its row", name)
			var tall int
			require.NoError(t, page.eval(`Math.max(...[...document.querySelectorAll('[data-block="recent"] .line-clamp-2')].map(e => e.offsetHeight))`, &tall))
			assert.LessOrEqual(t, tall, 56, "a text is taller than two lines")
			page.shot(t, "home-"+name+"-"+theme)
		}
	}
}
