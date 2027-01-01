// The setup page's shared code (setup.html loads it before its step scripts).
// Shared by the purpose and memory steps (#1183): ask the daemon to
// restart itself, wait for it to go down and come back, then ask it
// whether a first question can work (#1184). say(kind, title, lines)
// is the calling step's own message box. Answers true once restarted.
window.vornikSetup = (function () {
  function sleep(ms) { return new Promise(function (res) { setTimeout(res, ms); }); }
  function errDetail(body, status) {
    return (body && body.error && body.error.message) || (body && body.message)
      || (body && typeof body.error === 'string' ? body.error : '') || ('HTTP ' + status);
  }
  function errCode(body) { return (body && body.error && body.error.code) || ''; }
  async function post(url, payload) {
    // A hung request must not leave the buttons disabled forever.
    var r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload || {}), signal: AbortSignal.timeout(60000) });
    var body = await r.json().catch(function () { return {}; });
    return { status: r.status, ok: r.ok, body: body, boot: r.headers && r.headers.get('X-Vornik-Boot-Id') };
  }
  // The boot id of the daemon that answers ready, '' when none does.
  async function readyBoot() {
    try { var r = await fetch('/readyz', { cache: 'no-store' }); return r.ok ? (r.headers.get('X-Vornik-Boot-Id') || 'none') : ''; } catch (e) { return ''; }
  }
  function shellFallback(say, title) {
    // The unit this daemon runs under (GitHub #1162), from the page.
    var cmds = document.getElementById('restart-commands') || { dataset: {} };
    say('warn', title, ['Restart Vornik from a terminal on this machine: ' + (cmds.dataset.restart || ''), 'Then reload this page.', 'If it does not come back: ' + (cmds.dataset.logs || '')]);
  }
  // Wait until a daemon other than oldBoot, the one that took the apply,
  // answers ready (within 300 s, the unit's start timeout). A ready answer
  // from oldBoot is from before the restart, whatever failed in between, and
  // a restart too short to see is still a new boot (GitHub #1176). The old
  // one must be gone within 120 s: the graceful stop measured 25 s, and a
  // background tab throttles timers. Without an id from the apply answer (a
  // proxy may remove the header) the daemon must be seen down first.
  async function waitForRestart(oldBoot) {
    var start = Date.now(), down = false;
    while (Date.now() - start < 300000) {
      var boot = await readyBoot();
      if (!boot) down = true;
      if (boot && (oldBoot ? boot !== oldBoot : down)) return 'back';
      if (boot && Date.now() - start > 120000) return 'never-left';
      await sleep(2000);
    }
    return 'timeout';
  }
  async function applyAndWait(say) {
    var a = await post('/api/v1/setup/apply', {});
    var code = errCode(a.body);
    if (code === 'NO_SUPERVISOR' || code === 'RESTART_NOT_WIRED') { shellFallback(say, 'Saved. One step needs a terminal on this install'); return false; }
    if (code === 'ALREADY_APPLYING') { say('warn', 'Already applying', ['Vornik is restarting from another tab or click; wait for it, then reload this page.']); return false; }
    if (code === 'JOB_RUNNING') { say('warn', 'Saved. A job is running', ['Vornik restarts once nothing is running: choose again when the job finishes.']); return false; }
    if (!a.ok) { say('err', 'Saved, but Vornik could not restart itself', [errDetail(a.body, a.status)]); return false; }
    say('ok', 'Applying your settings, about 30 seconds…', ['Keep this page open.']);
    var how = await waitForRestart(a.boot);
    if (how !== 'back') { shellFallback(say, how === 'never-left' ? 'Vornik did not restart' : 'Vornik is taking longer than expected'); return false; }
    return true;
  }
  // checkHealth opens "Say hello" when every check passes, and
  // otherwise lists the ones that fail.
  async function checkHealth() {
    var step = document.getElementById('hello-step'), open = document.getElementById('hello-open');
    var list = document.getElementById('hello-checks'), note = document.getElementById('hello-note'), again = document.getElementById('hello-again');
    note.textContent = 'Checking that everything works… A model on your own computer may take a few minutes to load.';
    list.replaceChildren(); again.classList.add('hidden');
    var h = null;
    try {
      var r = await fetch('/api/v1/setup/health', { cache: 'no-store', signal: AbortSignal.timeout(210000) }); // the daemon gives the model 3 minutes (#1796)
      if (r.ok) h = await r.json();
    } catch (e) { h = null; }
    var ok = !!(h && h.ready);
    open.classList.toggle('hidden', !ok);
    step.classList.toggle('opacity-60', !ok);
    note.classList.toggle('hidden', ok);
    again.classList.toggle('hidden', ok);
    if (ok) return true;
    note.textContent = h ? 'Not ready yet:' : 'Vornik could not be checked.';
    ((h && h.checks) || []).filter(function (c) { return !c.ok; }).forEach(function (c) {
      var li = document.createElement('li'); li.textContent = c.detail || c.label; list.appendChild(li);
    });
    return false;
  }
  return { post: post, errDetail: errDetail, errCode: errCode, applyAndWait: applyAndWait, checkHealth: checkHealth };
})();

