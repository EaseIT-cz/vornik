package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1089 (found by the console audit, measured on production
// 2026-12-12): a page load that ended in http.Error or http.NotFound showed
// one line of plain text at desktop width (no viewport meta), outside the
// console layout. ui-phone-first-design.md, "The change (2026-12-12, GitHub
// #1089, slice 1)": withConsoleErrorPages renders those in the console
// layout with the same status and a status-specific link.

// pageLoad is a browser's navigation request.
func pageLoad(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("Sec-Fetch-Dest", "document")
	return r
}

func serveWrapped(t *testing.T, s *Server, h http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.withConsoleErrorPages(h).ServeHTTP(rec, req)
	return rec
}

func TestConsoleErrorPages_RendersPlainTextErrorsInTheLayout_1089(t *testing.T) {
	s := NewServer()
	for _, tc := range []struct {
		status      int
		title, link string
	}{
		{http.StatusUnauthorized, "Sign in to see this page", `href="/ui/"`}, // no browser sign-in here: Home
		{http.StatusForbidden, "You do not have access to this page", `href="/ui/"`},
		{http.StatusNotFound, "Page not found", `href="/ui/"`},
		{http.StatusNotImplemented, "Not available on this installation", `href="/ui/"`},
		{http.StatusInternalServerError, "Something went wrong", `href="/ui/tasks?x=1"`},
		{http.StatusConflict, "The request could not be completed", `href="/ui/"`},
	} {
		h := func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "99")
			http.Error(w, "the handler's own reason", tc.status)
		}
		rec := serveWrapped(t, s, h, pageLoad(http.MethodGet, "/tasks?x=1"))
		body := rec.Body.String()
		assert.Equalf(t, tc.status, rec.Code, "status %d", tc.status)
		assert.Equalf(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"), "status %d", tc.status)
		assert.Emptyf(t, rec.Header().Get("Content-Length"), "status %d: the handler's Content-Length must not survive", tc.status)
		assert.Containsf(t, body, `name="viewport"`, "status %d: no viewport meta", tc.status)
		assert.Containsf(t, body, tc.title, "status %d", tc.status)
		assert.Containsf(t, body, "the handler&#39;s own reason", "status %d: the message", tc.status)
		assert.Containsf(t, body, tc.link, "status %d: the link", tc.status)
	}
}

func TestConsoleErrorPages_401OffersSignInWhenTheInstallationHasIt_1089(t *testing.T) {
	s := NewServer(WithSessionUserResolver(func(*http.Request) string { return "" }))
	h := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "sign in to see your account", http.StatusUnauthorized)
	}
	rec := serveWrapped(t, s, h, pageLoad(http.MethodGet, "/account"))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Contains(t, rec.Body.String(), `href="/ui/login"`)
}

func TestConsoleErrorPages_HeadIsAPageLoadToo_1089(t *testing.T) {
	s := NewServer()
	h := func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }
	rec := serveWrapped(t, s, h, pageLoad(http.MethodHead, "/nope"))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
}

func TestConsoleErrorPages_MessageIsEscaped_1089(t *testing.T) {
	s := NewServer()
	h := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `<script>alert(1)</script>`, http.StatusBadRequest)
	}
	rec := serveWrapped(t, s, h, pageLoad(http.MethodGet, "/x"))
	assert.NotContains(t, rec.Body.String(), "<script>alert(1)</script>")
	assert.Contains(t, rec.Body.String(), "&lt;script&gt;alert(1)&lt;/script&gt;")
}

func TestConsoleErrorPages_PassesEverythingElseThrough_1089(t *testing.T) {
	s := NewServer()
	plainErr := func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", http.StatusForbidden) }
	htmx := pageLoad(http.MethodGet, "/x")
	htmx.Header.Set("HX-Request", "true")
	fetchReq := httptest.NewRequest(http.MethodGet, "/x", nil)
	fetchReq.Header.Set("Sec-Fetch-Dest", "empty") // what fetch() sends
	curlReq := httptest.NewRequest(http.MethodGet, "/x", nil)
	curlReq.Header.Set("Accept", "*/*")
	for name, tc := range map[string]struct {
		h   http.HandlerFunc
		req *http.Request
	}{
		"an htmx request": {plainErr, htmx},
		"a fetch() call":  {plainErr, fetchReq},
		"curl":            {plainErr, curlReq},
		"a redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/ui/", http.StatusFound)
		}, pageLoad(http.MethodGet, "/x")},
		"a POST": {plainErr, pageLoad(http.MethodPost, "/x")},
		"a JSON error": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "nope"})
		}, pageLoad(http.MethodGet, "/x")},
		"an HTML error page": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<p>project not found</p>"))
		}, pageLoad(http.MethodGet, "/x")},
		"a 200 then a superfluous error": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("ok body"))
			http.Error(w, "late", http.StatusInternalServerError)
		}, pageLoad(http.MethodGet, "/x")},
	} {
		direct := httptest.NewRecorder()
		tc.h(direct, tc.req)
		wrapped := serveWrapped(t, s, tc.h, tc.req)
		assert.Equalf(t, direct.Code, wrapped.Code, "%s: status changed", name)
		assert.Equalf(t, direct.Body.String(), wrapped.Body.String(), "%s: body changed", name)
		assert.Equalf(t, direct.Header().Get("Content-Type"), wrapped.Header().Get("Content-Type"), "%s: content type changed", name)
	}
}

// flushRecorder counts flushes, as an SSE client would see them.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushRecorder) Flush() { f.flushes++; f.ResponseRecorder.Flush() }

func TestConsoleErrorPages_StreamsStillFlushAndReachTheWriter_1089(t *testing.T) {
	s := NewServer()
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	reached := false
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		require.True(t, ok, "the SSE and task-log handlers assert http.Flusher")
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 3; i++ {
			_, _ = w.Write([]byte("data: x\n\n"))
			flusher.Flush()
		}
		// admin_blackbox.go calls SetWriteDeadline through a ResponseController;
		// the recorder does not support it, so reaching it shows as ErrNotSupported
		// from the recorder itself rather than from the wrapper hiding it.
		err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second))
		reached = err != nil && strings.Contains(err.Error(), "not supported")
	})
	s.withConsoleErrorPages(h).ServeHTTP(rec, pageLoad(http.MethodGet, "/events"))
	assert.Equal(t, 3, rec.flushes, "each event must be flushed through the wrapper")
	assert.Equal(t, strings.Repeat("data: x\n\n", 3), rec.Body.String())
	assert.True(t, reached, "the ResponseController must reach the underlying writer through Unwrap")
}

// A browser without Sec-Fetch-Dest that accepts HTML is a page load too.
func TestConsoleErrorPages_OlderBrowserAcceptingHTML_1089(t *testing.T) {
	s := NewServer()
	req := httptest.NewRequest(http.MethodGet, "/nope", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec := serveWrapped(t, s, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "Page not found")
}

// The message cap never splits a character.
func TestConsoleErrorPages_CapKeepsWholeCharacters_1089(t *testing.T) {
	s := NewServer()
	msg := strings.Repeat("a", errorMessageCap-1) + "é and more"
	rec := serveWrapped(t, s, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, msg, http.StatusBadRequest) }, pageLoad(http.MethodGet, "/x"))
	assert.True(t, utf8.ValidString(rec.Body.String()), "the page holds a split character")
	assert.Contains(t, rec.Body.String(), strings.Repeat("a", 64))
	assert.NotContains(t, rec.Body.String(), "and more")
}
