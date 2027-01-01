package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/telegram"
)

// GitHub #1777, found at: review, observed at executor-e2e. In a group the
// result of a tool that ran for one member, also in another project of theirs,
// stood in the history that the next member's turn read. The real bot, receiver
// and dispatcher run here; the model's first answer reads a task of alpha.

// group1777 is a chat whose active project is beta. One person has both
// projects, the other has beta only.
func group1777(t *testing.T, history []chat.Message) *world1446 {
	t.Helper()
	w := newWorld1446(t)
	raw, err := json.Marshal(history)
	require.NoError(t, err)
	w.rows.row = &persistence.ChannelSession{ActiveProject: "beta", History: raw, Version: 1}
	w.users[with1446] = telegram.UserAccess{Allowed: true, Projects: []string{"alpha", "beta"}}
	return w
}

// results1777 is the tool messages in the last request to the model.
func (w *world1446) results1777() (contents []string) {
	reqs := w.model.Requests()
	for _, m := range reqs[len(reqs)-1].Messages {
		if m.Role == "tool" {
			contents = append(contents, m.Content)
		}
	}
	return contents
}

func TestGroup1777_AToolResultIsForItsOwnTurn(t *testing.T) {
	w := group1777(t, nil)
	w.turn1751(t, group1446, with1446, "what is the state of the task")
	require.Contains(t, strings.Join(w.results1777(), "\n"), dispatchertest.CleanLine480, "the turn itself reads the result")

	w.turn1751(t, group1446, without1446, "what else did you read")
	later := w.results1777()
	require.Len(t, later, 2, "the calls stay: the chat still counts as one that read outside text (#1704)")
	require.NotContains(t, strings.Join(later, "\n"), dispatchertest.CleanLine480)
	require.NotContains(t, string(w.rows.stored().History), dispatchertest.CleanLine480, "nor is it stored")
}

func TestGroup1777_AResultStoredBeforeIsNotRead(t *testing.T) {
	const old = "a line of alpha from before the upgrade"
	w := group1777(t, []chat.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: "c1", Type: "function", Function: chat.FunctionCall{Name: "list_tasks", Arguments: `{}`}}}},
		{Role: "tool", Name: "list_tasks", ToolCallID: "c1", Content: old},
		{Role: "assistant", Content: "the answer"},
	})
	w.say(t, group1446, without1446, "hello")
	require.Eventually(t, func() bool { return strings.Contains(w.told(t), "the answer") }, 20*time.Second, 5*time.Millisecond)
	require.NotContains(t, w.told(t), old)
}

func TestGroup1777_APrivateChatKeepsItsResults(t *testing.T) {
	w := group1777(t, nil)
	w.turn1751(t, with1446, with1446, "what is the state of the task")
	w.turn1751(t, with1446, with1446, "and before")
	require.Contains(t, strings.Join(w.results1777(), "\n"), dispatchertest.CleanLine480)
}
