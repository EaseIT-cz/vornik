package slack

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/voice"
)

// GitHub #1465, found at: review, observed at production. In a channel, every
// recording of an allowed person was downloaded and transcribed, also when it was
// not meant for Vornik. A picture is asked "is this for us?" first.

const (
	root1465 = "1785367141.211839"
	own1465  = "1785370000.000100" // the message that carries the recording
)

// slack1465 is Slack with one recording, and the transcription. It counts both.
type slack1465 struct {
	*httptest.Server
	noShare             bool
	thread              string // of the recording's message; "" at channel level
	words               string // written next to the recording
	rootAuthor          string
	history, replies    bool // whether Slack answers these two questions
	downloaded, spokeTo int
}

func (s *slack1465) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	own := map[string]any{"ts": own1465, "text": s.words, "user": "U_alice"}
	root := map[string]any{"ts": s.thread, "text": "<@U_bot> an older mention", "user": s.rootAuthor}
	var out map[string]any
	switch r.URL.Path {
	case "/files.info":
		file := map[string]any{"id": "F1", "mimetype": "audio/mp4", "url_private_download": s.URL + "/download"}
		if !s.noShare {
			file["shares"] = map[string]any{"public": map[string]any{"C_general": []any{map[string]any{"ts": own1465, "thread_ts": s.thread}}}}
		}
		out = map[string]any{"ok": true, "file": file}
	case "/conversations.history": // knows no message inside a thread
		var found []any
		switch q.Get("latest") {
		case own1465:
			if s.thread == "" {
				found = []any{own}
			}
		case s.thread:
			found = []any{root}
		}
		out = map[string]any{"ok": s.history, "messages": found}
	case "/conversations.replies": // the first message of the thread always comes along
		out = map[string]any{"ok": s.replies, "messages": []any{root, own}}
	case "/download":
		s.downloaded++
		_, _ = io.WriteString(w, "the recording")
		return
	default:
		out = map[string]any{"ok": true, "ts": "1.1"}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *slack1465) Transcribe(context.Context, io.Reader, voice.Hint) (voice.Transcript, error) {
	s.spokeTo++
	return voice.Transcript{Text: "White, please"}, nil
}

func TestSlack1465_ARecordingIsForVornikBeforeItIsFetched(t *testing.T) {
	const channel = "C_general"
	answers := slack1465{history: true, replies: true, rootAuthor: "U_carol"}
	with := func(change func(*slack1465)) slack1465 {
		s := answers
		change(&s)
		return s
	}
	for name, tc := range map[string]struct {
		slack   slack1465
		in      string
		engaged bool
		ours    bool
	}{
		"channel, nobody is mentioned":      {slack: with(func(s *slack1465) { s.words = "for Carol" }), in: channel},
		"channel, another person's mention": {slack: with(func(s *slack1465) { s.words = "<@U_carol> listen" }), in: channel},
		"channel, a mention":                {slack: with(func(s *slack1465) { s.words = "<@U_bot> listen" }), in: channel, ours: true},
		"channel, Slack does not say":       {slack: with(func(s *slack1465) { s.words, s.history = "<@U_bot> listen", false }), in: channel},
		"channel, no place is known":        {slack: with(func(s *slack1465) { s.words, s.noShare = "<@U_bot> listen", true }), in: channel},
		"thread of other people":            {slack: with(func(s *slack1465) { s.thread = root1465 }), in: channel},
		"thread of other people, a mention": {slack: with(func(s *slack1465) { s.thread, s.words = root1465, "<@U_bot> listen" }), in: channel, ours: true},
		"thread of others, Slack is silent": {slack: with(func(s *slack1465) { s.thread, s.words, s.replies = root1465, "<@U_bot>", false }), in: channel},
		"thread Vornik takes part in":       {slack: with(func(s *slack1465) { s.thread = root1465 }), in: channel, engaged: true, ours: true},
		"thread under a message of Vornik":  {slack: with(func(s *slack1465) { s.thread, s.rootAuthor = root1465, "U_bot" }), in: channel, ours: true},
		"direct message":                    {slack: with(func(s *slack1465) { s.noShare = true }), in: "D_alice", ours: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := tc.slack
			s.Server = httptest.NewServer(&s)
			defer s.Close()
			cfg := validConfig()
			cfg.APIBaseURL, cfg.Voice = s.URL, VoiceProviders{STT: &s}
			ch := makeChannel(t, cfg, time.Now())
			ch.SetThreadEngagementChecker(&engagementStub{engaged: map[string]bool{"T123/C_general#" + root1465: tc.engaged}})
			rec := &recordingReceiver{}
			bindReceiver(ch, rec)

			postSignedJSON(t, ch, cfg.SigningSecret, time.Now(), map[string]any{
				"type": "event_callback", "team_id": "T123", "event_id": "Ev1465",
				"authorizations": []any{map[string]any{"is_bot": true, "user_id": "U_bot"}},
				"event": map[string]any{"type": "file_shared", "user_id": "U_alice", "channel_id": tc.in,
					"event_ts": "1785370001.000200", "file": map[string]any{"id": "F1"}},
			})

			want := 0
			if tc.ours {
				want = 1
			}
			require.Equal(t, want, s.downloaded, "downloads")
			require.Equal(t, want, s.spokeTo, "transcriptions")
			got := rec.snapshot()
			require.Len(t, got, want)
			if tc.ours {
				require.Equal(t, "White, please", got[0].Text)
				require.True(t, strings.HasPrefix(got[0].SessionID, "T123/"+tc.in+"#"))
			}
		})
	}
}
