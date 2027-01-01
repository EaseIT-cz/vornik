//go:build e2e_ui

package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/test/e2e/testbed"
)

// The console on an iPhone (ui-phone-first-design.md, the change of
// 2026-12-26). Three times in two days a person found a control that no thumb
// could reach: #1403 (answers over each other, Close under the clock) and
// #1479 (Send under the bar). The sweep now holds every page to it.

// A held is one way to hold an iPhone: what Safari leaves of its screen, and
// the strips the page does not have there: the clock at the top, the home
// indicator at the bottom, the camera's notch at the sides.
type held struct {
	width, height     int64
	top, bottom, side int64
	text              int // the reader's text size, in percent
}

// holds are a current iPhone and a small one, one on its side (wider than the
// console's phone layout: it shows the rail), and one whose reader enlarged the text.
var holds = []held{
	{phone, 664, 47, 34, 0, 100},
	{375, 560, 47, 34, 0, 100},
	{844, 340, 0, 21, 47, 100},
	{phone, 664, 47, 34, 0, 130},
}

func (h held) String() string { return fmt.Sprintf("%dx%d, text %d %%", h.width, h.height, h.text) }

// hold gives a window the size of a phone, with its strips.
func (b *tab) hold(h held) {
	b.t.Helper()
	if err := call(b.ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: h.width, Height: h.height, DeviceScaleFactor: 1, Mobile: true}); err != nil {
		b.t.Fatal(err)
	}
	if err := call(b.ctx, emulation.SetSafeAreaInsetsOverride, emulation.SetSafeAreaInsetsOverrideParams{Insets: &emulation.SafeAreaInsets{Top: &h.top, Bottom: &h.bottom, Left: &h.side, Right: &h.side}}); err != nil {
		b.t.Fatalf("this browser has no safe area: %v", err)
	}
	if h.text != 100 {
		js[bool](b, fmt.Sprintf(largerText, float64(h.text)/100))
	}
}

// largerText is what Safari's larger text does to an open page: every size of
// text and of its lines grows, no other length does.
const largerText = `(f => {
  const all = [...document.body.querySelectorAll('*')].filter(e => e.style && !e.closest('svg')).map(e => { const s = getComputedStyle(e); return [e, parseFloat(s.fontSize), parseFloat(s.lineHeight)]; });
  for (const [e, size, line] of all) { e.style.setProperty('font-size', size * f + 'px', 'important'); if (line) e.style.setProperty('line-height', line * f + 'px', 'important'); }
  return true;
})(%g)`

// phoneFaults looks at the open page in every hold: at its start, on the way
// down and at its end, with its closed sections opened, and with every dialog
// and drawer it has.
func (b *tab) phoneFaults(path string) (faults []string) {
	b.t.Helper()
	for _, h := range holds {
		b.hold(h)
		for _, f := range js[[]string](b, fmt.Sprintf("(%s)(%t)", phoneCheck, h.text != 100)) {
			faults = append(faults, fmt.Sprintf("%s (%s): %s", path, h, f))
		}
		b.picture(path, h)
	}
	b.hold(holds[0])
	return faults
}

// picture keeps the page's start, its end and its dialogs where VORNIK_E2E_PICTURES says, for a
// person who wants to look at the whole console.
func (b *tab) picture(path string, h held) {
	dir := os.Getenv("VORNIK_E2E_PICTURES")
	if dir == "" {
		return
	}
	name := regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(b.t.Name()+strings.TrimPrefix(path, "/ui"), "-")
	for _, at := range append(js[[]string](b, `[...document.querySelectorAll('dialog')].map(d => d.id).filter(i => i !== 'palette')`), "end", "start") {
		js[bool](b, fmt.Sprintf(`((at) => { document.querySelectorAll('dialog[open]').forEach(d => d.close());
			window.scrollTo({top: at === 'end' ? 1e7 : 0, behavior: 'instant'}); document.getElementById(at)?.showModal?.(); return true })(%q)`, at))
		shot, err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot())
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d-%d-%s.png", name, h.width, h.text, at)), shot, 0o600)
		}
		if err != nil {
			b.t.Fatal(err)
		}
	}
}

