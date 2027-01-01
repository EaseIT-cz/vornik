package onboarding

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// shortenServer answers like an OpenAI-compatible endpoint whose model makes
// 2560-dimension vectors, and records the `dimensions` of each request.
// onDimensions answers a request that carries the field.
func shortenServer(t *testing.T, asked *[]int, onDimensions func(w http.ResponseWriter, dims int)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Dimensions int `json:"dimensions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		*asked = append(*asked, body.Dimensions)
		if body.Dimensions == 0 {
			writeVector(w, 2560)
			return
		}
		onDimensions(w, body.Dimensions)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func writeVector(w http.ResponseWriter, width int) {
	_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"index": 0, "embedding": make([]float32, width)}}})
}

func honours(w http.ResponseWriter, dims int) { writeVector(w, dims) }
func ignores(w http.ResponseWriter, _ int)    { writeVector(w, 2560) }
func status(code int) func(http.ResponseWriter, int) {
	return func(w http.ResponseWriter, _ int) { w.WriteHeader(code) }
}

// GitHub #1191 (production, 2026-12-20): setup had no way to use a model wider
// than the column. Through the real embedder: a model that can shorten passes
// and setup says so; every other one stays refused.
func TestMemoryValidator1191_AsksAWideModelForTheColumnWidth(t *testing.T) {
	for name, tc := range map[string]struct {
		model        string
		may          bool
		declared     int
		onDimensions func(http.ResponseWriter, int)
		asked        string // the `dimensions` of each probe, 0 for none
		shortened    bool
		says         string
	}{
		"can shorten":                {"qwen3-embedding:4b", true, 0, honours, "[0 1024]", true, "shortened from 2560 to 1024"},
		"can shorten, 1024 declared": {"qwen3-embedding:4b", true, 1024, honours, "[0 1024]", true, "shortened from 2560 to 1024"},
		// An install from before the setting saved the model's own width, and
		// setup fills it in again (review 2026-12-24 B1).
		"can shorten, own width declared":    {"qwen3-embedding:4b", true, 2560, honours, "[0 1024]", true, "shortened from 2560 to 1024"},
		"cannot, own width declared":         {"qwen3-embedding:4b", true, 2560, ignores, "[0 1024]", false, "do not fit"},
		"not documented, width declared":     {"e5-mistral-7b", true, 2560, honours, "[]", false, "do not fit"},
		"caller cannot save, width declared": {"qwen3-embedding:4b", false, 2560, honours, "[]", false, "memory.embedding_shorten to true"},
		"server ignores the field":           {"qwen3-embedding:4b", true, 0, ignores, "[0 1024]", false, "do not fit"},
		"server refuses the field":           {"qwen3-embedding:4b", true, 0, status(http.StatusBadRequest), "[0 1024]", false, "do not fit"},
		// Not settled is said, never reported as "cannot".
		"server fails the second time": {"qwen3-embedding:4b", true, 0, status(http.StatusServiceUnavailable), "[0 1024]", false, "Test again"},
		"key refused the second time":  {"qwen3-embedding:4b", true, 0, status(http.StatusForbidden), "[0 1024]", false, "Test again"},
		// Ollama cuts every model's vectors when asked, also a model that was
		// never trained for it (measured 2026-12-23), so the answer proves
		// nothing about a model whose maker does not document it.
		"not documented to shorten": {"e5-mistral-7b", true, 0, honours, "[0]", false, "do not fit"},
		"caller cannot save it":     {"qwen3-embedding:4b", false, 0, honours, "[0]", false, "do not fit"},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []int
			url := shortenServer(t, &asked, tc.onDimensions)
			res := NewMemoryValidator().WithColumnWidth(column1024).Validate(context.Background(), MemoryConfigProposal{
				Enabled: true, EmbeddingEndpoint: url, EmbeddingModel: tc.model, EmbeddingDimension: tc.declared, MayShorten: tc.may,
			})
			if fmt.Sprint(asked) != tc.asked {
				t.Errorf("asked for %v, want %s", asked, tc.asked)
			}
			if res.EmbeddingOK != tc.shortened || res.Shortened != tc.shortened {
				t.Errorf("ok=%v shortened=%v, want both %v", res.EmbeddingOK, res.Shortened, tc.shortened)
			}
			if tc.shortened && res.ReturnedDimension != 1024 {
				t.Errorf("returned dimension = %d, want the one to save, 1024", res.ReturnedDimension)
			}
			if len(res.Failures) != 1 || !strings.Contains(res.Failures[0].Message+" "+res.Failures[0].Remediation, tc.says) {
				t.Errorf("failures = %+v, want one that says %q", res.Failures, tc.says)
			}
			if !tc.shortened && res.Failures[0].Name != FailureEmbeddingWidth {
				t.Errorf("failure = %s, want the unchanged refusal", res.Failures[0].Name)
			}
		})
	}
}

// A vector narrower than the column cannot be lengthened: no second probe.
func TestMemoryValidator1191_DoesNotAskANarrowModel(t *testing.T) {
	res, asked := validateWidth(MemoryConfigProposal{Enabled: true, EmbeddingEndpoint: "http://e/v1", EmbeddingModel: "qwen3-embedding", MayShorten: true}, 768, true, column1024)
	if res.EmbeddingOK || len(asked) != 1 {
		t.Fatalf("asked %v, result %+v; want one probe and a refusal", asked, res)
	}
}

// A provider that is down does not make a saved width of 2560 fit: the refusal
// stands beside the outage, so force cannot save it.
func TestMemoryValidator1191_AnOutageDoesNotPassAWidthThatDoesNotFit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	res := NewMemoryValidator().WithColumnWidth(column1024).Validate(context.Background(), MemoryConfigProposal{
		Enabled: true, EmbeddingEndpoint: srv.URL, EmbeddingModel: "qwen3-embedding:4b", EmbeddingDimension: 2560, MayShorten: true,
	})
	if len(res.Failures) != 2 || res.Failures[0].Name != "embedding_unreachable" || !strings.Contains(widthFailure(res), "Test again") {
		t.Fatalf("failures = %+v, want the outage and the width", res.Failures)
	}
}

// The health check sends one request, the one the running daemon sends.
func TestMemoryValidator1191_ChecksTheRunningSettingWithOneRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		shorten  bool
		declared int
		asked    string
		ok       bool
	}{
		"shortens":                     {true, 1024, "[1024]", true},
		"shortens, no dimension":       {true, 0, "[1024]", true},
		"full width, does not fit":     {false, 1024, "[0]", false},
		"shortens to a width too wide": {true, 2560, "[]", false},
	} {
		var asked []int
		res := NewMemoryValidator().WithColumnWidth(column1024).Validate(context.Background(), MemoryConfigProposal{
			Enabled: true, EmbeddingEndpoint: shortenServer(t, &asked, honours), EmbeddingModel: "qwen3-embedding:4b", EmbeddingDimension: tc.declared, Shortening: tc.shorten,
		})
		if fmt.Sprint(asked) != tc.asked || res.EmbeddingOK != tc.ok {
			t.Errorf("%s: asked %v, result %+v; want %s and ok=%v", name, asked, res, tc.asked, tc.ok)
		}
	}
}
