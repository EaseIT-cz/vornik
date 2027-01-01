package telegram

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
)

// faultyTelegram1635 answers getUpdates and panics on every other call.
type faultyTelegram1635 struct {
	mu   sync.Mutex
	urls []string
}

func (f *faultyTelegram1635) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.Contains(r.URL.Path, "getUpdates") {
		if strings.Contains(r.URL.Path, "answerCallbackQuery") {
			panic("a fault")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":true}`)), Request: r}, nil
	}
	f.mu.Lock()
	f.urls = append(f.urls, r.URL.String())
	n := len(f.urls)
	f.mu.Unlock()
	body := `{"ok":true,"result":[]}`
	if n == 1 {
		body = `{"ok":true,"result":[{"update_id":7,"callback_query":{"id":"c","from":{"id":1},"data":"not ours"}}]}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// GitHub #1635: an update whose handling panicked ended the daemon before the
// offset was stored, so every start got the same update again.
func TestPollLoop1635_APanicEndsThatUpdateOnly(t *testing.T) {
	rt, state := &faultyTelegram1635{}, newStubPollerStateRepo()
	bot, err := NewBot(BotConfig{Token: "t"}, chat.NewClient("https://example.com", "k", "m"),
		WithHTTPClient(&http.Client{Transport: rt}), WithPollerStateRepository(state, "bot"))
	if err != nil {
		t.Fatal(err)
	}
	if err := bot.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bot.Stop() }()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		state.mu.Lock()
		stored := state.rows["bot"]
		state.mu.Unlock()
		rt.mu.Lock()
		polls := len(rt.urls)
		rt.mu.Unlock()
		if polls > 1 && stored == 8 {
			return
		}
	}
	t.Fatal("the bot did not go on after the update")
}

type panickingReceiver1635 struct{}

func (panickingReceiver1635) Receive(context.Context, conversation.ChannelMessage) error {
	panic("a fault")
}

func TestReceiverTurn1635_APanicIsToldAndFreesTheChat(t *testing.T) {
	bot, rec := newBotWithRecorder(t, BotConfig{Token: "t"})
	for range 2 { // the second turn finds the chat's lock free
		bot.handleReceiverTurn(panickingReceiver1635{}, &Message{ChatID: 5, UserID: 1, Text: "hi"})
	}
	told := 0
	for _, m := range rec.snapshot() {
		told += strings.Count(m.Text, "a fault in Vornik")
	}
	if told != 2 {
		t.Fatalf("told %d times, want 2: %+v", told, rec.snapshot())
	}
}
