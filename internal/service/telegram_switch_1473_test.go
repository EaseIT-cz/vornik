package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/telegram"
)

// GitHub #1473, found at: review, observed at production. A switch_project in a
// group handed the conversation of one project to another, and a turn that ended
// late switched the project back. The real bot, receiver and dispatcher run here
// with a scripted model.

const (
	both1473   = int64(7)    // may use alpha, beta and gamma
	other1473  = int64(8)    // may use the same
	beta1473   = int64(1412) // may use beta only
	group1473  = int64(-1473)
	secret1473 = "SECRET-OF-ALPHA"
	// finished1473 stands in the turn that the bot starts when a task ends.
	finished1473 = "completed successfully"
)

// model1473 answers "answer to <the last message>". A message with
// "MOVE <id>,<id>" makes it call switch_project first, once for each; one with "SLOW" waits for release.
type model1473 struct {
	mu      sync.Mutex
	reqs    []chat.ChatRequest
	started chan struct{}
	release chan struct{}
}

func (m *model1473) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req chat.ChatRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	m.mu.Lock()
	m.reqs = append(m.reqs, req)
	m.mu.Unlock()
	last := req.Messages[len(req.Messages)-1]
	done := 0 // the tool answers of this turn
	for i := len(req.Messages) - 1; req.Messages[i].Role != "user"; i-- {
		if req.Messages[i].Role == "tool" {
			done++
		}
	}
	asked := lastUser1473(req)
	msg, finish := map[string]any{"role": "assistant", "content": "answer to " + asked}, "stop"
	if last.Role == "user" && strings.Contains(asked, "SLOW") {
		m.started <- struct{}{}
		<-m.release
	}
	if _, rest, ok := strings.Cut(asked, "MOVE "); ok {
		if to := strings.Split(strings.Fields(rest)[0], ","); done < len(to) {
			finish = "tool_calls"
			msg = map[string]any{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
				"id": fmt.Sprintf("move%d", done), "type": "function",
				"function": map[string]any{"name": "switch_project", "arguments": fmt.Sprintf(`{"project_id":%q}`, to[done])},
			}}}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "r", "object": "chat.completion", "model": "m",
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
	})
}

func lastUser1473(req chat.ChatRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			text := req.Messages[i].Content
			if _, said, ok := strings.Cut(text, "\n\n"); ok && strings.HasPrefix(text, "From: ") {
				return said // without the writer's name (GitHub #1751)
			}
			return text
		}
	}
	return ""
}

type world1473 struct {
	t     *testing.T
	bot   *telegram.Bot
	model *model1473
	out   *sent1412
	rows  *row1446
}

func newWorld1473(t *testing.T) *world1473 { return startWorld1473(t, &row1446{}) }

// startWorld1473 is a daemon just started over what is stored.
func startWorld1473(t *testing.T, rows *row1446) *world1473 {
	t.Helper()
	w := &world1473{t: t, out: &sent1412{}, rows: rows, model: &model1473{started: make(chan struct{}, 1), release: make(chan struct{})}}
	srv := httptest.NewServer(w.model)
	t.Cleanup(srv.Close)
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"alpha": {ID: "alpha"}, "beta": {ID: "beta"}, "gamma": {ID: "gamma"}})
	all := telegram.UserAccess{Allowed: true, Projects: []string{"alpha", "beta", "gamma"}}
	bot, err := telegram.NewBot(telegram.BotConfig{Token: "t", AllowedUsers: map[int64]telegram.UserAccess{
		both1473: all, other1473: all, beta1473: {Allowed: true, Projects: []string{"beta"}},
	}}, nil, telegram.WithHTTPClient(&http.Client{Transport: w.out}), telegram.WithRegistry(reg),
		telegram.WithSessionPersister(sessionstore.New(w.rows, "telegram", zerolog.Nop())))
	require.NoError(t, err)
	c := container480(t, &dispatchertest.StatusModel{URL: srv.URL}, bot)
	telegram.WithTaskRepository(c.repos.Tasks)(bot)
	w.bot = bot
	return w
}

func (w *world1473) say(person int64, text string) {
	w.t.Helper()
	require.NoError(w.t, w.bot.HandleMessage(context.Background(), &telegram.Message{ID: 1, ChatID: group1473, UserID: person, Text: text}))
}

// ask says it and waits for the answer.
func (w *world1473) ask(person int64, text string) {
	w.t.Helper()
	w.say(person, text)
	w.answered(text)
}

