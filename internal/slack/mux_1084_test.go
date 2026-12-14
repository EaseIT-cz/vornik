package slack

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// GitHub #1084 (slack-channel-continuity.md, amendment 2026-12-11): two
// Slack apps in one workspace reach two projects. The mux keeps both
// channels of the team and picks the one whose signing secret verifies.

func twoAppsOnOneTeam(t *testing.T, now time.Time) (*MuxHandler, *recordingReceiver, *recordingReceiver) {
	t.Helper()
	mk := func(secret string) (*Channel, *recordingReceiver) {
		ch, err := New(Config{SigningSecret: secret, TeamID: "T_SHARED", TeamAllowlist: []string{"T_SHARED"}, AllowUnlistedSenders: true})
		if err != nil {
			t.Fatal(err)
		}
		ch.clock = func() time.Time { return now }
		rec := &recordingReceiver{}
		bindReceiver(ch, rec)
		return ch, rec
	}
	chA, recA := mk("s-app-a")
	chB, recB := mk("s-app-b")
	return NewMuxHandler([]*Channel{chA, chB}, zerolog.Nop()), recA, recB
}

func dmEvent(t *testing.T, eventID, user, channel string) []byte {
	return mustEncode(t, map[string]any{
		"type": "event_callback", "team_id": "T_SHARED", "event_id": eventID,
		"event": map[string]any{"type": "message", "user": user, "text": "hello",
			"channel": channel, "ts": "1700000010.000100", "channel_type": "im"},
	})
}

func TestMuxHandler1084_TwoAppsOnOneTeamEachReachTheirOwnProject(t *testing.T) {
	now := time.Unix(1700000000, 0)
	mux, recA, recB := twoAppsOnOneTeam(t, now)

	for _, tc := range []struct {
		secret, eventID string
		wantA, wantB    int
	}{
		{"s-app-a", "Ev_1", 1, 0},
		{"s-app-b", "Ev_2", 1, 1},
		{"s-neither", "Ev_3", 1, 1}, // signed by no configured app: dropped
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, signedRequest(t, tc.secret, now.Unix(), dmEvent(t, tc.eventID, "U_x", "D_"+tc.eventID)))
		mux.waitInFlight()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200 (Slack retries on anything else)", tc.secret, w.Code)
		}
		if a, b := len(recA.snapshot()), len(recB.snapshot()); a != tc.wantA || b != tc.wantB {
			t.Fatalf("after %s: A has %d, B has %d; want %d and %d", tc.secret, a, b, tc.wantA, tc.wantB)
		}
	}
}

// A slash command is form-encoded; it routes by signature the same way. A
// forged team_id only chooses which channels are tried.
func TestMuxHandler1084_SlashCommandRoutesBySignature(t *testing.T) {
	now := time.Unix(1700000000, 0)
	mux, recA, recB := twoAppsOnOneTeam(t, now)
	form := url.Values{"team_id": {"T_SHARED"}, "channel_id": {"D_b"}, "user_id": {"U_b"},
		"command": {"/vornik"}, "text": {"status"}, "trigger_id": {"tr-1"}}.Encode()
	req := signedRequest(t, "s-app-b", now.Unix(), []byte(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	mux.waitInFlight()
	deadline := time.Now().Add(time.Second)
	for len(recB.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(recA.snapshot()) != 0 || len(recB.snapshot()) != 1 {
		t.Fatalf("slash command: A %d, B %d; want 0 and 1", len(recA.snapshot()), len(recB.snapshot()))
	}
}

// Code review b56c: the production shape, with no allow_unlisted_senders. App
// A serves channel C_a; app B (DMs only, as a personal assistant) serves no
// shared channel. A's channel message reaches A only; a DM signed by B
// reaches B only; a message in C_a signed by B reaches neither (B does not
// admit the channel).
func TestMuxHandler1084_ProductionShapeDisjointAllowlists(t *testing.T) {
	now := time.Unix(1700000000, 0)
	mk := func(secret string, channels []string) (*Channel, *recordingReceiver) {
		ch, err := New(Config{SigningSecret: secret, TeamID: "T_SHARED", TeamAllowlist: []string{"T_SHARED"},
			SenderAllowlist: []string{"U_alice"}, ChannelAllowlist: channels})
		if err != nil {
			t.Fatal(err)
		}
		ch.clock = func() time.Time { return now }
		rec := &recordingReceiver{}
		bindReceiver(ch, rec)
		return ch, rec
	}
	chA, recA := mk("s-app-a", []string{"C_a"})
	chB, recB := mk("s-app-b", nil)
	mux := NewMuxHandler([]*Channel{chA, chB}, zerolog.Nop())
	// In a shared channel the bot answers a mention; in a DM, any message.
	send := func(secret, eventID, channel, channelType string) {
		evType, text := "message", "hi"
		if channelType == "channel" {
			evType, text = "app_mention", "<@bot> hi"
		}
		body := mustEncode(t, map[string]any{
			"type": "event_callback", "team_id": "T_SHARED", "event_id": eventID,
			"event": map[string]any{"type": evType, "user": "U_alice", "text": text,
				"channel": channel, "ts": "1700000010.000100", "channel_type": channelType},
		})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, signedRequest(t, secret, now.Unix(), body))
		mux.waitInFlight()
	}
	send("s-app-a", "Ev_a", "C_a", "channel")
	send("s-app-b", "Ev_b", "D_b", "im")
	send("s-app-b", "Ev_x", "C_a", "channel")
	if a, b := len(recA.snapshot()), len(recB.snapshot()); a != 1 || b != 1 {
		t.Fatalf("A received %d, B received %d; want 1 each (A's channel to A, B's DM to B, nothing for C_a signed by B)", a, b)
	}
}
