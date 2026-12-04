package api

import (
	"context"
	"net/http"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// WithLLMCallFailureRepository wires the store the chat proxy writes a
// failed agent model call into (GitHub #996, agent-quality benchmark design
// §12.46.6): code and step only, for every internal agent call, no opt-in.
func WithLLMCallFailureRepository(repo persistence.LLMCallFailureRepository) ServerOption {
	return func(s *Server) { s.llmCallFailureRepo = repo }
}

// recordCallFailure writes one failed call of the request's execution
// (design §12.46.7). It writes only for an execution the proxy has checked:
// with the execution repository wired, authorizeChatProxyTask has refused
// any id that does not exist or is not the caller's project; without it the
// header is unchecked, so nothing is written. The code is the proxy's own
// class; the provider's text is never stored. Detached and best-effort like
// the proxy's other recorders: a failed insert is a log line, never a
// changed reply.
func (s *Server) recordCallFailure(ctx context.Context, r *http.Request, executionID, code string) {
	if s.llmCallFailureRepo == nil || s.executionRepo == nil || executionID == "" || code == "" {
		return
	}
	stepID := r.Header.Get(headerStepID)
	// Synchronous, like the exchange recorder on this path, on a context the
	// client's leaving cannot cancel, bounded so a slow database cannot hold
	// the error reply long (review 65fa F4: no goroutine per failed call).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callFailureWriteTimeout)
	defer cancel()
	if err := s.llmCallFailureRepo.Record(wctx, executionID, stepID, code); err != nil {
		s.logger.Warn().Err(err).Str("execution_id", executionID).Str("code", code).
			Msg("chat proxy: could not record a failed model call")
	}
}

// callFailureWriteTimeout bounds one failed-call insert.
const callFailureWriteTimeout = 2 * time.Second
