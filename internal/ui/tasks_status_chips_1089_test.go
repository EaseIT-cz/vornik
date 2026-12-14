package ui

// GitHub #1089, proposal 1 (ui-phone-first-design.md, "the tasks list's
// status block is one row of chips on a phone"): the block was about 780 px
// on a 390 px phone with 10 of its 15 cells at 0. Found at: production (the
// #1089 audit). Regression test at: integration (the tasks handler in
// headless Chromium). Lower because: production's counts are not in CI; the
// fixture has counts in three statuses.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

const chipsMeasureJS = `(() => {
	const vis = el => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(el).display !== 'none'; };
	const chips = [...document.querySelectorAll('a[aria-label^="Filter to"]')].filter(vis);
	const heads = [...document.querySelectorAll('[data-status-group-heading]')].filter(vis);
	const block = document.querySelector('[data-status-block]');
	const current = chips.filter(c => c.getAttribute('aria-current') === 'page').map(c => c.getAttribute('aria-label'));
	const focusable = block ? [...block.querySelectorAll('a,button,[tabindex]')].filter(vis).length : -1;
	return JSON.stringify({Chips: chips.length, MinH: Math.min(999, ...chips.map(c => Math.round(c.getBoundingClientRect().height))), MaxH: Math.max(0, ...chips.map(c => Math.round(c.getBoundingClientRect().height))),
		Heads: heads.length, BlockH: block ? Math.round(block.getBoundingClientRect().height) : -1, Current: current.join('|'), Focusable: focusable});
})()`

func TestTasksStatusChips_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = renamedStatusRepo() // counts in LEASED, WAITING_FOR_CHILDREN, AWAITING_EXTERNAL
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	type res struct {
		Chips, MinH, MaxH, Heads, BlockH, Focusable int
		Current                                     string
	}
	measure := func(width int, path string) res {
		if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 2, "mobile": width < 640}, nil); err != nil {
			t.Fatal(err)
		}
		page.navigate(t, ts.URL+path)
		var r res
		page.evalJSON(t, chipsMeasureJS, &r)
		return r
	}
	phone := measure(390, "/ui/tasks")
	if phone.Chips != 5 {
		t.Errorf("a phone shows %d status chips, want 5 (All, Active and the 3 statuses with tasks)", phone.Chips)
	}
	if phone.MinH < 44 {
		t.Errorf("the shortest chip is %d px; a chip is a 44 px touch target", phone.MinH)
	}
	if phone.MaxH > 52 {
		t.Errorf("the tallest chip is %d px; a chip is one line (about 44 px)", phone.MaxH)
	}
	if phone.Heads != 0 {
		t.Errorf("%d group headings are visible on a phone, want none", phone.Heads)
	}
	if phone.BlockH < 0 || phone.BlockH > 300 {
		t.Errorf("the status block is %d px tall on a phone, want at most 300", phone.BlockH)
	}
	if phone.Focusable != phone.Chips {
		t.Errorf("%d focusable elements in the block for %d visible chips; a hidden chip must leave the tab order", phone.Focusable, phone.Chips)
	}
	// Fixture B: the active filter stays visible, and marked, even at 0.
	if r := measure(390, "/ui/tasks?status=FAILED"); r.Chips != 6 || !strings.HasPrefix(r.Current, "Filter to Failed") {
		t.Errorf("with the Failed filter active (0 tasks) a phone shows %d chips with aria-current on %q; want 6, on Failed", r.Chips, r.Current)
	}
	if desk := measure(1024, "/ui/tasks"); desk.Chips != 15 || desk.Heads != 3 {
		t.Errorf("a laptop shows %d cells and %d headings, want all 15 and 3", desk.Chips, desk.Heads)
	}
	// An empty install: All and Active still show, so the list stays reachable.
	srv.taskRepo = &mocks.MockTaskRepository{
		ListFunc:          func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
		CountByStatusFunc: func(context.Context, string) (map[persistence.TaskStatus]int64, error) { return nil, nil },
	}
	if r := measure(390, "/ui/tasks"); r.Chips != 2 || r.Heads != 0 {
		t.Errorf("an empty install shows %d chips and %d headings on a phone, want 2 (All, Active) and none", r.Chips, r.Heads)
	}
}
