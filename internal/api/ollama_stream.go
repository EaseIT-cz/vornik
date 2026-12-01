package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/ctxerr"
)

// ndjsonStream writes one Ollama-compatible streamed reply (/api/chat and
// /api/generate), by the rules the OpenAI stream follows (Ollama compat
// design, change 2026-11-29, GitHub #960): nothing is written before the
// first line, so an error before any text can still be an HTTP error; a
// callback that rewrites sent text ends the stream instead of resending it.
type ndjsonStream struct {
	w       http.ResponseWriter
	flusher http.Flusher
	line    func(delta string) any // the endpoint's delta line

	mu        sync.Mutex
	started   bool
	restarted bool
	// closed is set, under mu, when the provider call has returned; a
	// callback holds mu for its whole write, so after close the handler is
	// the only writer.
	closed bool
	sent   strings.Builder
}

func newNDJSONStream(w http.ResponseWriter, line func(string) any) *ndjsonStream {
	f, _ := w.(http.Flusher)
	return &ndjsonStream{w: w, flusher: f, line: line}
}

// start writes the headers and status (mu held, or the stream closed).
func (st *ndjsonStream) start() {
	if st.started {
		return
	}
	st.started = true
	st.w.Header().Set("Content-Type", "application/x-ndjson")
	st.w.Header().Set("Cache-Control", "no-cache")
	st.w.WriteHeader(http.StatusOK)
}

// write sends one NDJSON line (mu held, or the stream closed). A write to a
// connection the client closed fails silently: nobody reads it.
func (st *ndjsonStream) write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = st.w.Write(append(b, '\n'))
	if st.flusher != nil {
		st.flusher.Flush()
	}
}

// onText is the provider's callback: it sends the new suffix of the
// accumulated text. The same text twice sends nothing; text that does not
// start with what was sent is a rewrite, which cancels the call.
func (st *ndjsonStream) onText(cancel context.CancelFunc) chat.StreamCallback {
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
		st.write(st.line(delta))
	}
}

// sendTail sends the final text's unsent part as one delta line (the
// stream closed, so the handler is the only writer).
func (st *ndjsonStream) sendTail(tail string) {
	if tail == "" {
		return
	}
	st.sent.WriteString(tail)
	st.write(st.line(tail))
}

// close stops further callbacks and reports whether the stream restarted.
func (st *ndjsonStream) close() (restarted bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.closed = true
	return st.restarted
}

// ollamaStreamFailed answers a stream that did not succeed and reports
// whether it did; false means the caller writes its done line. A rewrite
// and an error after text end in an {"error"} line marked over the text
// sent, with no done; an error before any text is the buffered HTTP error;
// a client whose call ended with its request context gets nothing more. A
// call that completes after the client left takes the success path, so its
// known spend is recorded and its frames go to a closed connection (the
// OpenAI stream's rule, chat proxy design §8.2). After close no callback
// writes st.sent, so the handler reads it without the lock (Ollama compat
// design, change 2026-11-29, items 1 to 4).
func (s *Server) ollamaStreamFailed(w http.ResponseWriter, r *http.Request, st *ndjsonStream, model, endpoint string, resp *chat.ChatResponse, err error, restarted bool) bool {
	switch {
	case restarted:
		if err != nil {
			s.logger.Warn().Err(err).Str("model", model).Msg("ollama " + endpoint + ": the provider also failed after a rewrite")
		}
		s.ollamaErrorLine(w, r, st, model, errStreamRestarted)
	case err != nil && r.Context().Err() != nil && ctxerr.Classify(r.Context(), err) == ctxerr.Cancelled:
		s.logger.Debug().Err(err).Str("model", model).Int("bytes_sent", st.sent.Len()).
			Msg("ollama " + endpoint + ": stream client went away")
	case err != nil && !st.started:
		// The buffered path's reply, with the stream's 240-byte cut kept on
		// the message (review 06bd F2): this is the common
		// first-call failure a client renders inline.
		status, code, msg := providerErrorReply(err)
		s.logger.Warn().Err(err).Str("model", model).Str("code", code).
			Msg("ollama " + endpoint + ": provider returned error before any text")
		respondError(w, status, code, truncateOllamaErr(msg))
	case err != nil:
		s.ollamaErrorLine(w, r, st, model, err)
	case resp == nil && !st.started:
		respondError(w, http.StatusBadGateway, "PROVIDER_ERROR", "provider returned nil response")
	case resp == nil:
		s.ollamaErrorLine(w, r, st, model, errNilProviderResponse)
	default:
		return false
	}
	return true
}

// ollamaErrorLine ends a started stream as Ollama's server does: one
// {"error": "<code>: <message>"} line and no done, plus the mark over the
// text sent (ollamaMark runs on a context a cancelled call cannot reach).
func (s *Server) ollamaErrorLine(w http.ResponseWriter, r *http.Request, st *ndjsonStream, model string, err error) {
	_, code, msg := providerErrorReply(err)
	switch err {
	case errStreamRestarted:
		code, msg = streamRestartedCode, "the model's output was rewritten after part of it was sent; retry"
	case errNilProviderResponse:
		code, msg = "PROVIDER_ERROR", "provider returned nil response"
	}
	s.logger.Warn().Err(err).Str("model", model).Str("code", code).
		Msg("ollama: stream ended with an error after text was sent")
	if !strings.HasPrefix(msg, code) {
		msg = code + ": " + msg
	}
	line := map[string]any{"error": truncateOllamaErr(msg)}
	if g := s.ollamaMark(w, r, st.sent.String(), false); g != nil {
		line["ai_generated"] = g
	}
	st.start()
	st.write(line)
}
