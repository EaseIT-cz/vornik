package api

import (
	"net/http"
	"strings"
)

// rootBrowserRedirect sends a browser that opens the instance's address to
// the console (GitHub #1195; Ollama compat design, amendment 2026-12-20).
// "/" needs a key, so a page load got 401 with a Basic challenge: a
// password popup. A GET or HEAD to exactly "/" that is a page navigation is
// answered 302 to /ui/, before authentication; it reads no credential and
// sets no cookie. Every other request, among them the Ollama banner probe
// and in-page fetch(), passes through unchanged.
func rootBrowserRedirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && isPageNavigation(r) {
			// A caching proxy keyed on the URL must not hand this to an
			// Ollama client, nor its answer to a browser.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Vary", "Sec-Fetch-Dest, Accept")
			http.Redirect(w, r, "/ui/", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isPageNavigation reports a browser page load: Sec-Fetch-Dest: document,
// which browsers send on navigation and HTTP libraries never send; or, from
// a browser too old for Fetch metadata, an Accept header whose first media
// type is text/html. In-page fetch() sends Sec-Fetch-Dest: empty and is not
// a navigation.
func isPageNavigation(r *http.Request) bool {
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" {
		return strings.EqualFold(dest, "document")
	}
	first, _, _ := strings.Cut(r.Header.Get("Accept"), ",")
	mediaType, _, _ := strings.Cut(first, ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "text/html")
}
