package ui

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"vornik.io/vornik/internal/persistence"
)

// Resume on the live page names the approval step the page shows: the one it
// was loaded with, then the one that the stream announced, each with the start
// of its wait (GitHub #1508). For a moment after
// a new step appears it takes no click, so a double click does not approve it
// (GitHub #1505). The page runs in headless Chromium against a stub API.
func TestLive1505Browser_ResumeNamesTheApprovalStep(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srvUI := NewServer()
	exec := &persistence.Execution{ID: "e1", TaskID: "t1", Status: persistence.ExecutionStatusPaused,
		StateSnapshot: []byte(`{"pausedReason":"awaiting_approval","approvalPendingStep":"read","approvalPendingSince":"T1"}`)}
	data := LiveTaskPageData{Title: "Live", Execution: exec,
		Task: &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusPending}}
	data.PauseText, data.ApprovalStep, data.WaitingSince = executionPause(exec)
	bodies, next := make(chan string, 9), make(chan struct{})
	mux := http.NewServeMux()
	mux.Handle("/ui/", http.StripPrefix("/ui", srvUI.Handler()))
	mux.HandleFunc("/t", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var buf bytes.Buffer
		if err := srvUI.templates.ExecuteTemplate(&buf, "task_live.html", data); err != nil {
			t.Errorf("render: %v", err)
		}
		_, _ = w.Write(buf.Bytes())
	})
	mux.HandleFunc("/api/v1/executions/e1/resume", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- string(b)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/api/v1/executions/e1/live", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		select {
		case <-next:
		case <-ctx.Done():
			return
		}
		for _, f := range []string{`{"seq":1,"kind":"resumed","payload":{}}`,
			`{"seq":2,"kind":"paused","payload":{"pause_kind":"awaiting_approval","step_id":"pay","waiting_since":"T2"}}`} {
			_ = c.Write(ctx, websocket.MessageText, []byte(f))
		}
		<-ctx.Done()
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
	const button = `const b = document.getElementById('btn-resume'); `
	sent := func(want string) {
		t.Helper()
		page.waitFor(t, func() bool { return js(button+`return String(!b.disabled)`) == "true" })
		js(button + `b.click(); return ''`)
		select {
		case got := <-bodies:
			if got != want {
				t.Errorf("Resume sent %s, want %s", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("Resume sent nothing, want %s", want)
		}
	}
	sent(`{"step_id":"read","waiting_since":"T1"}`)
	// Note the state of the button at the moment the page takes the new step.
	js(`window.__atPause = ''; const el = document.getElementById('header-status');
		new MutationObserver(() => { if (el.textContent.includes('Paused')) window.__atPause = window.__atPause || String(document.getElementById('btn-resume').disabled); }).observe(el, {childList: true}); return ''`)
	close(next)
	page.waitFor(t, func() bool { return js(`return window.__atPause`) != "" })
	if got := js(`return window.__atPause`); got != "true" {
		t.Errorf("the button takes a click as the new step appears")
	}
	sent(`{"step_id":"pay","waiting_since":"T2"}`)
}
