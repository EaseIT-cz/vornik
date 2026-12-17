package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// GitHub #1108 (added, 2026.12.3 audit g1-6): the OAuth surface registers a
// /.well-known/ catch-all (404 before authentication). Through the full
// router, a more specific /.well-known/ route registered elsewhere must
// still reach its own handler, whatever the registration order: the AI-mark
// keys document answers a POST with its own 405 and Allow header, which the
// catch-all would answer 404.
func TestWellKnownCatchAllLeavesSpecificRoutes_1108(t *testing.T) {
	e := newOAuthEnv673(t)
	h := NewRouter(e.s, e.cfg).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, aiMarkKeysPath, nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, rec.Body.String())
	assert.Equal(t, http.MethodGet, rec.Header().Get("Allow"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/unknown-doc", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code, "an unserved path reaches the catch-all")
}
