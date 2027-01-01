package ui

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// GitHub #1315 (found in production, 2026-12-24): a sign-in writes a cookie that
// says whether this person has trading, and the menu's script hid every entry
// whose capability the cookie does not name. It never names missions, so nobody
// who had signed in saw Manage > Missions. The page's own menu script runs here
// in Node, on the page's own links.
func TestNav_WhoeverSignedInSeesMissions_1315(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	srv := newMissionRig(t, WithTradingEnabled(), WithProjectRegistry(navTradingRegistry(t, t.TempDir(), true))).srv
	rec := httptest.NewRecorder()
	srv.render(rec, "missions.html", MissionsData{Title: "Missions", CurrentPage: "missions", Off: true})
	dir := t.TempDir()
	for name, body := range map[string]string{"page.html": rec.Body.String(), "run.js": navHarness1315} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command(node, filepath.Join(dir, "run.js")).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const navHarness1315 = `
const assert = require('assert'), fs = require('fs'), path = require('path'), vm = require('vm');
const html = fs.readFileSync(path.join(__dirname, 'page.html'), 'utf8');
const script = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map(m => m[1]).filter(s => s.includes('vornik_session_caps'));
assert.strictEqual(script.length, 1, 'the menu script');
// The visible menu links after the script ran with these cookies.
function menu(cookie) {
  const els = [...html.matchAll(/<(?:a|details|button|div)\b([^>]*)>/g)].map(m => {
    const attrs = Object.fromEntries([...m[1].matchAll(/([\w-]+)(?:="([^"]*)")?/g)].map(a => [a[1], a[2] || '']));
    const classes = new Set((attrs.class || '').split(/\s+/));
    return { tagName: 'A', attrs, classList: { add: c => classes.add(c), remove: c => classes.delete(c) }, hidden: () => classes.has('hidden'),
      getAttribute: n => n in attrs ? attrs[n] : null, setAttribute: (n, v) => { attrs[n] = v; } };
  });
  const document = { cookie, querySelectorAll: sel => els.filter(e => sel.slice(1, -1) in e.attrs) };
  vm.runInNewContext(script[0], { document });
  return href => els.filter(e => e.attrs.href === href && 'class' in e.attrs && e.classList && !e.hidden()).length > 0;
}
const cases = [
  // cookies, Missions, Trading
  ['vornik_session_ui=admin; vornik_session_caps=trading', true, true],
  ['vornik_session_ui=admin', true, true],
  ['vornik_session_ui=1; vornik_session_caps=', false, false],
  ['vornik_session_ui=1; vornik_session_caps=trading', false, true],
  ['vornik_session_ui=owner; vornik_session_caps=', false, false],
];
for (const [cookie, missions, trading] of cases) {
  const shown = menu(cookie);
  assert.strictEqual(shown('/ui/missions'), missions, 'Missions with ' + cookie);
  assert.strictEqual(shown('/ui/trading'), trading, 'Trading with ' + cookie);
}
`
