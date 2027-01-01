package service

// GitHub #240: a person on the phone gets a task's files and asks how the
// installation is, without a model. The world is the one of
// mission_talk_1378_test.go: a Telegram update goes in, and what reaches
// Telegram is read.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/registry"
)

// ended adds a finished task whose workflow names its deliverables, with files
// of the given names, oldest first.
func (w *talkWorld) ended(project, id, parent string, deliverables []string, names ...string) {
	w.t.Helper()
	task := &persistence.Task{ID: id, ProjectID: project, Status: persistence.TaskStatusCompleted, Payload: []byte(`{}`)}
	if parent != "" {
		task.ParentTaskID = &parent
	}
	require.NoError(w.t, w.c.repos.Tasks.Create(w.ctx, task))
	snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Deliverables: deliverables})
	require.NoError(w.t, err)
	require.NoError(w.t, w.c.repos.Executions.Create(w.ctx, &persistence.Execution{ID: "x-" + id, TaskID: id, ProjectID: project,
		WorkflowID: "wf", WorkflowSnapshot: snapshot, Status: persistence.ExecutionStatusCompleted}))
	for i, name := range names {
		src := filepath.Join(w.t.TempDir(), "src")
		require.NoError(w.t, os.WriteFile(src, []byte("BODY of "+name+" of "+id), 0o600))
		a, err := w.stored.Store(w.ctx, project, "x-"+id, id, name, src)
		require.NoError(w.t, err)
		_, err = w.db.Exec(`UPDATE artifacts SET created_at = ? WHERE id = ?`, persistence.SQLiteTime(time.Now().Add(time.Duration(i-100)*time.Second)), a.ID)
		require.NoError(w.t, err)
	}
}

func (w *talkWorld) documents() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.files...)
}

func labels(p post1378) string {
	var all []string
	for l := range p.buttons {
		all = append(all, l)
	}
	return strings.Join(all, "\n")
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	require.Eventually(t, done, 30*time.Second, 2*time.Millisecond)
}

// The whole way: list the project, tap, get the file; the notice that an AI
// made it comes first and once.
func TestTelegramFiles240_ListTapAndGet(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	w.bot.SetAIDisclosure(aidisclosure.New(aidisclosure.Config{}, sqlite.NewChannelDisclosureRepository(w.db.DB))) // as initTelegram
	w.ended("alpha", "task_a", "", []string{"report.md"}, "report-20261224-aaaa.md", "report-20261225-bbbb.md", "ledger-20261225-cccc.json", "plan-response-20261225-dddd.md")
	w.ended("alpha", "task_b", "", nil, "chart-20261225-eeee.png", "draw-response-20261225-ffff.md")
	w.ended("beta", "task_c", "", nil, "other-20261225-0000.md")

	require.Contains(t, w.one(func() { w.types("/files") }).text, "choose a project first")
	w.types("/project alpha")
	list := w.one(func() { w.types("/files") })
	require.Contains(t, list.text, "Files of project 'alpha'")
	require.Len(t, list.buttons, 2, "one report, no ledger, no transcript, nothing of beta: %s", labels(list))
	require.Contains(t, labels(list), "report.md")
	require.Contains(t, labels(list), "chart.png")

	asked := w.asked()
	notice := w.new(func() {
		w.taps(talkAdmin, talkAdmin, list, "report.md")
		waitFor(t, func() bool { return len(w.documents()) == 1 })
	})
	require.Len(t, notice, 1, "the AI notice")
	require.Contains(t, w.documents()[0], "BODY of report-20261225-bbbb.md of task_a", "the newest")
	require.Contains(t, w.documents()[0], `filename="report.md"`)
	require.Empty(t, w.new(func() {
		w.taps(talkAdmin, talkAdmin, list, "chart.png")
		waitFor(t, func() bool { return len(w.documents()) == 2 })
	}), "the notice comes once")
	require.Equal(t, asked, w.asked(), "no model")

	one := w.one(func() { w.types("/files task_a") })
	require.Len(t, one.buttons, 1)
	require.Contains(t, one.text, "1 other file was not sent; it is on the page of task task_a.")
	require.Contains(t, w.one(func() { w.types("/files beta") }).text, "Files of project 'beta'")
	require.Contains(t, w.one(func() { w.types("/files nothing") }).text, "Task 'nothing' not found.")
}

// A task that only delegated shows what the task below it made.
func TestTelegramFiles240_FilesOfTheTaskBelow(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	w.ended("alpha", "task_top", "", []string{"report.md"}, "route-response-20261225-aaaa.md")
	w.ended("alpha", "task_below", "task_top", nil, "report-20261225-bbbb.md", "notes-20261225-cccc.md")
	list := w.one(func() { w.types("/files task_top") })
	require.Len(t, list.buttons, 1, labels(list))
	require.Contains(t, labels(list), "report.md")
	require.NotContains(t, list.text, "made none")
}

