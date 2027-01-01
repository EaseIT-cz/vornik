// Failure-path coverage for the chat proxies. These tests pin the
// contract that a client ALWAYS gets a well-formed terminal frame —
// never a hang on a half-open stream and never a bare 500 with an
// empty/opaque body. They focus on the gaps the existing
// chat_proxy_test.go / chat_endpoints_coverage_test.go suites leave:
//
//   - the streaming error frame's truncateOllamaErr (240-char) cap
//     and "error: " prefix on /api/chat and /api/generate,
//   - that the streaming error frame is the SOLE terminal frame (no
//     stray content delta precedes a provider-pre-flight failure),
//   - that every non-stream failure mode (no provider, empty
//     messages, malformed JSON, oversized body, provider error,
//     nil response) decodes into the canonical {error:{code,message}}
//     envelope with a non-empty code/message and a non-500 status.
//
// Reuses the package helpers (streamingStub, openaiStub, NewServer /
// WithChatProvider). New helpers/types are prefixed "ee" per the
// file-ownership rule.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"

	"github.com/rs/zerolog"
)

// eeDecodeErrorEnvelope decodes the canonical respondError body
// shape ({"error":{"code","message"}}). Fails the test if the body
// isn't valid JSON in that shape — a bare/empty 500 body would not
// decode, which is exactly the regression these tests guard against.
func eeDecodeErrorEnvelope(t *testing.T, body []byte) (code, message string) {
	t.Helper()
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("error body is not a well-formed envelope: %v — raw=%s", err, string(body))
	}
	return env.Error.Code, env.Error.Message
}

