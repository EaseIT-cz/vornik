package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/slack"
	"vornik.io/vornik/internal/voice"
)

// recordings1465 is one recording on Slack, in a thread of C1, and its transcription.
type recordings1465 struct {
	*talkWorld
	thread      string
	transcribed atomic.Int32
}

func (v *recordings1465) RoundTrip(r *http.Request) (*http.Response, error) {
	body := "the recording"
	switch {
	case strings.HasSuffix(r.URL.Path, "/files.info"):
		body = fmt.Sprintf(`{"ok":true,"file":{"id":"F1","mimetype":"audio/mp4","url_private_download":"https://files.slack.com/F1",
			"shares":{"public":{"C1":[{"ts":"1800000001.000001","thread_ts":%q}]}}}}`, v.thread)
	case strings.HasSuffix(r.URL.Path, "/F1"):
	default:
		return v.talkWorld.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (v *recordings1465) Transcribe(context.Context, io.Reader, voice.Hint) (voice.Transcript, error) {
	v.transcribed.Add(1)
	return voice.Transcript{Text: "White, please"}, nil
}

// GitHub #1465: a recording is asked "is this for Vornik?" before it is fetched. A
// recording under a task's question still is, also after a restart, when nothing
// but Slack knows whose thread it is.
func TestSlack1465_ARecordingUnderATasksQuestion(t *testing.T) {
	w := newTalkWorld(t, admins1378)
	task := w.task("slack:UADMIN", "slack:T1/C1#main", persistence.TaskStatusAwaitingInput)
	question := w.asks(task, "Which colour?", `{"kind":"action_required"}`)
	w = w.restart()

	v := &recordings1465{talkWorld: w, thread: question.id}
	sl, err := slack.New(slack.Config{SigningSecret: "secret", TeamAllowlist: []string{"T1"}, HTTPClient: &http.Client{Transport: v},
		Voice: slack.VoiceProviders{STT: v}, PostMessageRPS: 1000, PostMessageBurst: 1000, ProgressSignalDelay: -1,
		Installations: []slack.InstallationConfig{{TeamID: "T1", BotToken: "xoxb", ProjectID: "alpha",
			SenderAllowlist: []string{"UADMIN"}, ChannelAllowlist: []string{"C1"}}}})
	require.NoError(t, err)
	sl.SetIdentityShim(chatauth.New(admins1378, nil, zerolog.Nop()))
	sl.SetThreadEngagementChecker(w.sessions)
	w.sl, w.c.SlackChannels = sl, []*slack.Channel{sl}
	w.wire()

	raw, _ := json.Marshal(map[string]any{"type": "event_callback", "team_id": "T1", "event_id": "E1465",
		"authorizations": []map[string]any{{"user_id": "UBOT", "is_bot": true}},
		"event": map[string]any{"type": "file_shared", "user_id": "UADMIN", "channel_id": "C1", "event_ts": "1800000002.000001",
			"file": map[string]any{"id": "F1"}}})
	got := w.modelGets(func() { w.slackSend("application/json", string(raw)) })
	require.Contains(t, got, "White, please")
	require.EqualValues(t, 1, v.transcribed.Load())
	// As before #1465, a recording on Slack talks to the assistant and answers no question.
	require.Empty(t, w.recorded(task))
}
