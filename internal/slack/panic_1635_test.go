package slack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"vornik.io/vornik/internal/conversation"
)

type panickingReceiver struct{ called chan struct{} }

func (r panickingReceiver) Receive(context.Context, conversation.ChannelMessage) error {
	r.called <- struct{}{}
	panic("a fault")
}

// GitHub #1635: Slack's events are handled after the request was answered, in a
// goroutine that no HTTP server recovers. Before the fix this ended the test binary.
func TestHandleWebhook1635_APanicEndsThatEventOnly(t *testing.T) {
	cfg := dmBotConfig()
	ch, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	recv := panickingReceiver{called: make(chan struct{}, 1)}
	bindReceiver(ch, recv)
	for _, id := range []string{"Ev1", "Ev2"} {
		body := []byte(`{"type":"event_callback","team_id":"T123","event_id":"` + id + `",
			"event":{"type":"message","channel_type":"im","user":"U1","channel":"D1","text":"hi","ts":"9.` + id[2:] + `"}}`)
		rec := httptest.NewRecorder()
		ch.HandleWebhook(rec, signedRequest(t, cfg.SigningSecret, time.Now().Unix(), body))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		<-recv.called
		ch.inFlight.Wait()
	}
}
