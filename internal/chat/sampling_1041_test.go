package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

// GitHub #1041 (found 2026-12-06 restarting the qwen4 study on a new engine,
// which would have changed presence_penalty from 0 to 1.5 behind Vornik's
// back): a model's configured sampling is sent on every OpenAI-compatible
// request, buffered and streamed; a field the request sets is kept; a model
// with none configured sends none. Found at: production (operator
// observation). Regression test at: unit, on the wire body. Lower because:
// the body is built in this package.
func TestSampling_SentOnTheWire_1041(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	k := 20
	cfg := map[string]Sampling{"qwen4": {Temperature: f(0), TopP: f(0.8), TopK: &k, PresencePenalty: f(0)}}
	send := func(model string, stream bool) map[string]any {
		var body map[string]any
		srv := captureWireBody(t, func(_ *http.Request, b []byte) { body = decodeWireMap(t, b) })
		defer srv.Close()
		c := NewClient(srv.URL, "k", model, WithSampling(cfg))
		msgs := []Message{{Role: "user", Content: "hi"}}
		var err error
		if stream {
			_, err = c.CompleteWithToolsStream(context.Background(), msgs, nil, nil)
		} else {
			_, err = c.Complete(context.Background(), msgs)
		}
		if err != nil {
			t.Fatalf("%s stream=%v: %v", model, stream, err)
		}
		return body
	}
	for _, stream := range []bool{false, true} {
		b := send("qwen4", stream)
		if v, ok := b["temperature"]; !ok || v != 0.0 {
			t.Errorf("stream=%v: temperature %v (present %v), want 0 sent", stream, v, ok)
		}
		if b["top_p"] != 0.8 || b["top_k"] != 20.0 || b["presence_penalty"] != 0.0 {
			t.Errorf("stream=%v: sampling on the wire %v", stream, b)
		}
		if _, ok := b["min_p"]; ok {
			t.Errorf("stream=%v: min_p sent though not configured", stream)
		}
	}
	other := send("other", false)
	for _, f := range []string{"temperature", "top_p", "top_k", "presence_penalty"} {
		if _, ok := other[f]; ok {
			t.Errorf("a model with no sampling sent %s", f)
		}
	}
}

// A field the caller set is kept; the rest is filled. The lookup is the
// request's model, so a model sent through any client gets its own settings
// (review 612d F2).
func TestSampling_CallerWinsAndRequestModelDecides_1041(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cfg := map[string]Sampling{"qwen4": {Temperature: f(0.7), TopP: f(0.8)}}
	for _, clientModel := range []string{"qwen4", "some-other-default"} {
		c := NewClient("http://unused", "k", clientModel, WithSampling(cfg))
		req := ChatRequest{Model: "qwen4", Temperature: f(0.2)}
		c.prepareRequestForProvider(context.Background(), &req)
		if *req.Temperature != 0.2 || req.TopP == nil || *req.TopP != 0.8 {
			t.Errorf("client %s: temperature %v top_p %v, want the caller's 0.2 and the model's 0.8", clientModel, *req.Temperature, req.TopP)
		}
	}
	// A caller's top_p decodes into the request (the proxy's OpenAI dialect).
	var req ChatRequest
	if err := json.Unmarshal([]byte(`{"model":"qwen4","top_p":0.5,"temperature":0}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.TopP == nil || *req.TopP != 0.5 || req.Temperature == nil || *req.Temperature != 0 {
		t.Fatalf("decoded caller sampling: top_p %v temperature %v", req.TopP, req.Temperature)
	}
}

// The fill copies values: a request's field never aliases the configured
// settings, so changing one request cannot change the next (review fea0 F1).
// A fallback twin reached through WithModel gets its own model's settings,
// because the clone carries the map and the request takes the clone's model.
func TestSampling_NoAliasingAndFallbackTwin_1041(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cfg := map[string]Sampling{"primary": {Temperature: f(0.7)}, "twin": {Temperature: f(0.3)}}
	c := NewClient("http://unused", "k", "primary", WithSampling(cfg))
	req := ChatRequest{Model: "primary"}
	c.prepareRequestForProvider(context.Background(), &req)
	*req.Temperature = 1.9
	if *cfg["primary"].Temperature != 0.7 {
		t.Fatalf("mutating a request changed the configured temperature to %v", *cfg["primary"].Temperature)
	}
	twin := c.WithModel("twin").(*Client)
	treq := ChatRequest{Model: twin.model}
	twin.prepareRequestForProvider(context.Background(), &treq)
	if treq.Temperature == nil || *treq.Temperature != 0.3 {
		t.Fatalf("fallback twin: temperature %v, want the twin's 0.3", treq.Temperature)
	}
}
