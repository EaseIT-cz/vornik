package chat

import (
	"crypto/sha256"
	"encoding/hex"
)

// ResponseCacheKey hashes the (model, purpose, messages) triple into
// the canonical LLM response-cache key: SHA-256 hex over a
// NUL-delimited fingerprint of model, purpose, then each message's
// Role and Content. Single home for the key formerly duplicated in
// internal/intentjudge, internal/memory/graph and
// internal/memory.ResponseCacheKey (#1615); memory.ResponseCacheKey
// now delegates here, so stored llm_response_cache keys are unchanged.
func ResponseCacheKey(model, purpose string, messages []Message) string {
	h := sha256.New()
	_, _ = h.Write([]byte(model))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(purpose))
	_, _ = h.Write([]byte{0})
	for _, m := range messages {
		_, _ = h.Write([]byte(m.Role))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(m.Content))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
