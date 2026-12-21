package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// GitHub #1214 (found at production, operator 2026-12-21: on /ui/setup,
// "Test embedding" stayed disabled after saving chat until the page was
// reloaded). The page renders the memory step's buttons disabled while chat
// is unconfigured; the chat save's success branch must enable them, as a
// reload would. Lower because: no browser runs in the unit lane; this reads
// the rendered page's script, the code a browser would run.
func TestSetupPage1214_ChatSaveEnablesTheMemoryStep(t *testing.T) {
	srv := NewServer(WithOnboardingDetector(onboarding.Detector{Config: &config.Config{}}))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	body := rec.Body.String()

	// Chat is unconfigured: the buttons start disabled and the note shows.
	for _, want := range []string{`id="mem-test-btn" disabled`, `id="mem-save-btn" disabled`, `id="mem-chat-first"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the page with chat unconfigured lacks %q", want)
		}
	}
	// The chat save's success branch calls onChatConnected.
	ok := strings.Index(body, "pill('ok', 'Model connected'")
	if ok < 0 {
		t.Fatal("no chat save success branch")
	}
	branch := body[ok:]
	if end := strings.Index(branch, "} catch (e) {"); end > 0 {
		branch = branch[:end]
	}
	if !strings.Contains(branch, "onChatConnected();") {
		t.Error("the chat save's success branch does not call onChatConnected()")
	}
	// onChatConnected enables both memory buttons and hides the note.
	start := strings.Index(body, "function onChatConnected()")
	if start < 0 {
		t.Fatal("the page has no onChatConnected function")
	}
	fn := body[start:]
	if end := strings.Index(fn, "\n                          }\n"); end >= 0 {
		fn = fn[:end]
	}
	for _, want := range []string{"'mem-test-btn', 'mem-save-btn'", "b.disabled = false", "getElementById('mem-chat-first')", "classList.add('hidden')", "[data-use-case]"} {
		if !strings.Contains(fn, want) {
			t.Errorf("onChatConnected lacks %q", want)
		}
	}
}
