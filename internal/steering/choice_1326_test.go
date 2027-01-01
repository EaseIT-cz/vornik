package steering

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1326 (found by review, 2026-12-24): a button named its task and an
// option's number, so a tap on an older question answered the open one.
func TestChoice_1326_AButtonNamesItsQuestion(t *testing.T) {
	task, older, open := persistence.GenerateID("task"), persistence.GenerateID("tmsg"), persistence.GenerateID("tmsg")
	value, ok := EncodeChoice(task, older, 11)
	if !ok || len(value) > maxCallbackBytes {
		t.Fatalf("%q does not fit", value)
	}
	c, ok := ParseChoice(strings.TrimPrefix(value, ChoicePrefix))
	if !ok || c.TaskID != task || c.Option != 11 {
		t.Fatalf("read back as %+v, %v", c, ok)
	}
	if !c.IsFor(older) || c.IsFor(open) {
		t.Errorf("its own question: %v, a newer one: %v", c.IsFor(older), c.IsFor(open))
	}
}

func TestChoice_1326_WithoutATagItAnswersTheOpenQuestion(t *testing.T) {
	c, ok := ParseChoice("task_1:2") // sent before the tag existed
	if !ok || c.TaskID != "task_1" || c.Option != 2 || !c.IsFor("tmsg_any") {
		t.Errorf("%+v, %v", c, ok)
	}
	long := strings.Repeat("t", 50) // no room for the tag
	if v, ok := EncodeChoice(long, "tmsg_12345678", 0); !ok || v != ChoicePrefix+long+":0" {
		t.Errorf("%q, %v", v, ok)
	}
	if _, ok := EncodeChoice(strings.Repeat("t", 60), "tmsg_12345678", 0); ok {
		t.Error("a value over the cap was accepted")
	}
	for _, bad := range []string{"", "task_1", "task_1:", "task_1:x", "task_1:-1", ":1", " :1", "task_1:1:", "task_1:1:a:b"} {
		if _, ok := ParseChoice(bad); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestNotify_1326_TheNoticeNamesItsQuestion(t *testing.T) {
	row := &persistence.ChatAuditEntry{ID: "c", ChatID: "555", ProjectID: "p"}
	n, tg := newNotifier(t, row, &fakeChannel{name: "telegram"}, true)
	n.checkpoints = stubCheckpointReader{cp: &persistence.TaskMessage{ID: "tmsg_12345678", Metadata: []byte(`{"options":[{"id":"a"}]}`)}}
	n.NotifySteeringRequired(context.Background(), &persistence.Task{ID: "t", ProjectID: "p", ChatTurnID: turnID("c")}, string(persistence.TaskStatusAwaitingInput))
	if len(tg.sent) != 1 || tg.sent[0].ChannelSpecific[conversation.ChannelSpecificCheckpointID] != "tmsg_12345678" {
		t.Fatalf("sent %+v", tg.sent)
	}
	if got := tg.sent[0].Buttons[0][0].CallbackData; got != "steer:c:t:0:12345678" {
		t.Errorf("button %q", got)
	}
}

// The operator alert kept one 30 s window a task, so the second question of an
// autonomous task was never announced.
func TestOperatorAlert_1326_ASecondQuestionIsAnnounced(t *testing.T) {
	n, tg := newOperatorAlert(t, &fakeChannel{name: "telegram"}, OperatorAlertConfig{Channel: "telegram", Session: "555"}, true)
	for _, id := range []string{"cp-1", "cp-1", "cp-2"} {
		n.SetCheckpoints(stubCheckpointReader{cp: &persistence.TaskMessage{ID: id}})
		n.NotifySteeringRequired(context.Background(), autonomyTask(), string(persistence.TaskStatusAwaitingInput))
	}
	if len(tg.sent) != 2 {
		t.Fatalf("%d alerts for two questions, one of them fired twice; want 2", len(tg.sent))
	}
	if got := tg.sent[1].ChannelSpecific[conversation.ChannelSpecificCheckpointID]; got != "cp-2" {
		t.Errorf("the alert names question %q", got)
	}
}
