package slack

// GitHub #1414: a Slack app serves one project, but its gate asked only
// whether the person's account had any project. A linked member of project beta
// in the same workspace talked to the app of alpha, in alpha. These tests drive
// the real webhook, gate and shim; the receiver, the account store and Slack's
// API are stand-ins.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
)

const refusal1414 = "has no access to"

type rig1414 struct {
	ch   *Channel
	mux  *MuxHandler
	recv *recordingReceiver
	stub *slackStub
	now  time.Time
}

// newRig1414 is the app of project alpha in workspace T123. U_alice is on its
// allowlist and has an account with beta.
func newRig1414(t *testing.T) *rig1414 {
	t.Helper()
	stub := newSlackStub(t)
	srv := httptest.NewServer(http.HandlerFunc(stub.handle))
	t.Cleanup(srv.Close)
	cfg := validConfig()
	cfg.APIBaseURL, cfg.HTTPClient = srv.URL, srv.Client()
	cfg.Installations = []InstallationConfig{{ProjectID: "alpha", TeamID: cfg.TeamID, BotToken: cfg.BotToken, ChannelAllowlist: cfg.ChannelAllowlist, SenderAllowlist: cfg.SenderAllowlist}}
	r := &rig1414{now: time.Unix(1700000000, 0), stub: stub, recv: &recordingReceiver{}}
	r.ch = makeChannel(t, cfg, r.now)
	member := func(projects ...string) *authz.Principal {
		return &authz.Principal{UserID: "u", Role: authz.RoleUser, Projects: projects}
	}
	r.ch.SetIdentityShim(chatauth.New(fakeResolver{linked: map[string]*authz.Principal{
		"slack:U_of_alpha": member("alpha"),
		"slack:U_of_beta":  member("beta"),
		"slack:U_of_none":  member(),
		"slack:U_admin":    {UserID: "a", Role: authz.RoleAdmin, Projects: []string{"*"}},
		"slack:U_alice":    member("beta"),
	}}, nil, zerolog.Nop()))
	bindReceiver(r.ch, r.recv)
	r.mux = NewMuxHandler([]*Channel{r.ch}, zerolog.Nop())
	return r
}

func (r *rig1414) post(t *testing.T, contentType, body string) string {
	t.Helper()
	req := signedRequest(t, validConfig().SigningSecret, r.now.Unix(), []byte(body))
	req.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	r.mux.waitInFlight()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	return w.Body.String()
}

func (r *rig1414) message(t *testing.T, user, channel, id string) {
	t.Helper()
	event := map[string]any{"type": "app_mention", "user": user, "channel": channel, "ts": id + ".1", "text": "<@BOT> read the plan"}
	if strings.HasPrefix(channel, "D") {
		event["type"], event["channel_type"] = "message", "im"
	}
	body, _ := json.Marshal(map[string]any{"type": "event_callback", "team_id": "T123", "event_id": id, "event": event})
	r.post(t, "application/json", string(body))
}

func (r *rig1414) turns() int {
	for range 100 { // a slash command's turn runs on its own goroutine
		if len(r.recv.snapshot()) > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	return len(r.recv.snapshot())
}

func (r *rig1414) posted() string {
	r.stub.mu.Lock()
	defer r.stub.mu.Unlock()
	return strings.Join(r.stub.bodies, "\n")
}

func TestSlackApp1414_OnlyThePeopleOfItsProject(t *testing.T) {
	for user, want := range map[string]struct{ admitted, told bool }{
		"U_of_alpha": {admitted: true},
		"U_admin":    {admitted: true},
		"U_alice":    {admitted: true}, // the allowlist admits as before, whatever the account has
		"U_of_beta":  {told: true},
		"U_of_none":  {told: true},
		"U_stranger": {},
	} {
		t.Run(user, func(t *testing.T) {
			r := newRig1414(t)
			r.message(t, user, "D1", "Ev1")
			if got := r.turns() == 1; got != want.admitted {
				t.Errorf("a direct message started a turn: %v, want %v", got, want.admitted)
			}
			r.message(t, user, "D1", "Ev2")
			if got := strings.Count(r.posted(), refusal1414); got != map[bool]int{true: 1}[want.told] {
				t.Errorf("two direct messages were refused in words %d times, want at most once: %v", got, want.told)
			}

			r = newRig1414(t)
			r.message(t, user, "C_general", "Ev3")
			if got := r.turns() == 1; got != want.admitted || strings.Contains(r.posted(), refusal1414) {
				t.Errorf("a mention in a channel started a turn: %v, want %v; posted %q", got, want.admitted, r.posted())
			}

			r = newRig1414(t)
			answer := r.post(t, "application/x-www-form-urlencoded", url.Values{"team_id": {"T123"}, "channel_id": {"C_general"}, "user_id": {user},
				"command": {"/vornik"}, "text": {"read the plan"}, "trigger_id": {"t1"}}.Encode())
			if got := r.turns() == 1; got != want.admitted || strings.Contains(answer, refusal1414) != want.told {
				t.Errorf("a slash command started a turn: %v, want %v; answer %q", got, want.admitted, answer)
			}

			if got := r.ch.MayStillRead("T123/D1#main", "slack:"+user, "alpha"); got != want.admitted {
				t.Errorf("may read a result of alpha: %v, want %v", got, want.admitted)
			}
		})
	}
}

// A button of a message that is still in the chat asks again who presses it.
func TestSlackApp1414_AButtonAsksAgain(t *testing.T) {
	r := newRig1414(t)
	for user, want := range map[string]bool{"U_of_alpha": true, "U_alice": true, "U_of_beta": false, "U_stranger": false} {
		payload := `{"type":"block_actions","team":{"id":"T123"},"user":{"id":"` + user + `"},"channel":{"id":"D1"},"actions":[{"value":"steer:c:task_1:0"}]}`
		got, err := r.ch.ParseInteraction(signedInteraction(t, validConfig().SigningSecret, payload, r.now), r.now)
		if err != nil {
			t.Fatal(err)
		}
		if got.Admitted() != want {
			t.Errorf("%s admitted: %v, want %v", user, !want, want)
		}
	}
}

// The configuration assistant changes the app's project: the account must have
// it, also for a person whom the allowlist admits to chat.
func TestSlackApp1414_TheConfigurationAssistant(t *testing.T) {
	for user, want := range map[string]bool{"U_admin": true, "U_of_alpha": true, "U_alice": false} {
		r := newRig1414(t)
		a := &stubAssistant{}
		r.ch.SetConfigAssistant(a)
		w := httptest.NewRecorder()
		r.ch.tryConfigAssistant(w, r.ch.installations[0], user, "config raise the retry budget")
		if refused := strings.Contains(w.Body.String(), refusal1414); refused == want {
			t.Errorf("%s: %s", user, w.Body.String())
		}
	}
}