document.addEventListener('DOMContentLoaded', function () {
  var step = document.getElementById('hello-step');
  if (!step) return;
  document.getElementById('hello-again').addEventListener('click', function () { window.vornikSetup.checkHealth(); });
  if (step.dataset.done === '1') { window.vornikSetup.checkHealth(); }
  connectApps();
});

// "Connect AI apps" (#1164). Absent once app sign-in is on.
function connectApps() {
  var form = document.getElementById('apps-form');
  if (!form) return;
  var V = window.vornikSetup, url = document.getElementById('apps-url'), save = document.getElementById('apps-save');
  var out = document.getElementById('apps-result'), work = document.getElementById('apps-start-work');
  if (!url.value && location.protocol === 'https:') { url.value = location.origin; }
  if (work) {
    work.addEventListener('change', function () { document.getElementById('apps-budget-row').classList.toggle('hidden', !work.checked); });
  }
  function say(kind, title, lines) {
    var box = document.createElement('div');
    box.className = 'rounded-lg border px-4 py-3 text-sm ' + (kind === 'ok'
      ? 'border-emerald-500/30 bg-emerald-500/5 text-emerald-800 dark:text-emerald-200'
      : kind === 'warn' ? 'border-amber-500/30 bg-amber-500/5 text-amber-800 dark:text-amber-200'
      : 'border-rose-500/30 bg-rose-500/5 text-rose-800 dark:text-rose-200');
    [title].concat(lines || []).forEach(function (ln, i) {
      var d = document.createElement('div'); d.className = i ? 'mt-1' : 'font-semibold'; d.textContent = ln; box.appendChild(d);
    });
    out.replaceChildren(box);
  }
  form.addEventListener('submit', async function (ev) {
    ev.preventDefault();
    var body = { public_url: url.value.trim() };
    if (form.dataset.choices === '1') {
      body.project_id = document.getElementById('apps-project').value;
      body.remember = document.getElementById('apps-remember').checked;
      body.start_work = work.checked;
      body.budget_usd = work.checked ? (parseInt(document.getElementById('apps-budget').value, 10) || 0) : 0;
    }
    save.disabled = true;
    try {
      var r = await V.post('/api/v1/setup/connect-apps', body);
      if (!r.ok) { say('err', 'Could not turn it on', [V.errDetail(r.body, r.status)]); return; }
      if (!(await V.applyAndWait(say))) return;
      say('ok', 'App sign-in is on.', ['In Claude or ChatGPT, add a custom connector with this address, then sign in when asked:', r.body.connector_url]);
      form.classList.add('hidden');
      V.checkHealth();
    } catch (e) {
      say('err', 'Network error', [e.message]);
    } finally {
      save.disabled = false;
    }
  });
}
