package ui

import (
	"bytes"
	"net/http"
	"strings"
	"unicode/utf8"
)

// withConsoleErrorPages renders a page load's plain-text error (what
// http.Error and http.NotFound write) as the console's error page, with the
// same status (GitHub #1089; ui-phone-first-design.md, "The change
// (2026-12-12, GitHub #1089, slice 1)"). Only a browser's GET or HEAD page
// load is touched (isConsolePageLoad); fetch() and htmx requests, POSTs,
// JSON, HTML errors and streams pass through as they are.
func (s *Server) withConsoleErrorPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isConsolePageLoad(r) {
			next.ServeHTTP(w, r)
			return
		}
		ew := &errorPageWriter{ResponseWriter: w}
		next.ServeHTTP(ew, r)
		if ew.intercepted {
			s.renderConsoleError(w, r, ew.status, strings.TrimSpace(ew.message.String()))
		}
	})
}

// isConsolePageLoad reports a browser's page load: GET or HEAD, not htmx,
// and Sec-Fetch-Dest "document" (a navigation; fetch() sends "empty"). A
// client that sends no Sec-Fetch-Dest counts only when it accepts text/html,
// so curl and scripts keep the plain-text body.
func isConsolePageLoad(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.Header.Get("HX-Request") != "" {
		return false
	}
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" {
		return dest == "document"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// errorMessageCap bounds how much of an error body becomes the page's
// message; http.Error messages are one line.
const errorMessageCap = 2048

// errorPageWriter decides once, at the first WriteHeader or Write: a status
// of 400 or more with a text/plain body is held back for the error page;
// anything else goes straight to the client.
type errorPageWriter struct {
	http.ResponseWriter
	decided     bool
	intercepted bool
	status      int
	message     bytes.Buffer
}

func (e *errorPageWriter) WriteHeader(code int) {
	if e.decided {
		if !e.intercepted {
			e.ResponseWriter.WriteHeader(code) // superfluous, as without the wrapper
		}
		return
	}
	e.decided = true
	if code >= 400 && strings.HasPrefix(e.Header().Get("Content-Type"), "text/plain") {
		e.intercepted, e.status = true, code
		return
	}
	e.ResponseWriter.WriteHeader(code)
}

func (e *errorPageWriter) Write(b []byte) (int, error) {
	if !e.decided {
		e.decided = true // an implicit 200
	}
	if e.intercepted {
		n := len(b) // the handler wrote all of it, as far as it can tell
		if room := errorMessageCap - e.message.Len(); room > 0 {
			if len(b) > room {
				b = b[:room]
				for len(b) > 0 && !utf8.Valid(b) {
					b = b[:len(b)-1] // back off to a whole character
				}
			}
			e.message.Write(b)
		}
		return n, nil
	}
	return e.ResponseWriter.Write(b)
}

// Flush forwards to the client's writer: the SSE and task-log handlers
// assert http.Flusher.
func (e *errorPageWriter) Flush() {
	if e.intercepted {
		return
	}
	if f, ok := e.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.NewResponseController reach the client's writer.
func (e *errorPageWriter) Unwrap() http.ResponseWriter { return e.ResponseWriter }

type consoleErrorData struct {
	Title, CurrentPage string
	Status             int
	Heading, Message   string
	LinkHref, LinkText string
}

// renderConsoleError writes the console error page for status.
func (s *Server) renderConsoleError(w http.ResponseWriter, r *http.Request, status int, message string) {
	d := consoleErrorData{Status: status, Message: message, LinkHref: "/ui/", LinkText: "Go to Home"}
	switch {
	case status == http.StatusUnauthorized:
		d.Heading = "Sign in to see this page"
		if s.personalLoginAvailable() {
			d.LinkHref, d.LinkText = "/ui/login", "Sign in"
		}
	case status == http.StatusForbidden:
		d.Heading = "You do not have access to this page"
	case status == http.StatusNotFound:
		d.Heading = "Page not found"
	case status == http.StatusNotImplemented:
		d.Heading = "Not available on this installation"
	case status >= 500:
		d.Heading = "Something went wrong"
		d.LinkHref, d.LinkText = "/ui"+r.URL.RequestURI(), "Try again"
	default:
		d.Heading = "The request could not be completed"
	}
	d.Title = d.Heading
	h := w.Header()
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	if err := s.templates.ExecuteTemplate(w, "console_error.html", d); err != nil {
		s.logger.Error().Err(err).Msg("console error page: render failed")
	}
}
