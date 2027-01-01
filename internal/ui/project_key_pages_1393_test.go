package ui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/api"
)

// GitHub #1393 (2026-12-25): the console refused its installation-wide pages
// by the role of a session. A key limited to one project has no session role,
// so it read the audit page and changed another project's swarm.

// consolePatterns1393 reads every pattern of the console's mux from the source.
func consolePatterns1393(t *testing.T) (out []string) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`mux\.Handle(?:Func)?\("([^"]+)"`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pattern.FindAllStringSubmatch(string(b), -1) {
			out = append(out, m[1])
		}
	}
	return out
}

func TestProjectKey_InstallationWidePagesAreRefused_1393(t *testing.T) {
	var log bytes.Buffer
	h := NewServer(WithLogger(zerolog.New(&log))).Handler()
	ask := func(method, path string, projects ...string) int {
		r := httptest.NewRequest(method, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r.WithContext(api.ContextWithProjectScope(r.Context(), projects...)))
		return rec.Code
	}
	patterns := consolePatterns1393(t)
	if len(patterns) < 50 {
		t.Fatalf("only %d patterns found: the reader has gone blind", len(patterns))
	}
	refused := []string{}
	for _, p := range append(patterns, "/a-page-of-tomorrow") {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		if !projectKeyRefused(r.WithContext(api.ContextWithProjectScope(r.Context(), "alpha")), p) {
			continue
		}
		refused = append(refused, p)
		paths := []string{p}
		if strings.HasSuffix(p, "/") {
			paths = append(paths, p+"x", p+"x/edit", p+"x/delete", p+"new")
		}
		for _, path := range paths {
			for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
				if got := ask(method, path, "alpha"); got != http.StatusForbidden {
					t.Errorf("%s %s with a key of project alpha: HTTP %d, want 403", method, path, got)
				}
			}
		}
	}
	slices.Sort(refused)
	want := []string{"/a-page-of-tomorrow", "/assistant/draft", "/audit", "/mcp", "/setup", "/swarms", "/swarms/", "/workflows", "/workflows/"}
	if !slices.Equal(refused, want) {
		t.Errorf("refused: %v\nwant:    %v\nA page that shows more than the caller's projects must not be in projectKeyPages.", refused, want)
	}
	for _, path := range []string{"/projects/new", "/projects/new/wizard", "/projects/new/wizard/graph-preview"} {
		for _, method := range []string{"GET", "POST"} {
			if got := ask(method, path, "alpha"); got != http.StatusForbidden {
				t.Errorf("%s %s with a key of project alpha: HTTP %d, want 403", method, path, got)
			}
		}
	}
	// A path that only looks like an open page: the mux sends the caller to the
	// cleaned address, which is refused above.
	for _, path := range []string{"/tasks/../swarms/x/edit", "/tasks/%2e%2e/swarms/x/edit", "/static/../audit", "/projects//new"} {
		for _, method := range []string{"GET", "POST"} {
			if got := ask(method, path, "alpha"); got < 300 || got >= 400 && got != http.StatusForbidden && got != http.StatusNotFound {
				t.Errorf("%s %s with a key of project alpha: HTTP %d, want a redirect or a refusal", method, path, got)
			}
		}
	}
	if ask("GET", "/audit", "alpha"); !strings.Contains(log.String(), `"surface":"ui_project_key","outcome":"refused","path":"/audit"`) {
		t.Error("the log does not say that a project's key was refused, and where")
	}
	log.Reset()
	// A key without a limit and the pages of the key's own project stay open.
	for _, path := range []string{"/swarms", "/workflows", "/audit"} {
		if got := ask("GET", path, "*"); got != http.StatusOK {
			t.Errorf("GET %s with an unlimited key: HTTP %d, want 200", path, got)
		}
	}
	for _, path := range []string{"/tasks", "/projects", "/inbox"} {
		if got := ask("GET", path, "alpha"); got != http.StatusOK {
			t.Errorf("GET %s with a key of project alpha: HTTP %d, want 200", path, got)
		}
	}
	if strings.Contains(log.String(), "ui_project_key") {
		t.Errorf("a refusal is logged for a page that opened: %s", log.String())
	}
}
