package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
)

// The mission page "the line" (GitHub #1295, missions design 10.18): the rules of
// a mission's project, and its jobs, from one page.

const gardenYAML = `# who waters what
projectId: garden
displayName: Garden
swarmId: test-swarm
defaultWorkflowId: test-wf
budget:
  daily_hard_usd: 10 # agreed in May
  monthly_hard_usd: 300
taint_lineage:
  mode: enforce
`

type lineRig struct {
	*missionRig
	dir      string
	reg      *registry.Registry
	reloader *countingReloader
	msgs     persistence.TaskMessageRepository
}

func newLineRig(t *testing.T, yaml string, opts ...ServerOption) *lineRig {
	t.Helper()
	dir := t.TempDir()
	seedProjectFixture(t, dir, "garden")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "projects", "garden.yaml"), []byte(yaml), 0o600))
	reg := registry.New()
	require.NoError(t, reg.Load(dir))
	l := &lineRig{dir: dir, reg: reg, reloader: &countingReloader{reg: reg, dir: dir}}
	l.missionRig = newMissionRig(t)
	db := l.db.DB
	l.msgs = sqlite.NewTaskMessageRepository(db)
	for _, o := range append([]ServerOption{WithProjectRegistry(reg), WithConfigReloader(l.reloader), WithTaskMessageRepository(l.msgs),
		WithHintRepository(sqlite.NewExecutionHintRepository(db)), WithLLMUsageRepository(sqlite.NewTaskLLMUsageRepository(db)),
		WithAdminAuditRepository(sqlite.NewAdminAuditRepository(db)), WithTaintDefaults(taintlineage.Setting{Mode: "advisory"})}, opts...) {
		o(l.srv)
	}
	return l
}

