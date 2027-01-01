package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// GitHub #1184: "Say hello" is last and closed until the health check passes.
// Lower because: no browser runs in the unit lane; this reads the rendered page.
func TestSetupPage1184_HelloIsLastAndClosedUntilHealthy(t *testing.T) {
	cfg := &config.Config{}
	cfg.Chat.Enabled, cfg.Chat.Provider, cfg.Chat.Endpoint, cfg.Chat.Model = true, "http", "http://chat.example/v1", "m"
	cfg.Telegram.DispatcherProjectID = "assistant-project"
	done := renderSetup758(t, NewServer(WithOnboardingDetector(onboarding.Detector{Config: cfg}), WithProjectRegistry(newAssistantRegistry(t))))
	fresh := renderSetup758(t, NewServer(WithOnboardingDetector(onboarding.Detector{Config: &config.Config{}})))
	for name, body := range map[string]string{"done": done, "fresh": fresh} {
		hello := strings.Index(body, `<section id="hello-step"`)
		if hello < strings.Index(body, `id="memory-step"`) || hello < strings.Index(body, `id="purpose-step"`) {
			t.Errorf("%s: hello is not the last step", name)
		}
		if !strings.Contains(body, `<div id="hello-open" class="hidden">`) {
			t.Errorf("%s: the chat link is open before the check", name)
		}
		// The page checks by itself only when the steps are done.
		if got := strings.Contains(body[hello:], `data-done="1"`); got != (name == "done") {
			t.Errorf("%s: checks on load = %v", name, got)
		}
	}
}

// GitHub #1183: the memory save applies itself, through the purpose step's code.
func TestSetupPage1183_MemorySaveRestarts(t *testing.T) {
	body := renderSetup758(t, NewServer(WithOnboardingDetector(onboarding.Detector{Config: &config.Config{}})))
	js := setupJS1184(t)
	if n := strings.Count(body+js, "post('/api/v1/setup/apply'"); n != 1 {
		t.Errorf("the page has %d apply calls, want one shared", n)
	}
	if n := strings.Count(body, "await window.vornikSetup.applyAndWait("); n != 2 {
		t.Errorf("%d steps apply, want the purpose and memory steps", n)
	}
	for _, want := range []string{"RESTART_NOT_WIRED", "body.restart_required", "Blank uses the key you gave for the model"} {
		if !strings.Contains(body+js, want) {
			t.Errorf("setup page lacks %q", want)
		}
	}
}

func setupJS1184(t *testing.T) string {
	t.Helper()
	b, err := staticFS.ReadFile("static/setup.js")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// setup.js run in Node with a stand-in page: a refused restart says what to do
// and answers false, and the health answer opens or closes "Say hello".
func TestSetupJS1184_ApplyAndHealth(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	harness := `
const els = {};
function el(id) {
  if (els[id]) return els[id];
  const cls = new Set(['hidden']);
  return els[id] = { id, dataset: { restart: 'RESTART-CMD', logs: 'LOGS-CMD', done: '0' }, textContent: '', items: [], hidden: () => cls.has('hidden'),
    addEventListener() {}, replaceChildren() { this.items = []; }, appendChild(c) { this.items.push(c.textContent); },
    classList: { add: c => cls.add(c), toggle: (c, on) => on ? cls.add(c) : cls.delete(c) } };
}
globalThis.window = {};
globalThis.document = { getElementById: el, createElement: () => ({ textContent: '' }), addEventListener() {} };
let answer;
globalThis.fetch = async () => { if (!answer) throw new Error('down'); return { ok: answer.status < 300, status: answer.status, json: async () => answer.body }; };
` + setupJS1184(t) + `
const assert = require('assert');
(async () => {
  const V = window.vornikSetup;
  for (const [code, status, want] of [['NO_SUPERVISOR', 409, 'RESTART-CMD'], ['RESTART_NOT_WIRED', 503, 'RESTART-CMD'], ['ALREADY_APPLYING', 409, 'another tab'], ['JOB_RUNNING', 409, 'nothing is running'], ['CONFIG_LOCK', 503, 'why-text']]) {
    answer = { status, body: { error: { code, message: 'why-text' } } };
    const said = [];
    assert.strictEqual(await V.applyAndWait((k, t, l) => said.push(t, ...(l || []))), false, code);
    assert.ok(said.join(' ').includes(want), code + ': ' + said);
  }
  answer = { status: 200, body: { ready: false, checks: [{ name: 'daemon', ok: true }, { name: 'model', ok: false, detail: 'MODEL-DETAIL' }] } };
  assert.strictEqual(await V.checkHealth(), false);
  assert.ok(el('hello-open').hidden() && !el('hello-again').hidden());
  assert.deepStrictEqual(el('hello-checks').items, ['MODEL-DETAIL']);
  answer = null;
  assert.strictEqual(await V.checkHealth(), false);
  assert.ok(el('hello-open').hidden());
  answer = { status: 200, body: { ready: true, checks: [] } };
  assert.strictEqual(await V.checkHealth(), true);
  assert.ok(!el('hello-open').hidden() && el('hello-again').hidden());
})().catch(e => { console.error(e); process.exit(1); });
`
	f := filepath.Join(t.TempDir(), "s.js")
	if err := os.WriteFile(f, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	// The page's own step scripts must parse too.
	body := renderSetup758(t, NewServer(WithOnboardingDetector(onboarding.Detector{Config: &config.Config{}})))
	n := 0
	for _, m := range regexp.MustCompile(`(?s)<script[^>]*>(.*?)</script>`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(m[1], "window.vornikSetup") && !strings.Contains(m[1], "chat-config-form") {
			continue
		}
		n++
		if err := os.WriteFile(f, []byte(m[1]), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", f).CombinedOutput(); err != nil {
			t.Errorf("a step script does not parse: %v\n%s", err, out)
		}
	}
	if n != 3 {
		t.Errorf("examined %d step scripts, want 3", n)
	}
}