// Who may not read a project gets neither its list nor its file, a button of
// somebody else included, and nobody gets a file in a group.
func TestTelegramFiles240_OnlyWhoMayRead(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	w.ended("alpha", "task_a", "", nil, "secret-plan-20261225-aaaa.md", "plan-response-20261225-bbbb.md")
	list := w.one(func() { w.types("/files alpha") })

	member := func(text string) post1378 {
		return w.one(func() { w.update(talkMember, talkMember, text, nil) })
	}
	require.Contains(t, member("/files alpha").text, "not authorized")
	unknown, foreign := member("/files task_x").text, member("/files task_a").text
	require.Equal(t, strings.ReplaceAll(unknown, "task_x", "task_a"), foreign, "a foreign task is as unknown as none")

	require.Empty(t, w.new(func() { w.taps(talkMember, talkMember, list, "secret-plan.md") }))
	require.Contains(t, w.toast(), "you may not read it")
	require.Empty(t, w.new(func() { w.taps(talkAdmin, talkGroup, list, "secret-plan.md") }))
	require.Contains(t, w.toast(), "only in a private chat")

	group := w.one(func() { w.update(talkAdmin, talkGroup, "/files@vornikbot alpha", nil) })
	require.Contains(t, group.text, "only in a private chat")
	require.Empty(t, group.buttons)

	// A made-up button for a transcript is refused like a missing file.
	var transcript string
	require.NoError(t, w.db.QueryRow(`SELECT id FROM artifacts WHERE name LIKE 'plan-response%'`).Scan(&transcript))
	require.Empty(t, w.new(func() {
		w.taps(talkAdmin, talkAdmin, post1378{id: "1", buttons: map[string]string{"x": "file:get:" + transcript}}, "x")
	}))
	require.Contains(t, w.toast(), "not there any more")
	w.taps(talkAdmin, talkAdmin, list, "secret-plan.md") // the last send of the test: nothing else was sent before it
	waitFor(t, func() bool { return len(w.documents()) > 0 })
	require.Len(t, w.documents(), 1)
}

// What Telegram does not take is said, with the way to the file.
func TestTelegramFiles240_TooBigOrLost(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	w.ended("alpha", "task_a", "", nil, "film-20261225-aaaa.mp4", "lost-20261225-bbbb.md")
	_, err := w.db.Exec(`UPDATE artifacts SET size_bytes = ? WHERE name LIKE 'film%'`, 50<<20+1)
	require.NoError(t, err)
	var path string
	require.NoError(t, w.db.QueryRow(`SELECT storage_path FROM artifacts WHERE name LIKE 'lost%'`).Scan(&path))
	require.NoError(t, os.Remove(path))

	list := w.one(func() { w.types("/files alpha") })
	for name, says := range map[string]string{"film.mp4": "too big for Telegram, which takes up to 50.0 MB", "lost.md": "I could not send lost.md."} {
		got := w.one(func() {
			before := len(w.sent())
			w.taps(talkAdmin, talkAdmin, list, name)
			waitFor(t, func() bool { return len(w.sent()) > before })
		})
		require.Contains(t, got.text, says)
		require.Contains(t, got.text, "https://console.example/ui/artifacts/artifact_")
		require.NotContains(t, got.text, path)
	}
	require.Empty(t, w.documents())
}

// In a chat that talks to a mission both commands are the bot's, and the
// mission gets nothing.
func TestTelegram240_CommandsInAMissionsChat(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	w.c.wireTelegramHealth(api.NewServer())
	w.ended("alpha", "task_a", "", nil, "report-20261225-aaaa.md")
	m := w.mission("alpha", "Water the garden")
	w.types("/mission " + m.ID)
	asked := w.asked()
	require.Len(t, w.one(func() { w.types("/files alpha") }).buttons, 1)
	got := w.new(func() {
		before := len(w.sent())
		w.types("/health")
		waitFor(t, func() bool { return len(w.sent()) == before+2 })
	})
	require.Contains(t, got[0].text, "I am checking")
	require.Empty(t, w.inbox(m))
	require.Equal(t, asked, w.asked())
	require.Contains(t, w.one(func() { w.types("/mission leave") }).text, "You talk to the project's assistant again")
}

