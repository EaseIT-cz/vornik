package dispatcher

import (
	"context"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/conversation"
)

type panickingAgent struct{ stubAgent }

func (*panickingAgent) MarkAnswered(context.Context) { panic("a fault") }

// GitHub #1635: a panic in a chat turn is that turn's error, for every channel.
func TestChannelReceiver1635_APanicIsTheTurnsError(t *testing.T) {
	agent := &panickingAgent{stubAgent{processResult: Result{Text: "hello"}}}
	err := (&ChannelReceiver{Channel: &stubChannel{name: "slack"}, Agent: agent}).Receive(context.Background(),
		conversation.ChannelMessage{Source: "slack", SessionID: "s", SpeakerID: "u", Text: "hi"})
	if !errors.Is(err, conversation.ErrTurnPanicked) {
		t.Fatalf("err = %v", err)
	}
	if n := FailureNotice(context.Background(), err, false); !strings.Contains(n, "a fault in Vornik") || strings.Contains(n, "goroutine") {
		t.Errorf("notice = %q", n)
	}
}
