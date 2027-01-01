package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// Production, 2026-12-23 (GitHub #1252): Ollama Cloud answered 429 "you have
// reached your session usage limit" for 42 minutes and the circuit probed it
// again every 30 seconds. Each row runs a real client against an HTTP server
// that refuses, behind the health gate, and reads when the next call gets out.
func TestUsageLimit1252_TheCircuitWaitsAsLongAsTheLimitSays(t *testing.T) {
	now := time.Now()
	codexAuth := writeCodexAuth(t, t.TempDir(), "chatgpt", codexAuthToken{
		IDToken:      buildCodexJWT(t, "acct-1", now.Add(time.Hour)),
		AccessToken:  buildCodexJWT(t, "acct-1", now.Add(time.Hour)),
		RefreshToken: "rt", AccountID: "acct-1",
	})
	openAICompat := func(url string) Provider { return NewClient(url, "k", "m") }
	anthropic := func(url string) Provider { return NewAnthropicClient(url, "k", "m") }
	codex := func(url string) Provider {
		c := NewCodexSubscriptionClient("m", WithCodexSubscriptionAuthPath(codexAuth))
		c.responsesURL = url
		return c
	}
	const ollama = `{"error":"you have reached your session usage limit, upgrade for higher limits"}`
	for _, tc := range []struct {
		name       string
		client     func(url string) Provider
		stream     bool
		status     int
		retryAfter string
		body       string
		want       time.Duration
	}{
		{"usage limit, no reset time", openAICompat, true, 429, "", ollama, 5 * time.Minute},
		{"usage limit with a reset time, stream", openAICompat, true, 429, "1200", ollama, 20 * time.Minute},
		{"usage limit with a reset time, buffered", openAICompat, false, 429, "1200", ollama, 20 * time.Minute},
		{"a reset hours away is bounded", openAICompat, false, 429, "18000", ollama, time.Hour},
		{"short rate limit", openAICompat, true, 429, "", `{"error":{"message":"rate limit exceeded"}}`, 30 * time.Second},
		{"a short hint never shortens the cooldown", openAICompat, true, 429, "2", `{"error":{"message":"rate limit exceeded"}}`, 30 * time.Second},
		{"an outage", openAICompat, true, 503, "1200", `{"error":{"message":"down"}}`, 30 * time.Second},
		{"anthropic", anthropic, false, 429, "1200", `{"type":"error","error":{"type":"rate_limit_error","message":"x"}}`, 20 * time.Minute},
		{"codex, reset in the body", codex, false, 429, "",
			fmt.Sprintf(`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_at":%d}}`, now.Add(20*time.Minute).Unix()), 20 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			clk := &clock{t: now}
			gate := newGate(tc.client(srv.URL), testCfg(), clk.now)
			call := func() error {
				msgs := []Message{{Role: "user", Content: "hi"}}
				if tc.stream {
					_, err := gate.CompleteWithToolsStream(context.Background(), msgs, nil, func(string) {})
					return err
				}
				_, err := gate.Complete(context.Background(), msgs)
				return err
			}
			for i := 0; i < testCfg().MinSamples; i++ {
				if err := call(); err == nil || IsModelUnhealthy(err) {
					t.Fatalf("setup: call %d: %v", i, err)
				}
			}
			var rejected *ModelUnhealthyError
			if err := call(); !errors.As(err, &rejected) {
				t.Fatalf("the circuit must be open, got %v", err)
			}
			// Codex states the reset as a clock time in whole seconds.
			if d := rejected.RetryAt.Sub(now) - tc.want; d < -5*time.Second || d > time.Second {
				t.Fatalf("next try in %v, want %v", rejected.RetryAt.Sub(now), tc.want)
			}
			if !strings.Contains(rejected.Error(), "next try at "+rejected.RetryAt.Format(time.RFC3339)) {
				t.Fatalf("the reject does not say when: %s", rejected)
			}
			before := calls.Load()
			clk.add(tc.want - 10*time.Second)
			if err := call(); !IsModelUnhealthy(err) || calls.Load() != before {
				t.Fatalf("a call left before the hold ended: %v", err)
			}
			clk.add(11 * time.Second)
			if err := call(); IsModelUnhealthy(err) || calls.Load() == before {
				t.Fatalf("the hold is over, a probe must go out: %v", err)
			}
		})
	}
}

