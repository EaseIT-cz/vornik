package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A browser reads a field's pattern with the "v" flag, where a "-" last in a
// character class is an error. It then drops the pattern, so a wrong project
// name was only refused after sending the form, and the page logged an error
// (#1381, found by TestProjectsCreateAndFirstTask in test/e2e/ui).
func TestPatternsABrowserAccepts(t *testing.T) {
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	attribute := regexp.MustCompile(`\bpattern="([^"]*)"`)
	examined := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range attribute.FindAllStringSubmatch(string(b), -1) {
			examined++
			if strings.HasPrefix(m[1], "{{") {
				if !strings.Contains(m[1], "htmlPattern") {
					t.Errorf("%s: %s: pass it through htmlPattern", f, m[1])
				}
			} else if htmlPattern(m[1]) != m[1] {
				t.Errorf("%s: a browser refuses %s; write %s", f, m[1], htmlPattern(m[1]))
			}
		}
	}
	if examined < 5 {
		t.Fatalf("examined %d patterns: the search has gone blind", examined)
	}
	for in, want := range map[string]string{
		`[a-z0-9][a-z0-9-]{1,30}[a-z0-9]`: `[a-z0-9][a-z0-9\-]{1,30}[a-z0-9]`,
		`[A-Za-z0-9_.-]+/[A-Z.-]+`:        `[A-Za-z0-9_.\-]+/[A-Z.\-]+`,
		`[a-z0-9\-]+`:                     `[a-z0-9\-]+`,
	} {
		if got := htmlPattern(in); got != want {
			t.Errorf("htmlPattern(%s) = %s, want %s", in, got, want)
		}
	}
}
