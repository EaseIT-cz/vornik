package ui

// GitHub #1089, slice 3 (ui-phone-first-design.md, "The change
// (2026-12-12, GitHub #1089, slice 3)"): a console table wider than a phone
// becomes cards. Found at: production (18 of 55 pages had a table wider than
// its box at 390 px). Regression test at: integration (the console handler
// and console.js in headless Chromium). Lower because: production's data is
// not in CI; fixtures and a test page reproduce each case.

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// tableCardsCheckJS reports, for every visible table, whether it is wider
// than its box, and for each vk-cards table the cells, roles and header
// controls that break the design's rules.
const tableCardsCheckJS = `(() => {
  const out = {examined: 0, cards: 0, overflow: [], problems: []};
  const boxOf = t => { for (let p = t.parentElement; p; p = p.parentElement) { const o = getComputedStyle(p).overflowX; if (o === 'auto' || o === 'scroll') return p; } return null; };
  for (const t of document.querySelectorAll('table')) {
    const r = t.getBoundingClientRect();
    if (r.width === 0 || getComputedStyle(t).display === 'none') continue;
    out.examined++;
    const box = boxOf(t);
    const wide = box ? box.scrollWidth > box.clientWidth + 1 : r.width > t.parentElement.clientWidth + 1;
    if (wide) out.overflow.push((t.id || t.className || 'table') + ' ' + Math.round(box ? box.scrollWidth : r.width));
    if (!t.classList.contains('vk-cards')) continue;
    out.cards++;
    const name = t.id || 'table';
    if (t.getAttribute('role') !== 'table') out.problems.push(name + ': no table role');
    const thead = t.tHead;
    if (thead && getComputedStyle(thead).display === 'none') out.problems.push(name + ': the header row is display:none');
    if (thead) for (const c of thead.querySelectorAll('a[href], button')) if (c.getAttribute('tabindex') !== '-1') out.problems.push(name + ': a header control is in the tab order');
    const heads = thead ? [...thead.rows[0].cells].map(c => c.textContent.trim()) : [];
    for (const row of t.tBodies[0] ? t.tBodies[0].rows : []) {
      if (row.getAttribute('role') !== 'row') out.problems.push(name + ': a row without its role');
      let col = 0;
      [...row.cells].forEach((cell, i) => {
        const span = cell.colSpan || 1;
        if (cell.getAttribute('role') !== 'cell') out.problems.push(name + ': a cell without its role');
        const head = span === 1 ? heads[col] : '';
        const title = i === 0 && cell.classList.contains('vk-card-title');
        if (head && !title && !cell.querySelector(':scope > .vk-cell-label')) out.problems.push(name + ': cell under "' + head + '" has no label');
        col += span;
      });
    }
  }
  return JSON.stringify(out);
})()`

type tableCardsReport struct {
	Examined, Cards    int
	Overflow, Problems []string
}

func phonePageAt(t *testing.T, chrome string, width int) *cdpPage {
	t.Helper()
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 2, "mobile": width < 768}, nil); err != nil {
		t.Fatalf("viewport override: %v", err)
	}
	return page
}

