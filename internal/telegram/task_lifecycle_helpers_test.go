// Package telegram: tests for the pure JSON helpers (taskTitleFromPayload,
// renderInbox, handleInbox). All exercised in isolation — no network, no DB.
package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chatview"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// --- taskTitleFromPayload --------------------------------------------

func TestTaskTitleFromPayload(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		max     int
		want    string
	}{
		{"empty", "", 80, ""},
		{"invalid-json", "{not-json", 80, ""},
		{"no-prompt", `{"context":{}}`, 80, ""},
		{"whitespace-prompt", `{"context":{"prompt":"   "}}`, 80, ""},
		{"short-fits", `{"context":{"prompt":"do the thing"}}`, 80, "do the thing"},
		{"long-gets-truncated", `{"context":{"prompt":"` + strings.Repeat("x", 100) + `"}}`, 20, strings.Repeat("x", 17) + "..."},
		{"max-too-small-no-truncate", `{"context":{"prompt":"long prompt text"}}`, 3, "long prompt text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := taskTitleFromPayload([]byte(tc.payload), tc.max, chatview.View(true, nil))
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// --- taskTitleFromPayload ------------------------------------------------

func TestTaskTitleFromPayload_HappyPath(t *testing.T) {
	payload := []byte(`{"context":{"prompt":"Migrate auth to JWT"}}`)
	if got := taskTitleFromPayload(payload, 80, chatview.View(true, nil)); got != "Migrate auth to JWT" {
		t.Errorf("got %q", got)
	}
}

func TestTaskTitleFromPayload_TruncatesLong(t *testing.T) {
	long := strings.Repeat("a", 100)
	payload, _ := json.Marshal(map[string]any{"context": map[string]string{"prompt": long}})
	got := taskTitleFromPayload(payload, 30, chatview.View(true, nil))
	if len(got) != 30 {
		t.Errorf("len = %d, want 30", len(got))
	}
	if !strings.HasSuffix(got, "...") {
		t.Errorf("truncated title should end with ...; got %q", got)
	}
}

func TestTaskTitleFromPayload_EmptyOrMissing(t *testing.T) {
	if got := taskTitleFromPayload(nil, 80, chatview.View(true, nil)); got != "" {
		t.Errorf("nil payload: got %q", got)
	}
	if got := taskTitleFromPayload([]byte("not json"), 80, chatview.View(true, nil)); got != "" {
		t.Errorf("invalid: got %q", got)
	}
	if got := taskTitleFromPayload([]byte(`{}`), 80, chatview.View(true, nil)); got != "" {
		t.Errorf("empty payload: got %q", got)
	}
	if got := taskTitleFromPayload([]byte(`{"context":{"prompt":"   "}}`), 80, chatview.View(true, nil)); got != "" {
		t.Errorf("whitespace prompt: got %q", got)
	}
}

// --- renderInbox / handleInbox -------------------------------------------

func TestRenderInbox_NoTaskRepo(t *testing.T) {
	b := newBareTestBot(t, BotConfig{Token: "t"})
	out, err := b.renderInbox(context.Background(), 0, 0)
	if err != nil {
		t.Fatalf("renderInbox: %v", err)
	}
	if !strings.Contains(out, "Inbox unavailable") {
		t.Errorf("expected 'Inbox unavailable' fallback; got %q", out)
	}
}

func TestRenderInbox_EmptyList(t *testing.T) {
	repo := &mocks.MockTaskRepository{
		ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) {
			return nil, nil
		},
	}
	b := newBareTestBot(t, BotConfig{Token: "t"})
	WithTaskRepository(repo)(b)

	out, err := b.renderInbox(context.Background(), 0, 0)
	if err != nil {
		t.Fatalf("renderInbox: %v", err)
	}
	if !strings.Contains(out, "📭") {
		t.Errorf("expected empty-state emoji; got %q", out)
	}
}

func TestRenderInbox_PopulatedList(t *testing.T) {
	phase := "review"
	repo := &mocks.MockTaskRepository{
		ListFunc: func(_ context.Context, filter persistence.TaskFilter) ([]*persistence.Task, error) {
			// We expect the filter to scope to AWAITING_INPUT.
			if filter.Status == nil || *filter.Status != persistence.TaskStatusAwaitingInput {
				t.Errorf("filter.Status: got %v, want AWAITING_INPUT", filter.Status)
			}
			payload, _ := json.Marshal(map[string]any{"context": map[string]string{"prompt": "Approve deploy"}})
			return []*persistence.Task{
				{ID: "t-1", Payload: payload, CurrentPhase: &phase},
				{ID: "t-2"},
			}, nil
		},
	}
	b := newBareTestBot(t, BotConfig{Token: "t"})
	WithTaskRepository(repo)(b)
	b.SetTaskTextScrubber(scrubber497(t))

	out, err := b.renderInbox(context.Background(), 0, 0)
	if err != nil {
		t.Fatalf("renderInbox: %v", err)
	}
	if !strings.Contains(out, "Approve deploy") {
		t.Errorf("expected payload prompt in summary; got %q", out)
	}
	if !strings.Contains(out, "t-2") {
		t.Errorf("expected task ID for prompt-less task; got %q", out)
	}
	if !strings.Contains(out, "review") {
		t.Errorf("expected phase tag; got %q", out)
	}
}

func TestHandleInbox_NilBot_ExactWording(t *testing.T) {
	got := handleInbox(context.Background(), nil, 100, 0)
	if got != "Bot unavailable." {
		t.Errorf("nil-bot fallback: got %q", got)
	}
}

func TestHandleInbox_DelegatesToRenderInbox(t *testing.T) {
	b := newBareTestBot(t, BotConfig{Token: "t"})
	got := handleInbox(context.Background(), b, 100, 0)
	if !strings.Contains(got, "Inbox unavailable") {
		t.Errorf("expected delegation to renderInbox; got %q", got)
	}
}

// memTaskMessages is the record of messages about tasks, in memory.
type memTaskMessages map[string]persistence.TaskChatMessage

func (m memTaskMessages) Remember(_ context.Context, r persistence.TaskChatMessage) error {
	m[r.Channel+"|"+r.Chat+"|"+r.MessageID] = r
	return nil
}

func (m memTaskMessages) Get(_ context.Context, channel, chat, messageID string) (*persistence.TaskChatMessage, error) {
	if r, ok := m[channel+"|"+chat+"|"+messageID]; ok {
		return &r, nil
	}
	return nil, persistence.ErrNotFound
}

func (m memTaskMessages) LastInThread(context.Context, string, string, string) (*persistence.TaskChatMessage, error) {
	return nil, persistence.ErrNotFound
}
