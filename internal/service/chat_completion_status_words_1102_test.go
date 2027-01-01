package service

// GitHub #1102: the completion notice on Slack, GitHub and web chat uses the
// console's words, and names no status when the in-memory task's is stale.
// Found at: review (the #1102 sweep of chat channels), where a user sees it
// in the channel. Regression test at: unit. Lower because: the text is
// composed by one function and the send path has its own tests.

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/webchat"
)

func TestChatCompletionStatusWords_1102(t *testing.T) {
	n := &chatCompletionNotifier{}
	same := func(s string) string { return s }
	for _, channel := range []string{"slack", webchat.ChannelName} {
		for status, want := range map[persistence.TaskStatus]string{
			persistence.TaskStatusFailed:    "`t1` (Failed)",
			persistence.TaskStatusCancelled: "`t1` (Cancelled)",
			persistence.TaskStatusLeased:    "`t1`.",
			persistence.TaskStatusRunning:   "`t1`.",
		} {
			got := n.composeText(channel, &persistence.Task{ID: "t1", Status: status}, false, "", same)
			if !strings.Contains(got, want) || strings.Contains(got, string(status)) {
				t.Errorf("%s, %s: want %q; got %q", channel, status, want, got)
			}
		}
	}
}