// as sends a request as an administrator's session, as the gate stamps it.
func (l *lineRig) as(method, path string, form url.Values) *httptest.ResponseRecorder {
	l.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req = sessionContext1295(l.t, req, admin794)
	req = req.WithContext(admin.ContextWithAdmin(req.Context(), "session:admin"))
	rec := httptest.NewRecorder()
	l.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (l *lineRig) page(m *persistence.Mission) string {
	l.t.Helper()
	rec := l.as(http.MethodGet, missionPath(m), nil)
	require.Equal(l.t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

func (l *lineRig) yaml() string {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(l.dir, "projects", "garden.yaml"))
	require.NoError(l.t, err)
	return string(b)
}

// wasOf is the fingerprint in the form of one stage.
func wasOf(t *testing.T, page, stage string) string {
	t.Helper()
	m := regexp.MustCompile(`name="stage" value="` + stage + `">\s*<input type="hidden" name="was" value="([^"]+)"`).FindStringSubmatch(page)
	require.NotNil(t, m, "no rules of stage %q on the page", stage)
	return m[1]
}

func (l *lineRig) audits() []*persistence.AdminAuditEntry {
	l.t.Helper()
	rows, err := sqlite.NewAdminAuditRepository(l.db.DB).List(l.t.Context(), persistence.AdminAuditFilter{Action: "project.guardrails.save", PageSize: 10})
	require.NoError(l.t, err)
	return rows
}

// hold parks a job for the review of its outside text, as the executor does.
func (l *lineRig) hold(m *persistence.Mission, title, state, draft string) (*persistence.Task, string) {
	l.t.Helper()
	step := "publish"
	task := l.task(m, title, persistence.TaskStatusAwaitingInput, &persistence.Execution{Status: persistence.ExecutionStatusPaused, CurrentStepID: &step, StateSnapshot: []byte(state)})
	meta, err := json.Marshal(map[string]any{"kind": "decision", "question": "This task's change request follows text from outside.", "draft": draft,
		"decision": map[string]any{"kind": taintlineage.CheckpointDecisionKind, "write_surface": "forge", "source_count": 3, "shown_count": 2, "source_set_hash": "h1"},
		"options":  []map[string]any{{"id": "allow", "label": "Reviewed"}, {"id": "cancel", "label": "Block (cancel)"}}})
	require.NoError(l.t, err)
	exec := "exec_" + task.ID
	msg := &persistence.TaskMessage{TaskID: task.ID, ExecutionID: &exec, AuthorKind: persistence.TaskMessageAuthorLead,
		MessageKind: persistence.TaskMessageKindCheckpoint, Content: "review", Metadata: meta, CreatedAt: l.now}
	require.NoError(l.t, l.msgs.Insert(l.t.Context(), msg))
	_, err = l.db.Exec(`UPDATE tasks SET open_checkpoint_id = ? WHERE id = ?`, msg.ID, task.ID)
	require.NoError(l.t, err)
	return task, msg.ID
}

func (l *lineRig) taskNow(id string) *persistence.Task {
	l.t.Helper()
	task, err := sqlite.NewTaskRepository(l.db.DB).Get(l.t.Context(), id)
	require.NoError(l.t, err)
	return task
}

const heldState = `{"heldPublish":{"commit":"c","change":{"title":"fix: the door shuts","text":"It stood open.","files":[
 {"path":"shed/door.txt","added":1,"removed":1,"text":"@@ -1 +1 @@\n-open <b>\n+shut <script>x</script>\n"},{"path":"pic.png","binary":true},{"path":"long.txt","cut":true,"text":"@@ -0 +1 @@\n+a\n"}],"moreFiles":2,"masked":1}}}`

func stageOf(t *testing.T, page, id string) string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	require.NoError(t, err)
	for n := range doc.Descendants() {
		for _, a := range n.Attr {
			if a.Key == "id" && a.Val == id {
				var b strings.Builder
				require.NoError(t, html.Render(&b, n))
				return b.String()
			}
		}
	}
	t.Fatalf("no %s", id)
	return ""
}

func TestMissionLine1295_EachJobStandsInItsStage(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	page := l.page(m)
	assert.Contains(t, stageOf(t, page, "ml-working"), "The mission decides on its next one")
	assert.NotContains(t, page, "Do first")

	l.task(m, "Sow the peas", persistence.TaskStatusQueued, nil)
	step, started := "dig_deep", time.Now().Add(-11*time.Minute)
	l.task(m, "Plant the tree", persistence.TaskStatusRunning, &persistence.Execution{Status: persistence.ExecutionStatusRunning, CurrentStepID: &step, StartedAt: &started,
		CompletedSteps: []string{"measure"}, WorkflowSnapshot: []byte(`{"ID":"w","Entrypoint":"measure","Steps":{"measure":{"OnSuccess":"dig_deep"},"dig_deep":{"OnSuccess":"plant"},"plant":{}}}`)})
	l.hold(m, "Paint the door", heldState, "")
	l.task(m, "Cut the hedge", persistence.TaskStatusCompleted, nil)
	page = l.page(m)
	for id, want := range map[string]string{"ml-next": "Sow the peas", "ml-working": "Plant the tree", "ml-held": "Paint the door", "ml-results": "Cut the hedge"} {
		for other, title := range map[string]string{"ml-next": "Sow the peas", "ml-working": "Plant the tree", "ml-held": "Paint the door", "ml-results": "Cut the hedge"} {
			assert.Equal(t, other == id, strings.Contains(stageOf(t, page, id), title), "%s in %s (%s)", title, id, want)
		}
	}
	working := stageOf(t, page, "ml-working")
	assert.Regexp(t, `(?s)measure.*aria-current="step"[^>]*>.*dig deep.*plant`, working)
	assert.Contains(t, working, "11m")
	assert.Contains(t, page, "1 job needs you")
	assert.NotRegexp(t, `(?i)pull request`, stageOf(t, page, "ml-next")+working, "a mission is not only about code")
}

func TestMissionLine1295_MoneyIsWhatTheLimitCounts(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	usage := sqlite.NewTaskLLMUsageRepository(l.db.DB)
	require.NoError(t, usage.Record(t.Context(), &persistence.TaskLLMUsage{ID: "u", ProjectID: "garden", StepID: "s", Role: "r", Model: "m", Source: "dispatcher",
		CostUSD: 2.1, CostSource: persistence.CostSourceProvider, RecordedAt: time.Now()}))
	state := stageOf(t, l.page(m), "ml-money")
	assert.Contains(t, state, "$2.10 of $10 today")
	assert.Contains(t, state, "of $300 this month")
	assert.Contains(t, state, "whole project")
}

func TestMissionLine1295_QuestionsElsewhere(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	assert.NotContains(t, stageOf(t, l.page(m), "ml-elsewhere"), "question")
	other := l.mission("garden", "Feed the birds.", nil)
	l.hold(other, "Buy seeds", heldState, "")
	page := l.page(m)
	assert.Contains(t, page, "1 question elsewhere")
	assert.Contains(t, page, `href="/ui`+missionPath(other)+`"`)
	assert.Contains(t, page, "Feed the birds.")
	assert.NotContains(t, stageOf(t, page, "ml-held"), "Buy seeds")
}

func TestMissionLine1295_TheHeldDraftIsShownAndDecided(t *testing.T) {
	why := fakeWriteDecisions{{Answer: "unsure", Reason: "The page asks for a new lock.", Model: "judge-m", TaskID: "t"}}
	l := newLineRig(t, gardenYAML, WithWriteDecisions(why))
	m := l.mission("garden", "Water the garden.", nil)
	task, cp := l.hold(m, "Paint the door", heldState, "web_fetch: https://shed.example/door\nforge: issue 7  (gave more than one text)\nand 1 more\n")
	require.NoError(t, sqlite.NewTaskLLMUsageRepository(l.db.DB).Record(t.Context(), &persistence.TaskLLMUsage{ID: "u1306", ProjectID: "garden", TaskID: &task.ID,
		StepID: "paint", Role: "r", Model: "model-w", Iterations: 1, Source: persistence.TaskLLMUsageSourceWorkflowStep, RecordedAt: l.now}))
	assert.Contains(t, l.as(http.MethodGet, missionPath(m)+"/jobs/"+task.ID+"/watch", nil).Body.String(), "model-w worked (paint).")
	rec := l.as(http.MethodGet, missionPath(m)+"/jobs/"+task.ID+"/decide", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	panel := rec.Body.String()
	assert.NotContains(t, panel, "<html", "a part of the page")
	for _, s := range []string{"Paint the door", "follows text from outside", "The page asks for a new lock.", "judge-m", "model-w worked (paint).",
		"https://shed.example/door", "gave more than one text", "and 1 more", "fix: the door shuts", "It stood open.", "shed/door.txt", "pic.png", "long.txt", "2 more files", "1 likely secret", "&lt;script&gt;x",
		"Open the draft", "Block it", "Ask about it"} {
		assert.Contains(t, panel, s)
	}
	assert.NotContains(t, panel, "<script>x")
	assert.NotContains(t, panel, `href="https://shed.example`)
	assert.NotContains(t, l.page(m), "fix: the door shuts", "a held job opens when the operator asks (GitHub #1331)")
	assert.Contains(t, l.as(http.MethodGet, missionPath(m)+"?decide="+task.ID, nil).Body.String(), "fix: the door shuts", "and by a plain link")

	answer := func(cp, choice string) *httptest.ResponseRecorder {
		return l.as(http.MethodPost, missionPath(m)+"/jobs/"+task.ID+"/answer", url.Values{"checkpoint_id": {cp}, "choice": {choice}})
	}
	rec = answer("9999", "allow")
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Equal(t, persistence.TaskStatusAwaitingInput, l.taskNow(task.ID).Status, "an answer to another question")
	assert.Contains(t, l.as(http.MethodGet, strings.TrimPrefix(rec.Header().Get("Location"), "/ui"), nil).Body.String(), "answered already")

	rec = answer(cp, "allow")
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.True(t, strings.HasPrefix(rec.Header().Get("Location"), "/ui"+missionPath(m)), "the operator stays on the page")
	assert.Equal(t, persistence.TaskStatusQueued, l.taskNow(task.ID).Status)
	assert.Contains(t, taintlineage.ReadLatchHashes(t.Context(), l.msgs, task.ID), "h1")

	task, cp = l.hold(m, "Move the shed", `{}`, "")
	assert.Contains(t, l.as(http.MethodGet, missionPath(m)+"/jobs/"+task.ID+"/decide", nil).Body.String(), "no copy of the change")
	answer(cp, "cancel")
	assert.Equal(t, persistence.TaskStatusCancelled, l.taskNow(task.ID).Status)
}

// A failed walk is not "nothing was read".
func TestMissionLine1295_UnknownSourcesAreNotNone(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	task, cp := l.hold(m, "Paint the door", heldState, "")
	_, err := l.db.Exec(`UPDATE task_messages SET metadata = replace(metadata, '"source_count":3', '"lineage_unavailable":true,"source_count":0') WHERE id = ?`, cp)
	require.NoError(t, err)
	panel := l.as(http.MethodGet, missionPath(m)+"/jobs/"+task.ID+"/decide", nil).Body.String()
	assert.Contains(t, panel, "could not be read")
	assert.NotContains(t, panel, "0 outside")
}

func TestMissionLine1295_AWordToAJob(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	runs := l.task(m, "Plant the tree", persistence.TaskStatusRunning, nil)
	held, _ := l.hold(m, "Paint the door", heldState, "")
	ended := l.task(m, "Cut the hedge", persistence.TaskStatusCompleted, nil)
	say := func(to, text string) *httptest.ResponseRecorder {
		return l.as(http.MethodPost, missionPath(m)+"/say", url.Values{"to": {to}, "text": {text}, "question": {"-"}})
	}
	hints := func(id string) int {
		rows, err := sqlite.NewExecutionHintRepository(l.db.DB).ListByTask(t.Context(), id)
		require.NoError(t, err)
		return len(rows)
	}
	require.Equal(t, http.StatusSeeOther, say("hint:"+runs.ID, "deeper").Code)
	assert.Equal(t, 1, hints(runs.ID), "a running job reads it at its next step")
	assert.Equal(t, persistence.TaskStatusRunning, l.taskNow(runs.ID).Status)

	// The form was filled while the job still ran; now a word would restart it.
	rec := say("hint:"+held.ID, "use green paint")
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "use green paint", "what was typed is kept")
	assert.Equal(t, persistence.TaskStatusAwaitingInput, l.taskNow(held.ID).Status)
	require.Equal(t, http.StatusSeeOther, say("restart:"+held.ID, "use green paint").Code)
	assert.Equal(t, persistence.TaskStatusQueued, l.taskNow(held.ID).Status)

	for _, to := range []string{"hint:" + ended.ID, "restart:" + ended.ID} {
		assert.Equal(t, http.StatusConflict, say(to, "again").Code, to)
	}
	assert.Equal(t, persistence.TaskStatusCompleted, l.taskNow(ended.ID).Status, "a word to an ended job must not start it again")
	assert.Equal(t, http.StatusBadRequest, say("hint:"+runs.ID, strings.Repeat("x", api.MaxHintBytes+1)).Code)
	assert.Equal(t, 1, hints(runs.ID))
	evs, err := l.repo.PendingEvents(t.Context(), m.ID)
	require.NoError(t, err)
	assert.Empty(t, evs, "none of it went to the mission")
}

func TestMissionLine1295_OnlyItsOwnJobs(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	other := l.mission("garden", "Feed the birds.", nil)
	theirs, cp := l.hold(other, "Buy seeds", heldState, "")
	base := missionPath(m) + "/jobs/" + theirs.ID
	for _, part := range []string{"decide", "watch"} {
		assert.Equal(t, http.StatusNotFound, l.as(http.MethodGet, base+"/"+part, nil).Code, part)
	}
	for _, act := range []string{"answer", "approve", "reject", "stop"} {
		assert.Equal(t, http.StatusNotFound, l.as(http.MethodPost, base+"/"+act, url.Values{"checkpoint_id": {cp}, "choice": {"cancel"}}).Code, act)
	}
	assert.Equal(t, http.StatusNotFound, l.as(http.MethodPost, missionPath(m)+"/say", url.Values{"to": {"restart:" + theirs.ID}, "text": {"x"}}).Code)
	assert.Equal(t, persistence.TaskStatusAwaitingInput, l.taskNow(theirs.ID).Status)
	assert.Equal(t, http.StatusNotFound, l.as(http.MethodPost, missionPath(other)+"/jobs/"+theirs.ID+"/close", nil).Code, "only what the page offers")

	mine := l.task(m, "Plant the tree", persistence.TaskStatusQueued, nil)
	require.Equal(t, http.StatusSeeOther, l.as(http.MethodPost, missionPath(m)+"/jobs/"+mine.ID+"/stop", nil).Code)
	assert.Equal(t, persistence.TaskStatusCancelled, l.taskNow(mine.ID).Status)
	gate := l.task(m, "Dig a pond", persistence.TaskStatusAwaitingApproval, nil)
	assert.Contains(t, l.as(http.MethodGet, missionPath(m)+"/jobs/"+gate.ID+"/decide", nil).Body.String(), "/approve")
	require.Equal(t, http.StatusSeeOther, l.as(http.MethodPost, missionPath(m)+"/jobs/"+gate.ID+"/approve", nil).Code)
	assert.Equal(t, persistence.TaskStatusQueued, l.taskNow(gate.ID).Status)
}

// GitHub #1308: a job that a job of the mission called in another project is
// on the page with its project's name, and opens and stops like any other.
func TestMissionLine1295_ACalledJobSaysWhereItRuns(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	called, _ := l.hold(m, "Review the diff", heldState, "")
	own := l.task(m, "Plant the tree", persistence.TaskStatusRunning, nil)
	_, err := l.db.Exec(`UPDATE tasks SET project_id = 'desk' WHERE id = ?`, called.ID)
	require.NoError(t, err)
	page := l.page(m) + l.as(http.MethodGet, missionPath(m)+"?decide="+called.ID, nil).Body.String()
	assert.Contains(t, page, "Review the diff (in project desk)")
	assert.NotContains(t, page, "Plant the tree (in project")
	base := missionPath(m) + "/jobs/" + called.ID
	assert.Contains(t, page, base+"/answer", "the open decision posts to the mission's own page")
	assert.NotContains(t, page, "/desk/")
	for _, part := range []string{"decide", "watch"} {
		rec := l.as(http.MethodGet, base+"/"+part, nil)
		require.Equal(t, http.StatusOK, rec.Code, part)
		assert.Contains(t, rec.Body.String(), "(in project desk)", part)
	}
	require.Equal(t, http.StatusSeeOther, l.as(http.MethodPost, base+"/stop", nil).Code)
	assert.Equal(t, persistence.TaskStatusCancelled, l.taskNow(called.ID).Status)
	assert.Equal(t, persistence.TaskStatusRunning, l.taskNow(own.ID).Status)
}

func (l *lineRig) rule(m *persistence.Mission, stage, was string, form url.Values) *httptest.ResponseRecorder {
	l.t.Helper()
	form.Set("stage", stage)
	form.Set("was", was)
	return l.as(http.MethodPost, missionPath(m)+"/rules", form)
}

func TestMissionLine1295_ARuleIsSavedAsEveryProjectEdit(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	page := l.page(m)
	was := wasOf(t, page, "money")
	rec := l.rule(m, "money", was, url.Values{"daily_usd": {"4.5"}, "monthly_usd": {"300"}})
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	assert.Contains(t, l.yaml(), "daily_hard_usd: 4.5 # agreed in May", "comments stay")
	assert.Contains(t, l.yaml(), "# who waters what")
	assert.Equal(t, 4.5, l.reg.GetProject("garden").Budget.DailyHardUSD, "reloaded")
	backups, err := filepath.Glob(filepath.Join(l.dir, "projects", "garden.yaml.bak-*"))
	require.NoError(t, err)
	assert.Len(t, backups, 1)
	rows := l.audits()
	require.Len(t, rows, 1)
	assert.Equal(t, "ui", rows[0].Source)
	assert.Equal(t, "garden", rows[0].Target)
	assert.JSONEq(t, `{"budget.daily_hard_usd":10}`, rows[0].Before)
	assert.JSONEq(t, `{"budget.daily_hard_usd":4.5}`, rows[0].After)
	assert.NotEmpty(t, rows[0].Principal)

	// The same form again: it was filled before that change.
	rec = l.rule(m, "money", was, url.Values{"daily_usd": {"3"}, "monthly_usd": {"300"}})
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "changed since you opened this page")
	assert.Contains(t, l.yaml(), "daily_hard_usd: 4.5")
	assert.Len(t, l.audits(), 1)

	// An edit of another field by somebody else is no conflict.
	was = wasOf(t, l.page(m), "money")
	require.NoError(t, os.WriteFile(filepath.Join(l.dir, "projects", "garden.yaml"), []byte(strings.Replace(l.yaml(), "Garden", "The garden", 1)), 0o600))
	require.Equal(t, http.StatusSeeOther, l.rule(m, "money", was, url.Values{"daily_usd": {"3"}, "monthly_usd": {"300"}}).Code)
	assert.Contains(t, l.yaml(), "The garden")
	assert.Contains(t, l.yaml(), "daily_hard_usd: 3")
}

