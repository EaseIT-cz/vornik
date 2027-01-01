package service

// GitHub #1412: in chat an empty list of projects meant every project. The
// turn that the bot starts itself after a task has no speaker, so its list was
// empty and the assistant reached every project in the chat of a person who
// has one. It was the second bug of this kind after #1406. Real are the bot,
// its receiver, the container's dispatcher with its tools, and SQLite.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/telegram"
)

// sent1412 keeps the texts that the bot sends.
type sent1412 struct {
	mu    sync.Mutex
	texts []string
}

func (s *sent1412) RoundTrip(r *http.Request) (*http.Response, error) {
	var body struct {
		Text   string          `json:"text"`
		Markup json.RawMessage `json:"reply_markup"`
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
	}
	s.mu.Lock()
	s.texts = append(s.texts, body.Text+string(body.Markup))
	s.mu.Unlock()
	return okTransport{}.RoundTrip(r)
}

func (s *sent1412) all() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.texts, "\n")
}

// chat1412 is a daemon with the projects alpha and beta. Its model asks for the
// status of a task of alpha in its first answer.
func chat1412(t *testing.T, cfg telegram.BotConfig, identities *resolver480) (*telegram.Bot, *dispatchertest.StatusModel, *sent1412) {
	t.Helper()
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"alpha": {ID: "alpha"}, "beta": {ID: "beta"}})
	out := &sent1412{}
	cfg.Token = "t"
	bot, err := telegram.NewBot(cfg, nil, telegram.WithHTTPClient(&http.Client{Transport: out}), telegram.WithRegistry(reg))
	require.NoError(t, err)
	if identities != nil {
		bot.SetIdentityShim(chatauth.New(*identities, nil, zerolog.Nop()))
	}
	model := dispatchertest.NewStatusModel(t)
	c := container480(t, model, bot)
	telegram.WithTaskRepository(c.repos.Tasks)(bot)
	return bot, model, out
}

// status1412 waits for the answers of the two status tools and says whether
// the task of alpha was read.
func status1412(t *testing.T, model *dispatchertest.StatusModel) bool {
	t.Helper()
	require.Eventually(t, func() bool { return len(model.ToolResults()) == 2 }, 20*time.Second, 5*time.Millisecond)
	read := 0
	for _, r := range model.ToolResults() {
		if strings.Contains(r, dispatchertest.CleanLine480) {
			read++
		}
	}
	require.Contains(t, []int{0, 2}, read, "both tools have one rule")
	return read == 2
}

func TestChatScope1412_TheTurnAfterATask(t *testing.T) {
	const person, group = int64(1412), int64(-1412)
	for name, tc := range map[string]struct {
		projects []string
		linked   *authz.Principal
		chat     int64
		of       string // the project of the task that ended
		reads    bool
	}{
		"a person of beta":                    {projects: []string{"beta"}, chat: person, of: "beta"},
		"a person of alpha":                   {projects: []string{"alpha"}, chat: person, of: "alpha", reads: true},
		"a person of both, a task of beta":    {projects: []string{"alpha", "beta"}, chat: person, of: "beta", reads: true},
		"a person of all":                     {projects: []string{"*"}, chat: person, of: "beta", reads: true},
		"a linked member of beta":             {linked: &authz.Principal{UserID: "u", Role: authz.RoleUser, Projects: []string{"beta"}}, chat: person, of: "beta"},
		"a linked administrator":              {linked: admin480, chat: person, of: "beta", reads: true},
		"a group, a task of beta":             {projects: []string{"*"}, chat: group, of: "beta"},
		"a group, a task of the same project": {projects: []string{"*"}, chat: group, of: "alpha", reads: true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, ids := telegram.BotConfig{}, resolver480{principals: map[string]*authz.Principal{}}
			if tc.linked != nil {
				ids.principals["telegram:1412"] = tc.linked
			} else {
				cfg.AllowedUsers = map[int64]telegram.UserAccess{person: {Allowed: true, Projects: tc.projects}}
			}
			bot, model, _ := chat1412(t, cfg, &ids)
			bot.RegisterFollowup(tc.chat, "t-done", tc.of)
			bot.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t-done", ProjectID: tc.of, Status: persistence.TaskStatusCompleted}, true, "done")
			require.Equal(t, tc.reads, status1412(t, model))
		})
	}
}

// What an installation may have in telegram.allowed_users keeps its meaning.
func TestChatScope1412_TheAllowlist(t *testing.T) {
	const person = int64(1412)
	entry := func(projects ...string) telegram.BotConfig {
		return telegram.BotConfig{AllowedUsers: map[int64]telegram.UserAccess{person: {Allowed: true, Projects: projects}}}
	}
	for name, tc := range map[string]struct {
		cfg   telegram.BotConfig
		reads bool
	}{
		"true or [*]":          {cfg: entry("*"), reads: true},
		"[alpha]":              {cfg: entry("alpha"), reads: true},
		"[beta]":               {cfg: entry("beta")},
		"allow_unlisted_users": {cfg: telegram.BotConfig{AllowUnlistedUsers: true}, reads: true},
		"[]":                   {cfg: entry()},
	} {
		for _, shim := range []*resolver480{nil, {}} {
			t.Run(name, func(t *testing.T) {
				bot, model, out := chat1412(t, tc.cfg, shim)
				ask := func(text string) {
					require.NoError(t, bot.HandleMessage(context.Background(), &telegram.Message{ID: 1, ChatID: person, UserID: person, Text: text}))
				}
				ask("why did the task fail?")
				require.Equal(t, tc.reads, status1412(t, model))
				require.Equal(t, name == "[]", strings.Contains(out.all(), telegram.NoProjectText), "told that they have no project, and who can change it")
				require.Equal(t, tc.reads, bot.UserCanAccessProject(person, "alpha"))

				ask("/tasks")
				require.Equal(t, tc.reads, strings.Contains(out.all(), dispatchertest.TaskID480))
				ask("/project")
				require.Equal(t, tc.reads, strings.Contains(out.all(), "alpha"), "the picker offers what the person may use")
			})
		}
	}
}

// A linked administrator's "every project" is a "*", which /tasks and /inbox
// looked up as the name of a project.
func TestChatScope1412_ALinkedAdministratorSeesTheTasks(t *testing.T) {
	bot, _, out := chat1412(t, telegram.BotConfig{}, &resolver480{principals: map[string]*authz.Principal{"telegram:1001": admin480}})
	require.NoError(t, bot.HandleMessage(context.Background(), &telegram.Message{ID: 1, ChatID: 1001, UserID: 1001, Text: "/tasks"}))
	require.Contains(t, out.all(), dispatchertest.TaskID480)
}
