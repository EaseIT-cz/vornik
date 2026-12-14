//go:build phoneprobe

package ui

// A measuring probe, not a test (GitHub #1089, as-built record): it drives a
// RUNNING console at phone size and writes one JSON line per page. Never runs
// in CI (build tag phoneprobe). Usage:
//
//	PHONE_PROBE_URL=http://localhost:8080 PHONE_PROBE_KEY_FILE=<file> PHONE_PROBE_OUT=<file> \
//	  go test -tags phoneprobe ./internal/ui/ -run TestPhoneProbe -timeout 30m
//
// The key is read from a file and sent as a request header; it is never
// printed or written.

import (
	"encoding/json"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

const phoneProbeJS = `(() => {
  const vw = innerWidth, de = document.documentElement;
  const scroller = el => { for (let p = el.parentElement; p; p = p.parentElement) {
      const o = getComputedStyle(p).overflowX; if (o === 'auto' || o === 'scroll' || o === 'hidden') return true; } return false; };
  const label = el => el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') +
      (el.className && typeof el.className === 'string' ? '.' + el.className.trim().split(/\s+/).slice(0, 3).join('.') : '');
  const wide = [];
  for (const el of document.body.querySelectorAll('*')) {
    const r = el.getBoundingClientRect();
    if (window.__probeAll ? (r.right <= vw + 1 && r.left <= vw) : (r.width === 0 || r.right <= vw + 1 || scroller(el))) continue;
    if (window.__probeAll && scroller(el)) continue;
    wide.push({el: label(el), right: Math.round(r.right), text: (el.innerText || '').trim().slice(0, 60), pos: getComputedStyle(el).position, w: Math.round(r.width)});
  }
  wide.sort((a, b) => b.right - a.right);
  const ctl = [...document.querySelectorAll('a[href], button, input:not([type=hidden]), select, textarea, summary, [role=button]')]
    .filter(el => { const r = el.getBoundingClientRect(); const s = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none'; });
  const small = ctl.filter(el => { const r = el.getBoundingClientRect(); return Math.min(r.width, r.height) < 44; });
  const tiny = ctl.filter(el => { const r = el.getBoundingClientRect(); return Math.min(r.width, r.height) < 32; });
  const bar = document.querySelector('[data-phone-bar]');
  const barH = bar && getComputedStyle(bar).display !== 'none' ? bar.getBoundingClientRect().height : 0;
  const tables = [...document.querySelectorAll('table')].filter(t => t.scrollWidth > t.clientWidth + 1 || t.getBoundingClientRect().right > vw + 1).length;
  return JSON.stringify({vw, sw: de.scrollWidth, height: de.scrollHeight, overflow: de.scrollWidth > vw + 1,
    widest: wide.slice(0, 4), controls: ctl.length, under44: small.length, under32: tiny.length,
    barHeight: Math.round(barH), bodyPadBottom: getComputedStyle(document.body).paddingBottom, clippedTables: tables,
    title: document.title, status: document.querySelector('meta[name=viewport]') ? 'viewport' : 'NO-VIEWPORT-META'});
})()`

const phoneProbeLinksJS = `JSON.stringify([...document.querySelectorAll('a[href^="/ui/"]')].map(a => a.getAttribute('href')))`

func TestPhoneProbe(t *testing.T) {
	base := os.Getenv("PHONE_PROBE_URL")
	keyFile := os.Getenv("PHONE_PROBE_KEY_FILE")
	outPath := os.Getenv("PHONE_PROBE_OUT")
	if base == "" || keyFile == "" || outPath == "" {
		t.Skip("PHONE_PROBE_URL, PHONE_PROBE_KEY_FILE and PHONE_PROBE_OUT are required")
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(raw))
	chrome := findHeadlessChrome(t)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatalf("viewport: %v", err)
	}
	_ = page.b.call(page.session, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{"top": 47, "bottom": 34}}, nil)
	_ = page.b.call(page.session, "Network.enable", map[string]any{}, nil)
	if err := page.b.call(page.session, "Network.setExtraHTTPHeaders", map[string]any{"headers": map[string]any{"X-API-Key": key}}, nil); err != nil {
		t.Fatalf("headers: %v", err)
	}

	seeds := strings.Fields(os.Getenv("PHONE_PROBE_SEEDS"))
	crawl := map[string]bool{"/ui/": true, "/ui/admin/": true, "/ui/manage": true}
	for _, s := range strings.Fields(os.Getenv("PHONE_PROBE_CRAWL")) {
		crawl[s] = true
	}
	queue := append([]string{}, seeds...)
	seen := map[string]bool{}
	skip := func(p string) bool {
		for _, bad := range []string{"/logout", "format=", "/export", "/delete", "/download", "/raw", "/static/", "/events", "/stream", "/sse"} {
			if strings.Contains(p, bad) {
				return true
			}
		}
		return false
	}
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	enc := json.NewEncoder(out)
	limit := 90
	for len(queue) > 0 && len(seen) < limit {
		p := queue[0]
		queue = queue[1:]
		if u, err := url.Parse(p); err == nil {
			p = u.Path
			if u.RawQuery != "" && strings.Contains(u.RawQuery, "id=") {
				p += "?" + u.RawQuery
			}
		}
		if seen[p] || skip(p) {
			continue
		}
		seen[p] = true
		loadMs := probeNavigate(page, strings.TrimRight(base, "/")+p)
		time.Sleep(1500 * time.Millisecond) // let htmx fragments land
		var res map[string]any
		var s string
		if os.Getenv("PHONE_PROBE_ALL") != "" {
			var ignored string
			_ = page.eval(`window.__probeAll = true; ''`, &ignored)
		}
		if err := page.eval(phoneProbeJS, &s); err != nil {
			res = map[string]any{"error": err.Error()}
		} else {
			_ = json.Unmarshal([]byte(s), &res)
		}
		if res == nil {
			res = map[string]any{}
		}
		res["path"] = p
		res["loadMs"] = loadMs
		if os.Getenv("PHONE_PROBE_POSITIONED") != "" {
			var pos string
			_ = page.eval(`(() => [...document.querySelectorAll('*')].filter(el => { const cs = getComputedStyle(el); const r = el.getBoundingClientRect();
				return (cs.position === 'absolute' || cs.position === 'fixed') && r.right > innerWidth + 1; }).slice(0, 6).map(el => { const r = el.getBoundingClientRect(); const cs = getComputedStyle(el);
				return el.tagName.toLowerCase() + '.' + String(el.className).trim().split(/\s+/).slice(0, 5).join('.') + ' right=' + Math.round(r.right) + ' w=' + Math.round(r.width) + ' pos=' + cs.position + ' vis=' + cs.visibility + ' | ' + (el.innerText || '').trim().slice(0, 50); }).join('\n'))()`, &pos)
			res["positioned"] = pos
		}
		if sel := os.Getenv("PHONE_PROBE_CHAIN"); sel != "" {
			var chain string
			_ = page.eval(`(() => { const out = []; for (let el = document.querySelector(`+jsString(sel)+`); el; el = el.parentElement) {
				const r = el.getBoundingClientRect(), cs = getComputedStyle(el);
				out.push(el.tagName.toLowerCase() + '.' + String(el.className).trim().split(/\s+/).slice(0, 4).join('.') + ' w=' + Math.round(r.width) + ' sw=' + el.scrollWidth + ' ox=' + cs.overflowX + ' disp=' + cs.display + ' pos=' + cs.position + ' minw=' + cs.minWidth); }
				return out.join('\n'); })()`, &chain)
			res["chain"] = chain
		}
		_ = enc.Encode(res)
		if crawl[p] {
			var ls string
			if err := page.eval(phoneProbeLinksJS, &ls); err == nil {
				var links []string
				_ = json.Unmarshal([]byte(ls), &links)
				sort.Strings(links)
				queue = append(queue, links...)
			}
		}
	}
	t.Logf("probed %d pages into %s", len(seen), outPath)
}

// probeNavigate loads url and waits up to 15 s for a usable DOM; unlike the
// harness's navigate it never fails the run on a page that redirects or
// holds a connection open. It returns the milliseconds waited (-1: timed out).
func probeNavigate(page *cdpPage, url string) int64 {
	start := time.Now()
	var before string
	_ = page.eval(`String(performance.timeOrigin)`, &before)
	if err := page.b.call(page.session, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		return -1
	}
	for time.Since(start) < 15*time.Second {
		var state string
		if page.eval(`String(performance.timeOrigin) + '|' + document.readyState`, &state) == nil {
			parts := strings.SplitN(state, "|", 2)
			if len(parts) == 2 && parts[0] != before && parts[1] != "loading" {
				return time.Since(start).Milliseconds()
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return -1
}
