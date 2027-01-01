package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1747 (audit #1697): /tasks, /inbox and the first message of a task's
// forum topic showed the task's text as it was written. The security model
// promises everybody but an administrator in their private chat a text with
// mail addresses and paths replaced and lines with a secret left out.

const (
	mail1747 = "jane.doe@customer.example"
	path1747 = "/home/jane/notes.txt"
	// The mail address ends beyond the 60 characters of a /tasks title, so a cut
	// before the scrub would leave its first half.
	text1747 = "Read " + path1747 + " and send it to our customer " + mail1747
)

func task1747() *persistence.Task {
	return &persistence.Task{ID: "task-1", ProjectID: "p", Status: persistence.TaskStatusAwaitingInput,
		Payload: []byte(`{"context":{"prompt":"` + text1747 + `"}}`)}
}

func TestTaskTitles1747_ScrubbedForAllButAnAdministratorAlone(t *testing.T) {
	for _, command := range []string{"/tasks", "/inbox"} {
		rec := newTelegramRecorder(t)
		bot := newBot497(t, rec)
		bot.taskRepo = &mocks.MockTaskRepository{
			ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) {
				return []*persistence.Task{task1747()}, nil
			},
		}
		answer := func(chatID, userID int64) string {
			t.Helper()
			before := len(rec.snapshot())
			require.NoError(t, bot.HandleMessage(context.Background(), &Message{ID: 1, ChatID: chatID, UserID: userID, Text: command}))
			sent := rec.snapshot()
			require.Len(t, sent, before+1)
			return sent[before].Text
		}
		require.Contains(t, answer(adminChat497, adminChat497), "Read "+path1747, "%s: the administrator's private chat", command)
		for name, chatID := range map[string]int64{"a user's private chat": userChat497, "a group": groupChat497} {
			userID := chatID
			if chatID < 0 {
				userID = adminChat497
			}
			got := answer(chatID, userID)
			require.Contains(t, got, "/status task-1", "%s in %s", command, name)
			require.Contains(t, got, "Read ", "%s in %s keeps the rest of the title", command, name)
			require.NotContains(t, got, "/home/jane", "%s in %s", command, name)
			require.NotContains(t, got, "jane.doe", "%s in %s", command, name)
		}
	}
}

func TestForumBrief1747_IsScrubbed(t *testing.T) {
	var brief string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "createForumTopic") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_thread_id":77,"name":"x"}}`))
			return
		}
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		brief += string(body)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()
	bot := newBot497(t, newTelegramRecorder(t))
	bot.baseURL, bot.forumChatID, bot.threadRepo = server.URL, -100, newStubThreadRepo()
	_, _, err := bot.ensureTaskThread(context.Background(), task1747())
	require.NoError(t, err)
	require.Contains(t, brief, "send it to our customer")
	require.NotContains(t, brief, "/home/jane")
	require.NotContains(t, brief, "jane.doe")
}
