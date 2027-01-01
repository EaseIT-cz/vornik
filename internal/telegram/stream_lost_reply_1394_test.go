package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/conversation"
)

const (
	lost1394    = "Telegram applies the edit and its reply is lost"
	gateway1394 = "<html>502 Bad Gateway</html>"
	ok1394      = `{"ok":true,"result":{"message_id":7}}`
	gone1394    = `{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`
	server1394  = `{"ok":false,"error_code":500,"description":"Internal Server Error"}`
)

// stream1394 opens a stream whose every piece is an edit. The n-th edit gets
// the n-th answer, and a later one gets the last. It returns a reader of the
// edits' texts: the server's goroutines write them.
func stream1394(t *testing.T, answers ...string) (*Channel, conversation.Stream, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var edits []string
	b := newBotWithCustomServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/editMessageText") {
			_, _ = w.Write([]byte(ok1394))
			return
		}
		var m struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		edits = append(edits, m.Text)
		answer := answers[min(len(edits), len(answers))-1]
		mu.Unlock()
		if answer == lost1394 {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(answer))
	})
	ch := NewChannel(b)
	stream, err := ch.StreamingSend(context.Background(), "100")
	if err != nil {
		t.Fatal(err)
	}
	stream.(*telegramStream).minEditEvery = 0
	return ch, stream, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(edits)
	}
}

// GitHub #1394 (found by TestServicesTelegramFails): Telegram applied an edit in
// mid-answer and its reply was lost. The stream ended, the receiver sent the
// whole answer as a new message, and the person had it twice.
func TestStream_1394_ALostReplyInMidAnswerLeavesItToTheFinalEdit(t *testing.T) {
	for name, c := range map[string]struct {
		first func(*Channel, conversation.Stream) error
		shown string
	}{
		"text": {func(_ *Channel, s conversation.Stream) error { return s.Append("We open ") }, "We open "},
		"status": {func(ch *Channel, s conversation.Stream) error {
			ch.SetTurnStatus(context.Background(), "100", "⏳ working")
			return s.Append("We open ")
		}, "⏳ working"},
	} {
		t.Run(name, func(t *testing.T) {
			ch, stream, edits := stream1394(t, lost1394, ok1394)
			if err := c.first(ch, stream); err != nil {
				t.Fatalf("the receiver is told to send the answer again: %v", err)
			}
			if err := stream.Append("at nine."); err != nil {
				t.Fatal(err)
			}
			if _, err := stream.Close(); err != nil {
				t.Fatal(err)
			}
			if want := []string{c.shown, "We open at nine."}; !reflect.DeepEqual(edits(), want) {
				t.Errorf("edits %q, want %q", edits(), want)
			}
			if ch.bot.openStreams.get(100) != nil {
				t.Error("the closed stream is still in the list of open ones")
			}
		})
	}
}

// The final edit decides alone, so it must know that it arrived: Close reports
// an error when it did not, and the receiver then sends the answer (#1326).
func TestStream_1394_TheFinalEditKnowsWhetherItArrived(t *testing.T) {
	for name, c := range map[string]struct {
		final []string
		edits int // the final ones
		fails bool
	}{
		"lost for good":                 {[]string{lost1394}, telegramSendRetries, true},
		"not JSON once":                 {[]string{gateway1394, ok1394}, 2, false},
		"not JSON for good":             {[]string{gateway1394}, telegramSendRetries, true},
		"a server error once":           {[]string{server1394, ok1394}, 2, false},
		"the person deleted the answer": {[]string{gone1394}, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, stream, edits := stream1394(t, append([]string{lost1394}, c.final...)...)
			if err := stream.Append("We open at nine."); err != nil {
				t.Fatal(err)
			}
			if _, err := stream.Close(); (err != nil) != c.fails {
				t.Errorf("error %v, want one: %v", err, c.fails)
			}
			if n := len(edits()) - 1; n != c.edits {
				t.Errorf("%d final edits, want %d", n, c.edits)
			}
		})
	}
}
