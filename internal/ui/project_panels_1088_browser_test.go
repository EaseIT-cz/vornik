package ui

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// GitHub #1088: a deferred panel's placeholder loads its fragment after the
// page. A 404 from the scope gate or a dropped connection has no panel body to
// swap in, so console.js marks the placeholder failed and keeps its direct
// link instead of leaving "Loading…" on the page. A 200 replaces it once.
const panelTestPage = `<!doctype html><html>%s<body>
<div id="ok" data-panel-placeholder hx-get="/frag/ok" hx-trigger="load" hx-swap="outerHTML">Spend: Loading… <a href="/frag/ok">Open this panel</a></div>
<div id="gone" data-panel-placeholder hx-get="/frag/gone" hx-trigger="load" hx-swap="outerHTML">Drift: Loading… <a href="/frag/gone">Open this panel</a></div>
<details id="sw" data-panel-placeholder hx-get="/frag/gone" hx-trigger="toggle once" hx-swap="outerHTML"><summary>Swarm</summary><p data-panel-note>Role quality loads when this panel opens. <a href="/frag/gone">Open with role quality</a></p><p>roles</p></details>
</body></html>`

func TestProjectPanelPlaceholders_SwapOnceOrSayTheyFailed_1088(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srvUI := NewServer()
	var okHits atomic.Int32
	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", srvUI.Handler()))
	mux.HandleFunc("/frag/ok", func(w http.ResponseWriter, _ *http.Request) {
		okHits.Add(1)
		_, _ = fmt.Fprint(w, `<div id="spend-panel" data-panel="spend">Spend 24h $1.00</div>`)
	})
	mux.HandleFunc("/frag/gone", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("/t", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var head bytes.Buffer
		if err := srvUI.templates.ExecuteTemplate(&head, "pageHead", map[string]any{"Title": "panels"}); err != nil {
			t.Errorf("render pageHead: %v", err)
		}
		_, _ = fmt.Fprintf(w, panelTestPage, head.String())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	page := startCDP(t, chrome).newPage(t)
	page.navigate(t, srv.URL+"/t")

	js := func(expr string) string {
		t.Helper()
		var out string
		if err := page.eval(`(() => { `+expr+` })()`, &out); err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		return out
	}
	waitFor := func(what, expr string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for js(expr) != "true" {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	waitFor("the ok panel", `return String(document.getElementById('spend-panel') !== null)`)
	if got := js(`return String(document.getElementById('ok') === null)`); got != "true" {
		t.Errorf("the placeholder is still on the page next to its panel")
	}

	waitFor("the failed panel", `return String(document.getElementById('gone').hasAttribute('data-panel-failed'))`)
	if got := js(`return document.getElementById('gone').textContent`); got != "Could not load this panel. Open this panel" {
		t.Errorf("failed placeholder reads %q", got)
	}
	if got := js(`return document.querySelector('#gone a').getAttribute('href')`); got != "/frag/gone" {
		t.Errorf("failed placeholder lost its direct link: %q", got)
	}

	// The collapsed swarm panel loads only when opened, and a failure keeps
	// the panel and its summary.
	if got := js(`return String(document.getElementById('sw').hasAttribute('data-panel-failed'))`); got != "false" {
		t.Errorf("the swarm panel loaded before it was opened")
	}
	js(`document.getElementById('sw').open = true; return ''`)
	waitFor("the failed swarm panel", `return String(document.getElementById('sw').hasAttribute('data-panel-failed'))`)
	if got := js(`return document.querySelector('#sw summary').textContent`); got != "Swarm" {
		t.Errorf("the swarm panel lost its summary: %q", got)
	}
	if got := js(`return String(document.querySelector('#sw [data-panel-note]') === null) + '|' + document.querySelector('#sw summary').nextElementSibling.textContent`); got != "true|Could not load this panel. Open with role quality" {
		t.Errorf("the failed swarm panel reads %q: the stale note must go and the error line follow the summary", got)
	}

	time.Sleep(300 * time.Millisecond)
	if n := okHits.Load(); n != 1 {
		t.Errorf("the ok fragment was fetched %d times, want once", n)
	}
}