func (w *world1473) answered(text string) {
	w.t.Helper()
	require.Eventually(w.t, func() bool { return strings.Contains(w.out.all(), "answer to "+text) }, 20*time.Second, 5*time.Millisecond, "no answer to %q", text)
}

// settled returns when every turn that ran before is stored: turns of one chat
// run one after the other.
func (w *world1473) settled() {
	w.t.Helper()
	w.ask(other1473, "is it quiet at "+time.Now().Format(time.RFC3339Nano))
}

// given is all that the model had before it for the turn of this message.
func (w *world1473) given(text string) string {
	w.t.Helper()
	w.model.mu.Lock()
	defer w.model.mu.Unlock()
	for _, req := range w.model.reqs {
		if strings.Contains(lastUser1473(req), text) {
			raw, err := json.Marshal(req)
			require.NoError(w.t, err)
			return string(raw)
		}
	}
	w.t.Fatalf("the model was not asked about %q", text)
	return ""
}

// talked is a group with a conversation in beta and one in alpha, which is active.
func (w *world1473) talked() {
	w.say(both1473, "/project beta")
	w.ask(both1473, "the question of beta")
	w.settled()
	w.say(both1473, "/project alpha")
	w.ask(both1473, "the question of alpha "+secret1473)
	w.settled()
}

func TestTelegram1473_ASwitchKeepsTheConversationsApart(t *testing.T) {
	w := newWorld1473(t)
	w.talked()
	w.ask(both1473, "please MOVE beta now")
	w.settled()
	w.ask(beta1473, "hello of the person of beta")
	got := w.given("hello of the person of beta")
	require.NotContains(t, got, secret1473)
	require.NotContains(t, got, "please MOVE beta")
	require.Contains(t, got, "the question of beta")
	require.Contains(t, w.out.all(), "Switched to project 'beta'. The next message continues the conversation of that project.")

	w.settled()
	w.say(both1473, "/project alpha")
	w.ask(both1473, "back in alpha")
	got = w.given("back in alpha")
	require.Contains(t, got, secret1473)
	require.Contains(t, got, "please MOVE beta", "the turn is kept where it began")
	require.NotContains(t, got, "the question of beta")
}

// A restart right after the switch finds the new project and its own conversation.
func TestTelegram1473_TheSwitchIsStored(t *testing.T) {
	w := newWorld1473(t)
	w.talked()
	w.ask(both1473, "please MOVE beta now")
	require.Eventually(t, func() bool { return w.rows.stored().ActiveProject == "beta" }, 20*time.Second, 5*time.Millisecond)
	require.Contains(t, string(w.rows.stored().History), "the question of beta")
	require.NotContains(t, string(w.rows.stored().History), secret1473)
}

func TestTelegram1473_AFinishedTaskDoesNotSwitchBack(t *testing.T) {
	w := newWorld1473(t)
	w.talked()
	w.say(both1473, "/project beta")
	w.bot.RegisterFollowup(group1473, "t-done", "alpha")
	w.bot.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t-done", ProjectID: "alpha", Status: persistence.TaskStatusCompleted}, true, "done")
	require.Eventually(t, func() bool {
		return strings.Contains(w.out.all(), "answer to ") && strings.Contains(w.asked(), finished1473)
	}, 20*time.Second, 5*time.Millisecond)
	w.settled()

	w.ask(beta1473, "hello of the person of beta")
	got := w.given("hello of the person of beta")
	require.NotContains(t, got, secret1473)
	require.NotContains(t, got, finished1473)

	w.settled()
	w.say(both1473, "/project alpha")
	w.ask(both1473, "back in alpha")
	require.Contains(t, w.given("back in alpha"), finished1473, "the follow-up is kept in alpha")
}

