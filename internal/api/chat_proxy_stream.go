package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/ctxerr"
)

// errStreamRestarted is the daemon's error for a stream whose provider
// callback rewrote text already sent. An OpenAI client appends every delta,
// so the stream ends instead of handing it a duplicated reply (OpenAI chat
// proxy design §8.2, GitHub #959). It is what telemetry and a recorded
// exchange carry, so a replay surfaces the code the client saw.
var errStreamRestarted = errors.New("stream restarted upstream: the model's output was rewritten after part of it was sent")

const streamRestartedCode = "STREAM_RESTARTED"

// sseStream writes one chat-proxy reply as OpenAI server-sent events. The
// headers go out with the first frame, so an error before any text can
// still get the buffered reply (§8.2).
type sseStream struct {
	w       http.ResponseWriter
	flusher http.Flusher
	id      string
	created int64
	model   string
	usage   bool // stream_options.include_usage: usage:null on every chunk before the usage chunk

	mu        sync.Mutex
	started   bool
	sent      strings.Builder
	restarted bool
	// closed is set, under mu, when the provider call has returned. A
	// callback holds mu for its whole body, write included, so the handler's
	// Lock waits out any callback in flight; every callback after that sees
	// closed and writes nothing. From then on the handler is the only
	// writer, unlocked, and nothing writes to w after ChatCompletions
	// returns.
	closed bool
}

func newSSEStream(w http.ResponseWriter, model string, includeUsage bool) *sseStream {
	f, _ := w.(http.Flusher)
	now := time.Now()
	return &sseStream{w: w, flusher: f, id: fmt.Sprintf("chatcmpl-vornik-%d", now.UnixNano()),
		created: now.Unix(), model: model, usage: includeUsage}
}

// start writes the headers and the role chunk. Callers hold mu, or are the
// handler after it set closed (see closed).
func (st *sseStream) start() {
	if st.started {
		return
	}
	st.started = true
	h := st.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	st.w.WriteHeader(http.StatusOK)
	st.chunk(map[string]any{"role": "assistant"}, nil, nil)
}

