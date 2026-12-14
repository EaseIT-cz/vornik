package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1053 (found 2026-12-07 in production: a community comparison on CE
// 2026.12.2): probe-model sent max_tokens 4, which a Bedrock reasoning model
// behind a gateway refuses with HTTP 400 (16 answered "length", 64 "stop"),
// and the refusal read as "the endpoint cannot serve the model".
func stubMaxTokensFloor1053(t *testing.T, floor int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = w.Write([]byte(`{"data":[{"id":"bedrock-reasoner"}]}`))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var req struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.MaxTokens < floor {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"BedrockException - The provided request is not valid"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"model":"` + req.Model + `","choices":[{"finish_reason":"stop"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestProbeModel1053_AReasoningModelThatRefusesTinyCapsPasses(t *testing.T) {
	srv := stubMaxTokensFloor1053(t, 16)
	defer srv.Close()
	if err := probeModel(context.Background(), srv.Client(), srv.URL+"/v1", "", "bedrock-reasoner"); err != nil {
		t.Fatalf("a model that refuses max_tokens below 16 must pass the probe: %v", err)
	}
}

func TestProbeModel1053_ARefusedCompletionSaysTheListingPassed(t *testing.T) {
	srv := stubMaxTokensFloor1053(t, 1<<20) // refuses every completion
	defer srv.Close()
	err := probeModel(context.Background(), srv.Client(), srv.URL+"/v1", "", "bedrock-reasoner")
	if err == nil {
		t.Fatal("a refused completion must fail the probe")
	}
	for _, want := range []string{"lists \"bedrock-reasoner\"", "without it", "HTTP 400", "BedrockException"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err, want)
		}
	}
}

// Review 83d7 F3: a model that refuses the max_tokens parameter itself (it
// takes max_completion_tokens) passes on the retry without it.
func TestProbeModel1053_AModelThatRefusesMaxTokensItselfPasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"o-reasoner"}]}`))
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if _, has := req["max_tokens"]; has {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"max_tokens is not supported with this model; use max_completion_tokens"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"o-reasoner"}`))
	}))
	defer srv.Close()
	if err := probeModel(context.Background(), srv.Client(), srv.URL+"/v1", "", "o-reasoner"); err != nil {
		t.Fatalf("a model that refuses max_tokens itself must pass on the retry: %v", err)
	}
}