func TestConsoleTablesFitAPhone_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.auditRepo = longIDAuditRepo{}
	srv.healingTriggerRepo = oneTriggerRepo{}
	mux := http.NewServeMux()
	mux.Handle("GET /ui/admin/blackbox", http.StripPrefix("/ui", http.HandlerFunc(srv.AdminBlackBox)))
	mux.Handle("/", http.StripPrefix("/ui", srv.Handler()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := phonePageAt(t, chrome, 390)
	examined, cards := 0, 0
	for _, path := range []string{"/ui/projects/p1", "/ui/spend", "/ui/audit", "/ui/admin/blackbox", "/ui/projects/p1/config/form"} {
		page.navigate(t, ts.URL+path)
		time.Sleep(300 * time.Millisecond) // fonts.ready and the observer settle
		var rep tableCardsReport
		page.evalJSON(t, tableCardsCheckJS, &rep)
		examined += rep.Examined
		cards += rep.Cards
		for _, o := range rep.Overflow {
			t.Errorf("%s: a table is wider than its box on a 390 px phone: %s", path, o)
		}
		for _, p := range rep.Problems {
			t.Errorf("%s: %s", path, p)
		}
	}
	if examined == 0 {
		t.Fatal("no tables examined on the fixture pages")
	}
	t.Logf("examined %d visible tables on the fixture pages; %d became cards", examined, cards)
}

// The edge cases the design names, on one test page served with the console's
// own head (console.js and the stylesheet).
const tableCasesPage = `<!doctype html><html>%s<body><main style="padding:8px">
<div class="overflow-x-auto"><table id="wide"><thead><tr><th><a href="?sort=name">Name</a></th><th>Status</th><th>Owner</th><th>Created</th><th>Updated</th><th></th></tr></thead>
<tbody><tr><td>alpha-project-with-a-long-name</td><td>running</td><td>operator@example.org</td><td>2026-12-12 08:00:00</td><td>2026-12-12 09:00:00</td><td><button>Stop</button></td></tr>
<tr><td colspan="6">No more rows.</td></tr></tbody></table></div>
<div class="overflow-x-auto"><table id="checkfirst"><thead><tr><th>Select</th><th>Trigger</th><th>Workflow</th><th>Baseline</th><th>Comparison</th></tr></thead>
<tbody id="checkbody"><tr><td><input type="checkbox"></td><td>success_rate_drop_for_a_long_time</td><td>dev-pipeline-with-review</td><td>0.90 over 7 days</td><td>0.52 over 7 days</td></tr></tbody></table></div>
<div class="overflow-x-auto"><table id="rowspan"><thead><tr><th>A</th><th>B</th><th>C</th><th>D</th></tr></thead>
<tbody><tr><td rowspan="2">a-very-long-cell-value-here</td><td>b-very-long-cell-value</td><td>c-very-long-cell-value</td><td>d-very-long-cell-value</td></tr><tr><td>b</td><td>c</td><td>d</td></tr></tbody></table></div>
<div class="overflow-x-auto"><table id="partial"><thead><tr><th>Role</th><th>tool-one-long</th><th>tool-two-long</th><th>tool-three-long</th></tr></thead>
<tbody><tr><td>reviewer-role-long-name</td><td colspan="3">free: every tool is allowed for this role</td></tr></tbody></table></div>
<div class="overflow-x-auto"><table id="outer"><thead><tr><th>Outer</th><th>Inner</th></tr></thead>
<tbody><tr><td>outer-cell-with-a-long-value-in-it</td><td><table id="inner"><thead><tr><th>X</th><th>Y</th></tr></thead><tbody><tr><td>inner-x-long-value</td><td>inner-y-long-value</td></tr></tbody></table></td></tr></tbody></table></div>
<div class="overflow-x-auto"><table id="tworows"><thead><tr><th>Group-one</th><th>Group-two</th><th>Group-three</th><th>Group-four</th></tr><tr><th>a-header</th><th>b-header</th><th>c-header</th><th>d-header</th></tr></thead>
<tbody><tr><td>averylongvalueintworowsaaaa</td><td>bverylongvalueintworowsbbbb</td><td>cverylongvalueintworowscccc</td><td>dverylongvalueintworowsdddd</td></tr></tbody></table></div>
<div id="tabpanel" hidden><div class="overflow-x-auto"><table id="intab"><thead><tr><th>Key</th><th>Value</th><th>Source</th><th>Updated</th></tr></thead>
<tbody><tr><td>a-configuration-key-name</td><td>a-long-configuration-value</td><td>projects/assistant.yaml</td><td>2026-12-12 09:00</td></tr></tbody></table></div></div>
<details id="det"><summary>More</summary><div class="overflow-x-auto"><table id="hidden"><thead><tr><th>Key</th><th>Value</th><th>Source</th><th>Updated</th></tr></thead>
<tbody><tr><td>a-configuration-key-name</td><td>a-long-configuration-value</td><td>projects/assistant.yaml</td><td>2026-12-12 09:00</td></tr></tbody></table></div></details>
</main></body></html>`

func TestConsoleTableCards_EdgeCases_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srvUI := NewServer()
	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", srvUI.Handler()))
	mux.HandleFunc("/t", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var head bytes.Buffer
		if err := srvUI.templates.ExecuteTemplate(&head, "pageHead", map[string]any{"Title": "tables"}); err != nil {
			t.Errorf("render pageHead: %v", err)
		}
		_, _ = fmt.Fprintf(w, tableCasesPage, head.String())
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := phonePageAt(t, chrome, 390)
	page.navigate(t, ts.URL+"/t")
	time.Sleep(300 * time.Millisecond)
	js := func(expr string) string {
		t.Helper()
		var out string
		if err := page.eval(`(() => { `+expr+` })()`, &out); err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		return out
	}
	marked := func(id string) string {
		return js(`return String(document.getElementById(` + jsString(id) + `).classList.contains('vk-cards'))`)
	}
	for id, want := range map[string]string{"wide": "true", "checkfirst": "true", "rowspan": "false", "partial": "false", "outer": "false", "inner": "false", "intab": "false", "tworows": "false"} {
		if got := marked(id); got != want {
			t.Errorf("table %s marked=%s, want %s", id, got, want)
		}
	}
	var rep tableCardsReport
	page.evalJSON(t, tableCardsCheckJS, &rep)
	for _, p := range rep.Problems {
		t.Errorf("%s", p)
	}
	if got := js(`return document.querySelector('#wide tbody td').classList.contains('vk-card-title') ? 'title' : 'line'`); got != "title" {
		t.Errorf("the wide table's first cell (text, no control) should be the card title, got %s", got)
	}
	if got := js(`return document.querySelector('#checkfirst tbody td').classList.contains('vk-card-title') ? 'title' : 'line'`); got != "line" {
		t.Errorf("a first cell holding a checkbox must not be the title, got %s", got)
	}
	if got := js(`return document.querySelector('#wide tbody tr:last-child td').querySelector('.vk-cell-label') ? 'label' : 'none'`); got != "none" {
		t.Errorf("a cell spanning the whole row should carry no label, got %s", got)
	}
	// A swap appends a row to a carded table: the new row gets labels and the
	// table stays cards.
	js(`const tr = document.createElement('tr'); tr.innerHTML = '<td><input type="checkbox"></td><td>new-trigger-name-long</td><td>w</td><td>b</td><td>c</td>';
		document.getElementById('checkbody').appendChild(tr);
		document.body.dispatchEvent(new CustomEvent('htmx:afterSettle', {bubbles: true, detail: {elt: document.getElementById('checkbody')}})); return ''`)
	time.Sleep(100 * time.Millisecond)
	if got := marked("checkfirst"); got != "true" {
		t.Errorf("a second settle unmarked a carded table")
	}
	if got := js(`return String(document.querySelectorAll('#checkfirst tbody tr:last-child .vk-cell-label').length)`); got != "5" {
		t.Errorf("the appended row has %s label spans, want 5 (one per column; its first cell holds a checkbox, so it is not a title)", got)
	}
	// A swap that replaces the header row of a carded table: the new header
	// gets its roles and its links leave the tab order again.
	js(`const head = document.querySelector('#checkfirst thead');
		head.innerHTML = '<tr><th><a href="?sort=sel">Select</a></th><th>Trigger</th><th>Workflow</th><th>Baseline</th><th>Comparison</th></tr>';
		document.body.dispatchEvent(new CustomEvent('htmx:afterSettle', {bubbles: true, detail: {elt: head}})); return ''`)
	time.Sleep(100 * time.Millisecond)
	if got := js(`const th = document.querySelector('#checkfirst thead th'); return th.getAttribute('role') + '|' + th.querySelector('a').getAttribute('tabindex')`); got != "columnheader|-1" {
		t.Errorf("a swapped-in header of a carded table: role|tabindex = %s, want columnheader|-1", got)
	}
	// A table in a display:none container measures 0 and is not marked; the
	// ResizeObserver tests it when the container is shown. (Chromium lays out
	// a closed details' contents, so that table may be marked at load; either
	// way it must be cards once opened.)
	js(`document.getElementById('tabpanel').hidden = false; document.getElementById('det').open = true; return ''`)
	deadline := time.Now().Add(3 * time.Second)
	for (marked("intab") != "true" || marked("hidden") != "true") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := marked("intab"); got != "true" {
		t.Errorf("a wide table revealed by showing its hidden panel was not marked")
	}
	if got := marked("hidden"); got != "true" {
		t.Errorf("a wide table in an opened details is not cards")
	}
	// Widening past 768 px unmarks every table and leaves no trace.
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 1024, "height": 844, "deviceScaleFactor": 1, "mobile": false}, nil); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	left := ""
	for time.Now().Before(deadline) {
		left = js(`return String(document.querySelectorAll('.vk-cards, .vk-cell-label, .vk-card-title, table [role], table[role], thead [tabindex="-1"], [data-vk-marked], [data-vk-tabindex]').length)`)
		if left == "0" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if left != "0" {
		t.Errorf("after widening to 1024 px, %s marks remain (class, label, role or tabindex)", left)
	}
	if strings.Contains(js(`return document.querySelector('#wide thead a').outerHTML`), "tabindex") {
		t.Error("the header sort link kept a tabindex after unmarking")
	}
}
