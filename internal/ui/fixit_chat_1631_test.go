package ui

// GitHub #1631, found at production (the operator, 2026-12-29): the repair chat
// did not have the Ask page's box, button and bubbles, Enter did not send, and
// the sent words stayed in the box. Regression test at: integration (headless
// Chromium over the real handlers, a stub for the model). Lower because: no
// lane reaches the operator's own installation.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// repairDoctor1631 answers when released and keeps the talk in its row.
type repairDoctor1631 struct {
	stubUIFixItDoctor
	mu      sync.Mutex
	row     *persistence.FixItSession
	turns   []map[string]any
	fail    bool
	release chan struct{}
}

func (d *repairDoctor1631) SessionScope(context.Context, string, string) (string, string, bool, error) {
	return "proj-mine", "failed_task", true, nil
}

func (d *repairDoctor1631) Converse(_ context.Context, _, _, _, _, _, msg string) (*api.FixItResult, error) {
	<-d.release
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return nil, errors.New("the model is away")
	}
	const answer = "The **format rule** refused the first run."
	d.turns = append(d.turns, map[string]any{"role": "user", "content": msg},
		map[string]any{"role": "assistant", "content": answer, "envelope": map[string]any{"message": answer}})
	d.row.Transcript, _ = json.Marshal(d.turns)
	return &api.FixItResult{SessionID: d.row.ID}, nil
}

func (d *repairDoctor1631) Get(_ context.Context, id string) (*persistence.FixItSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id != d.row.ID {
		return nil, persistence.ErrNotFound
	}
	row := *d.row
	return &row, nil
}

func TestRepairChat1631_LooksAndWorksLikeAsk(t *testing.T) {
	chrome := findHeadlessChrome(t)
	d := &repairDoctor1631{release: make(chan struct{}), row: &persistence.FixItSession{ID: "fix-1", ProjectID: "proj-mine", FailureKind: "failed_task", FailureRefID: "t1"}}
	d.openingSummary = "Here's what I can see about this failed task:\n\n• Step 1 error detail: found **bold** words"
	repotest.AssertMiss(t, "FixItSessionRepository.Get", func() (*persistence.FixItSession, error) { return d.Get(context.Background(), "unknown") })
	srv := NewServer(WithFixItDoctor(d), WithFixItSessionReader(d))
	ts := httptest.NewServer(http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, scopedIdentityReq(r))
	})))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	js := func(expr string) (v any) {
		t.Helper()
		require.NoError(t, page.eval(expr, &v))
		return v
	}
	until := func(expr string) {
		t.Helper()
		require.Eventually(t, func() bool { var ok bool; return page.eval(expr, &ok) == nil && ok }, 10*time.Second, 50*time.Millisecond, expr)
	}
	size := func(w, h int) {
		require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": w < 768}, nil))
	}
	const talk = `document.querySelector('#fixit-transcript').innerText`
	enter := func(text string) {
		js(`(() => { const b = document.querySelector('#fixit-text'); b.focus(); b.value = '` + text + `'; b.dispatchEvent(new Event('input', {bubbles: true}));
			b.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true})); return true; })()`)
	}

	size(1280, 800)
	page.navigate(t, ts.URL+"/ui/fixit/failed_task/t1?project=proj-mine")
	require.Equal(t, true, js(`!!document.querySelector('#fixit-message .chat-composer .chat-send[aria-label="Send"]')`))
	require.Equal(t, true, js(`(() => { const r = document.querySelector('#fixit-message .chat-send').getBoundingClientRect(); return Math.abs(r.width - r.height) < 1; })()`), "a round button")
	require.Contains(t, js(talk), "**bold**", "the opening quotes error text as it is")
	page.shot(t, "repair-open")

	js(`(() => { const real = window.matchMedia; window.matchMedia = q => q === '(pointer: fine)' ? {matches: true} : real.call(window, q); return true; })()`) // headless has no mouse
	enter("Why did it fail")
	until(`!!document.querySelector('#fixit-transcript [data-pending] .chat-thinking')`)
	require.Contains(t, js(talk), "Why did it fail")
	require.Equal(t, "", js(`document.querySelector('#fixit-text').value`), "the sent words leave the box")
	enter("Sent twice") // a second one while the first is on its way stays in the box
	require.Equal(t, "Sent twice", js(`document.querySelector('#fixit-text').value`))
	js(`(() => { document.querySelector('#fixit-text').value = ''; return true; })()`)
	d.release <- struct{}{}
	until(`!!document.querySelector('#fixit-transcript .chat-assistant > .chat-md strong')`)
	require.Equal(t, 1.0, js(`document.querySelectorAll('#fixit-transcript .chat-user').length`))
	require.Equal(t, false, js(`!!document.querySelector('#fixit-transcript [data-pending]')`))
	page.shot(t, "repair-answered")

	// No answer: the words go back into the box and the talk stays.
	d.mu.Lock()
	d.fail = true
	d.mu.Unlock()
	enter("And the second run")
	d.release <- struct{}{}
	until(`!!document.querySelector('#fixit-transcript [data-unsent]')`)
	until(`document.querySelector('#fixit-text').value === 'And the second run'`)
	require.Contains(t, js(talk), "format rule")

	// No connection: the same.
	offline := func(off bool) {
		require.NoError(t, page.b.call(page.session, "Network.enable", map[string]any{}, nil))
		require.NoError(t, page.b.call(page.session, "Network.emulateNetworkConditions", map[string]any{"offline": off, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1}, nil))
	}
	offline(true)
	enter("Said into the dark")
	until(`document.querySelector('#fixit-text').value === 'Said into the dark' && !document.querySelector('#fixit-transcript [data-pending]')`)
	require.Contains(t, js(talk), "format rule")
	offline(false)

	size(390, 664)
	js(`(() => { document.activeElement.blur(); scrollTo(0, 1e6); return true; })()`)
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, true, js(`document.querySelector('#fixit-message .chat-send').getBoundingClientRect().bottom <= document.querySelector('[data-phone-bar]').getBoundingClientRect().top + 0.5`), "the button is above the phone's bar")
	require.Equal(t, true, js(`document.documentElement.scrollWidth <= innerWidth + 1`), "not wider than the phone")
	page.shot(t, "repair-phone")

	size(1280, 800)
	js(`(() => { document.documentElement.dataset.theme = 'dark'; return true; })()`)
	page.shot(t, "repair-dark")
}

