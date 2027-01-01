package ui

// The icon rail covered the left 24 px of every desktop page narrower than
// the content's maximum width, from 2026-06-09 to 2026-12-23: a comment in
// the page styles held "px-*/mx-auto", whose "*/" ended it, and the browser
// dropped the rule after it, the one that keeps content clear of the rail.
// Found at: production (seen while rendering pages for #1102; the released
// template has the same text). Regression test at: integration (the console
// handler in headless Chromium, and every template's style blocks). Lower
// because: production's pages are not in CI.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestStyleCommentsClose_1102(t *testing.T) {
	style := regexp.MustCompile(`(?s)<style[^>]*>(.*?)</style>`)
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	blocks := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range style.FindAllStringSubmatch(string(b), -1) {
			blocks++
			css := comment.ReplaceAllString(m[1], "")
			if i := strings.Index(css, "*/"); i >= 0 {
				t.Errorf("%s: a comment ends early, so the browser drops the rule after it: …%s", f, css[max(0, i-80):i+2])
			}
		}
	}
	t.Logf("examined %d style blocks in %d templates", blocks, len(files))
	if blocks == 0 {
		t.Error("no style block found; the scan is vacuous")
	}
}

func TestContentClearsTheRail_1102(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.sessionUser = func(*http.Request) string { return "" }
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	defer ts.Close()
	page := startCDP(t, chrome).newPage(t)
	for _, width := range []int{768, 1280} {
		if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false}, nil); err != nil {
			t.Fatal(err)
		}
		page.navigate(t, ts.URL+"/ui/swarms")
		var got struct{ Rail, Main float64 }
		page.evalJSON(t, `JSON.stringify({rail: document.querySelector('.nav-rail').getBoundingClientRect().right, main: document.querySelector('main').getBoundingClientRect().left})`, &got)
		if got.Rail < 40 || got.Main < got.Rail {
			t.Errorf("at %d px the rail ends at %.0f px and the content starts at %.0f px; want the content clear of a visible rail", width, got.Rail, got.Main)
		}
	}
}