func TestTelegram1473_ANewerChoiceStays(t *testing.T) {
	t.Run("a restart keeps it", func(t *testing.T) {
		for _, turn := range []string{"SLOW work in alpha", "SLOW then MOVE beta please"} {
			w := newWorld1473(t)
			w.talked()
			w.say(both1473, turn)
			<-w.model.started
			w.say(both1473, "/project beta")
			close(w.model.release)
			require.Eventually(t, func() bool { return w.rows.stored().ActiveProject == "beta" }, 20*time.Second, 5*time.Millisecond, turn)
			require.Contains(t, string(w.rows.stored().History), "the question of beta")
			require.NotContains(t, string(w.rows.stored().History), secret1473)
		}
	})
	t.Run("a turn that did not switch", func(t *testing.T) {
		w := newWorld1473(t)
		w.talked()
		w.say(both1473, "SLOW work in alpha")
		<-w.model.started
		w.say(both1473, "/project beta")
		w.say(both1473, "an instruction for beta") // not into alpha's running turn
		close(w.model.release)
		w.answered("SLOW work in alpha")
		w.answered("an instruction for beta")
		require.NotContains(t, w.given("an instruction for beta"), secret1473)
		w.settled()
		w.ask(beta1473, "hello of the person of beta")
		require.NotContains(t, w.given("hello of the person of beta"), secret1473)
	})
	for name, chosen := range map[string]string{"a turn that switched": "gamma", "the same project chosen again": "alpha"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld1473(t)
			w.talked()
			w.say(both1473, "SLOW then MOVE beta please")
			<-w.model.started
			w.say(both1473, "/project "+chosen)
			close(w.model.release)
			w.answered("SLOW then MOVE beta please")
			w.settled()
			w.ask(both1473, "where am I")
			require.Eventually(t, func() bool { return strings.Contains(string(w.rows.stored().History), "where am I") }, 20*time.Second, 5*time.Millisecond)
			require.Equal(t, chosen, w.rows.stored().ActiveProject)
			require.Contains(t, w.out.all(), "This chat stays in project '"+chosen+"', chosen meanwhile.")
		})
	}
}

// asked is everything the model was given.
func (w *world1473) asked() string {
	w.model.mu.Lock()
	defer w.model.mu.Unlock()
	raw, _ := json.Marshal(w.model.reqs)
	return string(raw)
}

// A conversation that was mixed before the fix is cut when it is read.
func TestTelegram1473_AnOldMixedConversationIsCut(t *testing.T) {
	old := func(id, to string) []chat.Message {
		return []chat.Message{
			{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: id, Type: "function", Function: chat.FunctionCall{Name: "switch_project", Arguments: `{"project_id":"` + to + `"}`}}}},
			{Role: "tool", Name: "switch_project", ToolCallID: id, Content: "Switched active project to '" + to + "'."},
		}
	}
	history := []chat.Message{{Role: "user", Content: "the question of alpha " + secret1473}, {Role: "assistant", Content: "ok"}, {Role: "user", Content: "to beta please"}}
	history = append(history, old("c1", "beta")...)
	history = append(history,
		chat.Message{Role: "assistant", Content: "in beta now; before, it was " + secret1473},
		// The dispatcher and a person can add messages in the middle of a turn.
		chat.Message{Role: "user", Content: "[Sent while you were working] and " + secret1473},
		chat.Message{Role: "assistant", Content: "that too: " + secret1473},
		chat.Message{Role: "user", Content: "the question of beta"}, chat.Message{Role: "assistant", Content: "the answer of beta"})
	raw, err := json.Marshal(history)
	require.NoError(t, err)
	w := startWorld1473(t, &row1446{row: &persistence.ChannelSession{ActiveProject: "beta", History: raw, Version: 1}})
	w.ask(beta1473, "hello of the person of beta")
	got := w.given("hello of the person of beta")
	require.NotContains(t, got, secret1473)
	require.Contains(t, got, "the question of beta")
	require.Contains(t, got, "the answer of beta")
	require.Eventually(t, func() bool { return strings.Contains(string(w.rows.stored().History), "hello of the person") }, 20*time.Second, 5*time.Millisecond)
	require.NotContains(t, string(w.rows.stored().History), secret1473, "the next turn stores it without the old part")
}

// What is stored since the fix is never cut, whatever its switches say.
func TestTelegram1473_ANewConversationIsNotCut(t *testing.T) {
	for name, steps := range map[string][]string{
		"to beta, and back with a command": {"please MOVE beta now", "/project alpha"},
		"alpha, beta, alpha in words":      {"please MOVE beta now", "please MOVE alpha now"},
		"alpha, beta, alpha in one turn":   {"please MOVE beta,alpha now"},
		"a switch to the project it is in": {"please MOVE alpha now"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld1473(t)
			w.talked()
			for _, step := range steps {
				if strings.HasPrefix(step, "/") {
					w.say(both1473, step)
				} else {
					w.ask(both1473, step)
				}
				w.settled()
			}
			// A command writes no row; the turn after it does, and answers before
			// it is stored (failed once under load, 2026-12-26).
			require.Eventually(t, func() bool { return w.rows.stored().ActiveProject == "alpha" }, 20*time.Second, 5*time.Millisecond)
			require.Contains(t, string(w.rows.stored().History), "switch_project")

			after := startWorld1473(t, w.rows)
			after.ask(both1473, "after the restart")
			got := after.given("after the restart")
			require.Contains(t, got, secret1473)
			require.Contains(t, got, steps[0])
		})
	}
}
