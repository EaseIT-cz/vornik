package telegram

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1326 (found by review, 2026-12-24): a tap or a reply on an older
// question's notice was recorded as the answer to the question open now.

func openQuestion1326() *persistence.TaskMessage {
	return &persistence.TaskMessage{ID: "tmsg_newer222", Metadata: []byte(`{"kind":"decision","options":[{"id":"a","label":"Roman"}]}`)}
}

func TestSteerCallback_1326_ATapOnAnOlderQuestion(t *testing.T) {
	for payload, recorded := range map[string]int{
		"task-1:0:older111": 0,
		"task-1:0:newer222": 1,
		"task-1:0":          1, // sent before the tag existed
	} {
		t.Run(payload, func(t *testing.T) {
			b, repo, texts, moved := replyBot(t, openQuestion1326(), true)
			if err := b.handleSteerCallback(context.Background(), 1, 1, "cb", 10, "c", payload); err != nil {
				t.Fatal(err)
			}
			if len(repo.inserts) != recorded || *moved != (recorded == 1) {
				t.Errorf("inserts=%d moved=%v", len(repo.inserts), *moved)
			}
			if told := strings.Contains(strings.Join(*texts, "\n"), "newer question"); told != (recorded == 0) {
				t.Errorf("the person read %q", *texts)
			}
		})
	}
}

func TestReply_1326_AReplyToAnOlderQuestion(t *testing.T) {
	for asked, recorded := range map[string]int{"tmsg_older111": 0, "tmsg_newer222": 1, "": 1} {
		t.Run("asked "+asked, func(t *testing.T) {
			b, repo, texts, moved := replyBot(t, openQuestion1326(), true)
			if _, err := (&Channel{bot: b}).Send(context.Background(), conversation.ChannelMessage{SessionID: "1", Text: "Which one?",
				ChannelSpecific: map[string]string{
					conversation.ChannelSpecificTaskID: "task-1", conversation.ChannelSpecificProjectID: "p1",
					conversation.ChannelSpecificCheckpointID: asked,
				}}); err != nil {
				t.Fatal(err)
			}
			if !b.takeTaskReply(context.Background(), &Message{ChatID: 1, UserID: 1, Text: "Roman", ReplyToMessageID: 77}) {
				t.Fatal("the reply went on to the assistant")
			}
			if len(repo.inserts) != recorded || *moved != (recorded == 1) {
				t.Errorf("inserts=%d moved=%v", len(repo.inserts), *moved)
			}
			if told := strings.Contains(strings.Join(*texts, "\n"), "newer question"); told != (recorded == 0) {
				t.Errorf("the person read %q", *texts)
			}
		})
	}
}
