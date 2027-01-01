package service

// GitHub #1119 (slack-channel-continuity.md, Amendment 2026-12-15): since #1084
// one daemon serves two Slack apps on one team, and a push that is not a reply
// (completion notice, reminder, turn status, operator alert) took the FIRST
// Slack channel. On the production host that was the other project's app, so
// every completion notice to the first project's DM failed with
// channel_not_found (11 times on 2026-12-15) and nobody heard a job finish.
// Found at: production. These tests sit at integration level (real slack
// channels against an HTTP Slack fake): a container lane cannot host two apps.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/slack"
)

// fakeSlack1119 answers as Slack would for two bots on one team: each token
// sees only its own DM; any other token gets channel_not_found.
type fakeSlack1119 struct {
	mu    sync.Mutex
	owner map[string]string // DM channel id -> token that owns it
	posts []string          // "token channel" per accepted chat.postMessage
	infos int               // conversations.info calls
}

func (f *fakeSlack1119) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	var channel string
	switch {
	case strings.HasSuffix(r.URL.Path, "/conversations.info"):
		f.infos++
		_ = r.ParseForm()
		channel = r.Form.Get("channel")
	case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
		var body struct {
			Channel string `json:"channel"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		channel = body.Channel
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if strings.HasPrefix(channel, "D") && f.owner[channel] != token {
		_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/chat.postMessage") {
		f.posts = append(f.posts, token+" "+channel)
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1765760000.000100"}`))
		return
	}
	_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"` + channel + `"}}`))
}

func slackApp1119(t *testing.T, srv *httptest.Server, projectID, token string, allow []string) (*slack.Channel, *registry.Project) {
	t.Helper()
	ch, err := slack.New(slack.Config{
		SigningSecret: "secret-" + projectID,
		APIBaseURL:    srv.URL,
		HTTPClient:    srv.Client(),
		Installations: []slack.InstallationConfig{{
			ProjectID: projectID, TeamID: "T1119", BotToken: token,
			ChannelAllowlist: allow, SenderAllowlist: []string{"U1"},
		}},
	})
	if err != nil {
		t.Fatalf("slack.New(%s): %v", projectID, err)
	}
	p := &registry.Project{ID: projectID, Slack: registry.ProjectSlack{TeamID: "T1119", ChannelAllowlist: allow}}
	return ch, p
}

// twoApps1119 builds the production shape: the app that sorts FIRST
// ("a-first") does not own the session under test.
func twoApps1119(t *testing.T) (*Container, *fakeSlack1119, *slack.Channel) {
	t.Helper()
	fake := &fakeSlack1119{owner: map[string]string{"D_OWNED_B": "xoxb-b", "D_OWNED_A": "xoxb-a"}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	chA, pA := slackApp1119(t, srv, "a-first", "xoxb-a", nil)
	chB, pB := slackApp1119(t, srv, "b-owner", "xoxb-b", []string{"C_B"})
	return &Container{SlackChannels: []*slack.Channel{chA, chB}, SlackProjects: []*registry.Project{pA, pB}}, fake, chB
}

func TestSlackSessionOwner1119_DMGoesThroughTheAppThatOwnsIt(t *testing.T) {
	c, fake, chB := twoApps1119(t)
	r := &containerChannelResolver{c: c}
	got := r.ResolveChannelForSession("slack", "T1119/D_OWNED_B#main")
	if got != conversation.Channel(chB) {
		t.Fatalf("DM owned by the second app resolved to %v; want the second app's channel", got)
	}
	if _, err := got.Send(context.Background(), conversation.ChannelMessage{SessionID: "T1119/D_OWNED_B#main", Text: "Task finished."}); err != nil {
		t.Fatalf("send through the owner: %v", err)
	}
	if len(fake.posts) != 1 || fake.posts[0] != "xoxb-b D_OWNED_B" {
		t.Fatalf("posts = %v; want one, with the owning app's token", fake.posts)
	}
	// The answer is cached: a second push asks Slack nothing more.
	infos := fake.infos
	_ = r.ResolveChannelForSession("slack", "T1119/D_OWNED_B#main")
	if fake.infos != infos {
		t.Fatalf("conversations.info calls %d -> %d; want the owner cached", infos, fake.infos)
	}
}

func TestSlackSessionOwner1119_ChannelGoesToTheAppThatAllowlistsIt(t *testing.T) {
	c, fake, chB := twoApps1119(t)
	r := &containerChannelResolver{c: c}
	if got := r.ResolveChannelForSession("slack", "T1119/C_B#1765760000.000100"); got != conversation.Channel(chB) {
		t.Fatalf("channel C_B resolved to %v; want the app whose channel_allowlist lists it", got)
	}
	if fake.infos != 0 {
		t.Fatalf("an allowlisted channel needs no Slack call; got %d", fake.infos)
	}
}

func TestSlackSessionOwner1119_NoOwnerIsRefusedNeverTheFirstApp(t *testing.T) {
	c, _, _ := twoApps1119(t)
	r := &containerChannelResolver{c: c}
	for _, sess := range []string{"T1119/D_NOBODY#main", "T1119/C_UNLISTED#1", "T_OTHER/D_OWNED_B#main", "garbage"} {
		if got := r.ResolveChannelForSession("slack", sess); got != nil {
			t.Fatalf("session %q resolved to %v; want no channel", sess, got)
		}
	}
}

func TestSlackSessionOwner1119_OneAppOnTheTeamIsUsedAsBefore(t *testing.T) {
	fake := &fakeSlack1119{owner: map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	ch, p := slackApp1119(t, srv, "solo", "xoxb-solo", nil)
	r := &containerChannelResolver{c: &Container{SlackChannels: []*slack.Channel{ch}, SlackProjects: []*registry.Project{p}}}
	if got := r.ResolveChannelForSession("slack", "T1119/D_ANY#main"); got != conversation.Channel(ch) {
		t.Fatalf("single app: got %v; want it, as before #1119", got)
	}
	if fake.infos != 0 {
		t.Fatalf("a single app needs no Slack call; got %d", fake.infos)
	}
}

func TestSlackSessionOwner1119_ReminderFileSenderUsesTheOwner(t *testing.T) {
	c, _, chB := twoApps1119(t)
	fs := (&containerReminderFileSenderResolver{c: c}).ResolveReminderFileSender("slack", "T1119/D_OWNED_B#main", "")
	got, ok := fs.(slackFileSender)
	if !ok || got.channel != chB {
		t.Fatalf("file sender = %#v; want the owning app's channel", fs)
	}
}

// Review 9dfc B2: an owner check that Slack answers with anything but ok or
// channel_not_found (rate limit, revoked token, outage) refuses the push and
// is not cached, so a later push asks again.
func TestSlackSessionOwner1119_UnclearOwnerCheckRefusesAndIsNotCached(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error":"ratelimited"}`))
	}))
	t.Cleanup(srv.Close)
	chA, pA := slackApp1119(t, srv, "a-first", "xoxb-a", nil)
	chB, pB := slackApp1119(t, srv, "b-owner", "xoxb-b", nil)
	r := &containerChannelResolver{c: &Container{SlackChannels: []*slack.Channel{chA, chB}, SlackProjects: []*registry.Project{pA, pB}}}
	if got := r.ResolveChannelForSession("slack", "T1119/D_OWNED_B#main"); got != nil {
		t.Fatalf("unclear owner: got %v; want no channel", got)
	}
	first := calls
	_ = r.ResolveChannelForSession("slack", "T1119/D_OWNED_B#main")
	if calls != 2*first || first != 2 {
		t.Fatalf("owner checks: first push %d, after second %d; want 2 then 4 (both apps asked, nothing cached)", first, calls)
	}
}

