package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/telegram"
	"vornik.io/vornik/internal/voice"
)

// GitHub #1462, found at: review, observed at production. A recording of a
// person without the chat's project was fetched and transcribed, and paid for,
// before the bot refused it.

const (
	group1462  = int64(-1462)
	reader1462 = int64(1003) // may use alpha only
)

// recordings1462 is Telegram's file server and the transcription, both counted.
type recordings1462 struct {
	next                 http.RoundTripper
	fetched, transcribed int
}

func (v *recordings1462) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	switch {
	case strings.HasSuffix(r.URL.Path, "/getFile"):
		v.fetched++
		body = `{"ok":true,"result":{"file_id":"v1","file_path":"voice/v1.ogg"}}`
	case strings.Contains(r.URL.Path, "/voice/v1.ogg"):
		body = "the recording"
	default:
		return v.next.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (v *recordings1462) Transcribe(context.Context, io.Reader, voice.Hint) (voice.Transcript, error) {
	v.transcribed++
	return voice.Transcript{Text: "White, please"}, nil
}

func world1462(t *testing.T) (*talkWorld, *recordings1462, resolver480) {
	t.Helper()
	people := resolver480{principals: map[string]*authz.Principal{
		"telegram:1001": admin480,
		"telegram:1002": {UserID: "u-beta", Role: authz.RoleUser, Projects: []string{"beta"}},
		"telegram:1003": {UserID: "u-alpha", Role: authz.RoleUser, Projects: []string{"alpha"}},
	}}
	w := newTalkWorld(t, people)
	v := &recordings1462{next: w}
	telegram.WithHTTPClient(&http.Client{Transport: v})(w.bot)
	telegram.WithVoiceProviders(telegram.VoiceProviders{STT: v})(w.bot)
	return w, v, people
}

// Telegram's two kinds of recording.
var kinds1462 = map[string]map[string]any{
	"voice": {"voice": map[string]any{"file_id": "v1", "duration": 3, "mime_type": "audio/ogg"}},
	"audio": {"audio": map[string]any{"file_id": "v1", "duration": 3, "mime_type": "audio/mpeg", "file_name": "a.mp3"}},
}

func TestTelegram1462_ARecordingInAGroup(t *testing.T) {
	for kind, recording := range kinds1462 {
		t.Run(kind, func(t *testing.T) {
			w, v, _ := world1462(t)
			w.update(talkAdmin, group1462, "/project alpha", nil)
			require.Equal(t, telegram.GroupProjectText, w.one(func() {
				w.update(talkMember, group1462, "", recording)
				w.update(talkMember, group1462, "", recording)
				w.update(talkMember, group1462, "typed", nil)
			}).text, "one answer in ten minutes, typed messages counted in")
			require.Zero(t, v.fetched, "the recording was fetched")
			require.Zero(t, v.transcribed, "the recording was transcribed")
			require.Zero(t, w.asked())

			got := w.modelGets(func() { w.update(reader1462, group1462, "", recording) })
			require.Contains(t, got, "White, please", "a person of the project talks to the assistant")
			require.Equal(t, 1, v.transcribed)
		})
	}
}

func TestTelegram1462_ARecordingAfterTheProjectIsLost(t *testing.T) {
	for kind, recording := range kinds1462 {
		t.Run(kind, func(t *testing.T) {
			w, v, people := world1462(t)
			w.update(talkMember, talkMember, "/project beta", nil)
			people.principals["telegram:1002"] = &authz.Principal{UserID: "u-beta", Role: authz.RoleUser, Projects: []string{"quiet"}}
			require.Contains(t, w.one(func() { w.update(talkMember, talkMember, "", recording) }).text, "access to project 'beta' has been revoked")
			require.Zero(t, v.fetched)
			require.Zero(t, v.transcribed)
		})
	}
}

func TestTelegram1462_ARecordingOfAStranger(t *testing.T) {
	for kind, recording := range kinds1462 {
		t.Run(kind, func(t *testing.T) {
			w, v, _ := world1462(t)
			require.Contains(t, w.one(func() { w.update(666, 666, "", recording) }).text, "not authorized")
			require.Contains(t, w.one(func() { w.update(666, group1462, "", recording) }).text, "not authorized")
			require.Zero(t, v.fetched)
			require.Zero(t, v.transcribed)
		})
	}
}

// A spoken reply to a task's question belongs to the task: its project decides,
// not the project of the group, and before the recording is fetched.
func TestTelegram1462_ASpokenAnswerToATask(t *testing.T) {
	w, v, _ := world1462(t)
	w.update(talkAdmin, group1462, "/project beta", nil)
	task := w.task("telegram:1001", "1001", persistence.TaskStatusAwaitingInput)
	question := w.asks(task, "Which colour?", `{"kind":"action_required"}`)
	w.c.taskNotices().Remember(w.ctx, persistence.TaskChatMessage{Channel: "telegram", Chat: fmt.Sprint(group1462), MessageID: question.id,
		TaskID: task.ID, ToTask: true, CheckpointID: *w.reads(task).OpenCheckpointID})
	id := 0
	_, _ = fmt.Sscan(question.id, &id)
	reply := map[string]any{"voice": kinds1462["voice"]["voice"], "reply_to_message": map[string]any{"message_id": id}}

	require.Contains(t, w.one(func() { w.update(talkMember, group1462, "", reply) }).text, "not authorized for this task's project")
	require.Zero(t, v.fetched)
	require.Zero(t, v.transcribed)
	require.Empty(t, w.recorded(task))

	require.Contains(t, w.one(func() { w.update(reader1462, group1462, "", reply) }).text, "recorded as answer")
	require.Equal(t, []string{"answer: White, please"}, w.recorded(task))
	require.Equal(t, 1, v.transcribed)

	// The question is answered: the reply is now for the assistant of the group.
	require.Equal(t, telegram.GroupProjectText, w.one(func() { w.update(reader1462, group1462, "", reply) }).text)
	require.Equal(t, 1, v.transcribed)
}

// topics1462 is one forum topic, 5, of one task.
type topics1462 struct {
	persistence.TelegramThreadRepository
	task string
}

func (r topics1462) GetByThread(_ context.Context, chatID, threadID int64) (*persistence.TelegramTaskThread, error) {
	if chatID != group1462 || threadID != 5 {
		return nil, persistence.ErrNotFound
	}
	return &persistence.TelegramTaskThread{TaskID: r.task, ChatID: chatID, ThreadID: threadID}, nil
}

func TestTopics1462_KeepsTheMissContract(t *testing.T) {
	repotest.AssertMiss(t, "TelegramThreadRepository.GetByThread", func() (*persistence.TelegramTaskThread, error) {
		return topics1462{}.GetByThread(context.Background(), 1, 1)
	})
}

// So does a recording in the task's own topic.
func TestTelegram1462_ARecordingInATasksTopic(t *testing.T) {
	w, v, _ := world1462(t)
	w.update(talkAdmin, group1462, "/project beta", nil)
	task := w.task("telegram:1001", "1001", persistence.TaskStatusRunning)
	telegram.WithForumChatID(group1462, 0)(w.bot)
	telegram.WithTelegramThreadRepository(topics1462{task: task.ID})(w.bot)
	recording := map[string]any{"voice": kinds1462["voice"]["voice"], "message_thread_id": 5}

	require.Contains(t, w.one(func() { w.update(talkMember, group1462, "", recording) }).text, "not authorized for this task's project")
	require.Zero(t, v.fetched)
	require.Zero(t, v.transcribed)
	w.update(reader1462, group1462, "", recording)
	require.Equal(t, []string{"directive: White, please"}, w.recorded(task))
	require.Equal(t, 1, v.transcribed)
}