func TestWizardChat1631_HasTheSharedBox(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv := NewServer()
	ts := httptest.NewServer(http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	})))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	page.navigate(t, ts.URL+"/ui/projects/new/wizard")
	var got struct {
		Box, Round, Reply bool
		Said, Left        string
	}
	page.evalJSON(t, `(() => { const q = s => document.querySelector(s), box = q('#wizard-input'), send = q('#wizard-form .chat-composer #wizard-submit.chat-send'), r = send.getBoundingClientRect();
		const real = window.matchMedia; window.matchMedia = m => m === '(pointer: fine)' ? {matches: true} : real.call(window, m); // headless has no mouse
		box.value = 'A shop for lamps'; box.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true}));
		return JSON.stringify({Box: !!send, Round: Math.abs(r.width - r.height) < 1, Reply: !!q('#wizard-transcript .chat-assistant > .chat-md'), Said: q('#wizard-transcript .chat-user')?.textContent || '', Left: box.value}); })()`, &got)
	page.shot(t, "wizard")
	require.True(t, got.Box && got.Round && got.Reply, "%+v", got)
	require.Equal(t, "A shop for lamps", got.Said, "Enter sends")
	require.Empty(t, got.Left)
	// This server has no API: the words come back.
	require.Eventually(t, func() bool {
		var back bool
		return page.eval(`document.querySelector('#wizard-input').value === 'A shop for lamps' && !document.querySelector('#wizard-transcript .chat-user')`, &back) == nil && back
	}, 5*time.Second, 50*time.Millisecond)
}

// GitHub #1639, found at review (reading the code at 35b9b46dd, 2026-12-29):
// a request that fails before an answer arrives (connection dropped, fetch
// aborted) emptied #wizard-input but never restored it, unlike a server
// refusal (#1631). Regression tests at: integration (headless Chromium
// over the real handlers). Lower because: no lane reaches the operator's
// own installation; the contract test below pins the same guard where no
// browser is installed.

// TestWizardChat1639_CatchRestoresOnlyBeforeAnAnswer pins the guard in
// submitWizardTurn's catch branch at the rendered-page level, where a
// browser would see it: an answered flag set once the successful body
// is read, unsent() called in catch only while the flag is unset.
// Before the fix the catch held only the "Network error" line and no
// flag, so this fails.
func TestWizardChat1639_CatchRestoresOnlyBeforeAnAnswer(t *testing.T) {
	var out strings.Builder
	if err := NewServer().templates.ExecuteTemplate(&out, "projects_new_wizard.html", &WizardPageData{ResumeTranscript: []wizardTurn{}}); err != nil {
		t.Fatalf("render: %v", err)
	}
	body := out.String()
	// The flag starts unset, before the fetch.
	flag := strings.Index(body, "let answered = false")
	fetch := strings.Index(body, "const resp = await fetch('/api/v1/projects/wizard/converse'")
	if flag < 0 || fetch < 0 || flag > fetch {
		t.Errorf("submitWizardTurn must declare 'let answered = false' before the fetch; flag=%d fetch=%d", flag, fetch)
	}
	// The flag is set after the successful response body is read, so a
	// later throw in the page's own rendering code cannot restore an
	// answered message.
	read := strings.Index(body, "const body = await resp.json();\n                answered = true;")
	if read < 0 {
		t.Error("submitWizardTurn must set answered = true immediately after 'const body = await resp.json();' (the success path only)")
	}
	// The catch restores only while no answer has arrived.
	catchAt := strings.Index(body, "} catch (e) {\n                els.error.textContent = 'Network error: ' + e.message;")
	if catchAt < 0 {
		t.Fatal("the catch branch with the 'Network error' line not found")
	}
	guard := strings.Index(body[catchAt:], "if (!answered) unsent();")
	if guard < 0 {
		t.Error("the catch branch must call unsent() guarded by 'if (!answered)', so a fetch failure restores the words but a throw after the answer does not")
	}
	// The refusal path is unchanged: it restores unconditionally.
	if !strings.Contains(body, "els.error.textContent = 'Wizard error (' + resp.status + '): ' + detail;\n                    els.error.classList.remove('hidden');\n                    unsent();") {
		t.Error("the !resp.ok refusal must still call unsent() unconditionally")
	}
}

