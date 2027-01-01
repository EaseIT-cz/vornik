// The companion page (GitHub #587, #1212; operations-api-contract-design.md
// §7.2.3a, §7.2.3c): create, list and revoke companion keys in the chosen
// project through the existing routes, each gated per project. Each key's
// spending cap is set at minting and changed later (#1222). The key is shown once,
// in this page's memory only, and never written into the page's HTML.
(function () {
    // Every value from the API reaches the page through textContent, never
    // as markup.
    var picker = document.getElementById('companion-project');
    function project() { return picker.value; }
    function keysURL() { return '/api/v1/companion/keys?projectId=' + encodeURIComponent(project()); }
    var grantURL = '/api/v1/companion/grant';
    function revokeBase() { return '/api/v1/projects/' + encodeURIComponent(project()) + '/keys/'; }
    var body = document.getElementById('companion-keys');
    var errBox = document.getElementById('companion-error');

    function showError(msg) {
        errBox.textContent = msg;
        errBox.classList.remove('hidden');
    }
    function cell(text) {
        var td = document.createElement('td');
        td.className = 'py-1 pr-2';
        td.textContent = text || '';
        return td;
    }
    // grants says in words what a key may do (GitHub #846).
    function grants(k) {
        var can = [];
        if (k.memoryWrite) { can.push('read and write memory'); } else if (k.memoryRead) { can.push('read memory'); }
        if (k.skillAdmin) { can.push('approve skills'); }
        if (k.skillWrite) { can.push('propose skills'); } else if (k.skillRead) { can.push('read skills'); }
        if (!k.delegateDisabled) { can.push('start work'); }
        return can.length ? can.join(', ') : 'nothing';
    }
    function day() { return new Date().toISOString().slice(0, 10); }
    // GitHub #1222: the cap entered at minting; empty means no cap. undefined
    // leaves budgetCapUsd out of the mint request; the server's CompanionGrant
    // treats an absent field as no cap.
    function mintCap() {
        var v = document.getElementById('companion-budget').value.trim();
        if (v === '') { return undefined; }
        var n = Number(v);
        return isFinite(n) && n > 0 ? n : NaN;
    }
    function usd(n) { return n.toFixed(2) + ' USD'; }
    // spending says what a key has spent against its cap (GitHub #1222):
    // the spend the delegate budget check counts, absent when unreadable.
    function spending(k) {
        var spent = (typeof k.budgetSpentUsd === 'number') ? k.budgetSpentUsd : null;
        if (k.budgetCapUsd == null) { return spent === null ? 'no cap' : 'no cap; ' + usd(spent) + ' spent'; }
        if (spent === null) { return 'cap ' + usd(k.budgetCapUsd) + '; spend unknown'; }
        if (spent >= k.budgetCapUsd) { return usd(spent) + ' of ' + usd(k.budgetCapUsd) + ': over the cap'; }
        return usd(spent) + ' of ' + usd(k.budgetCapUsd) + ' (' + usd(k.budgetCapUsd - spent) + ' left)';
    }
    async function changeCap(k) {
        var answer = prompt('New spending cap in USD for this key (leave empty for no cap):', k.budgetCapUsd == null ? '' : String(k.budgetCapUsd));
        if (answer === null) { return; }
        answer = answer.trim();
        var next = answer === '' ? null : Number(answer);
        if (next !== null && !(isFinite(next) && next > 0)) { showError('A cap must be an amount above 0, or empty for no cap.'); return; }
        var r = await fetch(revokeBase() + encodeURIComponent(k.id) + '/budget', {
            method: 'PUT',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
            body: JSON.stringify({ budgetCapUsd: next })
        });
        if (!r.ok) { showError('The cap could not be changed (' + r.status + ').'); return; }
        load();
    }
    // GitHub #766 (UI design §22): the project's companion hints, read only.
    // Every value goes in through cell(), so through textContent.
    function hintsURL() { return '/api/v1/companion/hints/report?projectId=' + encodeURIComponent(project()); }
    var keyNames = {};
    function hintsNote(msg) {
        var n = document.getElementById('companion-hints-note');
        n.textContent = msg;
        n.classList.remove('hidden');
    }
    function when(t) { return t ? new Date(t).toLocaleString() : 'never'; }
    function hintState(h) {
        if (h.state === 'backed_off' && h.backoff_until) { return 'backed off until ' + when(h.backoff_until); }
        return (h.state || '').replace('_', ' ');
    }
    function renderHints(rep) {
        var body = document.getElementById('companion-hints');
        var clients = document.getElementById('companion-hint-clients');
        body.textContent = '';
        clients.textContent = '';
        if (!rep.enabled) { hintsNote('Hints are off for this project.'); return; }
        (rep.hints || []).forEach(function (h) {
            var tr = document.createElement('tr');
            var win = h.window || '';
            var followed = (win.match(/1/g) || []).length;
            tr.appendChild(cell(h.id));
            tr.appendChild(cell(hintState(h)));
            tr.appendChild(cell(win.length ? followed + ' of ' + win.length + ' followed' : 'not shown yet'));
            tr.appendChild(cell((h.followed_total || 0) + ' of ' + (h.fired_total || 0)));
            body.appendChild(tr);
        });
        (rep.clients || []).forEach(function (c) {
            var tr = document.createElement('tr');
            tr.appendChild(cell(keyNames[c.key_id] || c.key_id));
            tr.appendChild(cell(when(c.last_fetch_at)));
            tr.appendChild(cell(when(c.last_upload_at)));
            clients.appendChild(tr);
        });
    }
    async function loadHints() {
        try {
            var res = await fetch(hintsURL(), { credentials: 'same-origin', headers: { 'Accept': 'application/json' } });
            if (!res.ok) { throw new Error('status ' + res.status); }
            renderHints(await res.json());
        } catch (e) {
            hintsNote('Hints are not available.');
        }
    }
    async function load() {
        var res = await fetch(keysURL(), { credentials: 'same-origin', headers: { 'Accept': 'application/json' } });
        if (!res.ok) { showError('The keys could not be listed (' + res.status + ').'); return; }
        var data = await res.json();
        var keys = Array.isArray(data.keys) ? data.keys : [];
        keys.forEach(function (k) { keyNames[k.id] = k.sessionLabel || k.keyPrefix; });
        body.replaceChildren();
        keys.filter(function (k) { return !k.revokedAt; }).forEach(function (k) {
            var tr = document.createElement('tr');
            tr.appendChild(cell(k.sessionLabel || k.keyPrefix));
            tr.appendChild(cell(k.clientKind));
            tr.appendChild(cell(grants(k)));
            var spend = cell(spending(k));
            // GitHub #1714: the API refuses a change of somebody else's key.
            if (k.mayManage && !k.delegateDisabled) {
                var change = document.createElement('button');
                change.type = 'button';
                change.className = 'ml-2 text-xs text-brand-400';
                change.textContent = 'Change cap';
                change.addEventListener('click', function () { changeCap(k); });
                spend.appendChild(change);
            }
            tr.appendChild(spend);
            tr.appendChild(cell(k.createdAt));
            tr.appendChild(cell(k.lastUsedAt || 'never'));
            var td = document.createElement('td');
            var btn = document.createElement('button');
            btn.type = 'button';
            btn.className = 'text-xs text-red-400';
            btn.textContent = 'Revoke';
            btn.addEventListener('click', async function () {
                if (!confirm('Revoke this key? A companion using it stops working.')) { return; }
                var r = await fetch(revokeBase() + encodeURIComponent(k.id), { method: 'DELETE', credentials: 'same-origin' });
                if (!r.ok) { showError('The key could not be revoked (' + r.status + ').'); return; }
                load();
            });
            if (k.mayManage) { td.appendChild(btn); }
            tr.appendChild(td);
            body.appendChild(tr);
        });
    }
    async function createKey(grant) {
        if (typeof grant.budgetCapUsd === 'number' && isNaN(grant.budgetCapUsd)) {
            showError('A spending cap must be an amount above 0, or empty for no cap.');
            return;
        }
        var res = await fetch(grantURL, {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
            body: JSON.stringify(grant)
        });
        if (!res.ok) { showError('The key could not be created (' + res.status + ').'); return; }
        var data = await res.json();
        document.getElementById('companion-key').textContent = data.secret || '';
        document.getElementById('companion-key-box').classList.remove('hidden');
        load();
    }
    document.getElementById('companion-create').addEventListener('click', function () {
        createKey({
            projectId: project(), clientKind: 'claude-code', sessionLabel: 'web ' + day(),
            memoryRead: true, memoryWrite: true, skillRead: true, skillWrite: true,
            budgetCapUsd: mintCap()
        });
    });
    // A read-only key for AWS DevOps Agent (GitHub #846, design 26 §3 C7).
    document.getElementById('companion-create-aws').addEventListener('click', function () {
        createKey({
            projectId: project(), clientKind: 'aws-devops-agent', sessionLabel: 'aws-devops-agent ' + day(),
            memoryRead: true, skillRead: true, delegateDisabled: true
        });
    });
    // A new project: forget the key shown for the last one, and list this one's.
    picker.addEventListener('change', function () {
        document.getElementById('companion-key').textContent = '';
        document.getElementById('companion-key-box').classList.add('hidden');
        load().then(loadHints, loadHints);
    });
    load().then(loadHints, loadHints);
})();
