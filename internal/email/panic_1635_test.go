package email

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/conversation"
)

type panickingVerifier struct{}

func (panickingVerifier) Verify(context.Context, ParsedMessage) error { panic("a fault") }

type panickingReceiver struct{}

func (panickingReceiver) Receive(context.Context, conversation.ChannelMessage) error {
	panic("a fault")
}

// GitHub #1635: a message whose handling panicked ended the daemon before it
// was marked seen, so every start fetched it again. It is dropped like one that
// cannot be parsed, and the next message is handled.
func TestPollCycle1635_APanicDropsThatMessageOnly(t *testing.T) {
	for name, set := range map[string]func(*Channel){
		"before the turn": func(c *Channel) { c.verifier = panickingVerifier{} },
		"in the turn":     func(c *Channel) { c.recv = panickingReceiver{} },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			imap := newFakeIMAP()
			cfg.IMAPClient = imap
			ch, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ch.recv = &captureReceiver{}
			set(ch)
			for _, uid := range []string{"1", "2"} {
				ch.handleRawMessageGuarded(context.Background(), RawMessage{UID: uid,
					Body: sampleEmail("a"+uid+"@b", "alice@external.test", "Hello vornik", "Please help")})
			}
			if seen := imap.snapshotMarkSeen(); len(seen) != 2 {
				t.Fatalf("marked seen: %v, want both", seen)
			}
		})
	}
}
