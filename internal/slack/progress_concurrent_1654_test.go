package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// GitHub #1654: replacing a placeholder must not hold progressMu while Slack deletes the old one.
func TestBeginProgressSignal_SlowDeleteDoesNotBlockOtherSessions(t *testing.T) {
	deleteStarted := make(chan struct{})
	releaseDelete := make(chan struct{})
	var blocked int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Ts string `json:"ts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/chat.delete" && atomic.CompareAndSwapInt32(&blocked, 0, 1) {
			close(deleteStarted)
			<-releaseDelete
		}
		ts := ""
		if r.URL.Path == "/chat.postMessage" {
			ts = "ts-1"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"ts":"` + ts + `"}`))
	}))
	defer srv.Close()
	var releaseOnce sync.Once
	defer func() { releaseOnce.Do(func() { close(releaseDelete) }) }()
	ch := progressChannel(t, srv.URL, 5*time.Millisecond)
	const s1, s2 = "T123/C_general#main", "T123/C_general#main2"

	ch.beginProgressSignal(context.Background(), s1)
	awaitPlaceholder(t, ch, s1)

	// Second begin for s1 replaces the placeholder: it deletes the old one.
	go ch.beginProgressSignal(context.Background(), s1)
	select {
	case <-deleteStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("old placeholder delete never started")
	}

	// While the delete is blocked, a second session must still proceed.
	done := make(chan struct{})
	go func() {
		defer close(done)
		ch.beginProgressSignal(context.Background(), s2)
		deadline := time.Now().Add(3 * time.Second)
		for ch.placeholderTs(s2) == "" && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if ch.placeholderTs(s2) == "" {
			t.Error("s2 placeholder never posted")
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("second session blocked by first session's slow delete")
	}
	releaseOnce.Do(func() { close(releaseDelete) })
}
