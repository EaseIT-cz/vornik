package api

// GitHub #964 (OpenAI chat proxy design §9.1): the chat proxy serves three
// wire dialects over one request path. A dialect decodes its request into
// the chat.ChatRequest the path takes, writes its buffered body and its
// error envelope, and frames its stream; everything between (authorization,
// the cross-project guard, the model override, options, the provider call,
// billing, audit, the recorded exchange and the Art 50 mark) is shared and
// written once.

import (
	"net/http"

	"vornik.io/vornik/internal/chat"
)

// chatDialect is one wire format of the chat proxy.
type chatDialect interface {
	// decode reads and validates the request body (the method, the
	// provider and the size cap are checked before it is called). False
	// when it has replied.
	decode(w http.ResponseWriter, body []byte) (chat.ChatRequest, bool)
	// fit adapts the decoded request to the provider that will serve it, for
	// a part the provider would lose, and returns the provider to call
	// (§9.11).
	fit(p chat.Provider, req *chat.ChatRequest) chat.Provider
	// errorReply writes an error before any reply text, in the dialect's
	// envelope.
	errorReply(w http.ResponseWriter, status int, code, msg string)
	// bufferedBody is the whole reply as one JSON value; mark is nil when
	// the reply is not marked.
	bufferedBody(resp *chat.ChatResponse, mark *aiGenerated) any
	// newStream is the encoder of one streamed reply.
	newStream() streamEncoder
}

// streamEncoder frames one streamed reply. The shared stream (sseStream)
// owns the headers, the lock, the text sent and the rewrite and disconnect
// rules; the encoder writes only the dialect's frames, with st's lock held or
// st closed.
type streamEncoder interface {
	// open writes the frames that start the reply, right after the headers.
	open(st *sseStream)
	// text writes one delta of reply text.
	text(st *sseStream, delta string)
	// finish writes the frames that end a reply that succeeded: tool calls,
	// the finish reason, usage and the mark.
	finish(st *sseStream, resp *chat.ChatResponse, finish string, mark *aiGenerated)
	// fail writes the frame that ends a reply cut by an error after text was
	// sent, with the mark over that text, and no completion frame.
	fail(st *sseStream, code, msg string, mark *aiGenerated)
}

// openAIChatDialect is the chat completions format: the request path of §3
// and the frames of §8.2.
type openAIChatDialect struct{ s *Server }

func (d openAIChatDialect) decode(w http.ResponseWriter, body []byte) (chat.ChatRequest, bool) {
	return d.s.decodeOpenAIChatBody(w, body)
}

func (openAIChatDialect) fit(p chat.Provider, _ *chat.ChatRequest) chat.Provider { return p }

func (openAIChatDialect) errorReply(w http.ResponseWriter, status int, code, msg string) {
	respondError(w, status, code, msg)
}

func (openAIChatDialect) bufferedBody(resp *chat.ChatResponse, mark *aiGenerated) any {
	resp = openAIUsage(resp)
	if mark == nil {
		return resp
	}
	return struct {
		*chat.ChatResponse
		AIGenerated aiGenerated `json:"ai_generated"`
	}{resp, *mark}
}

// openAIUsage is resp with its usage in OpenAI's convention, where
// prompt_tokens is the whole input and the cached part is named inside it. The
// daemon counts them apart (GitHub #1236), so fresh_prompt_tokens says that
// part too: the agent reports it to the ledger. resp itself is not changed.
func openAIUsage(resp *chat.ChatResponse) *chat.ChatResponse {
	out := *resp
	fresh := resp.Usage.PromptTokens
	out.Usage.FreshPromptTokens = &fresh
	out.Usage.PromptTokens = resp.InputTokens()
	out.Usage.PromptTokensDetails.CachedTokens = resp.Usage.CacheReadTokens
	return &out
}

func (openAIChatDialect) newStream() streamEncoder { return &openAIStream{} }

// openAIStream frames chat.completion.chunk events (§8.2).
type openAIStream struct{}

func (openAIStream) open(st *sseStream) { st.chunk(map[string]any{"role": "assistant"}, nil, nil) }

func (openAIStream) text(st *sseStream, delta string) {
	st.chunk(map[string]any{"content": delta}, nil, nil)
}

func (openAIStream) finish(st *sseStream, resp *chat.ChatResponse, finish string, mark *aiGenerated) {
	delta := map[string]any{}
	if len(resp.Choices) > 0 && len(resp.Choices[0].Message.ToolCalls) > 0 {
		calls := make([]map[string]any, 0, len(resp.Choices[0].Message.ToolCalls))
		for i, tc := range resp.Choices[0].Message.ToolCalls {
			calls = append(calls, map[string]any{"index": i, "id": tc.ID, "type": tc.Type,
				"function": map[string]any{"name": tc.Function.Name, "arguments": tc.Function.Arguments}})
		}
		delta["tool_calls"] = calls
	}
	var extra map[string]any
	if mark != nil {
		extra = map[string]any{"ai_generated": *mark}
	}
	st.chunk(delta, &finish, extra)
	if st.usage {
		st.frame(map[string]any{"id": st.id, "object": "chat.completion.chunk", "created": st.created,
			"model": st.model, "choices": []any{}, "usage": openAIUsage(resp).Usage})
	}
	st.raw("data: [DONE]\n\n")
}

func (openAIStream) fail(st *sseStream, code, msg string, mark *aiGenerated) {
	f := map[string]any{"error": map[string]any{"code": code, "message": msg}}
	if mark != nil {
		f["ai_generated"] = *mark
	}
	st.frame(f)
}