func TestWizardChat1639_NetworkFailureRestoresTheText(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv := NewServer()
	ts := httptest.NewServer(http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	})))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	js := func(expr string) (v any) {
		t.Helper()
		require.NoError(t, page.eval(expr, &v))
		return v
	}
	until := func(expr string) {
		t.Helper()
		require.Eventually(t, func() bool { var ok bool; return page.eval(expr, &ok) == nil && ok }, 10*time.Second, 50*time.Millisecond, expr)
	}
	page.navigate(t, ts.URL+"/ui/projects/new/wizard")
	// Headless has no mouse: chat-keys only sends for a fine pointer.
	js(`(() => { const real = window.matchMedia; window.matchMedia = q => q === '(pointer: fine)' ? {matches: true} : real.call(window, q); return true; })()`)
	require.NoError(t, page.b.call(page.session, "Network.enable", map[string]any{}, nil))
	require.NoError(t, page.b.call(page.session, "Network.emulateNetworkConditions", map[string]any{"offline": true, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1}, nil))
	defer func() {
		require.NoError(t, page.b.call(page.session, "Network.emulateNetworkConditions", map[string]any{"offline": false, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1}, nil))
	}()
	js(`(() => { const box = document.querySelector('#wizard-input'); box.value = 'A shop for lamps'; box.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true})); return true; })()`)
	// The request fails before any answer: the words go back into the
	// box and the user bubble is removed, alongside the error.
	until(`document.querySelector('#wizard-input').value === 'A shop for lamps' && !document.querySelector('#wizard-transcript .chat-user')`)
	require.Contains(t, js(`document.querySelector('#wizard-error').textContent`), "Network error")
}

// TestWizardChat1639_AnswerThenLocalFailureKeepsTheTextSent stubs the
// converse endpoint with a valid tier-3 bundle answer, then breaks the
// page's own rendering after resp.json() by removing the element
// renderComposerPlan writes to: the throw lands in catch, but the
// message was answered, so it must not return to the input.
func TestWizardChat1639_AnswerThenLocalFailureKeepsTheTextSent(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv := NewServer()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/projects/wizard/converse" {
			w.Header().Set("Content-Type", "application/json")
			// A tier-3 bundle answer: the page renders it through
			// renderComposerPlan, which the test breaks by removing
			// #composer-plan-steps before submitWizardTurn runs.
			_, _ = w.Write([]byte(`{"session_id":"pw-1639","envelope":{"message":"Here is the plan.","ready_to_commit":false,"bundle":{"plan":{},"project":{},"swarm":{},"workflows":[]}}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			http.Error(w, "stub", http.StatusNotFound)
			return
		}
		srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	}))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	js := func(expr string) (v any) {
		t.Helper()
		require.NoError(t, page.eval(expr, &v))
		return v
	}
	page.navigate(t, ts.URL+"/projects/new/wizard") // Handler() routes prefix-stripped paths (daemon mounts it under /ui)
	// Break the page's own rendering after resp.json(): renderComposerPlan
	// calls stepsEl.replaceChildren() on #composer-plan-steps; removing
	// the element makes it throw (null.replaceChildren) inside the
	// try, with the answer already read.
	require.Equal(t, true, js(`document.getElementById('composer-plan-steps').remove(), true`))
	js(`(() => { const box = document.querySelector('#wizard-input'); box.value = 'A shop for lamps'; window.submitWizardTurn(); return true; })()`)
	require.Eventually(t, func() bool {
		var ok bool
		return page.eval(`!document.querySelector('#wizard-input').disabled && document.querySelector('#wizard-transcript .chat-assistant') !== null`, &ok) == nil && ok
	}, 10*time.Second, 50*time.Millisecond, "the answered turn must finish and re-enable the box")
	require.Equal(t, "", js(`document.querySelector('#wizard-input').value`), "an answered message must not return to the box")
	require.Equal(t, "A shop for lamps", js(`document.querySelector('#wizard-transcript .chat-user')?.textContent || ''`), "the user bubble stays in the transcript")
}
