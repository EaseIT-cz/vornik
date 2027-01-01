package slack

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func delivery1590(t *testing.T, ch *Channel, secret string, now time.Time, retryReason string) int {
	t.Helper()
	body, err := json.Marshal(map[string]any{"type": "event_callback", "team_id": "T123", "event_id": "Ev1590",
		"event": map[string]any{"type": "message", "user": "U_alice", "text": "hello", "channel": "D_alice", "ts": "1700000002.000400", "channel_type": "im"}})
	if err != nil {
		t.Fatal(err)
	}
	req := signedRequest(t, secret, now.Unix(), body)
	if retryReason != "" {
		req.Header.Set("X-Slack-Retry-Num", "1")
		req.Header.Set("X-Slack-Retry-Reason", retryReason)
	}
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, req)
	ch.waitInFlight()
	return rec.Code
}

// GitHub #1590, CI run 52187988973: every delivery that Slack marked as a retry
// was dropped, also when the first attempt had reached nobody. A message sent
// while the daemon restarted was lost.
func TestRetry1590_IsDroppedOnlyWhenTheFirstAttemptMayHaveArrived(t *testing.T) {
	cfg, now := dmBotConfig(), time.Unix(1700000000, 0)
	for reason, want := range map[string]int{
		"connection_failed": 1, "http_error": 1, "ssl_error": 1, "too_many_redirects": 1,
		"http_timeout": 0, "unknown_error": 0, "something new": 0,
	} {
		ch, recv := makeChannel(t, cfg, now), &recordingReceiver{}
		bindReceiver(ch, recv)
		if code := delivery1590(t, ch, cfg.SigningSecret, now, reason); code != http.StatusOK {
			t.Errorf("%s: status %d", reason, code)
		}
		if got := len(recv.snapshot()); got != want {
			t.Errorf("%s: the message was handled %d times, want %d", reason, got, want)
		}
		// Whatever the reason says, this daemon answers an event once.
		delivery1590(t, ch, cfg.SigningSecret, now, "connection_failed")
		delivery1590(t, ch, cfg.SigningSecret, now, "http_error")
		if got := len(recv.snapshot()); got != 1 {
			t.Errorf("%s: after two more retries the message was handled %d times, want 1", reason, got)
		}
	}
}

// GitHub #1590: the daemon listens before its Slack receivers are bound. An event
// in between was acknowledged and dropped.
func TestStart1590_AnEventBeforeTheReceiverIsSentAgain(t *testing.T) {
	cfg, now := dmBotConfig(), time.Unix(1700000000, 0)
	ch, recv := makeChannel(t, cfg, now), &recordingReceiver{}
	if code := delivery1590(t, ch, cfg.SigningSecret, now, ""); code != http.StatusServiceUnavailable {
		t.Errorf("before the receiver: status %d, want 503 so that Slack sends the event again", code)
	}
	bindReceiver(ch, recv)
	if code := delivery1590(t, ch, cfg.SigningSecret, now, "http_error"); code != http.StatusOK {
		t.Errorf("the retry: status %d", code)
	}
	if got := len(recv.snapshot()); got != 1 {
		t.Errorf("the message was handled %d times, want 1", got)
	}
}

// Slack does not repeat a slash command, so the person is told.
func TestStart1590_ASlashCommandBeforeTheReceiverSaysSo(t *testing.T) {
	cfg, now := dmBotConfig(), time.Unix(1700000000, 0)
	ch := makeChannel(t, cfg, now)
	req := signedRequest(t, cfg.SigningSecret, now.Unix(), []byte("team_id=T123&channel_id=D_alice&user_id=U_alice&command=%2Fvornik&text=hello&trigger_id=1590"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "starting") {
		t.Errorf("status %d, answer %q", rec.Code, rec.Body.String())
	}
}
