package ui

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
)

// RenderOAuthPage draws a companion OAuth page (the consent page or a
// notice) with the console's templates, so it looks like the rest of the
// console (LLD 25 F5.3, GitHub #1031). It renders into a buffer first. On
// failure it writes nothing, so the api handler can fall back to its plain
// page. Once the status is written it returns nil whatever happens next: a
// fallback then could only append a second page (review bb09 F2). It has the api.OAuthPageRenderer signature; the daemon wiring
// installs it with api.Server.SetOAuthPageRenderer.
//
// The page carries the console's CSP (same-origin scripts plus the hashes
// of the console's inline scripts, no 'unsafe-inline') with framing
// forbidden outright, stricter than the plain page's frame-ancestors-only
// policy.
func (s *Server) RenderOAuthPage(w http.ResponseWriter, status int, name string, data any) error {
	switch name {
	case "oauth_consent.html", "oauth_message.html":
	default:
		return fmt.Errorf("ui: unknown OAuth page %q", name)
	}
	var buf bytes.Buffer
	if err := s.templates.ExecuteTemplate(&buf, name, data); err != nil {
		return fmt.Errorf("ui: render %s: %w", name, err)
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", oauthPageCSP())
	w.WriteHeader(status)
	if _, err := w.Write(buf.Bytes()); err != nil {
		s.logger.Warn().Err(err).Str("page", name).Msg("OAuth page: the client went away mid-write")
	}
	return nil
}

// oauthPageCSP is the console CSP with frame-ancestors 'none': the consent
// page must never be framed, by this origin or another. The replacement
// keys on the console's exact directive; TestRenderOAuthPage_ConsentUsesTheConsole
// fails if it ever stops matching (review bb09 F3).
func oauthPageCSP() string {
	return strings.Replace(consoleCSPHeader(), "frame-ancestors 'self'", "frame-ancestors 'none'", 1)
}
