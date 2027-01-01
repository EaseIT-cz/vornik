package telegram

// GitHub #1250: the forum topic gets a task's question from the steering
// notice, not from a completion call. The container-level regression test is
// TestQuestionNotice_1250_IsNotACompletion (internal/service).

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/report"
)

// scrubGHP1250 withholds as the daemon's scrubber does: it returns "" and
// true, and report.ScrubLines puts report.WithheldLine there.
func scrubGHP1250(line string) (string, bool) {
	if strings.Contains(line, "ghp_") {
		return "", true
	}
	return line, false
}

// A topic is read by a group: a secret in the question or in an option never
// reaches it.
func TestForumQuestion1250_IsScrubbed(t *testing.T) {
	const secret = "ghp_Q4wE7rT0yUQ4wE7rT0yUQ4wE7rT0yUQ4wE"
	bot := &Bot{taskTextScrub: scrubGHP1250, taskMessageRepo: &stubTaskMessageRepo{openByTask: map[string]*persistence.TaskMessage{
		"t": {ID: "c", TaskID: "t", Content: "Which one?\nthe key is " + secret,
			Metadata: []byte(`{"options":[{"id":"a","label":"Use A"},{"id":"` + secret + `","label":"` + secret + `"}]}`)},
	}}}
	got := bot.formatTaskEvent(context.Background(), &persistence.Task{ID: "t", Status: persistence.TaskStatusAwaitingInput}, true, "", false)
	if strings.Contains(got, "ghp_") {
		t.Errorf("a secret reached the topic:\n%s", got)
	}
	for _, want := range []string{"Which one?", "a — Use A", "• " + report.WithheldLine + " — " + report.WithheldLine} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

// The text is sent when NotifySteeringRequired returns; a stalled file upload
// does not hold the park. An approval, which the topic never announced, stays
// unannounced.
func TestForumQuestion1250_AStalledUploadDoesNotHoldThePark(t *testing.T) {
	var texts, uploads atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "createForumTopic"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_thread_id":42}}`))
		case strings.Contains(r.URL.Path, "sendDocument"):
			uploads.Add(1)
			<-release
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":2}}`))
		default:
			if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), "Waiting for your answer") {
				texts.Add(1)
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
		}
	}))
	defer server.Close()
	defer close(release)
	size := int64(3)
	bot := newTestBotWithForum(t, server, WithForumChatID(-1, 0), WithTelegramThreadRepository(newStubThreadRepo()),
		WithArtifactRepository(&stubArtifactRepo{rows: []*persistence.Artifact{{ID: "a1", Name: "draft.md", SizeBytes: &size,
			ArtifactClass: persistence.ArtifactClassOutput, StoragePath: writeTempArtifact(t, "draft.md", "abc")}}}))
	task := &persistence.Task{ID: "t", Status: persistence.TaskStatusAwaitingInput}

	bot.NotifySteeringRequired(context.Background(), task, string(persistence.TaskStatusAwaitingApproval))
	if texts.Load() != 0 {
		t.Fatal("an approval was posted to the topic")
	}

	returned := make(chan struct{})
	go func() {
		bot.NotifySteeringRequired(context.Background(), task, string(persistence.TaskStatusAwaitingInput))
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatal("the park waited for the upload")
	}
	if texts.Load() != 1 {
		t.Fatalf("%d messages when the notice returned, want the question", texts.Load())
	}
	for deadline := time.Now().Add(10 * time.Second); uploads.Load() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the task's file never followed the question")
		}
	}
}

// A nil bot is a daemon without Telegram.
func TestForumQuestion1250_NilBot(*testing.T) {
	var b *Bot
	b.NotifySteeringRequired(context.Background(), &persistence.Task{ID: "t"}, string(persistence.TaskStatusAwaitingInput))
}

// Telegram refuses a text over 4096 characters, and then nobody sees the
// question. A lead that writes a message and a question gets both shown.
func TestForumQuestion1250_FitsOneMessage(t *testing.T) {
	var opts []string
	for range 60 {
		opts = append(opts, `{"id":"`+strings.Repeat("i", 90)+`","label":"`+strings.Repeat("ž", 400)+`"}`)
	}
	bot := &Bot{taskTextScrub: scrubGHP1250, taskMessageRepo: &stubTaskMessageRepo{openByTask: map[string]*persistence.TaskMessage{
		"t": {ID: "c", TaskID: "t", Content: "I compared them. " + strings.Repeat("long ", 2000),
			Metadata: []byte(`{"question":"Which one? ` + strings.Repeat("more ", 2000) + `","options":[` + strings.Join(opts, ",") + `]}`)},
	}}}
	got := bot.formatTaskEvent(context.Background(), &persistence.Task{ID: "t", Status: persistence.TaskStatusAwaitingInput}, true, strings.Repeat("m", 9000), false)
	if len(got) > 4096 {
		t.Errorf("%d bytes, over Telegram's limit", len(got))
	}
	for _, want := range []string{"I compared them.", "Which one?", "more, on the task page", "Reply in this thread"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
}
