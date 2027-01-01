package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1409, by the real Telegram bot and Slack channel: a typed "abort" to a
// recovery question ran the job again.
func TestAbort1409_TypedInAChat(t *testing.T) {
	const question = `{"kind":"decision","options":[{"id":"again","label":"Try again"},{"id":"abort","label":"abort with explanation","action":{"type":"abort"}}]}`
	for channel, say := range map[string]func(w *talkWorld, asked post1378, words string) string{
		"telegram": func(w *talkWorld, asked post1378, words string) string {
			return w.one(func() { w.repliesTo(asked, botID1382, words, nil) }).text
		},
		"slack": func(w *talkWorld, asked post1378, words string) string {
			return w.slackSays("UADMIN", "C1", words, map[string]any{"thread_ts": asked.id}).text
		},
	} {
		for words, want := range map[string]persistence.TaskStatus{"Abort: wrong month": persistence.TaskStatusCancelled, "Do not abort, try again": persistence.TaskStatusQueued} {
			t.Run(channel+" "+words, func(t *testing.T) {
				w := newTalkWorld(t, admins1378)
				person, chatID := "telegram:1001", "1001"
				if channel == "slack" {
					person, chatID = "slack:UADMIN", "slack:T1/C1#main"
				}
				task := w.task(person, chatID, persistence.TaskStatusAwaitingInput)
				said := say(w, w.asks(task, "The upload failed. What now?", question), words)
				got := w.reads(task)
				require.Equal(t, want, got.Status, said)
				require.Equal(t, []string{"answer: " + words}, w.recorded(task))
				if want == persistence.TaskStatusCancelled {
					require.Contains(t, said, "the task is stopped")
					require.Equal(t, "Stopped by a person: wrong month", *got.LastError)
				} else {
					require.Contains(t, said, "re-queued")
				}
			})
		}
	}
}