// phoneCheck returns what a thumb cannot do on this page. A page without
// viewport-fit=cover never lies under the strips: iOS keeps it between them.
// With larger text only what hides a control counts: a word may be cut short.
const phoneCheck = `larger => {
  const out = new Set(), H = innerHeight, W = innerWidth;
  const cover = /viewport-fit=cover/.test(document.querySelector('meta[name=viewport]')?.content || '');
  const strips = document.body.appendChild(document.createElement('div')); // the strips, as the page is told them
  for (const at of ['top', 'right', 'bottom', 'left']) strips.style['padding-' + at] = 'env(safe-area-inset-' + at + ')';
  const strip = at => cover ? parseFloat(getComputedStyle(strips)['padding-' + at]) : 0;
  const top = strip('top'), bottom = H - strip('bottom'), left = strip('left'), right = W - strip('right');
  strips.remove();
  const what = e => { const c = e.cloneNode(false).outerHTML.replace(/\s+/g, ' ').slice(0, 110); return c + (e.innerText || '').trim().replace(/\s+/g, ' ').slice(0, 40); };
  const controls = 'a[href],button,input:not([type=hidden]),select,textarea,summary,[role=button]';
  // What is left of a box after every element from p up that cuts it off.
  const seen = (e, box, p) => {
    let r = {left: box.left, top: box.top, right: box.right, bottom: box.bottom};
    if (getComputedStyle(e).position === 'fixed') p = null;
    for (; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
      const s = getComputedStyle(p);
      if (s.overflowX !== 'visible' || s.overflowY !== 'visible') {
        const q = p.getBoundingClientRect();
        r = {left: Math.max(r.left, q.left), top: Math.max(r.top, q.top), right: Math.min(r.right, q.right), bottom: Math.min(r.bottom, q.bottom)};
      }
      if (s.position === 'fixed') break;
    }
    return r.right - r.left > 2 && r.bottom - r.top > 2 ? r : null;
  };
  const visible = e => e.checkVisibility({visibilityProperty: true, opacityProperty: true}) && !e.closest('.sr-only,[inert],.vk-cards > thead');
  // Everything a person reads or taps in a part of the page, with its boxes.
  const things = root => {
    const list = [];
    for (const e of root.querySelectorAll(controls)) {
      if (!visible(e)) continue;
      for (const box of e.getClientRects()) { const r = seen(e, box, e.parentElement); if (r) list.push({e, r}); }
    }
    const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    if (!larger) for (let n; (n = w.nextNode());) {
      const e = n.parentElement;
      if (!n.data.trim() || /^(SCRIPT|STYLE|OPTION|NOSCRIPT|TEXTAREA)$/.test(e.tagName) || e.closest('svg') || !visible(e) || getComputedStyle(e).pointerEvents === 'none') continue;
      const range = document.createRange();
      range.selectNodeContents(n);
      for (const box of range.getClientRects()) { const r = seen(e, box, e); if (r) list.push({e, r}); }
    }
    return list;
  };
  const pinned = e => { // the part of the page that does not scroll with it
    for (let p = e; p && p !== document.documentElement; p = p.parentElement) {
      const s = getComputedStyle(p);
      if (s.position === 'fixed') return p;
      if (s.position === 'sticky') {
        const q = p.getBoundingClientRect();
        if (s.top !== 'auto' && Math.abs(q.top - parseFloat(s.top)) < 2) return p;
        if (s.bottom !== 'auto' && Math.abs(H - q.bottom - parseFloat(s.bottom)) < 2) return p;
      }
    }
    return null;
  };
  // The part that the rest of the page passes under, and at which edge. A sticky
  // one counts before it has reached its edge too: scrolling still moves it off.
  const passing = e => {
    for (let p = e; p && p !== document.documentElement; p = p.parentElement) {
      const s = getComputedStyle(p), q = p.getBoundingClientRect();
      if (s.position === 'fixed') return {p, high: q.top + q.bottom < H};
      if (s.position === 'sticky') return {p, high: s.top !== 'auto'};
    }
    return {};
  };
  const mine = (e, hit) => !hit || e.contains(hit) || hit.contains(e) || [...(e.labels || [])].some(l => l.contains(hit)) || (hit.closest('label') && hit.closest('label').contains(e));
  // What lies over a thing, if anything does at one of 15 points.
  const over = t => {
    const r = t.r, d = Math.min(4, (r.right - r.left) / 3, (r.bottom - r.top) / 3), points = [];
    for (const x of [0, 0.25, 0.5, 0.75, 1]) for (const y of [0, 0.5, 1])
      points.push([r.left + d + x * (r.right - r.left - 2 * d), r.top + d + y * (r.bottom - r.top - 2 * d)]);
    for (const [a, b] of points) {
      if (a < 0 || a >= W || b < 0 || b >= H) continue;
      const hit = document.elementFromPoint(a, b);
      if (!mine(t.e, hit)) return hit;
    }
    return null;
  };
  const jump = y => scrollTo({top: y, behavior: 'instant'});
  const covered = (where, atStart, atEnd) => {
    for (const t of things(document.body)) {
      if (t.r.bottom <= 0 || t.r.top >= H) continue;
      const hit = over(t);
      if (!hit) continue;
      const {p, high} = passing(hit), own = pinned(t.e);
      if (p && !own && !(high ? atStart : atEnd)) continue; // at the start and the end nothing can move away
      if (own && !p && mine(t.e, document.elementFromPoint((t.r.left + t.r.right) / 2, (t.r.top + t.r.bottom) / 2))) continue; // the corner of a round button
      if (own && p && own !== p && !atStart && !atEnd) continue;
      out.add(where + ': ' + what(t.e) + ' lies under ' + what(p || hit));
    }
  };
  const scrolls = (e, top) => { // a part up to top that scrolls, so that e comes up
    for (let p = e; p; p = p.parentElement) {
      if (/auto|scroll/.test(getComputedStyle(p).overflowY) && p.scrollHeight > p.clientHeight) return true;
      if (p === top) return false;
    }
  };
  const underTheStrips = (where, all) => {
    for (const t of things(document.body)) {
      if (t.r.left < left - 1 || t.r.right > right + 1) out.add(where + ': under the notch: ' + what(t.e));
      if (t.r.bottom > bottom + 1 && pinned(t.e) && getComputedStyle(pinned(t.e)).position === 'fixed' && !scrolls(t.e, pinned(t.e))) out.add(where + ': too low to reach, and it does not scroll: ' + what(t.e));
      if (t.r.top >= top - 1 || t.r.bottom <= 0) continue;
      if (all || pinned(t.e)) out.add(where + ': under the status bar: ' + what(t.e));
    }
  };
  const tooWide = where => {
    const wide = document.documentElement.scrollWidth - W;
    if (wide > 0 && !larger) {
      // Name what is too wide: an element, or words that stick out of theirs.
      const far = [...document.querySelectorAll('body *')].filter(e => {
        if (!visible(e)) return false;
        for (let p = e; p && p !== document.body; p = p.parentElement) if (getComputedStyle(p).overflowX !== 'visible') return false;
        const range = document.createRange();
        range.selectNodeContents(e);
        return Math.max(e.getBoundingClientRect().right, range.getBoundingClientRect().right) > W;
      });
      out.add(where + ': scrolls sideways by ' + wide + ' px: ' + (far.length ? what(far[far.length - 1]) : '?'));
    }
    for (const e of document.querySelectorAll(controls)) {
      if (!visible(e)) continue;
      const r = e.getBoundingClientRect(), rest = seen(e, r, e.parentElement);
      let scrolls = false;
      for (let p = e.parentElement; p; p = p.parentElement) if (/auto|scroll/.test(getComputedStyle(p).overflow)) scrolls = true;
      if (scrolls || (r.width === 0 && r.height === 0)) continue;
      if (r.right > W + 1 || r.left < -1) out.add(where + ': past the edge of the screen: ' + what(e));
      else if (!rest || rest.right - rest.left < Math.min(24, r.width * 0.6)) out.add(where + ': cut off: ' + what(e));
    }
    if (larger) return;
    // Words that a parent cuts off at its edge, with nothing that says so.
    const w = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let n; (n = w.nextNode());) {
      const e = n.parentElement;
      if (!n.data.trim() || !visible(e) || e.closest('svg,select,script,style')) continue;
      const range = document.createRange();
      range.selectNodeContents(n);
      const right = Math.max(...[...range.getClientRects()].map(r => r.right));
      for (let p = e; p && p !== document.body; p = p.parentElement) {
        const s = getComputedStyle(p);
        if (/auto|scroll/.test(s.overflowX) || s.textOverflow === 'ellipsis' || s.webkitLineClamp !== 'none') break;
        const q = p.getBoundingClientRect();
        if (s.overflowX !== 'visible' && q.width > 2 && right > q.right + 2) { out.add(where + ': words cut off: ' + what(e)); break; }
      }
    }
  };
  const look = where => {
    const end = document.documentElement.scrollHeight - H;
    tooWide(where);
    for (let y = 0, i = 0; i < 40; i++, y += H * 0.6) {
      const at = Math.min(y, Math.max(0, end));
      jump(at);
      const atStart = at === 0, atEnd = at >= end - 1;
      covered(where, atStart, atEnd);
      underTheStrips(where, atStart);
      if (atEnd) break;
    }
    jump(1e7);
    covered(where, end <= 1, true);
    jump(0);
  };
  // A part that opens over the page: all of it is reached, and it closes again.
  const opened = (box, where, closes) => {
    let last = null;
    const inside = () => [...box.querySelectorAll(controls)].filter(visible);
    const scrollers = [box, ...box.querySelectorAll('*')].filter(e => /auto|scroll/.test(getComputedStyle(e).overflowY));
    for (const end of [false, true]) {
      for (const s of scrollers) s.scrollTop = end ? 1e7 : 0;
      const all = things(box);
      for (const t of all) {
        if (t.r.left < left - 1 || t.r.right > right + 1) out.add(where + ': under the notch: ' + what(t.e));
        if (t.r.top < top - 1 && (!end || pinned(t.e) !== box)) out.add(where + ': under the status bar: ' + what(t.e));
        if (t.r.top >= 0 && t.r.bottom <= H) { const hit = over(t); if (hit && !(pinned(hit) !== pinned(t.e) && box.contains(hit))) out.add(where + ': ' + what(t.e) + ' lies under ' + what(hit)); }
      }
      if (end && (last = inside().pop())) {
        const r = last.getBoundingClientRect();
        if (r.bottom > bottom + 1 || r.top < top - 1) out.add(where + ': its last control is out of reach: ' + what(last));
      }
      if (!closes().some(c => { const r = c.getBoundingClientRect(); return visible(c) && r.top >= top - 1 && r.bottom <= bottom + 1 && !over({e: c, r}); }))
        out.add(where + ': no way to close it' + (end ? ' at its end' : ''));
      const b = box.getBoundingClientRect();
      if (b.left < -1 || b.right > W + 1) out.add(where + ': wider than the screen');
    }
    for (const s of scrollers) s.scrollTop = 0;
  };
  const closers = box => [...box.querySelectorAll('button,a')].filter(e => /^(close|cancel|not now)/i.test((e.getAttribute('aria-label') || e.innerText || '').trim()));

  document.activeElement?.blur?.();
  const wasOpen = [...document.querySelectorAll('dialog[open]')];
  wasOpen.forEach(d => d.close());
  look('page');
  for (const d of document.querySelectorAll('dialog')) {
    if (d.id === 'palette') continue; // only a keyboard opens it, and its Escape closes it
    d.showModal();
    if (d.checkVisibility()) opened(d, 'dialog #' + d.id, () => closers(d));
    d.close();
  }
  for (const d of document.querySelectorAll('.hidden.fixed')) {
    d.classList.remove('hidden');
    const by = [...document.querySelectorAll('[aria-controls="' + d.id + '"]')].filter(visible);
    if (d.id && d.checkVisibility()) opened(d, 'part #' + d.id, () => [...by, ...closers(d)]);
    d.classList.add('hidden');
  }
  const shut = [...document.querySelectorAll('main details:not([open])')].filter(d => visible(d) && !getComputedStyle(d.lastElementChild).position.match(/absolute|fixed/));
  if (shut.length) {
    shut.forEach(d => d.open = true);
    look('sections open');
    shut.forEach(d => d.open = false);
  }
  jump(0);
  return [...out].slice(0, 60);
}`