// /health: real readiness checks and the real doctor, in plain words.
func TestTelegramHealth240_PlainWordsForAdministrators(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	const secret = "postgres://vornik:hunter2@10.1.2.3/db" //nolint:gosec // made up
	broken := context.DeadlineExceeded
	server := api.NewServer(api.WithReadinessCheck("scheduler_heartbeat", func(context.Context) error { return nil }),
		api.WithReadinessCheck("chat_provider", func(context.Context) error { return &os.PathError{Op: "dial", Path: secret, Err: broken} }))
	w.c.Config.Telegram.WebUIBaseURL = "https://console.example"
	w.c.doctorHandlers = api.NewDoctorHandlers(w.db.DB)
	w.c.wireTelegramHealth(server)

	for _, refused := range [][2]int64{{talkMember, talkMember}, {talkAdmin, talkGroup}} {
		p := w.one(func() { w.update(refused[0], refused[1], "/health", nil) })
		require.Contains(t, p.text, "Only an administrator can ask for this")
	}

	got := w.new(func() {
		before := len(w.sent())
		w.types("/health")
		waitFor(t, func() bool { return len(w.sent()) == before+2 })
	})
	text := got[1].text
	t.Log(text)
	require.Contains(t, text, "Vornik has a fault and needs a person now.")
	require.Contains(t, text, "Does not work: AI model of the chat")
	require.Contains(t, text, "Works: task scheduler")
	require.Contains(t, text, "Detailed checks: ")
	require.Contains(t, text, "https://console.example/ui/")
	require.NotContains(t, text, "another part")
	for _, never := range []string{"hunter2", "10.1.2.3", "dial", "chat_provider", "scheduler_heartbeat"} {
		require.NotContains(t, text, never)
	}
}

// One check at a time, and it can be asked again after it.
func TestTelegramHealth240_OneAtATime(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	running, finish := make(chan struct{}), make(chan struct{})
	w.bot.SetHealthReport(func(context.Context) string { close(running); <-finish; panic("a check broke") })
	w.types("/health")
	<-running
	require.Contains(t, w.one(func() { w.types("/health") }).text, "running already")
	before := len(w.sent())
	close(finish)
	waitFor(t, func() bool { return len(w.sent()) > before })
	require.Contains(t, w.sent()[before].text, "The check itself failed")
	w.bot.SetHealthReport(func(context.Context) string { return "All is well." })
	waitFor(t, func() bool {
		w.types("/health")
		sent := w.sent()
		return sent[len(sent)-1].text != "A check is running already. Please ask again in half a minute."
	})
	waitFor(t, func() bool {
		for _, p := range w.sent() {
			if p.text == "All is well." {
				return true
			}
		}
		return false
	})
}

// The words for each state; every number adds up to the checks that ran.
func TestHealthText240(t *testing.T) {
	ok := []api.ReadinessResult{{Name: "database", Status: "ok"}}
	fine := healthText(ok, []api.DoctorCheck{{Name: "model_health", Status: "OK"}, {Name: "host_checks", Status: "SKIPPED"}}, "")
	require.Contains(t, fine, "Nothing needs a person now.")
	require.Contains(t, fine, "Detailed checks: 2. Fine: 1, problems: 0, worth a look: 0, not examined here: 1.")
	require.NotContains(t, fine, "Details:")

	bad := healthText(ok, []api.DoctorCheck{
		{Name: "api_key_strength", Status: "ERROR", Message: "key abc is weak", Items: []string{"/etc/key"}},
		{Name: "model_health", Status: "WARNING", Message: "host x"}, {Name: "fallback_rungs", Status: "WARNING"}}, "")
	require.Contains(t, bad, "something needs a person")
	require.Contains(t, bad, "Needs a person:\n• Keys, access and data protection: 1")
	require.Contains(t, bad, "Worth a look, not urgent:\n• AI models: 2")
	require.Contains(t, bad, "Details: vornikctl doctor on the server")
	for _, never := range []string{"abc", "/etc", "host x", "api_key_strength", "model_health"} {
		require.NotContains(t, bad, never)
	}

	unknown := healthText(nil, nil, "")
	require.Contains(t, unknown, "Nothing could be checked.")
	require.Contains(t, unknown, "The detailed checks are not available here.")
}

// A readiness check without a word of its own would read "another part".
func TestHealthText240_EveryReadinessCheckHasAWord(t *testing.T) {
	src, err := os.ReadFile("container_http.go")
	require.NoError(t, err)
	registered := regexp.MustCompile(`With(?:Provider)?ReadinessCheck\("([^"]+)"`).FindAllSubmatch(src, -1)
	require.GreaterOrEqual(t, len(registered), 4)
	for _, m := range registered {
		require.NotEmpty(t, readinessWords[string(m[1])], "add the readiness check %q to readinessWords", m[1])
	}
}
