package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chatauth"

	"github.com/rs/zerolog"
)

// GitHub #1382: a reply sent while a turn runs joins that turn, and says there
// too what it replies to. The way through a whole turn is tested in
// internal/service/replies_1382_test.go.
func TestReplies1382_AReplyThatJoinsARunningTurn(t *testing.T) {
	b := newBareTestBot(t, BotConfig{Token: "77:t"})
	b.SetLinkCodeExposureGuard(chatauth.NewExposureGuard(nil, nil, zerolog.Nop()))
	_, done := b.beginTurn(42, false, 42)
	defer done()
	var upd Update
	if err := json.Unmarshal([]byte(`{"message":{"message_id":2,"chat":{"id":42},"from":{"id":42},"text":"this one",
		"reply_to_message":{"message_id":1,"from":{"id":77},"text":"The harbour opens at nine."}}}`), &upd); err != nil {
		t.Fatal(err)
	}
	msg := &Message{ID: upd.Message.ID, ChatID: 42, UserID: 42, Text: upd.Message.Text, Quoted: b.quotedMessage(upd.Message.ReplyToMessage, upd.Message.Quote, 42)}
	if !b.offerSteer(context.Background(), msg) {
		t.Fatal("the running turn did not take it")
	}
	b.stops.mu.Lock()
	inbox := b.stops.running[42].inbox
	b.stops.mu.Unlock()
	got := inbox.Drain()
	if len(got) != 1 || !strings.HasPrefix(got[0], "this one\n") || !strings.Contains(got[0], "you sent earlier") || !strings.Contains(got[0], "The harbour opens at nine.") {
		t.Fatalf("the turn got %q", got)
	}
	if msg.Text != "this one" {
		t.Fatalf("the person's words changed: %q", msg.Text)
	}
}
