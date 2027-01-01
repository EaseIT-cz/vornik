package memory

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
)

// noChoices1459 answers with usage and no choices, or, when free, with neither.
type noChoices1459 struct {
	titlerFakeProvider
	free bool
}

func (p *noChoices1459) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	p.calls.Add(1)
	resp := &chat.ChatResponse{Model: "fake"}
	if !p.free {
		resp.Usage.PromptTokens, resp.Usage.CompletionTokens = 120, 30
	}
	return resp, nil
}

// GitHub #1459: the title, class and summary workers looked for a choice before
// they billed, so an answer without one was paid, tried again and not recorded.
func TestMemoryWorkers_1459_AnAnswerWithoutChoicesIsBilled(t *testing.T) {
	ctx := context.Background()
	workers := map[string]func(chat.Provider, llmspend.Recorder) error{
		"title": func(c chat.Provider, s llmspend.Recorder) error {
			_, err := NewTitler(c, "m", s).Title(ctx, "some text", "proj", "chunk")
			return err
		},
		"class": func(c chat.Provider, s llmspend.Recorder) error {
			_, err := NewClassifier(c, "m", s).Classify(ctx, "some text", "", "", "proj", "chunk")
			return err
		},
		"summary": func(c chat.Provider, s llmspend.Recorder) error {
			_, err := NewNarrativeWriter(c, "m", s).Write(ctx, nil, "some text", "proj")
			return err
		},
	}
	for name, run := range workers {
		for _, free := range []bool{false, true} {
			rec := &fakeUsageRecorder{}
			client := &noChoices1459{free: free}
			if err := run(client, llmspend.New(rec, fixedPricing{}, persistence.TaskLLMUsageSourceMemoryTitler, "test")); err == nil {
				t.Errorf("%s: an answer without choices was accepted", name)
			}
			calls := int(client.calls.Load())
			want := calls
			if free {
				want = 0
			}
			if calls != 2 || len(rec.rows) != want {
				t.Errorf("%s (answer without usage: %v): %d calls left %d rows, want 2 calls and %d rows", name, free, calls, len(rec.rows), want)
			}
		}
	}
}