// TestOllamaChat_StreamErrorBeforeText_IsAnHTTPError — when the provider
// fails before any content (the common auth/rate-limit-on-first-call
// case), nothing has been streamed, so the reply is an HTTP error with a
// JSON body, as Ollama's own server answers it (GitHub #960; until then it
// was a 200 stream holding one done:true frame). The provider's text stays
// in the daemon log (#667).
func TestOllamaChat_StreamErrorBeforeText_IsAnHTTPError(t *testing.T) {
	stub := &streamingStub{model: "stub", err: errors.New("boom on first token")}
	s := NewServer(WithChatProvider(stub), WithLogger(zerolog.Nop()))
	body := bytes.NewBufferString(`{"messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", body)
	rr := httptest.NewRecorder()
	s.OllamaChat(rr, asModelCaller(req))
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); strings.Contains(ct, "ndjson") {
		t.Errorf("Content-Type = %q: nothing was streamed", ct)
	}
	if !strings.Contains(rr.Body.String(), "PROVIDER_ERROR") || strings.Contains(rr.Body.String(), "boom on first token") {
		t.Errorf("body %s: want the class code, not the provider's text", rr.Body.String())
	}
}

// ollamaErrorLineOf returns the last NDJSON line's "error" and whether it
// carries done.
func ollamaErrorLineOf(t *testing.T, body string) (string, bool) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(body), "\n")
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatalf("last line %q: %v", lines[len(lines)-1], err)
	}
	msg, _ := last["error"].(string)
	_, done := last["done"]
	return msg, done
}

// checkOllamaErrorCut pins the 240-byte cut (truncateOllamaErr) of a
// mid-stream error line: the leading code kept, the long text cut.
func checkOllamaErrorCut(t *testing.T, msg, longErr string) {
	t.Helper()
	if !strings.HasPrefix(msg, "MODEL_UNHEALTHY: ") {
		t.Errorf("the cut must keep the leading code, got %q", msg[:min(40, len(msg))])
	}
	if strings.Contains(msg, longErr) || !strings.HasSuffix(msg, "…") {
		t.Errorf("the %d-byte text was not cut: tail %q", len(longErr), eeTail(msg))
	}
	if n := len(strings.TrimSuffix(msg, "…")); n != 240 {
		t.Errorf("cut payload = %d bytes, want 240 (truncateOllamaErr cap)", n)
	}
}

// TestOllamaChat_StreamErrorLine_TruncatesLongError — a mid-stream error
// line routes its message through truncateOllamaErr (240 bytes) so a long
// error does not blow up Open WebUI's inline rendering, and carries no done
// (GitHub #960). Since #667 only daemon-built text reaches it, so the long
// text is an open-circuit error for a 1000-byte model name.
func TestOllamaChat_StreamErrorLine_TruncatesLongError(t *testing.T) {
	longErr := strings.Repeat("z", 1000)
	stub := &sseStub{model: "stub", texts: []string{"some text"}, err: &chat.ModelUnhealthyError{Route: "r", Model: longErr, State: "open"}}
	s := NewServer(WithChatProvider(stub), WithLogger(zerolog.Nop()))
	body := bytes.NewBufferString(`{"messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", body)
	rr := httptest.NewRecorder()
	s.OllamaChat(rr, asModelCaller(req))
	msg, done := ollamaErrorLineOf(t, rr.Body.String())
	if done {
		t.Error("the error line carries done: a client reading done would take a cut stream as finished")
	}
	checkOllamaErrorCut(t, msg, longErr)
}

// TestOllamaGenerate_StreamErrorLine_TruncatesLongError — the same on
// /api/generate, which shares the stream writer since #960.
func TestOllamaGenerate_StreamErrorLine_TruncatesLongError(t *testing.T) {
	longErr := strings.Repeat("q", 1000)
	stub := &sseStub{model: "stub", texts: []string{"some text"}, err: &chat.ModelUnhealthyError{Route: "r", Model: longErr, State: "open"}}
	s := NewServer(WithChatProvider(stub), WithLogger(zerolog.Nop()))
	body := bytes.NewBufferString(`{"prompt":"hi"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/generate", body)
	rr := httptest.NewRecorder()
	s.OllamaGenerate(rr, asModelCaller(req))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (text was streamed before the error)", rr.Code)
	}
	msg, done := ollamaErrorLineOf(t, rr.Body.String())
	if done {
		t.Error("the generate error line carries done")
	}
	checkOllamaErrorCut(t, msg, longErr)
}

// TestOllamaChat_FailureModes_ReturnWellFormedEnvelope walks the
// non-stream failure surface of /api/chat and asserts each one lands
// as the canonical {error:{code,message}} envelope with a non-empty
// code + message and a 4xx/502 status — never a bare 500 and never an
// empty body. Table-driven so a new failure mode is one row away.
func TestOllamaChat_FailureModes_ReturnWellFormedEnvelope(t *testing.T) {
	type tcase struct {
		name        string
		provider    bool // wire a chat provider?
		providerErr error
		nilResp     bool
		body        string
		wantStatus  int
		wantCode    string
	}
	cases := []tcase{
		{
			name:       "no_provider_503",
			provider:   false,
			body:       `{"stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "CHAT_NOT_CONFIGURED",
		},
		{
			name:       "malformed_json_400",
			provider:   true,
			body:       `{"messages":[`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_JSON",
		},
		{
			name:       "empty_messages_400",
			provider:   true,
			body:       `{"stream":false,"messages":[]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "EMPTY_MESSAGES",
		},
		{
			name:        "provider_error_502",
			provider:    true,
			providerErr: errors.New("upstream exploded"),
			body:        `{"stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "PROVIDER_ERROR",
		},
		{
			name:       "nil_response_502",
			provider:   true,
			nilResp:    true,
			body:       `{"stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus: http.StatusBadGateway,
			wantCode:   "PROVIDER_ERROR",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var s *Server
			if tc.provider {
				stub := &streamingStub{model: "stub", err: tc.providerErr}
				if !tc.nilResp && tc.providerErr == nil {
					stub.finalResp = buildOllamaOKResponse("stub", "ok")
				}
				s = NewServer(WithChatProvider(stub), WithLogger(zerolog.Nop()))
			} else {
				s = NewServer(WithLogger(zerolog.Nop()))
			}
			req := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewBufferString(tc.body))
			rr := httptest.NewRecorder()
			s.OllamaChat(rr, asModelCaller(req))

			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d — body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if rr.Code == http.StatusInternalServerError {
				t.Fatal("must never return a bare 500 for a routed failure mode")
			}
			code, msg := eeDecodeErrorEnvelope(t, rr.Body.Bytes())
			if code != tc.wantCode {
				t.Errorf("error.code = %q, want %q", code, tc.wantCode)
			}
			if msg == "" {
				t.Error("error.message must be non-empty so the client can render a reason")
			}
		})
	}
}

// TestChatProxy_FailureModes_ReturnWellFormedEnvelope is the
// /v1/chat/completions counterpart. Same contract: every failure
// mode is a typed envelope, never a bare 500. Also pins the
// 2026-05-29 sanitization rule on the provider-error path (raw
// upstream text must NOT leak to the wire) at the envelope level.
func TestChatProxy_FailureModes_ReturnWellFormedEnvelope(t *testing.T) {
	const secretErr = "upstream said: api_key=sk-leak-me"
	type tcase struct {
		name        string
		provider    bool
		providerErr error
		nilResp     bool
		oversize    bool
		body        string
		wantStatus  int
		wantCode    string
		forbidLeak  string // substring that must NOT appear in the body
	}
	cases := []tcase{
		{
			name:       "no_provider_503",
			provider:   false,
			body:       `{"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "CHAT_NOT_CONFIGURED",
		},
		{
			name:       "malformed_json_400",
			provider:   true,
			body:       `{"messages":[`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_JSON",
		},
		{
			name:       "empty_messages_400",
			provider:   true,
			body:       `{"messages":[]}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "EMPTY_MESSAGES",
		},
		{
			// Since #959 stream:true is served as SSE; an error before any
			// text still gets this envelope, sanitized (chat proxy design §8.2).
			name:        "stream_provider_error_before_text_502_sanitized",
			provider:    true,
			providerErr: errors.New(secretErr),
			body:        `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "PROVIDER_ERROR",
			forbidLeak:  "sk-leak-me",
		},
		{
			name:        "provider_error_502_sanitized",
			provider:    true,
			providerErr: errors.New(secretErr),
			body:        `{"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "PROVIDER_ERROR",
			forbidLeak:  "sk-leak-me",
		},
		{
			name:       "nil_response_502",
			provider:   true,
			nilResp:    true,
			body:       `{"messages":[{"role":"user","content":"hi"}]}`,
			wantStatus: http.StatusBadGateway,
			wantCode:   "PROVIDER_ERROR",
		},
		{
			name:       "oversized_body_413",
			provider:   true,
			oversize:   true,
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCode:   "BODY_TOO_LARGE",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var s *Server
			if tc.provider {
				stub := &streamingStub{model: "stub", err: tc.providerErr}
				if !tc.nilResp && tc.providerErr == nil {
					stub.finalResp = buildOllamaOKResponse("stub", "ok")
				}
				s = NewServer(WithChatProvider(stub), WithLogger(zerolog.Nop()))
			} else {
				s = NewServer(WithLogger(zerolog.Nop()))
			}

			var reqBody *bytes.Reader
			if tc.oversize {
				// One byte over the cap: a valid-ish JSON wrapper around
				// a huge string so the size check fires before the JSON
				// decode would.
				filler := bytes.Repeat([]byte{'a'}, maxChatProxyBodyBytes+1)
				reqBody = bytes.NewReader(filler)
			} else {
				reqBody = bytes.NewReader([]byte(tc.body))
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", reqBody)
			rr := httptest.NewRecorder()
			s.ChatCompletions(rr, asModelCaller(req))

			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d — body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if rr.Code == http.StatusInternalServerError {
				t.Fatal("must never return a bare 500 for a routed failure mode")
			}
			code, msg := eeDecodeErrorEnvelope(t, rr.Body.Bytes())
			if code != tc.wantCode {
				t.Errorf("error.code = %q, want %q", code, tc.wantCode)
			}
			if msg == "" {
				t.Error("error.message must be non-empty")
			}
			if tc.forbidLeak != "" && strings.Contains(rr.Body.String(), tc.forbidLeak) {
				t.Errorf("sanitization breach: raw upstream substring %q leaked into the wire envelope", tc.forbidLeak)
			}
		})
	}
}

// tail returns the last few characters of s for diagnostic output,
// safe on short/multibyte strings.
func eeTail(s string) string {
	r := []rune(s)
	if len(r) <= 6 {
		return s
	}
	return string(r[len(r)-6:])
}
