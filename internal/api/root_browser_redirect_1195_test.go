package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// GitHub #1195 (found at production, operator 2026-12-20): a browser that
// opened the instance's address got 401 with a Basic challenge, so a
// password popup, while /ui sends a browser to the console's sign-in. A
// browser page load of exactly "/" is now redirected to /ui/; every other
// request at "/" answers as before. The router is the production
// middleware chain (applyMiddleware) with authentication on.

const (
	navAccept    = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	operatorAuth = "Bearer static-operator-key"
)

func rootGet(h http.Handler, method string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/", nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRootBrowserRedirect_APageLoadGoesToTheConsole_1195(t *testing.T) {
	h := rootAliasRouter(newConformanceEnv(t))
	cases := []struct {
		name    string
		method  string
		headers []string
	}{
		{"a current browser's page load", http.MethodGet,
			[]string{"Accept", navAccept, "Sec-Fetch-Dest", "document", "Sec-Fetch-Mode", "navigate"}},
		{"HEAD of a page load", http.MethodHead,
			[]string{"Accept", navAccept, "Sec-Fetch-Dest", "document"}},
		{"an old browser without Fetch metadata", http.MethodGet,
			[]string{"Accept", navAccept}},
		{"the Accept fallback with a parameter and in upper case", http.MethodGet,
			[]string{"Accept", "TEXT/HTML;q=0.9, */*;q=0.1"}},
		{"a page load that carries a key (a page never needs the banner)", http.MethodGet,
			[]string{"Accept", navAccept, "Sec-Fetch-Dest", "document", "Authorization", operatorAuth}},
	}
	for _, tc := range cases {
		rec := rootGet(h, tc.method, tc.headers...)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/ui/" {
			t.Errorf("%s: got %d Location=%q, want 302 to /ui/", tc.name, rec.Code, rec.Header().Get("Location"))
		}
		if rec.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s: a redirect must not challenge for a password", tc.name)
		}
		// A caching proxy keyed on the URL must never hand the redirect to
		// an Ollama client (design review a609 F1).
		if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Vary") != "Sec-Fetch-Dest, Accept" {
			t.Errorf("%s: Cache-Control=%q Vary=%q, want no-store and Sec-Fetch-Dest, Accept", tc.name,
				rec.Header().Get("Cache-Control"), rec.Header().Get("Vary"))
		}
	}
}

func TestRootBrowserRedirect_OllamaClientsAndEverythingElseAreUnchanged_1195(t *testing.T) {
	h := rootAliasRouter(newConformanceEnv(t))
	cases := []struct {
		name     string
		method   string
		path     string
		headers  []string
		wantCode int
	}{
		{"an Ollama client's probe with a key", http.MethodGet, "/",
			[]string{"Accept", "*/*", "Authorization", operatorAuth}, http.StatusOK},
		{"a probe asking for JSON, with a key", http.MethodGet, "/",
			[]string{"Accept", "application/json", "Authorization", operatorAuth}, http.StatusOK},
		{"a probe without a key", http.MethodGet, "/",
			[]string{"Accept", "*/*"}, http.StatusUnauthorized},
		{"a probe with no Accept header", http.MethodGet, "/", nil, http.StatusUnauthorized},
		{"in-page fetch() with a key", http.MethodGet, "/",
			[]string{"Accept", "*/*", "Sec-Fetch-Dest", "empty", "Sec-Fetch-Mode", "cors", "Authorization", operatorAuth}, http.StatusOK},
		{"Fetch metadata that is not a document never falls back to Accept", http.MethodGet, "/",
			[]string{"Sec-Fetch-Dest", "empty", "Authorization", operatorAuth}, http.StatusOK},
		{"in-page fetch() asking for HTML first", http.MethodGet, "/",
			[]string{"Accept", navAccept, "Sec-Fetch-Dest", "empty", "Authorization", operatorAuth}, http.StatusOK},
		{"a page load of another path", http.MethodGet, "/no-such-page",
			[]string{"Accept", navAccept, "Sec-Fetch-Dest", "document"}, http.StatusUnauthorized},
		{"text/htmlx is not text/html", http.MethodGet, "/",
			[]string{"Accept", "text/htmlx", "Authorization", operatorAuth}, http.StatusOK},
		{"HTML listed second", http.MethodGet, "/",
			[]string{"Accept", "application/json, text/html", "Authorization", operatorAuth}, http.StatusOK},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		for i := 0; i+1 < len(tc.headers); i += 2 {
			req.Header.Set(tc.headers[i], tc.headers[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.wantCode || rec.Header().Get("Location") != "" {
			t.Errorf("%s: got %d Location=%q, want %d and no redirect", tc.name, rec.Code, rec.Header().Get("Location"), tc.wantCode)
		}
	}

	// The companion alias (#1181) is untouched: a credential-less POST gets
	// the Bearer challenge, even from a browser asking for HTML.
	if rec := rootCall(h, http.MethodPost, "", "Accept", navAccept, "Sec-Fetch-Dest", "document"); rec.Code != http.StatusUnauthorized ||
		rec.Header().Get("Location") != "" {
		t.Errorf("POST / from a browser: got %d Location=%q, want the companion's 401", rec.Code, rec.Header().Get("Location"))
	}
}
