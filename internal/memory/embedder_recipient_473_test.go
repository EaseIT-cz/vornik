package memory

// GitHub #473 (GDPR design §4.24): an embedding call sends chunk text to the
// embedding endpoint, which the chat router does not serve, so the embedder
// names that endpoint itself.

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
)

type usageCapture473 struct{ rows []*persistence.TaskLLMUsage }

func (u *usageCapture473) Record(_ context.Context, r *persistence.TaskLLMUsage) error {
	u.rows = append(u.rows, r)
	return nil
}
func (u *usageCapture473) Upsert(_ context.Context, r *persistence.TaskLLMUsage) error {
	u.rows = append(u.rows, r)
	return nil
}

func TestEmbedRecipient473(t *testing.T) {
	cases := []struct {
		cfg  Config
		want string
	}{
		{Config{EmbeddingProvider: "bedrock", BedrockRegion: "eu-central-1", EmbeddingModel: "cohere.embed-v4"}, "bedrock:aws/eu-central-1"},
		{Config{EmbeddingEndpoint: "https://api.openai.com/v1", EmbeddingModel: "text-embedding-3-small"}, "embedding:api.openai.com"},
		{Config{EmbeddingEndpoint: "http://127.0.0.1:11434/v1", EmbeddingModel: "nomic"}, "local"},
	}
	for _, c := range cases {
		repo := &usageCapture473{}
		e := &Embedder{cfg: c.cfg}
		// The router resolver names a chat route; the embedder's own recipient must win.
		e.SetSpend(llmspend.New(repo, nil, "memory_embed", "embedder",
			llmspend.WithRecipients(func(string) string { return "chat-route-wrong" })))
		e.recordEmbedUsage(context.Background(), EmbedScope{ProjectID: "p"}, 10, false)
		if len(repo.rows) != 1 || repo.rows[0].Recipient != c.want {
			t.Errorf("%+v: rows %+v, want recipient %q", c.cfg, repo.rows, c.want)
		}
	}
}