// chunk writes one chat.completion.chunk (mu held, or st closed).
func (st *sseStream) chunk(delta map[string]any, finish *string, extra map[string]any) {
	c := map[string]any{
		"id": st.id, "object": "chat.completion.chunk", "created": st.created, "model": st.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	if st.usage {
		c["usage"] = nil
	}
	for k, v := range extra {
		c[k] = v
	}
	st.frame(c)
}

// frame writes one data event and flushes (mu held, or st closed). A write to a
// connection the client closed fails silently: nobody reads it.
func (st *sseStream) frame(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = st.w.Write([]byte("data: "))
	_, _ = st.w.Write(b)
	_, _ = st.w.Write([]byte("\n\n"))
	if st.flusher != nil {
		st.flusher.Flush()
	}
}

// onText is the provider's callback: it sends the new suffix of the
// accumulated text. The same text twice sends nothing; text that does not
// start with what was sent is a rewrite, which cancels the call.
func (st *sseStream) onText(cancel context.CancelFunc) chat.StreamCallback {
	return func(accumulated string) {
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.restarted || st.closed {
			return
		}
		sent := st.sent.String()
		if !strings.HasPrefix(accumulated, sent) {
			st.restarted = true
			cancel()
			return
		}
		delta := accumulated[len(sent):]
		if delta == "" {
			return
		}
		st.start()
		st.sent.WriteString(delta)
		st.chunk(map[string]any{"content": delta}, nil, nil)
	}
}

// streamChatCompletion serves a stream:true request (OpenAI chat proxy
// design §8.2 and §8.3). The prepared call is the buffered path's; only the
// reply differs.
func (s *Server) streamChatCompletion(w http.ResponseWriter, r *http.Request, call *chatProxyCall) {
	req, provider := call.req, call.provider
	model := req.Model
	if model == "" {
		model = provider.Model()
	}
	if s.markCapable(r) {
		// Intent, set before the text exists: markOutput fails open, so a
		// signing or ledger failure can leave the last frame unmarked.
		w.Header().Set("AI-Disclosure", "ai-generated")
	}
	st := newSSEStream(w, model, req.StreamOptions != nil && req.StreamOptions.IncludeUsage)

	// callCtx derives from the request, so a client that goes away stops
	// the provider call; the handler's own cancel stops it on a rewrite.
	callCtx, cancel := context.WithCancel(call.ctx)
	defer cancel()
	start := time.Now()
	s.emitLLMCallStarted(call.ctx, call.executionID, req.Model)
	resp, err := provider.CompleteWithToolsStream(callCtx, req.Messages, req.Tools, st.onText(cancel))

	st.mu.Lock()
	st.closed = true
	restarted := st.restarted
	st.mu.Unlock()
	switch {
	case restarted:
		s.endStreamWithError(w, r, call, st, errStreamRestarted, start)
	case err != nil && r.Context().Err() != nil && ctxerr.Classify(r.Context(), err) == ctxerr.Cancelled:
		// Only the request's own context ending is a client that left: a
		// provider returning a wrapped context.Canceled while the client is
		// still there takes the error path (review 06bd F1, #960).
		s.streamClientGone(r, call, st, err, start)
	case err != nil:
		s.endStreamWithError(w, r, call, st, err, start)
	case resp == nil:
		s.endStreamWithError(w, r, call, st, errNilProviderResponse, start)
	default:
		s.finishStream(r, call, st, resp, start)
	}
}

var errNilProviderResponse = errors.New("provider returned nil response")

// streamTail is the part of the provider's final text the stream has not
// sent: all of it when no callback ran, the rest when the last callback
// came before the end. A final text that does not extend what was sent (a
// provider that trims it) adds nothing and is logged, not treated as a
// rewrite: the client already holds a reply (release audit 2026-11-29,
// review 5364 F3).
func (s *Server) streamTail(sent, final, surface string) string {
	if strings.HasPrefix(final, sent) {
		return final[len(sent):]
	}
	s.logger.Warn().Int("sent_bytes", len(sent)).Int("final_bytes", len(final)).
		Msg(surface + ": the final text does not extend the streamed text; the streamed text stands")
	return ""
}

// endStreamWithError replies to a failed stream: the buffered error envelope
// when no text was sent, else an error frame with the mark over the text
// sent and no [DONE]. Telemetry is the buffered path's for a provider error,
// on a context the client's leaving cannot cancel. st is closed.
func (s *Server) endStreamWithError(w http.ResponseWriter, r *http.Request, call *chatProxyCall, st *sseStream, err error, start time.Time) {
	status, code, msg := providerErrorReply(err)
	switch {
	case errors.Is(err, errStreamRestarted):
		code, msg = streamRestartedCode, "the model's output was rewritten after part of it was sent; retry"
	case errors.Is(err, errNilProviderResponse):
		status, code, msg = http.StatusBadGateway, "PROVIDER_ERROR", "provider returned nil response"
	}
	detached := context.WithoutCancel(call.ctx)
	s.logger.Warn().Err(err).Str("client_model", call.req.Model).Str("code", code).
		Bool("text_sent", st.started).Msg("chat proxy: stream ended with a provider error")
	if !st.started {
		w.Header().Del("AI-Disclosure") // no AI text was sent, so no intent header is owed
		respondError(w, status, code, msg)
	} else {
		f := map[string]any{"error": map[string]any{"code": code, "message": msg}}
		if compact := s.markOutput(detached, r, st.sent.String(), "chat_api"); compact != "" {
			f["ai_generated"] = aiGenerated{Mark: compact}
		}
		st.frame(f)
	}
	if code != "ROUTE_OVERFLOW" && code != "MODEL_UNHEALTHY" {
		s.emitLLMCallFinishedErr(detached, call.executionID, call.req.Model, err, time.Since(start))
	}
	if call.recordExchange {
		s.recordLLMExchange(detached, r, call.executionID, call.req, nil, err, time.Since(start))
	}
}

// streamClientGone handles a client that left mid-stream: not a provider
// error. Nothing more is written, no exchange, usage or audit row; the
// ledger still gets a row over the text sent, and the disconnect counter is
// bumped (§8.2). st is closed.
func (s *Server) streamClientGone(r *http.Request, call *chatProxyCall, st *sseStream, err error, start time.Time) {
	s.logger.Debug().Err(err).Str("client_model", call.req.Model).Int("bytes_sent", st.sent.Len()).
		Msg("chat proxy: stream client went away")
	detached := context.WithoutCancel(call.ctx)
	if st.sent.Len() > 0 {
		_ = s.markOutput(detached, r, st.sent.String(), "chat_api")
	}
	role, model := s.lengthCutoffLabels(call.projectID, r.Header.Get("X-Vornik-Role"), call.provider.Model())
	s.apiMetrics.RecordChatProxyStreamDisconnect(role, model)
	s.emitLLMCallFinishedErr(detached, call.executionID, call.req.Model, err, time.Since(start))
}

// finishStream writes the last chunk (tool calls, finish_reason, the mark),
// the usage chunk when asked, and [DONE], then runs the buffered path's
// telemetry. st is closed.
func (s *Server) finishStream(r *http.Request, call *chatProxyCall, st *sseStream, resp *chat.ChatResponse, start time.Time) {
	if resp.Model == "" {
		resp.Model = call.provider.Model()
	}
	if len(resp.Choices) > 0 {
		resp.Usage.ReasoningBytes = len(resp.Choices[0].Message.ReasoningContent)
	}
	st.start()
	if tail := s.streamTail(st.sent.String(), chatResponseText(resp), "chat proxy"); tail != "" {
		st.sent.WriteString(tail)
		st.chunk(map[string]any{"content": tail}, nil, nil)
	}
	finish := "stop"
	delta := map[string]any{}
	if len(resp.Choices) > 0 {
		c := resp.Choices[0]
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		if len(c.Message.ToolCalls) > 0 {
			calls := make([]map[string]any, 0, len(c.Message.ToolCalls))
			for i, tc := range c.Message.ToolCalls {
				calls = append(calls, map[string]any{"index": i, "id": tc.ID, "type": tc.Type,
					"function": map[string]any{"name": tc.Function.Name, "arguments": tc.Function.Arguments}})
			}
			delta["tool_calls"] = calls
		}
	}
	if finish == "length" {
		role, model := s.lengthCutoffLabels(call.projectID, r.Header.Get("X-Vornik-Role"), call.provider.Model())
		s.apiMetrics.RecordChatProxyLengthCutoff(role, model)
	}
	_, _, _ = s.observeContextTier(call.projectID, resp)
	var extra map[string]any
	// Detached: a provider can finish after the client left (§8.2), and the
	// mark's ledger row must land with the spend it accompanies.
	if compact := s.markOutput(context.WithoutCancel(call.ctx), r, st.sent.String(), "chat_api"); compact != "" {
		extra = map[string]any{"ai_generated": aiGenerated{Mark: compact}}
	}
	st.chunk(delta, &finish, extra)
	if st.usage {
		st.frame(map[string]any{"id": st.id, "object": "chat.completion.chunk", "created": st.created,
			"model": st.model, "choices": []any{}, "usage": resp.Usage})
	}
	_, _ = st.w.Write([]byte("data: [DONE]\n\n"))
	if st.flusher != nil {
		st.flusher.Flush()
	}

	telemetryCtx := context.WithoutCancel(call.ctx)
	cost := s.computeChatCallCost(call.req.Model, resp)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error().Interface("panic", rec).Msg("chat proxy: stream telemetry goroutine panicked")
			}
		}()
		s.recordChatAPIUsage(telemetryCtx, r, call.req.Model, resp)
		s.recordChatAPIAudit(telemetryCtx, r, start, call.req.Model, call.req.Messages, resp, cost)
		s.emitLLMCallFinished(telemetryCtx, call.executionID, call.req.Model, resp, time.Since(start))
		if call.recordExchange {
			s.recordLLMExchange(telemetryCtx, r, call.executionID, call.req, resp, nil, time.Since(start))
		}
	}()
}
