package github

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// deliveriesOnly1593 refuses the start's own check of the installation's rights,
// which these tests are not about and which only logs a failure.
func deliveriesOnly1593(gh *fakeGitHubDeliveries) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gh.handler().ServeHTTP(w, r)
	})
}

// GitHub #1593: the daemon listens before the receiver is bound. A mention in
// those seconds got a 200 and was dropped. GitHub does not send a failed
// delivery again by itself, so the channel refuses it and asks for it once it
// can answer.
func TestStart1593_AMentionBeforeTheReceiverIsAskedForAgain(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := &fakeGitHubDeliveries{t: t, pageSize: 5, authOK: true}
	srv := httptest.NewServer(deliveriesOnly1593(gh))
	defer srv.Close()
	ch := redeliveryChannel(t, srv, key)
	ch.redeliverDelay = 0
	deliver := func(id string) int {
		rec := httptest.NewRecorder()
		ch.HandleWebhook(rec, signedRequest("shhh", "issue_comment", id, bytes.Replace(mentionBody(), []byte(`"id": 1}`), []byte(`"id": 100}`), 1)))
		return rec.Code
	}

	if code := deliver("early"); code != http.StatusServiceUnavailable {
		t.Fatalf("a mention nobody can take: HTTP %d, want 503", code)
	}
	gh.mu.Lock()
	gh.deliveries = []fakeDelivery{{ID: 7, GUID: "early", At: time.Now(), StatusCode: http.StatusServiceUnavailable}}
	gh.mu.Unlock()

	recv := newBlockingReceiver()
	close(recv.release)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = ch.Start(ctx, recv) }()
	defer func() { cancel(); <-stopped }()

	deadline := time.Now().Add(10 * time.Second)
	for asked := 0; asked == 0; time.Sleep(5 * time.Millisecond) {
		gh.mu.Lock()
		asked = len(gh.posted)
		gh.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("GitHub was not asked to send the refused mention again")
		}
	}
	// GitHub sends it again under the same id; it runs, because the refused
	// attempt was not remembered as seen.
	if code := deliver("early"); code != http.StatusOK {
		t.Fatalf("the repeated mention: HTTP %d, want 200", code)
	}
	select {
	case <-recv.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the repeated mention started no turn")
	}
}

// A start that refused nothing asks GitHub nothing, and a comment that is not
// for Vornik is not refused.
func TestStart1593_NothingRefusedNothingAsked(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := &fakeGitHubDeliveries{t: t, pageSize: 5, authOK: true}
	srv := httptest.NewServer(deliveriesOnly1593(gh))
	defer srv.Close()
	ch := redeliveryChannel(t, srv, key)
	ch.redeliverDelay = 0
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, signedRequest("shhh", "issue_comment", "other", bytes.Replace(bytes.Replace(mentionBody(), []byte(`"id": 1}`), []byte(`"id": 100}`), 1), []byte("@vornik-companion"), []byte("Anna,"), 1)))
	if rec.Code != http.StatusOK {
		t.Fatalf("a comment that names nobody: HTTP %d, want 200", rec.Code)
	}
	ch.recvMu.RLock()
	defer ch.recvMu.RUnlock()
	if !ch.refusedSince.IsZero() {
		t.Fatal("a comment that is not for Vornik counts as refused")
	}
}

// Someone who may not talk to Vornik cannot make it ask GitHub for anything.
func TestStart1593_AStrangersMentionIsNotRefused(t *testing.T) {
	ch, err := New(Config{WebhookSecret: "shhh", Installations: []InstallationConfig{
		{ProjectID: "a", InstallationID: 100, RepoAllowlist: []string{"acme/api"}, SenderAllowlist: []string{"anna"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Replace(mentionBody(), []byte(`"id": 1}`), []byte(`"id": 100}`), 1)
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, signedRequest("shhh", "issue_comment", "stranger", body))
	if rec.Code != http.StatusOK || !ch.refusedSince.IsZero() {
		t.Fatalf("HTTP %d, refused since %v; want 200 and nothing refused", rec.Code, ch.refusedSince)
	}
}
