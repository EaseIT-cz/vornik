package ui

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"sync"
	"time"

	"vornik.io/vornik/internal/api"
)

// The number at "Needs you" is the same on every page (GitHub #1421;
// outcome-inbox-design.md, "the number on every page"). render knows
// the page's data but not the request, so Handler puts the request on the
// writer, and executePage counts for it when the page draws the bar.

// requestWriter carries the request it answers.
type requestWriter struct {
	http.ResponseWriter
	r *http.Request
}

// Flush and Unwrap: the event streams assert http.Flusher.
func (w *requestWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *requestWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func withRequestOnWriter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&requestWriter{ResponseWriter: w, r: r}, r)
	})
}

// requestOf is the request that w answers, or nil outside Handler.
func requestOf(w http.ResponseWriter) *http.Request {
	for {
		if rw, ok := w.(*requestWriter); ok {
			return rw.r
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
}

// executePage executes a page's template. The data goes in as a pointer of
// its own, under which the bar (navModelWithCount) finds this request's count;
// two requests never share one. A page without a bar costs no query, a page
// that counted already (navAttentionCounter) no second one.
func (s *Server) executePage(out io.Writer, r *http.Request, name string, data any) error {
	_, counted := data.(navAttentionCounter)
	v := reflect.Indirect(reflect.ValueOf(data))
	if r == nil || counted || v.Kind() != reflect.Struct || v.Type().Size() == 0 { // values of size 0 share an address
		return s.templates.ExecuteTemplate(out, name, data)
	}
	page := reflect.New(v.Type())
	page.Elem().Set(v)
	key := page.Interface()
	s.navCounts.Store(key, sync.OnceValue(func() int { return s.needsYouCount(r) }))
	defer s.navCounts.Delete(key)
	return s.templates.ExecuteTemplate(out, name, key)
}

// navCount hands navModelForPage a number as the page's own.
type navCount int

func (n navCount) NavAttentionCount() int { return int(n) }

// navModelWithCount is the templates' navModel: the areas of the bar, with
// the count of the page at Needs you.
func (s *Server) navModelWithCount() func(data any) []navAreaDef {
	model := navModelForPage(s.navCap)
	return func(data any) []navAreaDef { return model(navCount(s.navCountOf(data))) }
}

// navCountOf is the count for the page whose data is given.
func (s *Server) navCountOf(data any) int {
	if c, ok := data.(navAttentionCounter); ok {
		return c.NavAttentionCount()
	}
	if reflect.ValueOf(data).Kind() != reflect.Pointer {
		return 0
	}
	if count, ok := s.navCounts.Load(data); ok {
		return count.(func() int)()
	}
	return 0
}

// needsYouCount is the inbox's Count for this request, in its project scope,
// without the parts of the inbox that are not counted.
func (s *Server) needsYouCount(r *http.Request) int {
	// Nobody is signed in, which reads as "every project". The error page of
	// any public address has the bar (GitHub #1713).
	if api.IsAuthEnabledFromContext(r.Context()) && api.IdentityFromContext(r.Context()) == nil {
		return 0
	}
	if r.Header.Get("HX-Request") != "" && r.Header.Get("HX-History-Restore-Request") == "" {
		return 0 // the page takes a part out of the answer, never the bar
	}
	var data InboxData
	if s.taskRepo != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		s.inboxAttention(ctx, r, scopeQueryIDs(r), time.Now().Add(-failedRecencyWindow), &data)
	}
	s.inboxDecisions(r, &data)
	return data.needsYou()
}