func TestMissionLine1295_LooseningAsksFirst(t *testing.T) {
	const forgeYAML = "forge:\n  provider: github\n  issues:\n    repos: [acme/shed]\n    writes_without_approval: true\n    max_comments_per_run: 3\n"
	for name, tc := range map[string]struct {
		stage string
		form  url.Values
		means string
		has   string
	}{
		"a weaker decider":     {"decides", url.Values{"mode": {"advisory"}}, "Nobody is asked", "mode: \"advisory\""},
		"a second model":       {"decides", url.Values{"mode": {"judge"}, "judge_model": {"judge-m"}}, "without asking you", "judge_model: \"judge-m\""},
		"a higher limit":       {"money", url.Values{"daily_usd": {"20"}, "monthly_usd": {"300"}}, "$20", "daily_hard_usd: 20"},
		"no limit":             {"money", url.Values{"daily_usd": {""}, "monthly_usd": {"300"}}, "no daily limit", "monthly_hard_usd: 300"},
		"one more permission":  {"may", url.Values{"workflow": {"test-wf"}, "drafts": {"on"}}, "draft pull requests", "open_change_requests: true"},
		"more jobs at a time":  {"jobs", url.Values{"max_open": {"4"}}, "4 jobs", "max_open_tasks: 4"},
		"comments on an issue": {"may", url.Values{"workflow": {"test-wf"}, "comments": {"on"}}, "comment", "comments_enabled: true"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLineRig(t, gardenYAML+"missions:\n  max_open_tasks: 2\n"+forgeYAML)
			m := l.mission("garden", "Water the garden.", nil)
			before := l.yaml()
			was := wasOf(t, l.page(m), tc.stage)
			rec := l.rule(m, tc.stage, was, tc.form)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.means)
			assert.Contains(t, rec.Body.String(), `name="confirm" value="1"`)
			assert.Equal(t, before, l.yaml(), "nothing is written before the confirmation")
			assert.Empty(t, l.audits())
			tc.form.Set("confirm", "1")
			rec = l.rule(m, tc.stage, was, tc.form)
			require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
			assert.Contains(t, l.yaml(), tc.has)
			assert.Len(t, l.audits(), 1)
		})
	}
}

