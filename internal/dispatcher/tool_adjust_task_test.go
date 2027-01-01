package dispatcher

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/conversation"
)

// GitHub #1818. The way through a channel is tested in
// internal/service/chat_adjust_task_1818_test.go.

// A message that joins the running turn is part of what the person said; what
// the channel put around it, or a forwarded one, is not.
func TestPersonText1818_MessagesThatJoinTheTurn(t *testing.T) {
	in := NewSteerInbox()
	ctx := WithSteering(withPersonText(context.Background(), " only 4 stars "), in)
	in.Offer("and near the beach\n\n[quoted]", "and near the beach", nil)
	in.Offer("forwarded words", "", nil)
	if got := personTextFrom(ctx); got != "only 4 stars" {
		t.Fatalf("before the turn read them: %q", got)
	}
	in.Drain()
	if got := personTextFrom(ctx); got != "only 4 stars\nand near the beach" {
		t.Fatalf("after: %q", got)
	}
}

func TestAdjustTask1818_NotWired(t *testing.T) {
	res := (&ToolExecutor{}).adjustTask(withPersonText(context.Background(), "x"), `{"task_id":"t"}`, []string{"*"})
	if !strings.HasPrefix(res.Content, "Nothing was passed on") {
		t.Fatalf("got %q", res.Content)
	}
}

// The texts that send the model the right way.
func TestAdjustTask1818_TextsForTheModel(t *testing.T) {
	desc := map[string]string{}
	for _, tl := range DispatcherTools() {
		desc[tl.Function.Name] = tl.Function.Description
	}
	if strings.Contains(desc["retry_task"], "use create_task instead") {
		t.Error("retry_task still sends a change to create_task")
	}
	for _, name := range []string{"retry_task", "cancel_task"} {
		if !strings.Contains(desc[name], "adjust_task") {
			t.Errorf("%s does not name adjust_task", name)
		}
	}
	if !strings.Contains(BuildSystemPrompt("", nil), changeTheWorkBlock) {
		t.Error("the prompt lacks the rule")
	}
	about := ReplyContext(conversation.ChannelMessage{About: &conversation.AboutTask{TaskID: "t1", ProjectID: "p"}})
	if !strings.Contains(about, "task t1") || !strings.Contains(about, "adjust_task") {
		t.Errorf("a reply to a task's message: %q", about)
	}
}