// A probe that fails for another reason goes back to the ordinary cooldown.
func TestUsageLimit1252_TheHoldFollowsTheLastFailure(t *testing.T) {
	clk := &clock{t: time.Now()}
	b := NewBreaker(testCfg(), clk.now)
	limit := errors.New("gateway error 429: you have reached your weekly usage limit")
	for i := 0; i < testCfg().MinSamples; i++ {
		b.RecordErr(limit, false)
	}
	clk.add(5 * time.Minute)
	if _, probe, _ := b.Allow(); !probe {
		t.Fatal("setup: five minutes passed, this call is the probe")
	}
	b.RecordErr(&GatewayError{Status: 503}, true)
	if at, _ := b.HalfOpenAt(); !at.Equal(clk.now().Add(30 * time.Second)) {
		t.Fatalf("next try in %v, want 30s", at.Sub(clk.now()))
	}
}

func TestIsUsageLimit1252(t *testing.T) {
	for text, want := range map[string]bool{
		"you have reached your session usage limit":                         true,
		"UPSTREAM_RATE_LIMITED: ... its usage limit is reached":             true,
		"insufficient_quota":                                                true,
		"ThrottlingException: Too many tokens per day, please wait":         true,
		"rate limit exceeded":                                               false,
		"Quota exceeded for requests per minute per region":                 false,
		"ThrottlingException: Too many requests, please wait":               false,
		"UPSTREAM_RATE_LIMITED: refused the call for a usage or rate limit": false,
	} {
		if got := IsUsageLimit(errors.New(text)); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// Production, same hour: Bedrock charged 16384 output tokens of encrypted
// thinking, and the reply said "20 bytes" of reasoning, tokens "unknown".
func TestBedrock1252_AReplyOfOnlyThinkingCountsItsTokensAsReasoning(t *testing.T) {
	hidden := &bedrocktypes.ContentBlockMemberReasoningContent{
		Value: &bedrocktypes.ReasoningContentBlockMemberRedactedContent{Value: []byte{1, 2}}}
	usage := &bedrocktypes.TokenUsage{InputTokens: aws.Int32(4), OutputTokens: aws.Int32(16384), TotalTokens: aws.Int32(16388)}
	buffered := func(blocks ...bedrocktypes.ContentBlock) *ChatResponse {
		return bedrockOutputToChatResponse(&bedrocktypes.ConverseOutputMemberMessage{
			Value: bedrocktypes.Message{Content: blocks}}, "m", bedrocktypes.StopReasonMaxTokens, usage, "")
	}
	streamed := func(deltas ...bedrocktypes.ContentBlockDelta) *ChatResponse {
		events := make(bedrockEvents1236, len(deltas)+2)
		for i, d := range deltas {
			events <- &bedrocktypes.ConverseStreamOutputMemberContentBlockDelta{Value: bedrocktypes.ContentBlockDeltaEvent{
				ContentBlockIndex: aws.Int32(int32(i)), Delta: d}} //nolint:gosec // a test index
		}
		events <- &bedrocktypes.ConverseStreamOutputMemberMessageStop{Value: bedrocktypes.MessageStopEvent{StopReason: bedrocktypes.StopReasonMaxTokens}}
		events <- &bedrocktypes.ConverseStreamOutputMemberMetadata{Value: bedrocktypes.ConverseStreamMetadataEvent{Usage: usage}}
		close(events)
		resp, err := readBedrockStream(bedrockruntime.NewConverseStreamEventStream(
			func(es *bedrockruntime.ConverseStreamEventStream) { es.Reader = events }), "m", nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	hiddenDelta := &bedrocktypes.ContentBlockDeltaMemberReasoningContent{
		Value: &bedrocktypes.ReasoningContentBlockDeltaMemberRedactedContent{Value: []byte{1}}}
	for name, tc := range map[string]struct {
		resp *ChatResponse
		want int // -1: not reported
	}{
		"buffered, only thinking": {buffered(hidden), 16384},
		"streamed, only thinking": {streamed(hiddenDelta), 16384},
		"buffered, with text":     {buffered(hidden, &bedrocktypes.ContentBlockMemberText{Value: "a"}), -1},
		"streamed, with text":     {streamed(hiddenDelta, &bedrocktypes.ContentBlockDeltaMemberText{Value: "a"}), -1},
		"buffered, only text":     {buffered(&bedrocktypes.ContentBlockMemberText{Value: "a"}), -1},
	} {
		got := -1
		if d := tc.resp.Usage.CompletionTokensDetails; d != nil {
			got = d.ReasoningTokens
		}
		if got != tc.want {
			t.Errorf("%s: reasoning tokens %d, want %d", name, got, tc.want)
		}
	}
}