// TestEveryPageOfTheApprovals is the phone's own side: the pages at /ui/pair
// and /ui/approve, which only a paired phone opens, from the package's own list.
func TestEveryPageOfTheApprovals(t *testing.T) {
	example(t)
	w := shared.w
	status, body := w.Post(t, shared.admin, "/ui/settings/approvers/pair", url.Values{"label": {"Example phone"}})
	code := regexp.MustCompile(`tracking-widest[^>]*>([^<]+)<`).FindStringSubmatch(body)
	if status != http.StatusOK || code == nil {
		t.Fatalf("no pairing code: HTTP %d", status)
	}
	b := open(t, w, nil, phone)
	b.visit("/ui/pair")
	faults := b.phoneFaults("/ui/pair")
	b.fill("input[name=code]", strings.ReplaceAll(code[1], "-", ""))
	b.click("main button[type=submit]")
	b.reaches("/ui/approve/")

	// What an assistant asks for; only the daemon's own doors for an agent
	// make one, and the shared daemon has none.
	service := approverdevice.New(sqlite.NewApproverDeviceRepository(w.DB(t)))
	const asked = "e2e01"
	_, err := service.FileHostAction(context.Background(), "e2e", approverdevice.HostActionRequest{
		RequestID: asked, Digest: strings.Repeat("d", 64), Surface: "cli", TimeoutSeconds: 3600, PatternKey: "rm_recursive_in_a_long_named_folder",
		Command:     "rm -rf /srv/bikeshop/website/releases/2026-06-30T21-15-00Z-the-release-before-the-summer-sale",
		Description: "recursive delete", PatternKeys: []string{"rm"}, AllowedChoices: []string{"once", "session", "deny"}})
	if err != nil {
		t.Fatal(err)
	}
	opened := []string{"/ui/pair"}
	for _, r := range approverdevice.Routes() {
		path := strings.Replace(r.Path, "apr_example", approverdevice.HostActionID("e2e", asked), 1)
		if r.Method != http.MethodGet || slices.Contains(opened, path) || notForTheApprovals[path] != "" {
			continue
		}
		b.visit(path)
		b.clean(path)
		for _, f := range js[[]string](b, checkPage) {
			faults = append(faults, path+": "+f)
		}
		faults = append(faults, b.phoneFaults(path)...)
		opened = append(opened, path)
	}
	for _, f := range faults {
		t.Error(f)
	}
	t.Logf("opened %d pages of the approvals: %s; not opened: %v", len(opened), strings.Join(opened, " "), notForTheApprovals)
}