func TestMissionLine1295_ARuleIsRefused(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	page := l.page(m)
	assert.NotContains(t, page, `name="drafts"`, "a control that cannot work is not shown")
	assert.NotContains(t, page, `name="comments"`)
	before := l.yaml()
	for name, tc := range map[string]struct {
		stage string
		form  url.Values
		want  string
	}{
		"zero would mean no limit":   {"money", url.Values{"daily_usd": {"0"}, "monthly_usd": {"300"}}, "above 0"},
		"not a number":               {"money", url.Values{"daily_usd": {"NaN"}, "monthly_usd": {"300"}}, "above 0"},
		"a judge without a name":     {"decides", url.Values{"mode": {"judge"}}, "name the second model"},
		"a mode nobody knows":        {"decides", url.Values{"mode": {"maybe"}}, "choose who decides"},
		"six jobs":                   {"jobs", url.Values{"max_open": {"6"}}, "1 to 5"},
		"a workflow nobody knows":    {"may", url.Values{"workflow": {"rm -rf"}}, "workflow"},
		"no workflow":                {"may", url.Values{}, "at least one"},
		"drafts without a repo":      {"may", url.Values{"workflow": {"test-wf"}, "drafts": {"on"}, "confirm": {"1"}}, "repositor"},
		"nothing changed":            {"jobs", url.Values{"max_open": {"5"}}, "nothing to change"},
		"a stage nobody knows":       {"projectId", url.Values{"max_open": {"5"}}, ""},
		"below the soft limit, file": {"money", url.Values{"daily_usd": {"0.0001"}, "monthly_usd": {"0.00001"}, "confirm": {"1"}}, ""},
	} {
		if name == "below the soft limit, file" {
			continue // covered below, it needs another file
		}
		stage := tc.stage
		was := "x"
		if stage != "projectId" {
			was = wasOf(t, page, stage)
		}
		rec := l.rule(m, tc.stage, was, tc.form)
		assert.GreaterOrEqual(t, rec.Code, 400, name)
		assert.Less(t, rec.Code, 500, name)
		assert.Contains(t, rec.Body.String(), tc.want, name)
		assert.Equal(t, before, l.yaml(), name)
	}
	assert.Empty(t, l.audits())

	soft := newLineRig(t, gardenYAML+"missions:\n  max_open_tasks: 2\n")
	require.NoError(t, os.WriteFile(filepath.Join(soft.dir, "projects", "garden.yaml"), []byte(strings.Replace(soft.yaml(), "budget:\n", "budget:\n  daily_soft_usd: 5\n", 1)), 0o600))
	m = soft.mission("garden", "Water the garden.", nil)
	rec := soft.rule(m, "money", wasOf(t, soft.page(m), "money"), url.Values{"daily_usd": {"4"}, "monthly_usd": {"300"}})
	assert.Equal(t, http.StatusBadRequest, rec.Code, "the project's own validation decides")
	assert.Contains(t, rec.Body.String(), "daily_soft_usd")
	assert.Contains(t, soft.yaml(), "daily_hard_usd: 10")
}

