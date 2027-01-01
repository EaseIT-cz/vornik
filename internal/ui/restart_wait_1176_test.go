package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// GitHub #1176 D3-F5 (found at review, the 2026.12.5 audit): the restart button
// and the setup page took "not ready, then ready" as the restart. One failed
// poll made the old daemon's next answer count as the new one's, and a restart
// between two polls was never seen. Both scripts run in Node against a
// scripted daemon; time is simulated.
func TestRestartWait_TellsTheNewDaemonFromTheOld_1176(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	console, err := staticFS.ReadFile("static/console.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("setup.js", setupJS1184(t))
	write("console.js", string(console))
	out, err := exec.Command(node, write("run.js", restartWaitHarness1176)).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const restartWaitHarness1176 = `
const assert = require('assert'), fs = require('fs'), path = require('path'), vm = require('vm');
const src = n => fs.readFileSync(path.join(__dirname, n), 'utf8');
// polls: the boot id each /readyz poll sees, '' for a failed one; the last repeats.
function world(polls, applyBoot = 'old') {
  const w = { polls: 0, reloads: 0, clicks: [] };
  let now = 0;
  const headers = b => ({ get: h => h === 'X-Vornik-Boot-Id' ? b : null });
  const el = () => ({ dataset: {}, classList: { add() {}, remove() {}, toggle() {}, contains: () => false }, addEventListener() {}, appendChild() {}, setAttribute() {}, replaceChildren() {} });
  const box = {
    console, AbortSignal: { timeout: () => undefined }, JSON, Promise, Math, URL, Set, Map, WeakMap, WeakSet,
    Date: { now: () => now }, setTimeout: (f, ms) => { now += ms || 0; setImmediate(f); return 1; }, clearTimeout() {}, setInterval() { return 1; }, clearInterval() {},
    location: { reload: () => { w.reloads++; }, protocol: 'http:', pathname: '/', search: '', hash: '' }, history: {}, navigator: {}, localStorage: { getItem: () => null, setItem() {} },
    document: { readyState: 'loading', documentElement: el(), head: el(), body: el(), getElementById: () => null, querySelector: () => null, querySelectorAll: () => [], createElement: el,
      addEventListener: (t, f) => { if (t === 'click') w.clicks.push(f); } },
    addEventListener() {}, matchMedia: () => ({ matches: false, addEventListener() {} }), MutationObserver: class { observe() {} },
    fetch: async url => {
      if (url === '/api/v1/setup/apply') return { ok: true, status: 202, headers: headers(applyBoot), json: async () => ({ applying: true }) };
      const b = polls[Math.min(w.polls++, polls.length - 1)];
      if (!b) throw new Error('down');
      return { ok: true, status: 200, headers: headers(b === 'no id' ? null : b), json: async () => ({}) };
    },
  };
  box.window = box; box.globalThis = box;
  w.box = vm.createContext(box);
  return w;
}
const cases = [
  ['one failed poll, still the old daemon', ['old', '', 'old', 'old', '', 'new'], 6, true],
  ['a restart between two polls', ['old', 'new'], 2, true],
  ['the usual restart', ['old', '', '', 'new'], 4, true],
  ['it never restarts', ['old'], 0, false],
  // A proxy that removes the header (review 56fb F2): down, then ready.
  ['no id anywhere', ['no id', 'no id', '', 'no id'], 4, true, null],
  ['no id, never restarts', ['no id'], 0, false, null],
];
(async () => {
  for (const [name, polls, want, back, applyBoot] of cases) {
    const s = world(polls, applyBoot);
    vm.runInContext(src('setup.js'), s.box);
    const said = [];
    assert.strictEqual(await s.box.window.vornikSetup.applyAndWait((k, t) => said.push(t)), back, 'setup: ' + name);
    if (back) assert.strictEqual(s.polls, want, 'setup polls: ' + name);
    else assert.ok(said.includes('Vornik did not restart'), 'setup says so: ' + said);

    const c = world(polls, applyBoot);
    vm.runInContext(src('console.js'), c.box);
    const btn = { disabled: false, textContent: '' };
    const target = { closest: sel => sel === '[data-restart-now]' ? btn : null };
    assert.ok(c.clicks.length > 0, 'console.js registered no click handler');
    await Promise.all(c.clicks.map(f => Promise.resolve().then(() => f({ target, preventDefault() {}, stopPropagation() {} }))));
    assert.strictEqual(c.reloads, back ? 1 : 0, 'console: ' + name);
    if (back) assert.strictEqual(c.polls, want, 'console polls: ' + name);
  }
})().catch(e => { console.error(e); process.exit(1); });
`
