package ui

// GitHub #1089, slice 2 (ui-phone-first-design.md, "The change
// (2026-12-12, GitHub #1089, slice 2)"): on a phone every control is a
// 44 px target. Found at: production (the #1089 audit measured 43% to 87%
// of controls under 32 px on the worst pages). Regression test at:
// integration (the console handler in headless Chromium at 390x844). Lower
// because: production's data is not in CI; the slice 1 fixtures stand in,
// and the production re-measure is recorded in the design.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// touchControlSelector is the CSS rule's own definition of a control, so the
// check and the stylesheet agree on what counts.
const touchControlSelector = `button, summary, select, [role=button], input[type=submit], input[type=button], input[type=checkbox], input[type=radio], a.inline-flex, a.flex, a.tap, a[class~="py-0.5"], a[class~="py-1"], a[class~="py-1.5"], a[class~="py-2"], a[class~="py-3"], a[class~="py-4"]`

// wantTouchExceptions are the design's three exceptions, verbatim.
var wantTouchExceptions = []string{".chat-actions .v-btn", ".vk-disc-row > .vk-disc-sum", ".vk-hint-btn"}

// touchExceptions reads the exception selectors from input.css, where they
// are written once (the design's single source): one "- <selector>  #
// <reason>" line each, the reason after the first " # ".
func touchExceptions(t *testing.T) []string {
	t.Helper()
	css, err := os.ReadFile("tailwind/input.css")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)touch-exceptions:(.*?)\*/`).FindSubmatch(css)
	if m == nil {
		t.Fatal("input.css has no touch-exceptions comment block")
	}
	var out []string
	for _, line := range strings.Split(string(m[1]), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		sel := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(line, "- "), " # ", 2)[0])
		out = append(out, sel)
	}
	return out
}

const touchMeasureJS = `((controlSel, exceptSel) => {
  const out = {examined: 0, offenders: []};
  for (const el of document.querySelectorAll(controlSel)) {
    const r = el.getBoundingClientRect(), cs = getComputedStyle(el);
    if (r.width === 0 || r.height === 0 || cs.visibility === 'hidden' || cs.display === 'none') continue;
    if (exceptSel && el.matches(exceptSel)) continue;
    out.examined++;
    const isSelect = el.tagName === 'SELECT';
    const short = isSelect ? r.height : Math.min(r.width, r.height);
    if (short < 43.5) out.offenders.push(el.tagName.toLowerCase() + '.' + String(el.className).trim().split(/\s+/).slice(0, 4).join('.') +
      ' ' + Math.round(r.width) + 'x' + Math.round(r.height) + ' "' + (el.innerText || el.value || '').trim().slice(0, 30) + '"');
  }
  return JSON.stringify(out);
})`

func TestConsoleTouchTargets_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.sessionUser = func(*http.Request) string { return "" }
	srv.auditRepo = longIDAuditRepo{}
	srv.healingTriggerRepo = oneTriggerRepo{}
	mux := http.NewServeMux()
	mux.Handle("GET /ui/admin/blackbox", http.StripPrefix("/ui", http.HandlerFunc(srv.AdminBlackBox)))
	mux.Handle("/", http.StripPrefix("/ui", srv.Handler()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatalf("viewport override: %v", err)
	}
	got := touchExceptions(t)
	if strings.Join(got, "|") != strings.Join(wantTouchExceptions, "|") {
		t.Fatalf("input.css's touch-exceptions %q are not the design's three %q", got, wantTouchExceptions)
	}
	except := strings.Join(got, ", ")

	total := 0
	for _, pg := range phoneFitPages {
		if pg.status != http.StatusOK {
			continue
		}
		page.navigate(t, ts.URL+pg.path)
		var res struct {
			Examined  int
			Offenders []string
		}
		page.evalJSON(t, touchMeasureJS+"("+jsString(touchControlSelector)+", "+jsString(except)+")", &res)
		total += res.Examined
		if res.Examined == 0 {
			t.Errorf("%s: no controls examined; the check would pass on nothing", pg.path)
		}
		if len(res.Offenders) > 0 {
			t.Errorf("%s: %d of %d controls are under 44 px on a 390 px phone:\n  %s", pg.path, len(res.Offenders), res.Examined, strings.Join(res.Offenders, "\n  "))
		}
	}
	if total == 0 {
		t.Fatal("no controls examined on any page")
	}
	t.Logf("examined %d controls on %d pages", total, len(phoneFitPages)-3)
}

// The console draws checkboxes and radios itself on a phone: the mark, dash
// and dot must be there, in both themes.
func TestConsoleCheckboxDrawing_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatalf("viewport override: %v", err)
	}
	page.navigate(t, ts.URL+"/ui/projects/p1")
	var title string
	if err := page.eval(`document.title`, &title); err != nil || title == "" {
		t.Fatalf("the project page did not load (title %q, %v): the stylesheet was not examined", title, err)
	}
	for _, theme := range []string{"light", "dark"} {
		var res struct {
			Unchecked, Checked, Mixed, Radio, Size string
		}
		page.evalJSON(t, `(() => {
			document.documentElement.setAttribute('data-theme', `+jsString(theme)+`);
			const box = (type) => { const i = document.createElement('input'); i.type = type; document.body.appendChild(i); return i; };
			const u = box('checkbox'), c = box('checkbox'), m = box('checkbox'), r = box('radio');
			c.checked = true; m.indeterminate = true; r.checked = true;
			const bg = el => getComputedStyle(el).backgroundImage;
			const rr = c.getBoundingClientRect();
			const out = JSON.stringify({Unchecked: bg(u), Checked: bg(c), Mixed: bg(m), Radio: bg(r), Size: Math.round(rr.width) + 'x' + Math.round(rr.height)});
			[u, c, m, r].forEach(e => e.remove());
			return out;
		})()`, &res)
		if res.Size != "44x44" {
			t.Errorf("%s: a checkbox is %s on a phone, want 44x44", theme, res.Size)
		}
		for name, v := range map[string]string{"checked checkbox": res.Checked, "indeterminate checkbox": res.Mixed, "checked radio": res.Radio} {
			if v == "" || v == "none" {
				t.Errorf("%s: the %s draws no mark (background-image %q)", theme, name, v)
			}
		}
		if res.Checked == res.Mixed || res.Checked == res.Radio {
			t.Errorf("%s: the check mark, the dash and the dot must differ", theme)
		}
		if res.Unchecked != "none" && res.Unchecked == res.Checked {
			t.Errorf("%s: an unchecked box shows the check mark", theme)
		}
	}
}

// An input a custom control has styled away keeps its own look: the phone
// rules must not draw a second box (code review 9b18).
func TestConsoleCheckboxStyledAwayIsLeftAlone_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatalf("viewport override: %v", err)
	}
	page.navigate(t, ts.URL+"/ui/projects/p1")
	var res string
	page.evalJSON(t, `(() => {
		const out = {};
		for (const cls of ['sr-only', 'opacity-0', 'peer', 'appearance-none']) {
			const i = document.createElement('input'); i.type = 'checkbox'; i.className = cls; i.checked = true;
			document.body.appendChild(i);
			out[cls] = getComputedStyle(i).backgroundImage;
			i.remove();
		}
		const a = document.createElement('a'); a.className = 'py-2 hidden'; a.href = '#'; a.textContent = 'x';
		document.body.appendChild(a); out.hiddenLink = getComputedStyle(a).display; a.remove();
		return JSON.stringify(JSON.stringify(out));
	})()`, &res)
	if strings.Contains(res, "data:image") {
		t.Errorf("a styled-away checkbox got the console's drawn mark: %s", res)
	}
	if !strings.Contains(res, `"hiddenLink":"none"`) {
		t.Errorf("a hidden padded link was made visible: %s", res)
	}
}

// .tap must not replace an element's own display class (found on production
// 2026-12-13 by the phone probe after batch 43: .tap's inline-flex beat
// "block" on the card links of /ui/workflows, /ui/swarms, /ui/tasks and
// /ui/audit, so each card grew to its longest line, up to 46,910 px; it also
// beat "hidden" on the phone nav's admin-only tab and "flex" on nav buttons).
// Found at: production. Regression test at: integration (the console
// stylesheet in headless Chromium at 390x844). Lower because: production's
// data is not in CI; the elements are built on a console page so the real
// stylesheet applies.
func TestConsoleTapKeepsDisplayClasses_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatalf("viewport override: %v", err)
	}
	page.navigate(t, ts.URL+"/ui/workflows")
	var res struct {
		BlockDisplay, FlexDisplay, HiddenDisplay, PlainDisplay string
		TileDisplay, CountGap, PaddedGap                       string
		BlockWidth, PlainHeight                                float64
	}
	page.evalJSON(t, `(() => {
		const host = document.querySelector('main') || document.body;
		const mk = (tag, cls, html) => { const e = document.createElement(tag); e.className = cls; e.innerHTML = html; host.appendChild(e); return e; };
		const card = mk('a', 'tap block glass rounded-xl px-4 py-3', '<div class="truncate">' + 'x'.repeat(400) + '</div>');
		const fl = mk('button', 'flex flex-col tap', 'nav');
		const hid = mk('button', 'hidden flex-1 flex flex-col tap', 'admin');
		const plain = mk('span', 'tap p-1.5', 'i');
		// A status tile: a number over its label (the project page's task tiles).
		const tile = mk('a', 'tap text-center rounded-lg p-2', '<div>0</div><div>Pending</div>');
		// A tab with a count: the space between them must survive.
		const count = mk('a', 'tap px-3 py-2 rounded', 'Current <span>77</span>');
		// The same on a padded link with no display class (the skills tabs).
		const padded = mk('a', 'px-3 py-1 text-xs rounded-md', 'Current <span>77</span>');
		const out = JSON.stringify({BlockDisplay: getComputedStyle(card).display, BlockWidth: card.getBoundingClientRect().width,
			FlexDisplay: getComputedStyle(fl).display, HiddenDisplay: getComputedStyle(hid).display,
			PlainDisplay: getComputedStyle(plain).display, PlainHeight: plain.getBoundingClientRect().height,
			TileDisplay: getComputedStyle(tile).display, CountGap: getComputedStyle(count).columnGap,
			PaddedGap: getComputedStyle(padded).columnGap});
		[card, fl, hid, plain, tile, count, padded].forEach(e => e.remove());
		return out;
	})()`, &res)
	if res.BlockDisplay != "block" || res.BlockWidth > 390 {
		t.Errorf("a tap card with class block is %s and %.0f px wide on a 390 px phone; want block, at most 390", res.BlockDisplay, res.BlockWidth)
	}
	if res.FlexDisplay != "flex" {
		t.Errorf("a tap element with class flex is %s, want flex", res.FlexDisplay)
	}
	if res.HiddenDisplay != "none" {
		t.Errorf("a tap element with class hidden is %s, want none (the admin-only nav tab shows to everyone)", res.HiddenDisplay)
	}
	// Found in the visual review (2026-12-13): the tiles read "0Pending" and
	// the skills tabs "Current77".
	if res.TileDisplay != "block" {
		t.Errorf("a tap tile holding block content is %s; want block, so the number stays above its label", res.TileDisplay)
	}
	if res.CountGap == "" || res.CountGap == "normal" || res.CountGap == "0px" {
		t.Errorf("a tap link with text and a count has column-gap %q; an inline flex box drops the space between them", res.CountGap)
	}
	if res.PaddedGap == "" || res.PaddedGap == "normal" || res.PaddedGap == "0px" {
		t.Errorf("a padded link with text and a count has column-gap %q (the skills tabs read \"Current77\")", res.PaddedGap)
	}
	if res.PlainDisplay != "inline-flex" || res.PlainHeight < 43.5 {
		t.Errorf("a tap element with no display class is %s, %.0f px tall; want inline-flex, 44 px", res.PlainDisplay, res.PlainHeight)
	}
}
