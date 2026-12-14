package ui

// GitHub #1089, proposal 7 (ui-phone-first-design.md, "Home shows recent
// results before its numbers"): three ~250 px stat cards pushed "Recently
// done" below the first screen of a 390 px phone. Found at: production (the
// #1089 audit). Regression test at: integration (Home in headless Chromium).
// Lower because: production's data is not in CI; the layout is the same.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const homeLayoutJS = `(() => {
	const stats = document.querySelector('[data-block="stats"]'), recent = document.querySelector('[data-block="recent"]');
	if (!stats || !recent) { return JSON.stringify({Missing: true}); }
	const docOrder = !!(recent.compareDocumentPosition(stats) & Node.DOCUMENT_POSITION_FOLLOWING);
	const vals = [...stats.querySelectorAll('.v-stat__value')];
	const ctx = [...stats.querySelectorAll('.v-stat__context')].filter(e => e.getBoundingClientRect().height > 0);
	// The two numbers are one line; the third value is a project name or
	// "Nothing scheduled" and may wrap to two.
	const lines = v => v.getBoundingClientRect().height / parseFloat(getComputedStyle(v).lineHeight);
	const oneLine = vals.length === 3 && lines(vals[0]) < 1.5 && lines(vals[1]) < 1.5 && lines(vals[2]) < 2.5;
	return JSON.stringify({RecentFirstInDoc: docOrder, RecentAbove: recent.getBoundingClientRect().top < stats.getBoundingClientRect().top,
		StatsH: Math.round(stats.getBoundingClientRect().height), Values: vals.length, Contexts: ctx.length, OneLine: oneLine});
})()`

func TestHomeRecentBeforeCompactStats_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	type res struct {
		Missing, RecentFirstInDoc, RecentAbove, OneLine bool
		StatsH, Values, Contexts                        int
	}
	for _, width := range []int{390, 1024} {
		if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 2, "mobile": width < 640}, nil); err != nil {
			t.Fatal(err)
		}
		page.navigate(t, ts.URL+"/ui/")
		var r res
		page.evalJSON(t, homeLayoutJS, &r)
		if r.Missing {
			t.Fatalf("%d px: Home has no stats or recent block", width)
		}
		if !r.RecentFirstInDoc || !r.RecentAbove {
			t.Errorf("%d px: Recently done is not before the stats (document %v, screen %v)", width, r.RecentFirstInDoc, r.RecentAbove)
		}
		if width == 390 {
			if r.StatsH > 150 || r.Values != 3 || r.Contexts != 3 || !r.OneLine {
				t.Errorf("390 px: stats %d px tall, %d values, %d context lines, values one line: %v; want at most 150, 3, 3, true", r.StatsH, r.Values, r.Contexts, r.OneLine)
			}
		}
	}
}
