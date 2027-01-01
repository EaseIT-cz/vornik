package service

// GitHub #1250: a task that asked a person something was announced as
// finished: Slack, web chat and the A2A webhook said so, and a Telegram
// watcher was removed, so the real completion never reached it.
//
// Found at: review. A user sees it in the channel, so this drives the real
// Execute loop over SQLite with the container's own steering and completion
// fan-out: the real Slack channel, Telegram bot (a watcher and a forum topic)
// and web chat store. Only the A2A webhook is a recorder, because its dialer
// refuses a loopback address. Design: steering-notifications-design.md, "a
// question is not a completion".

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/slack"
	"vornik.io/vornik/internal/storage"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/telegram"
	"vornik.io/vornik/internal/ui"
)

// wire1250 is the Slack and Telegram API: it keeps what each place was told.
type wire1250 struct {
	mu   sync.Mutex
	sent map[string][]string
}

func (w *wire1250) add(place, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent[place] = append(w.sent[place], text)
}

func (w *wire1250) at(place string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.sent[place]...)
}

func (w *wire1250) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	reply := `{"ok":true,"ts":"1.2","channel":"C1","result":{"message_id":1,"message_thread_id":42}}`
	var m struct {
		ChatID   json.Number `json:"chat_id"`
		ThreadID int64       `json:"message_thread_id"`
		Text     string      `json:"text"`
	}
	switch {
	case strings.Contains(r.URL.Path, "chat.postMessage"):
		w.add("slack", string(body))
	case strings.Contains(r.URL.Path, "/sendMessage"):
		w.add("telegram request", string(body))
		_ = json.Unmarshal(body, &m)
		if m.ThreadID != 0 {
			w.add("topic", m.Text)
		} else {
			w.add("telegram", m.Text)
		}
	}
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	_, _ = rec.WriteString(reply)
	return rec.Result(), nil
}

// a2a1250 stands for the A2A webhook on both paths.
type a2a1250 struct{ w *wire1250 }

func (a a2a1250) NotifyTaskCompleted(context.Context, *persistence.Task, bool, string) {
	a.w.add("a2a", "completed final")
}
func (a a2a1250) NotifySteeringRequired(context.Context, *persistence.Task, string) {
	a.w.add("a2a", "input-required")
}

func registry1250(t *testing.T) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"projects/p1.yaml": "projectId: p1\ndisplayName: P\nswarmId: s1\ndefaultWorkflowId: wf1\n",
		"swarms/s1.md":     "---\nswarmId: s1\nroles:\n  - name: lead\n    runtime:\n      image: localhost/vornik-agent:test\n---\n",
		"workflows/wf1.md": "---\nworkflowId: wf1\nentrypoint: plan\nsteps:\n  plan:\n    type: plan\n    role: lead\n    prompt: \"plan it\"\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
	} {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	return reg
}

// runtime1250 can hold a container until the task is stopped.
type runtime1250 struct {
	e2e372Runtime
	hold chan struct{}
}