// A reload can wait for running tasks: the page must not claim the rule holds.
func TestMissionLine1295_SavedButNotInForce(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	l.srv.configReloader = busyReloader{}
	require.Equal(t, http.StatusSeeOther, l.rule(m, "jobs", wasOf(t, l.page(m), "jobs"), url.Values{"max_open": {"1"}}).Code)
	page := l.page(m)
	assert.Contains(t, page, "not in force yet")
	assert.Contains(t, page, `name="max_open" type="number" min="1" max="5" step="1" required value="1"`)
}

// busyReloader is a daemon that cannot load the file now.
type busyReloader struct{}

func (busyReloader) Reload() error { return nil }

func TestMissionLine1295_MoreTokensAskFirst(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	form := url.Values{"daily_tokens_m": {"2.5"}, "was": {l.stored(m).Fingerprint()}}
	rec := l.as(http.MethodPost, missionPath(m)+"/edit", form)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `name="confirm" value="1"`)
	assert.EqualValues(t, 1_000_000, l.stored(m).DailyTokenLimit)
	form.Set("confirm", "1")
	require.Equal(t, http.StatusSeeOther, l.as(http.MethodPost, missionPath(m)+"/edit", form).Code)
	assert.EqualValues(t, 2_500_000, l.stored(m).DailyTokenLimit)
	assert.Equal(t, "Water the garden.", l.stored(m).Charter, "a form without a charter does not touch it")
	form = url.Values{"daily_tokens_m": {"0.5"}, "was": {l.stored(m).Fingerprint()}}
	require.Equal(t, http.StatusSeeOther, l.as(http.MethodPost, missionPath(m)+"/edit", form).Code, "less needs no second look")
}