// Review 1740 N-D: a slash-command session ("T/C#slash:…") resolves by its
// channel like any other session.
func TestSlackSessionOwner1119_SlashSessionResolvesByItsChannel(t *testing.T) {
	c, _, chB := twoApps1119(t)
	r := &containerChannelResolver{c: c}
	if got := r.ResolveChannelForSession("slack", "T1119/C_B#slash:trigger-1"); got != conversation.Channel(chB) {
		t.Fatalf("slash session in C_B resolved to %v; want the app that allowlists C_B", got)
	}
}

// Review 1740 N-H: two apps that both admit a channel (a configuration the
// registry refuses) is refused here too, never resolved to the first.
func TestSlackSessionOwner1119_TwoOwnersAreRefused(t *testing.T) {
	fake := &fakeSlack1119{owner: map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	chA, pA := slackApp1119(t, srv, "a-first", "xoxb-a", []string{"C_BOTH"})
	chB, pB := slackApp1119(t, srv, "b-owner", "xoxb-b", []string{"C_BOTH"})
	r := &containerChannelResolver{c: &Container{SlackChannels: []*slack.Channel{chA, chB}, SlackProjects: []*registry.Project{pA, pB}}}
	if got := r.ResolveChannelForSession("slack", "T1119/C_BOTH#1765760000.000100"); got != nil {
		t.Fatalf("two owners: got %v; want no channel", got)
	}
}
