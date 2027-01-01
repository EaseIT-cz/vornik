package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// limitedServer refuses the first n sends as Telegram does over its rate.
func limitedServer(t *testing.T, n, retryAfter string, refusals int) (*Bot, *int) {
	t.Helper()
	posts := 0
	return newBotWithCustomServer(t, func(w http.ResponseWriter, _ *http.Request) {
		if posts++; posts <= refusals {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after ` + n + `","parameters":{"retry_after":` + retryAfter + `}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
	}), &posts
}

// Incident (GitHub #1381, found by TestServicesTelegramFails): a chat answer or
// a "task finished" message that Telegram refused with 429 was gone.
func TestSendMessage_1381_ARateLimitedMessageIsSentLater(t *testing.T) {
	b, posts := limitedServer(t, "1", "1", 1)
	begin := time.Now()
	if id, err := b.sendMessageGetID(context.Background(), 100, "hi"); err != nil || id != 7 {
		t.Fatalf("message %d, %v; want it sent on the second try", id, err)
	}
	if *posts != 2 || time.Since(begin) < time.Second {
		t.Errorf("%d posts in %s, want 2 with the asked second between them", *posts, time.Since(begin))
	}
}

func TestSendMessage_1381_ARateLimitIsNotWaitedForForever(t *testing.T) {
	b, posts := limitedServer(t, "1", "1", 1000)
	if _, err := b.sendMessageGetID(context.Background(), 100, "hi"); err == nil || *posts != telegramSendRetries {
		t.Errorf("%v after %d posts, want an error after %d", err, *posts, telegramSendRetries)
	}
	// A wait that the caller has no time for, or that is longer than the cap,
	// is given up at once.
	b, posts = limitedServer(t, "20", "20", 1000)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	begin := time.Now()
	if _, err := b.sendMessageGetID(ctx, 100, "hi"); err == nil || *posts != 1 || time.Since(begin) > 5*time.Second {
		t.Errorf("%v after %d posts and %s, want an error at once", err, *posts, time.Since(begin))
	}
	b, posts = limitedServer(t, "3600", "3600", 1000)
	if _, err := b.sendMessageGetID(context.Background(), 100, "hi"); err == nil || *posts != 1 {
		t.Errorf("%v after %d posts, want an error at once", err, *posts)
	}
}

// The chat's answer is the last edit of the message that shows it growing.
// Refused with 429 it was dropped without a word, and the person kept the "…".
func TestStream_1381_ARateLimitedFinalEditIsSentLater(t *testing.T) {
	for name, c := range map[string]struct {
		refusals int
		shown    string // "" when Close has to report the failure
	}{"limited once": {1, "We open at nine."}, "limited for good": {1000, ""}} {
		t.Run(name, func(t *testing.T) {
			edits, shown := 0, ""
			b := newBotWithCustomServer(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/editMessageText") {
					if edits++; edits <= c.refusals {
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 1","parameters":{"retry_after":1}}`))
						return
					}
					var m struct{ Text string }
					_ = json.NewDecoder(r.Body).Decode(&m)
					shown = m.Text
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
			})
			stream, err := NewChannel(b).StreamingSend(context.Background(), "100")
			if err != nil {
				t.Fatal(err)
			}
			stream.(*telegramStream).lastEdit = time.Now() // the text waits for the final edit
			if err := stream.Append("We open at nine."); err != nil {
				t.Fatal(err)
			}
			_, err = stream.Close()
			if shown != c.shown || (err != nil) != (c.shown == "") {
				t.Errorf("shown %q after %d edits, error %v; want %q", shown, edits, err, c.shown)
			}
		})
	}
}

// Telegram took the final edit and its answer was lost: the receiver sent the
// whole reply once more, and the person had it twice. An edit can be repeated.
func TestStream_1381_AFinalEditWhoseAnswerIsLostIsMadeAgain(t *testing.T) {
	var edits atomic.Int32 // the lost answer closes the connection, so the second edit has another goroutine
	b := newBotWithCustomServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			if edits.Add(1) == 1 {
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
	})
	stream, err := NewChannel(b).StreamingSend(context.Background(), "100")
	if err != nil {
		t.Fatal(err)
	}
	stream.(*telegramStream).lastEdit = time.Now()
	if err := stream.Append("We open at nine."); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Close(); err != nil || edits.Load() != 2 {
		t.Errorf("error %v after %d edits, want none after 2", err, edits.Load())
	}
}