func TestMissionLine1295_WhoMay(t *testing.T) {
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Water the garden.", nil)
	held, cp := l.hold(m, "Paint the door", heldState, "")
	before, was := l.yaml(), wasOf(t, l.page(m), "jobs")
	job := missionPath(m) + "/jobs/" + held.ID
	member := keysSessionBackend{role: auth.RoleUser, uid: "u-member", projects: []string{"garden"}}
	for _, tc := range []struct {
		name string
		site string
		who  func(*http.Request) *http.Request
		want int
	}{
		{"project's user", "same-origin", func(r *http.Request) *http.Request { return sessionContext1295(t, r, member) }, http.StatusNotFound},
		{"instance owner", "same-origin", func(r *http.Request) *http.Request { return sessionContext1295(t, r, owner754) }, http.StatusForbidden},
		{"agent's key", "same-origin", func(r *http.Request) *http.Request { return agentKeyContext1295(t, r) }, http.StatusForbidden},
		{"another site", "cross-site", func(r *http.Request) *http.Request { return sessionContext1295(t, r, admin794) }, http.StatusForbidden},
	} {
		for path, form := range map[string]url.Values{
			missionPath(m) + "/rules": {"stage": {"jobs"}, "was": {was}, "max_open": {"1"}},
			missionPath(m) + "/say":   {"to": {"restart:" + held.ID}, "text": {"x"}},
			job + "/answer":           {"checkpoint_id": {cp}, "choice": {"cancel"}},
			job + "/approve":          {}, job + "/reject": {}, job + "/stop": {},
		} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", tc.site)
			rec := httptest.NewRecorder()
			l.srv.Handler().ServeHTTP(rec, tc.who(req))
			assert.Equal(t, tc.want, rec.Code, "%s: %s", tc.name, path)
		}
		if tc.site == "cross-site" {
			continue
		}
		for _, part := range []string{"/decide", "/watch"} {
			rec := httptest.NewRecorder()
			l.srv.Handler().ServeHTTP(rec, tc.who(httptest.NewRequest(http.MethodGet, job+part, nil)))
			assert.Equal(t, tc.want, rec.Code, "%s: %s", tc.name, part)
			assert.NotContains(t, rec.Body.String(), "Paint")
		}
	}
	// Operator access alone is not enough for the project's file: it takes the
	// admin mark that every project editor asks for.
	rec := l.do(http.MethodPost, missionPath(m)+"/rules", &admin794, url.Values{"stage": {"jobs"}, "was": {was}, "max_open": {"1"}}, "same-origin")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "admin scope required")
	assert.Equal(t, before, l.yaml())
	assert.Equal(t, persistence.TaskStatusAwaitingInput, l.taskNow(held.ID).Status)
}

func TestMissionLine1295_OutsideTextStaysText(t *testing.T) {
	const evil = `"><img src=x onerror=alert(1)> [c](https://evil.example/md) javascript:alert(1)`
	why := fakeWriteDecisions{{Answer: evil, Surface: evil, Reason: evil, Action: evil, Model: evil, TaskID: "t"}}
	l := newLineRig(t, gardenYAML, WithWriteDecisions(why))
	m := l.mission("garden", evil, nil)
	state, err := json.Marshal(map[string]any{"heldPublish": map[string]any{"change": map[string]any{"title": evil, "text": evil, "problem": evil,
		"files": []map[string]any{{"path": evil, "added": 1, "text": "@@ " + evil + "\n+" + evil + "\n-" + evil + "\n " + evil + "\n"}}}}})
	require.NoError(t, err)
	held, cp := l.hold(m, evil, string(state), evil)
	meta, err := json.Marshal(map[string]any{"kind": evil, "question": evil, "draft": evil, "task_for_human": evil,
		"options": []map[string]any{{"id": evil, "label": evil}}, "decision": map[string]any{"kind": taintlineage.CheckpointDecisionKind, "write_surface": evil}})
	require.NoError(t, err)
	snap, err := json.Marshal(map[string]any{"ID": evil, "Entrypoint": evil, "Steps": map[string]any{evil: map[string]any{}}})
	require.NoError(t, err)
	l.task(m, evil, persistence.TaskStatusRunning, &persistence.Execution{Status: persistence.ExecutionStatusRunning, CurrentStepID: new(evil), WorkflowSnapshot: snap})
	l.task(m, evil, persistence.TaskStatusQueued, nil)
	l.asks(m, evil, persistence.MissionMessage{Kind: persistence.MissionMessageAssistant, Content: evil, CreatedAt: l.now})
	panel := missionPath(m) + "/jobs/" + held.ID + "/decide"
	check := func(where string, page string) {
		assert.NotContains(t, page, "<img src=x", where)
		assert.NotRegexp(t, `(href|src|action|hx-get|sse-connect)="[^"]*(evil\.example|javascript:)`, page, where)
		assert.Contains(t, page, "&lt;img src=x", "%s: the text itself is shown", where)
	}
	check("page", l.page(m))
	check("panel", l.as(http.MethodGet, panel, nil).Body.String())
	_, err = l.db.Exec(`UPDATE task_messages SET metadata = ? WHERE id = ?`, string(meta), cp)
	require.NoError(t, err)
	check("panel, hostile question", l.as(http.MethodGet, panel, nil).Body.String())
	rec := l.rule(m, "decides", wasOf(t, l.page(m), "decides"), url.Values{"mode": {"judge"}, "judge_model": {evil}})
	check("confirmation", rec.Body.String())
	rec = l.as(http.MethodPost, missionPath(m)+"/say", url.Values{"to": {"hint:" + held.ID}, "text": {evil}})
	check("refused word", rec.Body.String())
}