var notForTheApprovals = map[string]string{
	"/ui/pair/wait":                                 "sends a paired phone on; needs a second phone that waits",
	"/ui/approve/memory/proj_example":               "needs memory, which SQLite has not",
	"/ui/approve/memory/proj_example/export":        "a file, not a page",
	"/ui/approve/memory/proj_example/forget-source": "needs memory, which SQLite has not",
	"/ui/approve/connectors/agenda":                 "needs an agent namespace; no example yet",
}

// TestEveryPageWithMuchData holds the lists to the same check with what the
// example data has not: a long list, long names, and names without a space.
func TestEveryPageWithMuchData(t *testing.T) {
	const project, unbroken = "north-side-bicycle-workshop-and-rental-station", "https://shop.example/bells/front-door/0123456789abcdef0123456789abcdef0123456789abcdef"
	const name = "Bicycle workshop, rental station and second-hand shop on the north side of the river, including the Fahrradreparaturwerkstattverwaltung"
	w := testbed.Start(t, testbed.Options{Files: map[string]string{"projects/" + project + ".yaml": testbed.Project(project, name)}})
	p := w.SignIn(t, testbed.Administrator)
	mission := w.StartMission(t, project, "Keep every price of the spare parts up to date as in "+unbroken+", and say which supplier of Fahrradreparaturwerkstattverwaltungssoftware is late.")
	w.WaitMission(t, project, mission, func(m testbed.Mission) bool { return m.Turn > 0 && !m.Running })
	// Planted, not run: 120 jobs in every state a list shows, a third of them the mission's.
	states := []string{"COMPLETED", "FAILED", "CANCELLED"}
	for i := range 120 {
		var of any
		if i%3 == 0 {
			of = mission
		}
		prompt := []string{"Compare the offers of " + unbroken, "Fahrradreparaturwerkstattverwaltungssoftwareauswahl", strings.Repeat("Order brake pads, chains and bells for the summer. ", 12)}[i/3%3]
		at := time.Now().Add(-time.Duration(i) * time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z")
		if _, err := w.DB(t).Exec(`INSERT INTO tasks (id, project_id, mission_id, status, creation_source, attempt, max_attempts, payload,
			last_error, last_error_class, created_at, updated_at) VALUES (?, ?, ?, ?, 'USER', 1, 1, ?, ?, 'DEPENDENCIES_MISSING', ?7, ?7)`,
			fmt.Sprintf("task_20261226000000_%016x", i), project, of, states[i%len(states)],
			fmt.Sprintf(`{"context":{"prompt":%q}}`, prompt), "no such file: "+unbroken, at); err != nil {
			t.Fatal(err)
		}
	}
	b := open(t, w, p, phone)
	for _, path := range []string{"/ui/", "/ui/inbox", "/ui/tasks", "/ui/tasks?project=" + project, "/ui/projects", "/ui/projects/" + project,
		"/ui/missions", "/ui/missions/" + project + "/" + mission, "/ui/missions/" + project + "/" + mission + "?tab=talk",
		"/ui/missions/" + project + "/" + mission + "?tab=rules", "/ui/tasks/task_20261226000000_0000000000000001"} {
		b.visit(path)
		b.clean(path)
		for _, f := range append(js[[]string](b, checkPage), b.phoneFaults(path)...) {
			t.Errorf("%s: %s", path, f)
		}
	}
}
