package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/telegram"
)

// GitHub #1446, found at: review, observed at production. After a restart the
// stored conversation of a project went to a person who had lost the project.

const (
	without1446 = int64(1412) // may use beta
	with1446    = int64(7)    // may use alpha
	group1446   = int64(-1412)
	secret1446  = "SECRET-OF-ALPHA"
)

// row1446 is the one stored chat, as Postgres keeps it.
type row1446 struct {
	persistence.ChannelSessionRepository
	mu  sync.Mutex
	row *persistence.ChannelSession
}

// stored is the row as it is now, for a test that reads while turns run.
func (r *row1446) stored() persistence.ChannelSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.row == nil {
		return persistence.ChannelSession{}
	}
	return *r.row
}

func (r *row1446) Load(context.Context, string, string) (*persistence.ChannelSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.row == nil {
		return nil, persistence.ErrNotFound
	}
	cp := *r.row
	return &cp, nil
}

func (r *row1446) Version(context.Context, string, string) (bool, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.row == nil {
		return false, 0, nil
	}
	return true, r.row.Version, nil
}

func (r *row1446) SaveIfVersion(_ context.Context, kind, id, project string, history []byte, _ *int64) (int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	version := int64(1)
	if r.row != nil {
		version = r.row.Version + 1
	}
	r.row = &persistence.ChannelSession{Kind: kind, SessionID: id, ActiveProject: project, History: history, Version: version}
	return version, true, nil
}

func (r *row1446) Delete(context.Context, string, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.row = nil
	return nil
}
func (r *row1446) Fenced() bool { return true }

// autopilot1446 counts what /autopilot changed.
type autopilot1446 struct{ changed int }

func (a *autopilot1446) IsAutonomyEnabled(string) bool { return false }
func (a *autopilot1446) EnableProject(string) error    { a.changed++; return nil }
func (a *autopilot1446) DisableProject(string) error   { a.changed++; return nil }

// files1446 serves one file, and hands everything else to the bot's recorder.
type files1446 struct{ http.RoundTripper }

func (f files1446) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	switch {
	case strings.HasSuffix(r.URL.Path, "/getFile"):
		body = `{"ok":true,"result":{"file_id":"f1","file_path":"documents/f1.txt"}}`
	case strings.Contains(r.URL.Path, "documents/f1.txt"):
		body = "the file"
	default:
		return f.RoundTripper.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

type world1446 struct {
	bot       *telegram.Bot
	model     *dispatchertest.StatusModel
	out       *sent1412
	rows      *row1446
	auto      *autopilot1446
	users     map[int64]telegram.UserAccess
	workspace string
}

// newWorld1446 is a bot just started; the chat has a conversation of alpha
// from before the restart.
func newWorld1446(t *testing.T) *world1446 {
	t.Helper()
	w := &world1446{rows: &row1446{}, auto: &autopilot1446{}, workspace: t.TempDir(), users: map[int64]telegram.UserAccess{
		without1446: {Allowed: true, Projects: []string{"beta"}},
		with1446:    {Allowed: true, Projects: []string{"alpha"}},
	}}
	w.bot, w.model, w.out = chat1412(t, telegram.BotConfig{SessionPath: filepath.Join(t.TempDir(), "sessions.json"), AllowedUsers: w.users}, nil)
	w.bot.SetAutonomyManager(w.auto)
	telegram.WithProjectWorkspacePath(w.workspace)(w.bot)
	telegram.WithHTTPClient(&http.Client{Transport: files1446{w.out}})(w.bot)
	history, err := json.Marshal([]chat.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: secret1446}})
	require.NoError(t, err)
	w.rows.row = &persistence.ChannelSession{ActiveProject: "alpha", History: history, Version: 1}
	telegram.WithSessionPersister(sessionstore.New(w.rows, "telegram", zerolog.Nop()))(w.bot)
	return w
}

func (w *world1446) say(t *testing.T, chatID, person int64, text string) {
	t.Helper()
	msg := &telegram.Message{ID: 1, ChatID: chatID, UserID: person, Text: text}
	if text == "a file" {
		msg.FileID, msg.FileName = "f1", "f1.txt"
	}
	require.NoError(t, w.bot.HandleMessage(context.Background(), msg))
}

// chosen makes alpha the active project of the chat without a restart: its
// person has alpha at that moment.
func (w *world1446) chosen(t *testing.T, chatID, person int64) {
	t.Helper()
	now := w.users[person]
	w.users[person] = telegram.UserAccess{Allowed: true, Projects: []string{"alpha"}}
	w.say(t, chatID, person, "/project alpha")
	require.Contains(t, w.out.all(), "Switched to project 'alpha'")
	w.users[person] = now
	w.out.texts = nil
}

// uploads is how many files stand in alpha's folder.
func (w *world1446) uploads(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(w.workspace, "alpha", "uploads"))
	if err != nil {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	return len(entries)
}

// told is everything the model was given.
func (w *world1446) told(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(w.model.Requests())
	require.NoError(t, err)
	return string(raw)
}

func TestTelegram1446_AfterARestartTheLostProjectStaysClosed(t *testing.T) {
	t.Run("private chat", func(t *testing.T) {
		w := newWorld1446(t)
		w.say(t, without1446, without1446, "hello")
		w.say(t, without1446, without1446, "hello again") // the person goes on, without the project
		require.Eventually(t, func() bool { return len(w.model.Requests()) > 0 }, 20*time.Second, 5*time.Millisecond)
		require.NotContains(t, w.told(t), secret1446)
	})
	t.Run("group", func(t *testing.T) {
		w := newWorld1446(t)
		w.say(t, group1446, without1446, "hello")
		require.Never(t, func() bool { return len(w.model.Requests()) > 0 }, 500*time.Millisecond, 20*time.Millisecond, "no turn runs for this person")
		require.Contains(t, string(w.rows.row.History), secret1446, "the group keeps its conversation")
	})
	t.Run("the one who may use it goes on", func(t *testing.T) {
		w := newWorld1446(t)
		w.say(t, group1446, with1446, "hello")
		require.Eventually(t, func() bool { return strings.Contains(w.told(t), secret1446) }, 20*time.Second, 5*time.Millisecond)
	})
}

// A turn that reaches the store without the bot's own check gets nothing.
func TestTelegram1446_TheStoreChecksToo(t *testing.T) {
	for name, tc := range map[string]struct {
		chat, speaker string
		refused       bool
	}{
		"a private chat":                {"1412", "1412", true},
		"a group":                       {"-1412", "1412", true},
		"the bot's own, private chat":   {"1412", "", true},
		"the bot's own, in a group":     {"-1412", "", false},
		"a person of alpha, in a group": {"-1412", "7", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := telegram.NewSessionStore(newWorld1446(t).bot, nil).Load(context.Background(), conversation.ChannelMessage{SessionID: tc.chat, SpeakerID: tc.speaker, Text: "x"})
			if tc.refused {
				require.ErrorIs(t, err, conversation.ErrSpeakerUnknown)
				require.Empty(t, got.History)
				require.Empty(t, got.ActiveProject)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "alpha", got.ActiveProject)
			require.Len(t, got.History, 2)
		})
	}
}

// The double misses as the real repository does.
func TestRow1446_KeepsTheMissContract(t *testing.T) {
	repotest.AssertMiss(t, "ChannelSessionRepository.Load", func() (*persistence.ChannelSession, error) {
		return (&row1446{}).Load(context.Background(), "telegram", "absent")
	})
}