// In a browser: a refresh leaves alone what the operator typed or opened, the
// page fits its screen, and every control is large enough to touch.
// MISSION_SHOTS names a directory for screenshots of the made-up data.
func TestMissionLine1295_InABrowser(t *testing.T) {
	chrome := findHeadlessChrome(t)
	l := newLineRig(t, gardenYAML, WithWriteDecisions(fakeWriteDecisions{
		{Answer: "unsure", Reason: "The page it read asks for a change that the goal does not name.", Action: "forge.open_change_request", Model: "judge-model", TaskID: "t", CreatedAt: time.Now().Add(-9 * time.Minute)}}))
	seedProjectFixture(t, l.dir, "bug-fixing")
	require.NoError(t, os.WriteFile(filepath.Join(l.dir, "projects", "bug-fixing.yaml"), []byte(strings.NewReplacer("garden", "bug-fixing", "Garden", "Bug fixing").Replace(gardenYAML)+
		"forge:\n  issues:\n    repos: [acme/app]\n    max_comments_per_run: 2\n"), 0o600))
	require.NoError(t, l.reg.Load(l.dir))
	m := l.demo()
	held, _ := l.hold(m, "Issue 398: the date picker ignores the first day of the week", `{"heldPublish":{"commit":"c","change":{"files":[
		{"path":"web/calendar/week.go","added":3,"removed":1,"text":"@@ -12,5 +12,7 @@ func firstDay(locale string) time.Weekday {\n \tday := time.Monday\n-\treturn day\n+\tif d, ok := firstDays[locale]; ok {\n+\t\treturn d\n+\t}\n \t// a line that is much longer than a phone is wide, to see that the text scrolls inside its own box and not the page\n"},
		{"path":"web/calendar/week_test.go","added":21,"removed":0,"text":"@@ -0,0 +1 @@\n+package calendar\n"}]}}}`, "web_fetch: https://dates.example/week\nforge: issue 398\nand 1 more\n")
	l.task(m, "Issue 420: a wrong link in the footer", persistence.TaskStatusQueued, nil)
	var streams atomic.Int32
	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gone := r.Context()
		r = sessionContext1295(t, r, admin794)
		ctx, cancel := context.WithCancel(admin.ContextWithAdmin(r.Context(), "session:admin")) // the fixture's context does not end with the browser's request
		defer context.AfterFunc(gone, cancel)()
		defer cancel()
		if strings.HasSuffix(r.URL.Path, "/logs/stream") {
			streams.Add(1)
			defer streams.Add(-1)
		}
		l.srv.Handler().ServeHTTP(w, r.WithContext(ctx))
	})))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	size := func(w, h int, mobile bool) {
		require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": mobile}, nil))
	}
	js := func(expr string) string {
		t.Helper()
		var out string
		require.NoError(t, page.eval(`String(`+expr+`)`, &out))
		return out
	}
	sound := func(name string, touch bool) {
		t.Helper()
		var fit phoneFit
		page.evalJSON(t, phoneFitJS, &fit)
		assert.LessOrEqual(t, fit.SW, fit.VW+1, "%s is wider than its screen: %+v", name, fit.Widest)
		least := map[bool]string{true: "43.5", false: "31.5"}[touch]
		assert.Equal(t, "", js(strings.ReplaceAll(missionSmallJS, "LEAST", least)), "%s: text under 13px or a control that is too small", name)
	}
	one := ts.URL + "/ui" + missionPath(m)
	empty := l.mission("garden", "Keep the garden in order through the winter.", nil)
	paused := l.mission("garden", "Collect seeds for the spring.", func(m *persistence.Mission) { m.Status = persistence.MissionPaused })
	shots := map[string]string{"line": one, "line-empty": ts.URL + "/ui" + missionPath(empty), "line-paused": ts.URL + "/ui" + missionPath(paused),
		"line-talk": one + "?tab=talk", "line-rules": one + "?tab=rules", "line-decide": one + "?decide=" + held.ID, "home": ts.URL + "/ui/"}
	for _, screen := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1920, 1080, false}, {"laptop", 1366, 768, false}, {"narrow", 1000, 800, false}, {"phone", 390, 844, true}} {
		size(screen.w, screen.h, screen.mobile)
		for name, u := range shots {
			if !screen.mobile && strings.Contains(u, "?tab=talk") {
				continue
			}
			page.navigate(t, u)
			sound(name+" "+screen.name, screen.mobile)
			if !screen.mobile && name != "home" { // GitHub #1331: a scroll within the scroll hid the end of both
				assert.Equal(t, "true", js(`document.documentElement.scrollHeight <= innerHeight + 1 && document.querySelector('.ml-box').getBoundingClientRect().bottom <= innerHeight`), "%s %s: the page itself does not scroll", name, screen.name)
			}
			page.shot(t, name+"-"+screen.name)
			js(`document.documentElement.dataset.theme = 'dark'`)
			time.Sleep(200 * time.Millisecond) // colour transitions
			page.shot(t, name+"-"+screen.name+"-dark")
		}
	}

	size(1440, 900, false)
	page.navigate(t, one)
	js(`document.querySelector('#decide-` + held.ID + `').click()`)
	page.waitFor(t, func() bool { return js(`document.querySelectorAll('.ml-file').length`) == "2" })
	assert.Equal(t, "Open this draft pull request?", js(`document.querySelector('#ml-panel-title').textContent`))
	assert.Equal(t, "false", js(`document.querySelector('#ml-results').checkVisibility()`), "the open job takes the place of the list")
	js(`(() => { document.querySelector('#answer-text').value = 'half an ans'; document.querySelector('#r-day').value = '7';
		document.querySelectorAll('.ml-file')[1].open = true; document.querySelector('#ml-results details').open = true;
		document.querySelector('#watch-' + document.querySelector('[id^=watch-]').id.slice(6)).focus(); window.focused = document.activeElement.id;
		window.kept = document.querySelector('#ml-results details').id; })()`)
	l.task(m, "Issue 421: came while the page was open", persistence.TaskStatusCompleted, nil)
	l.task(m, "Issue 422: runs since a moment ago", persistence.TaskStatusRunning, nil)
	// htmx wires new links 20 ms after it puts them in, unless told settle:0ms. A click in between
	// followed the plain link: the page loaded anew and the half-typed answer was
	// gone (2026-12-24, found when this test failed under load).
	js(`document.addEventListener('htmx:oobAfterSwap', () => setTimeout(() => { const w = document.querySelector('#ml-working [id^=watch-]');
		if (w && window.wired === undefined) { window.wired = 'htmx-internal-data' in w; } }))`)
	js(`htmx.ajax("GET", document.querySelector("#ml-poll").getAttribute("hx-get"), {source: "#ml-poll", swap: document.querySelector("#ml-poll").getAttribute("hx-swap")}) && "sent"`)
	page.waitFor(t, func() bool {
		return js(`document.querySelector('#ml-results').innerText.includes('Issue 421') && window.wired !== undefined`) == "true"
	})
	assert.Equal(t, "true", js(`window.wired`), "a link that a refresh brings works at once")
	assert.Equal(t, "half an ans", js(`document.querySelector('#answer-text').value`))
	assert.Equal(t, "7", js(`document.querySelector('#r-day').value`))
	assert.Equal(t, "true", js(`document.querySelectorAll('.ml-file')[1].open`), "an open file stays open")
	assert.Equal(t, "true", js(`document.getElementById(window.kept).open`), "an open result stays open")
	assert.Equal(t, "true", js(`document.querySelector('#ml-working').innerText.includes('Issue 422')`))
	assert.Equal(t, js(`window.focused`), js(`document.activeElement.id`), "the keyboard stays where it was")

	js(`document.querySelector('[id^=steer-]').click()`)
	assert.Contains(t, js(`document.querySelector('#ml-to').value`), "hint:")
	assert.Equal(t, "answer-text", js(`document.activeElement.id`))
	js(`document.querySelector('[id^=watch-]').click()`)
	page.waitFor(t, func() bool { return js(`!!document.querySelector('.ml-log')`) == "true" })
	assert.Equal(t, "ml-panel-title", js(`document.activeElement.id`))
	page.waitFor(t, func() bool { return streams.Load() == 1 })
	js(`document.querySelector('[data-on-click="mission-close"]').click()`)
	page.waitFor(t, func() bool { return streams.Load() == 0 })
	js(`document.querySelector('#decide-` + held.ID + `').click()`)
	page.waitFor(t, func() bool { return js(`document.querySelectorAll('.ml-file').length`) == "2" })
	js(`document.querySelector('[data-on-click="mission-close"]').click()`)
	assert.Equal(t, "decide-"+held.ID, js(`document.activeElement.id`), "closing goes back to where it was opened")

	// GitHub #1331: what the operator hides stays hidden.
	refresh := func() {
		js(`window.swapped = 0`)
		js(`htmx.ajax("GET", document.querySelector("#ml-poll").getAttribute("hx-get"), {source: "#ml-poll", swap: document.querySelector("#ml-poll").getAttribute("hx-swap")}).then(() => { window.swapped = 1; }) && "sent"`)
		page.waitFor(t, func() bool { return js(`window.swapped`) == "1" })
	}
	rows := `[...document.querySelectorAll('.ml-result')].filter(r => r.checkVisibility()).map(r => r.dataset.kind).filter((k, i, a) => a.indexOf(k) === i).join()`
	js(`document.querySelector('#ml-chip-draft').click()`)
	assert.Equal(t, "draft", js(rows))
	l.task(m, "Issue 423: failed while the drafts were shown", persistence.TaskStatusFailed, nil)
	refresh()
	assert.Equal(t, "draft", js(rows), "a refresh keeps the filter")
	assert.Equal(t, "true", js(`document.querySelector('#ml-chip-draft').getAttribute('aria-pressed')`))
	assert.Equal(t, "true", js(`document.querySelector('#ml-results').textContent.includes('Issue 423')`))
	js(`document.querySelector('[data-view="jobs"][data-on-click]').click()`)
	page.navigate(t, one)
	assert.Equal(t, "false", js(`document.querySelector('.ml-talk').checkVisibility()`), "the browser remembers the view")
	js(`document.querySelector('[id^=steer-]').click()`)
	assert.Equal(t, "true", js(`document.querySelector('.ml-talk').checkVisibility()`), "writing shows the talk")
	js(`document.querySelector('[data-on-click="mission-settings"]').click()`)
	assert.Equal(t, "true", js(`document.querySelector('#ml-settings').matches(':modal')`))

	assert.Equal(t, "none", js(`getComputedStyle(document.querySelector('#r-jobs').closest('form').querySelector('.ml-save')).display`), "nothing to save yet")
	js(`(() => { const r = document.querySelector('#r-jobs'); r.value = '3'; r.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	assert.NotEqual(t, "none", js(`getComputedStyle(document.querySelector('#r-jobs').closest('form').querySelector('.ml-save')).display`))

	for _, form := range []string{`form[action$="` + m.ID + `/stop"]`, `form[action$="/stop"][action*="/jobs/"]`} {
		assert.NotEqual(t, "", js(`(() => { window.asked = ''; window.confirm = (q) => { window.asked = q; return false; }; document.querySelector('`+form+` button').click(); return window.asked; })()`))
	}
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, persistence.MissionWaitingOperator, l.stored(m).Status, "refusing the question stops nothing")
}

// missionSmallJS names visible text under 13px and controls under LEAST on the
// page itself (the console's own bars have their own tests). A link inside a
// sentence is text, not a control.
const missionSmallJS = `(() => {
  const bad = [], seen = (el) => el.checkVisibility() && el.getBoundingClientRect().width > 1;
  for (const el of document.querySelectorAll('.ml-root *')) {
    if (!seen(el)) continue;
    if ([...el.childNodes].some(n => n.nodeType === 3 && n.textContent.trim()) && parseFloat(getComputedStyle(el).fontSize) < 13) bad.push('text ' + el.className + ' ' + el.textContent.trim().slice(0, 30));
    if (el.matches('a, button, summary, select, textarea, input:not([type=hidden]):not([type=checkbox])') && !(el.matches('a') && el.closest('p, #ml-state')) && el.getBoundingClientRect().height < LEAST)
      bad.push('control ' + el.tagName + ' ' + (el.id || el.textContent.trim().slice(0, 30)) + ' ' + el.getBoundingClientRect().height);
  }
  return [...new Set(bad)].slice(0, 12).join('; ');
})()`