func (r *runtime1250) WaitForExit(ctx context.Context, _ string, _ time.Duration) (int, error) {
	if r.hold != nil {
		close(r.hold)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return 0, nil
}

const question1250 = "Which blind type?"

// daemon1250 is one task, started from chatID, and everybody who is told
// about it.
type daemon1250 struct {
	t        *testing.T
	c        *Container
	w        *wire1250
	e        *executor.Executor
	rt       *runtime1250
	tasks    persistence.TaskRepository
	messages persistence.TaskMessageRepository
	watchers persistence.TaskWatcherRepository
	sessions *sessionstore.Persister
	db       *sql.DB
}

// setup may change the container and add executor options before they are used.
func start1250(t *testing.T, chatID string, setup ...func(*Container) []executor.Option) *daemon1250 {
	t.Helper()
	ctx := context.Background()
	db := sqlitetest.File(t, "question1250.db")
	w := &wire1250{sent: map[string][]string{}}
	client := &http.Client{Transport: w}
	tasks := sqlite.NewTaskRepository(db.DB)
	messages := sqlite.NewTaskMessageRepository(db.DB)
	audit := sqlite.NewChatAuditRepository(db.DB)
	watchers := sqlite.NewTaskWatcherRepository(db.DB)

	c := &Container{Logger: zerolog.Nop(), DB: db.DB, AIDisclosure: alreadyDisclosedService(),
		Config: &config.Config{SteeringNotificationsEnabled: true},
		repos:  &storage.Repositories{Tasks: tasks, Messages: messages, ChatAudit: audit}}
	c.Config.Telegram.ForumChatID = -100
	c.repos.TaskCredentials = sqlite.NewTaskCredentialRepository(db.DB)
	c.repos.ToolAudit = sqlite.NewToolAuditRepository(db.DB)
	steering := &steeringMux{sinks: []executor.SteeringNotifier{c.combinedSteeringNotifier(), a2a1250{w}}}

	c.SlackChannels = []*slack.Channel{slackApp1250(t, w, "p1")}
	wireMail1354(t, c, w)
	// The SQLite session repository stores nothing, so use the shared fake.
	sessions := sessionstore.New(newFakeChanSessionRepo(), "webchat", zerolog.Nop())
	require.NoError(t, sessions.Save(ctx, "operator:cookie", "p1", []chat.Message{{Role: "user", Content: "order blinds"}}))
	c.uiServer.Store(ui.NewServer(ui.WithChatSessionPersister(sessions)))
	var err error
	c.TelegramBot, err = telegram.NewBot(telegram.BotConfig{Token: "t", AllowUnlistedUsers: true},
		chat.NewClient("https://llm.test", "k", "m"), telegram.WithHTTPClient(client), telegram.WithAIDisclosure(c.AIDisclosure),
		telegram.WithForumChatID(-100, 0), telegram.WithTelegramThreadRepository(sqlite.NewTelegramThreadRepository(db.DB)),
		telegram.WithTaskWatcherRepository(watchers), telegram.WithTaskCredentialRepository(c.sealedTaskCredentials()), telegram.WithTaskMessageRepository(persistence.NewRestrictedCheckpoints(messages, db.DB)))
	require.NoError(t, err)
	c.TelegramBot.SetTaskTextScrubber(c.taskTextScrubber())

	rt := &runtime1250{e2e372Runtime: e2e372Runtime{result: `{"outcome":"checkpoint","checkpoint":{"kind":"decision","question":"` + question1250 + `","options":[{"id":"a","label":"Roller"},{"id":"b","label":"Roman"}]}}`}}
	cfg := executor.DefaultConfig()
	cfg.RetryDelay = 0
	cfg.ProjectWorkspacePath = t.TempDir()
	opts := []executor.Option{executor.WithLogger(zerolog.Nop()), executor.WithWorkflowResolver(registry1250(t)),
		executor.WithConversationalLifecycle(messages, nil, tasks), executor.WithSteeringNotifier(steering),
		executor.WithCompletionNotifier(newMultiCompletionNotifier(c.TelegramBot, a2a1250{w}, c.chatCompletionSink()))}
	for _, f := range setup {
		opts = append(opts, f(c)...)
	}
	e := executor.NewWithOptions(rt, sqlite.NewExecutionRepository(db.DB), sqlite.NewArtifactRepository(db.DB), tasks, cfg, opts...)
	t.Cleanup(func() { _ = e.Stop(ctx) })

	turn := "turn1"
	person := "email:ann@example.com"
	if strings.HasPrefix(chatID, "slack:") {
		person = "slack:U1"
	}
	require.NoError(t, audit.Insert(ctx, &persistence.ChatAuditEntry{ID: turn, ChatID: chatID, ProjectID: "p1", Timestamp: time.Now().UTC(),
		UserID: person, UserMessage: "From: ann@example.com\nSubject: Blinds\n\nPlease order them."}))
	now := time.Now().UTC()
	require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusLeased, ChatTurnID: &turn,
		Attempt: 1, MaxAttempts: 3, Payload: []byte(`{"context":{"prompt":"go"}}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, watchers.Watch(ctx, "t1", 777))

	return &daemon1250{t: t, c: c, w: w, e: e, rt: rt, tasks: tasks, messages: messages, watchers: watchers, sessions: sessions, db: db.DB}
}

// slackApp1250 is the Slack app of one project in workspace T1; it admits
// everybody, and w records what it sends.
func slackApp1250(t *testing.T, w *wire1250, projectID string) *slack.Channel {
	t.Helper()
	ch, err := slack.New(slack.Config{SigningSecret: "s", APIBaseURL: "http://slack.test", HTTPClient: &http.Client{Transport: w},
		PostMessageRPS: 100, PostMessageBurst: 100, Installations: []slack.InstallationConfig{
			{ProjectID: projectID, TeamID: "T1", BotToken: "xoxb-b", AllowUnlistedSenders: true}}})
	require.NoError(t, err)
	return ch
}

// run executes the leased task to its end or its park.
func (d *daemon1250) run(want persistence.TaskStatus) {
	t := d.t
	t.Helper()
	require.NoError(t, d.e.Execute("t1"))
	require.Eventually(t, func() bool { return !d.e.IsExecuting("t1") }, 20*time.Second, 5*time.Millisecond)
	got, err := d.tasks.Get(context.Background(), "t1")
	require.NoError(t, err)
	require.Equal(t, want, got.Status)
}

// heard is what a place was told: the web chat's history, or the wire.
func (d *daemon1250) heard(place string) []string {
	d.t.Helper()
	if place != "webchat" {
		return d.w.at(place)
	}
	var out []string
	history, _, _, err := d.sessions.Load(context.Background(), "operator:cookie")
	require.NoError(d.t, err)
	require.NotEmpty(d.t, history)
	for _, m := range history[1:] {
		out = append(out, m.Content)
	}
	return out
}

func TestQuestionNotice_1250_IsNotACompletion(t *testing.T) {
	for _, origin := range []struct{ place, chatID string }{
		{"slack", "slack:T1/C1#1700000000.000100"},
		{"webchat", "web-chat:operator:cookie"},
		{"telegram", "telegram:555"},
		{"email", "email:<root@example.com>"},
	} {
		t.Run(origin.place, func(t *testing.T) {
			ctx := context.Background()
			d := start1250(t, origin.chatID)
			heard, w, tasks, messages, watchers := d.heard, d.w, d.tasks, d.messages, d.watchers

			d.run(persistence.TaskStatusAwaitingInput)

			asked := heard(origin.place)
			require.Len(t, asked, 1, "the person who started the task hears the question, once")
			for _, want := range []string{question1250, "Roller", "Roman"} {
				require.Contains(t, asked[0], want)
			}
			require.NotContains(t, asked[0], "inished")
			topic := heard("topic")
			require.NotEmpty(t, topic)
			q := topic[len(topic)-1] // the topic opens with the task's brief
			for _, want := range []string{"Waiting for your answer", question1250, "a — Roller", "b — Roman"} {
				require.Contains(t, q, want)
			}
			require.Equal(t, []string{"input-required"}, heard("a2a"), "the webhook must not say final")
			ids, err := watchers.GetWatchers(ctx, "t1")
			require.NoError(t, err)
			require.Equal(t, []int64{777}, ids, "the watcher still waits for the completion")
			for _, place := range []string{"slack", "webchat", "telegram", "email"} {
				if place != origin.place {
					require.Empty(t, heard(place), "%s was told about a question it did not start", place)
				}
			}

			// The answer re-queues the task, and the next run finishes it.
			require.NoError(t, messages.Insert(ctx, &persistence.TaskMessage{TaskID: "t1", AuthorKind: persistence.TaskMessageAuthorOperator,
				MessageKind: persistence.TaskMessageKindAnswer, Content: "a"}))
			ok, err := tasks.TransitionConditional(ctx, "t1", []persistence.TaskStatus{persistence.TaskStatusAwaitingInput},
				persistence.TaskStatusLeased, persistence.TransitionOpts{})
			require.NoError(t, err)
			require.True(t, ok)
			d.rt.mu.Lock()
			d.rt.result = `{"outcome":"closure_request","closure_request":{"summary":"Ordered."}}`
			d.rt.mu.Unlock()
			d.run(persistence.TaskStatusCompleted)

			finished := func(texts []string) (n int) {
				for _, s := range texts {
					if strings.Contains(s, "Finished") || strings.Contains(s, "ompleted") {
						n++
					}
				}
				return n
			}
			if origin.place != "telegram" { // a Telegram chat hears it as a watcher
				require.Equal(t, 1, finished(heard(origin.place)), "%v", heard(origin.place))
			}
			require.Equal(t, 1, finished(w.at("telegram")), "the watcher hears the completion: %v", w.at("telegram"))
			require.Equal(t, 1, finished(heard("topic")), "%v", heard("topic"))
			require.Equal(t, []string{"input-required", "completed final"}, heard("a2a"))
		})
	}
}

// GitHub #1250, review of 2026-12-23: once a question stopped being announced
// as a completion, a task that was cancelled or closed while it waited ended
// without a word, and a reminder waited for it for good. Regression test at:
// executor-e2e, with the shared cancel and close every surface calls.
func TestQuestionNotice_1250_ACancelledTaskSaysSoOnce(t *testing.T) {
	ctx := context.Background()
	cancel := func(d *daemon1250) {
		out, err := taskcancel.Cancel(ctx, d.tasks, d.e, "t1", persistence.ClientCancellableTaskStatuses())
		require.NoError(d.t, err)
		require.True(d.t, out.Transitioned)
	}
	for _, tc := range []struct {
		name string
		end  func(*daemon1250)
		says string
		// hasTopic: the task asked before it ended. An end alone opens no topic.
		hasTopic bool
	}{
		{"cancelled while it waits", func(d *daemon1250) {
			d.run(persistence.TaskStatusAwaitingInput)
			cancel(d)
		}, "cancelled", true},
		{"closed while it waits", func(d *daemon1250) {
			d.run(persistence.TaskStatusAwaitingInput)
			ok, err := taskcancel.Close(ctx, d.tasks, d.e, "t1", []persistence.TaskStatus{persistence.TaskStatusCompleted,
				persistence.TaskStatusAwaitingInput}, persistence.TransitionOpts{SetClosedAtNow: true})
			require.NoError(d.t, err)
			require.True(d.t, ok)
		}, "closed before it finished", true},
		{"cancelled in the queue", func(d *daemon1250) {
			require.NoError(d.t, d.tasks.UpdateStatus(ctx, "t1", persistence.TaskStatusQueued))
			cancel(d)
		}, "cancelled", false},
		{"cancelled while it runs", func(d *daemon1250) {
			d.rt.hold = make(chan struct{})
			require.NoError(d.t, d.e.Execute("t1"))
			<-d.rt.hold
			cancel(d)
		}, "cancelled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, origin := range []struct{ place, chatID string }{
				{"slack", "slack:T1/C1#1700000000.000100"}, {"webchat", "web-chat:operator:cookie"},
			} {
				d := start1250(t, origin.chatID)
				tc.end(d)
				ends := func(place string) (n int) {
					for _, s := range d.heard(place) {
						if strings.Contains(s, "final") || strings.Contains(s, "did not finish") || strings.Contains(s, "ailed") {
							n++
						}
					}
					return n
				}
				places := []string{origin.place, "telegram", "a2a"}
				if tc.hasTopic {
					places = append(places, "topic")
				}
				require.Eventually(t, func() bool {
					for _, p := range places {
						if ends(p) == 0 {
							return false
						}
					}
					return !d.e.IsExecuting("t1")
				}, 20*time.Second, 5*time.Millisecond, "somebody was not told that the task ended: %v", d.w.sent)
				time.Sleep(50 * time.Millisecond) // a second notice would follow at once
				for _, p := range places {
					require.Equal(t, 1, ends(p), "%s: %v", p, d.heard(p))
				}
				if !tc.hasTopic {
					require.Empty(t, d.heard("topic"), "a topic was opened only to say that the task ended")
				}
				said := d.heard(origin.place)
				require.Contains(t, strings.ToLower(said[len(said)-1]), tc.says)
			}
		})
	}
}

// A task that finished was announced when it finished: closing it later says
// nothing more.
func TestQuestionNotice_1250_ClosingAFinishedTaskIsSilent(t *testing.T) {
	ctx := context.Background()
	d := start1250(t, "slack:T1/C1#1700000000.000100")
	d.rt.result = `{"outcome":"closure_request","closure_request":{"summary":"Ordered."}}`
	d.run(persistence.TaskStatusCompleted)
	before := len(d.heard("slack")) + len(d.heard("a2a")) + len(d.heard("topic"))
	ok, err := taskcancel.Close(ctx, d.tasks, d.e, "t1", []persistence.TaskStatus{persistence.TaskStatusCompleted,
		persistence.TaskStatusAwaitingInput}, persistence.TransitionOpts{SetClosedAtNow: true})
	require.NoError(t, err)
	require.True(t, ok)
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, before, len(d.heard("slack"))+len(d.heard("a2a"))+len(d.heard("topic")))
}

// The topic never followed steering_notifications_enabled, and still does not.
func TestQuestionNotice_1250_TheTopicIsWiredWithSteeringNoticesOff(t *testing.T) {
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{SteeringNotificationsEnabled: false}}
	wired := func() (n int) {
		sinks := []executor.SteeringNotifier{c.combinedSteeringNotifier()}
		if m, ok := sinks[0].(*steeringMux); ok {
			sinks = m.sinks
		}
		for _, s := range sinks {
			if _, ok := s.(telegramTopicSteeringSink); ok {
				n++
			}
		}
		return n
	}
	require.Equal(t, 0, wired(), "no forum chat, no sink")
	c.Config.Telegram.ForumChatID = -100
	require.Equal(t, 1, wired())
}
