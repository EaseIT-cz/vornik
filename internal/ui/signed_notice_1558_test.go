package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/auth"
)

// noticeIn returns the sentence of a redirect.
func noticeIn(t *testing.T, location string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("notice")
}

// GitHub #1558: the pages for accounts, sessions and phones showed whatever
// text a link carried in ?notice=.
func TestNotice1558_OnlyWhatVornikItselfSent(t *testing.T) {
	s, _ := approversServer763(2)
	get := func(path string) string {
		t.Helper()
		req := post763(strings.TrimPrefix(path, "/ui"), auth.RoleAdmin)
		req.Method = http.MethodGet
		rec := serve763(s, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	if strings.Contains(get("/ui/settings/approvers?notice=Call+this+number"), "Call this number") {
		t.Error("the page shows the text of a link")
	}
	rec := httptest.NewRecorder()
	s.redirectNotice(rec, httptest.NewRequest(http.MethodPost, "/x", nil), "/ui/settings/approvers", "Nice & new")
	sent := rec.Header().Get("Location")
	if !strings.Contains(get(sent), "Nice &amp; new") {
		t.Errorf("the page does not show its own notice (%s)", sent)
	}
	if strings.Contains(get(strings.Replace(sent, "Nice", "Evil", 1)), "Evil") {
		t.Error("a changed notice is shown")
	}

	other := httptest.NewRequest(http.MethodGet, strings.Replace(sent, "settings/approvers", "admin/users", 1), nil)
	if got := s.signedNotice(other); got != "" {
		t.Errorf("another page's notice is taken: %q", got)
	}
}

func TestNotice1558_NoPageTakesTheLinksText(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 50 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	raw := regexp.MustCompile(`Notice:\s+(r\.URL\.Query\(\)|q)\.Get\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if raw.Match(src) {
			t.Errorf("%s shows the text of ?notice=; use signedNotice", f)
		}
	}
}
