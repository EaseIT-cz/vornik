package steering

// GitHub #1250: a question from a task that web chat started reaches that
// chat. The resolver cannot reach web chat, so the notice was dropped.

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

type webChatSink1250 struct{ keys, texts []string }

func (w *webChatSink1250) DeliverWebChatNotice(_ context.Context, key, text string) error {
	w.keys, w.texts = append(w.keys, key), append(w.texts, text)
	return nil
}

func askWebChat1250(t *testing.T, chatID string, cp *persistence.TaskMessage) *webChatSink1250 {
	t.Helper()
	sink := &webChatSink1250{}
	n := New(fakeAudit{row: &persistence.ChatAuditEntry{ID: "turn", ChatID: chatID}}, fakeResolver{},
		nil, stubCheckpointReader{cp: cp}, "", true, zerolog.Nop())
	n.SetWebChat(func() WebChatSink { return sink }, func(line string) (string, bool) {
		return line, strings.Contains(line, "ghp_")
	})
	tk := task()
	tk.ChatTurnID = turnID("turn")
	n.NotifySteeringRequired(context.Background(), tk, string(persistence.TaskStatusAwaitingInput))
	n.NotifySteeringRequired(context.Background(), tk, string(persistence.TaskStatusAwaitingInput)) // a repeat
	if len(sink.keys) != 1 {
		t.Fatalf("delivered %d times, want 1", len(sink.keys))
	}
	return sink
}

func TestWebChat1250_CarriesTheQuestion(t *testing.T) {
	sink := askWebChat1250(t, "web-chat:operator:cookie", decisionCheckpoint("Which blind type?", "roller", "roman"))
	if sink.keys[0] != "operator:cookie" {
		t.Errorf("history key %q", sink.keys[0])
	}
	for _, want := range []string{"Which blind type?", "1. Roller", "2. Roman", "](/ui/tasks/" + task().ID + "#cp1)"} {
		if !strings.Contains(sink.texts[0], want) {
			t.Errorf("missing %q:\n%s", want, sink.texts[0])
		}
	}
}

func TestWebChat1250_AMemberReadsTheScrubbedView(t *testing.T) {
	cp := decisionCheckpoint("Which one?\nkey ghp_secret", "a", "the ghp_other")
	if got := askWebChat1250(t, "web-chat:member:cookie", cp).texts[0]; strings.Contains(got, "ghp_") || !strings.Contains(got, "Which one?") {
		t.Errorf("a member's view:\n%s", got)
	}
}

// A lead may write a message and a question; the message alone was shown. A
// long message gives way to the question.
func TestNotice1250_ShowsTheMessageAndTheQuestion(t *testing.T) {
	for _, message := range []string{"I compared both.", "I compared both. " + strings.Repeat("long ", 2000)} {
		cp := decisionCheckpoint("", "roller")
		cp.Content = message
		cp.Metadata = []byte(`{"question":"Which blind type?","options":[{"id":"a","label":"Roller"}]}`)
		got := askWebChat1250(t, "web-chat:operator:cookie", cp).texts[0]
		m, q := strings.Index(got, "I compared both."), strings.Index(got, "Which blind type?")
		if m < 0 || q < m || len(got) > composeTextMaxBytes {
			t.Errorf("message at %d, question at %d, %d bytes:\n%.300s", m, q, len(got), got)
		}
	}
}

// GitHub #1250, recheck: a message with an open code fence took the question,
// the options and the link into the code block, and nothing capped the options.
func TestNotice1250_NothingSwallowsTheQuestion(t *testing.T) {
	cp := decisionCheckpoint("", "roller")
	cp.Content = "The log:\n```\n" + strings.Repeat("line\n", 2000)
	cp.Metadata = []byte(`{"question":"Which blind type?","options":[{"id":"a","label":"Roller"}]}`)
	got := askWebChat1250(t, "web-chat:operator:cookie", cp).texts[0]
	before, _, ok := strings.Cut(got, "Which blind type?")
	if !ok || strings.Count(before, "\n```") != 2 || len(got) > composeTextMaxBytes {
		t.Errorf("the fence is open at the question (%d bytes):\n%s", len(got), got[max(0, len(got)-300):])
	}

	labels := make([]string, 80)
	for i := range labels {
		labels[i] = strings.Repeat("ž", 300)
	}
	got = askWebChat1250(t, "web-chat:operator:cookie", decisionCheckpoint("Which one?", labels...)).texts[0]
	for _, want := range []string{"Which one?", "  1. ", "more, on the task page", "](/ui/tasks/"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if len(got) > composeTextMaxBytes {
		t.Errorf("%d bytes, over %d", len(got), composeTextMaxBytes)
	}
}
