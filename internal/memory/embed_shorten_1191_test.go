package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// GitHub #1191: a model with 2560-dimension vectors stored nothing in the 1024
// column. With shortening on, the request asks for the column's width; with it
// off, no existing install starts sending a field its server may refuse.
func TestEmbed1191_SendsDimensionsOnlyWhenShortening(t *testing.T) {
	for name, tc := range map[string]struct {
		shorten bool
		dim     int
		want    any
	}{
		"on":                      {true, 1024, float64(1024)},
		"off":                     {false, 1024, nil},
		"on, but no width to ask": {true, 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&body)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"index": 0, "embedding": make([]float32, 1024)}}})
			}))
			defer srv.Close()
			e := NewEmbedder(Config{EmbeddingEndpoint: srv.URL, EmbeddingModel: "qwen3-embedding:4b", EmbeddingDimension: tc.dim, EmbeddingShorten: tc.shorten})
			if _, err := e.EmbedQuery(context.Background(), EmbedScope{CallSite: EmbedCallSiteInfraProbe}, "q"); err != nil {
				t.Fatal(err)
			}
			if body["dimensions"] != tc.want {
				t.Fatalf("dimensions = %v, want %v", body["dimensions"], tc.want)
			}
		})
	}
}

func TestDocumentedShortening1191(t *testing.T) {
	for model, want := range map[string]bool{
		"qwen3-embedding:4b":              true,
		"Qwen/Qwen3-Embedding-8B":         true,
		"openai/text-embedding-3-large":   true,
		"text-embedding-ada-002":          false, // fixed at 1536
		"e5-mistral-7b-instruct":          false,
		"someone/not-qwen3-embedding-mix": false,
		"":                                false,
	} {
		if got := DocumentedShortening(model); got != want {
			t.Errorf("%q = %v, want %v", model, got, want)
		}
	}
}

// The start log and setup give the same way out (review 2026-12-24 B1): a
// model that can shorten is not told only to go away.
func TestRefuseWidth1191_NamesShorteningForAModelThatHasIt(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{{"", "qwen3-embedding:4b", true}, {"", "e5-mistral-7b", false}, {"bedrock", "qwen3-embedding:4b", false}} {
		var log bytes.Buffer
		e := &Embedder{cfg: Config{EmbeddingProvider: tc.provider, EmbeddingEndpoint: "http://e/v1", EmbeddingModel: tc.model, EmbeddingDimension: 2560, BedrockRegion: "eu-central-1"}}
		e.refuseWidth(1024, zerolog.New(&log))
		if !strings.Contains(log.String(), "Use a model that returns 1024") || strings.Contains(log.String(), "memory.embedding_shorten to true") != tc.want {
			t.Errorf("%s %s: %s", tc.provider, tc.model, log.String())
		}
	}
}
