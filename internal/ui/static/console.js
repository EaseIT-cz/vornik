// Vornik console: the one dispatcher of control actions (GitHub #416, phase 3
// of the CSP plan; web-ui-design.md, "C, phase 3: the plan in detail").
//
// A control names an action with data-on-<event>="<name>" (click, change,
// input, submit, keydown) and may pass JSON arguments in data-args. One
// bubble-phase listener per event type on document walks from the target up,
// running each named action as (element, event, ...args). The data-confirm
// listeners in pageHead are capture-phase, so a confirmation always runs
// first and a cancelled one runs no action.
//
// Actions come only from the registry: the built-ins below and what page
// scripts register with Vornik.action(name, fn) at top level. The registry is
// frozen at DOMContentLoaded; a later registration is refused. Nothing here
// looks a name up on window or evaluates an attribute, so markup can name
// only an action the page offers.
(function () {
    'use strict';
    var actions = Object.create(null);
    var frozen = false;

    function register(name, fn) {
        if (frozen || typeof name !== 'string' || typeof fn !== 'function' || actions[name]) {
            console.warn('Vornik.action: refused', name);
            return false;
        }
        actions[name] = fn;
        return true;
    }

    function byID(id) { return id ? document.getElementById(id) : null; }

    // The built-in actions, one per common handler shape.
    // The ⓘ hints (web-ui-design.md "Explanations behind an ⓘ — 2026-11-01"
    // and its amendment). The text stays in the hint's hidden .vk-hint-pop;
    // one body-level layer shows it, so a card's overflow or backdrop-filter
    // cannot clip it. Hover and focus show it; a tap pins it (is-open);
    // Escape, a click outside, scroll and resize hide it.
    var hintLayer = null, hintShown = null;
    function hintBtn(hint) { return hint.querySelector('.vk-hint-btn'); }
    function hideHint() {
        if (!hintShown) { return; }
        var b = hintBtn(hintShown);
        if (b) { b.removeAttribute('aria-describedby'); b.setAttribute('aria-expanded', 'false'); }
        hintShown.classList.remove('is-open');
        hintShown = null;
        if (hintLayer) { hintLayer.classList.remove('is-shown'); }
    }
    function showHint(hint) {
        var pop = hint.querySelector('.vk-hint-pop'), b = hintBtn(hint);
        if (!pop || !b) { return; }
        if (hintShown && hintShown !== hint) { hideHint(); }
        // A swap that replaced the body detaches the old layer: make a new one.
        if (!hintLayer || !hintLayer.isConnected) {
            hintLayer = document.createElement('div');
            hintLayer.id = 'vk-hint-layer';
            hintLayer.className = 'vk-hint-layer';
            hintLayer.setAttribute('role', 'tooltip');
            document.body.appendChild(hintLayer);
        }
        hintLayer.replaceChildren.apply(hintLayer, Array.prototype.map.call(pop.childNodes, function (n) { return n.cloneNode(true); }));
        hintLayer.classList.add('is-shown');
        var r = b.getBoundingClientRect(), w = hintLayer.offsetWidth, h = hintLayer.offsetHeight, m = 8;
        var left = Math.max(m, Math.min(r.left, window.innerWidth - w - m));
        var top = r.bottom + 4;
        if (top + h > window.innerHeight - m && r.top - h - 4 >= m) { top = r.top - h - 4; }
        hintLayer.style.left = left + 'px';
        hintLayer.style.top = Math.max(m, top) + 'px';
        b.setAttribute('aria-describedby', 'vk-hint-layer');
        hintShown = hint;
    }
    register('hint-toggle', function (el) {
        var hint = el.closest('.vk-hint');
        if (!hint) { return; }
        if (hint.classList.contains('is-open')) { hideHint(); return; }
        showHint(hint);
        hint.classList.add('is-open');
        el.setAttribute('aria-expanded', 'true');
    });
    function hintOf(t) { return t && t.closest ? t.closest('.vk-hint') : null; }
    document.addEventListener('mouseover', function (e) {
        var h = hintOf(e.target);
        if (h && !(hintShown && hintShown.classList.contains('is-open'))) { showHint(h); }
    });
    document.addEventListener('mouseout', function (e) {
        var h = hintOf(e.target);
        if (h && h === hintShown && !h.contains(e.relatedTarget) && !h.classList.contains('is-open')) { hideHint(); }
    });
    document.addEventListener('focusin', function (e) {
        var h = hintOf(e.target);
        if (h && !(hintShown && hintShown.classList.contains('is-open'))) { showHint(h); }
    });
    document.addEventListener('focusout', function (e) {
        var h = hintOf(e.target);
        if (h && h === hintShown && !h.classList.contains('is-open')) { hideHint(); }
    });
    document.addEventListener('click', function (e) {
        if (!hintOf(e.target)) { hideHint(); }
    });
    document.addEventListener('keydown', function (e) {
        if (e.key === 'Escape') { hideHint(); }
    });
    window.addEventListener('scroll', hideHint, true);
    window.addEventListener('resize', hideHint);

    register('submit-form', function (el) {
        // form.submit() fires no submit event, as this.form.submit() did; the
        // CSRF sender wraps HTMLFormElement.prototype.submit for this path.
        if (el.form) { el.form.submit(); }
    });
    register('stop', function (el, e) { e.stopPropagation(); });
    register('reload', function () { window.location.reload(); });
    register('navigate', function (el, e) {
        if (el.hasAttribute('data-stop')) { e.preventDefault(); e.stopPropagation(); }
        if (el.dataset.href) { window.location.href = el.dataset.href; }
    });
    // Always stops, unlike navigate: its one use (the projects setup link)
    // needs both, and an Enter that navigates must not also submit.
    register('navigate-on-enter', function (el, e) {
        if (e.key !== 'Enter') { return; }
        e.preventDefault();
        e.stopPropagation();
        if (el.dataset.href) { window.location.href = el.dataset.href; }
    });
    register('remove-closest', function (el) {
        var target = el.dataset.target && el.closest(el.dataset.target);
        if (target) { target.remove(); }
    });
    register('escape-clear', function (el, e) {
        if (e.key !== 'Escape') { return; }
        el.value = '';
        // One input event on the same element: its own filter action runs.
        // It cannot recurse: this action listens to keydown.
        el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    register('check-all', function (el) {
        var name = el.dataset.name;
        if (!name) { return; }
        document.querySelectorAll('input[name="' + CSS.escape(name) + '"]').forEach(function (c) { c.checked = el.checked; });
    });
    register('set-form-action', function (el) {
        var form = byID(el.dataset.form);
        var url = el.checked ? el.dataset.actionOn : el.dataset.actionOff;
        if (form && url) { form.action = url; }
    });
    register('show-modal', function (el) {
        var d = byID(el.dataset.dialog);
        if (d && d.showModal) { d.showModal(); }
    });
    register('close-modal', function (el) {
        var d = byID(el.dataset.dialog);
        if (d && d.close) { d.close(); }
    });
    // A filter box over a long list (#748, web-ui-design.md "Progressive
    // disclosure", B3): hides the [data-filter-item] rows of the nearest
    // [data-filter-scope] whose name does not contain the text. It only hides:
    // a hidden checkbox keeps its state and still posts.
    register('filter-list', function (el, e) {
        if (e.type === 'keydown') { return e.key !== 'Enter'; }
        var scope = el.closest('[data-filter-scope]');
        if (!scope) { return; }
        var q = el.value.trim().toLowerCase();
        var items = scope.querySelectorAll('[data-filter-item]'), shown = 0;
        items.forEach(function (item) {
            var name = (item.getAttribute('data-filter-item') || '').toLowerCase();
            var hide = q !== '' && name.indexOf(q) === -1;
            // style, not the hidden attribute: a row's display utility (flex) outranks [hidden].
            item.style.display = hide ? 'none' : '';
            if (!hide) { shown++; }
        });
        // The count, an aria-live region (#1089 proposal 3): "3 of 77 shown",
        // its data-filter-none text at zero, and nothing when the box is empty.
        var count = scope.querySelector('[data-filter-count]');
        if (count) {
            count.textContent = q === '' ? '' :
                shown === 0 ? (count.getAttribute('data-filter-none') || 'No matches') :
                shown + ' of ' + items.length + ' shown';
        }
    });

    // The mission page (GitHub #1295, 2026-12-23-missions-design.md 10.18). It
    // refreshes its lists every 10 seconds; what is open or typed is elsewhere.
    function missionRoot() { return document.querySelector('.ml-root'); }
    function draftKey() { var r = missionRoot(); return r ? 'mission-draft:' + r.dataset.mission : ''; }
    function keepDraft(text) {
        try { if (text) { sessionStorage.setItem(draftKey(), text); } else { sessionStorage.removeItem(draftKey()); } } catch (err) { /* no storage: the text is only in the box */ }
    }
    function missionTab(part) {
        var r = missionRoot();
        if (!r) { return; }
        r.dataset.tab = part;
        r.querySelectorAll('.ml-tabs a').forEach(function (a) {
            if (a.dataset.part === part) { a.setAttribute('aria-current', 'true'); } else { a.removeAttribute('aria-current'); }
        });
    }
    // On a phone the page scrolls as a whole: the talk opens at its newest words.
    function missionEnd() { if (missionRoot().dataset.tab === 'talk') { window.scrollTo(0, document.body.scrollHeight); } }
    register('mission-tab', function (el) { missionTab(el.dataset.part); missionEnd(); return false; });
    // On a wide screen: the jobs, the talk, or both. The browser remembers it.
    function missionView(view, keep) {
        var r = missionRoot();
        if (!r) { return; }
        r.dataset.view = view;
        r.querySelectorAll('[data-view][data-on-click]').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.view === view)); });
        try { if (keep) { localStorage.setItem('mission-view', view); } } catch (err) { /* it is both next time */ }
    }
    register('mission-view', function (el) { missionView(el.dataset.view, true); });
    register('mission-settings', function () {
        var d = byID('ml-settings');
        if (!d) { return true; }
        if (d.open) { d.close(); } else { d.showModal(); }
        return false;
    });
    // Shows one kind of finished job, in the page or in a part that a refresh brings.
    function missionFilter(scope) {
        var kind = missionRoot().dataset.filter || '', shown = 0, rows = scope.querySelectorAll('.ml-result'), none = scope.querySelector('.ml-none');
        rows.forEach(function (row) { row.hidden = !!kind && row.dataset.kind !== kind; if (!row.hidden) { shown++; } });
        if (none) { none.hidden = !rows.length || shown > 0; }
        scope.querySelectorAll('.ml-chips button').forEach(function (b) { b.setAttribute('aria-pressed', String(b.dataset.kind === kind)); });
    }
    register('mission-filter', function (el) { missionRoot().dataset.filter = el.dataset.kind; missionFilter(missionRoot()); });
    function growBox() {
        var box = byID('answer-text');
        if (box) { grow(box); }
    }
    // Every chat box outside the Ask page (chat.js): it grows with its text.
    function grow(box) { box.style.height = 'auto'; box.style.height = Math.min(box.scrollHeight + 2, 200) + 'px'; }
    register('chat-grow', function (el) { grow(el); });
    // A choice under the question goes into the box; only Send sends it.
    register('mission-answer', function (el) {
        var box = byID('answer-text'), text = box.value.trim();
        var chosen = Array.prototype.some.call(document.querySelectorAll('[data-on-click="mission-answer"]'), function (b) { return b.dataset.text === text; });
        box.value = !text || chosen ? el.dataset.text : box.value + '\n' + el.dataset.text;
        byID('ml-to').value = '';
        keepDraft(box.value); growBox(); box.focus();
    });
    // Goes to the message box: data-to picks a job, data-text starts the message.
    register('mission-write', function (el) {
        var box = byID('answer-text'), to = byID('ml-to');
        if (!box || !to) { return true; }
        missionTab('talk');
        missionEnd();
        if (missionRoot().dataset.view === 'jobs') { missionView('both'); }
        var value = el.dataset.to || '';
        if (value && !Array.prototype.some.call(to.options, function (o) { return o.value === value; })) {
            to.add(new Option(el.dataset.title || value, value)); // a job that came after the page was loaded
        }
        to.value = value;
        if (value) { to.hidden = false; }
        if (el.dataset.text && box.value.indexOf(el.dataset.text) < 0) { box.value = el.dataset.text + box.value; keepDraft(box.value); }
        growBox();
        box.focus();
        box.setSelectionRange(box.value.length, box.value.length);
        return false;
    });
    register('mission-draft', function (el) { keepDraft(el.value); growBox(); });
    // Once: a second Enter or tap while the first request is on its way would
    // give the mission the same words again. Released, should the request fail.
    register('mission-sent', function (el) {
        if (el.hasAttribute('data-sending')) { return false; }
        el.setAttribute('data-sending', '');
        setTimeout(function () { el.removeAttribute('data-sending'); }, 10000);
        keepDraft('');
    });
    // As on the Ask page: with a mouse, Enter sends and Shift+Enter starts a line.
    register('chat-keys', function (el, e) {
        if (e.key !== 'Enter' || e.shiftKey || e.isComposing || !window.matchMedia('(pointer: fine)').matches) { return true; }
        el.form.requestSubmit();
        return false;
    });
    register('mission-dirty', function (el) { el.setAttribute('data-dirty', ''); });
    register('mission-close', function (el) {
        var back = byID(el.dataset.back), live = document.querySelector('#ml-panel [sse-connect]');
        if (live && window.htmx) { window.htmx.trigger(live, 'htmx:beforeCleanupElement'); } // ends the live output
        byID('ml-panel').replaceChildren();
        if (back) { back.focus(); }
        return false;
    });
    document.addEventListener('DOMContentLoaded', function () {
        var r = missionRoot(), box = byID('answer-text'), at = r && r.querySelector('[data-focus]');
        if (!r) { return; }
        r.setAttribute('data-js', '');
        var view = 'both', settings = byID('ml-settings');
        try { view = localStorage.getItem('mission-view') || view; } catch (err) { /* both */ }
        missionView(view);
        if (settings && settings.open) { settings.close(); settings.showModal(); } // the server opened it: now over the page
        if (box && box.hasAttribute('data-kept')) { keepDraft(box.value); }
        try { if (box && !box.value) { box.value = sessionStorage.getItem(draftKey()) || ''; } } catch (err) { /* as above */ }
        growBox();
        missionEnd();
        if (at) { at.focus(); }
    });
    // A list is swapped only when it changed, and what is open in it stays open.
    document.addEventListener('htmx:oobBeforeSwap', function (e) {
        var old = e.detail.target, next = e.detail.fragment;
        if (!missionRoot() || !old || !next || !/^ml-/.test(old.id)) { return; }
        old.querySelectorAll('details[id][open]').forEach(function (d) {
            var same = next.querySelector('#' + CSS.escape(d.id));
            if (same) { same.setAttribute('open', ''); }
        });
        missionFilter(next);
        var fresh = next.id === old.id ? next : next.querySelector('#' + CSS.escape(old.id)) || next;
        if (fresh.innerHTML === old.innerHTML) { e.detail.shouldSwap = false; return; }
        // Who reads the newest words goes on to read the newest words.
        if (old.id === 'ml-says' && window.innerHeight + window.scrollY >= document.body.scrollHeight - 8) { setTimeout(missionEnd); }
    });
    // A refused switch comes back with the reason and the switches as they are now.
    document.addEventListener('htmx:beforeSwap', function (e) {
        var t = e.detail && e.detail.target;
        if (t && t.id === 'ml-tells' && /id="ml-tells"/.test(e.detail.serverResponse || '')) { e.detail.shouldSwap = true; e.detail.isError = false; }
    });
    function missionPoll(ok) {
        return function (e) {
            var lost = byID('ml-lost');
            if (lost && e.detail && e.detail.elt && e.detail.elt.id === 'ml-poll') { lost.hidden = ok; }
        };
    }
    document.addEventListener('htmx:sendError', missionPoll(false));
    document.addEventListener('htmx:responseError', missionPoll(false));
    document.addEventListener('htmx:afterOnLoad', missionPoll(true));
    document.addEventListener('htmx:afterSwap', function (e) {
        if (!e.target || e.target.id !== 'ml-panel') { return; }
        var title = byID('ml-panel-title');
        if (title) { title.focus(); title.closest('section').scrollIntoView({ block: 'nearest' }); }
    });

    function args(el) {
        var raw = el.getAttribute('data-args');
        if (!raw) { return []; }
        try {
            var v = JSON.parse(raw);
            return Array.isArray(v) ? v : [v];
        } catch (err) {
            console.warn('Vornik: data-args is not JSON on', el);
            return null;
        }
    }

    function dispatch(e) {
        var attr = 'data-on-' + e.type;
        var stopped = false;
        var origStop = e.stopPropagation;
        e.stopPropagation = function () { stopped = true; origStop.call(e); };
        for (var el = e.target; el && el !== document && !stopped; el = el.parentElement) {
            if (!el.getAttribute) { continue; }
            var name = el.getAttribute(attr);
            if (!name) { continue; }
            var fn = actions[name];
            if (!fn) {
                console.warn('Vornik: no action', name);
                continue;
            }
            var a = args(el);
            if (a === null) {
                // A malformed data-args runs nothing and cancels what it can,
                // so a guard cannot silently stop guarding (review 8beb N6).
                if (e.cancelable) { e.preventDefault(); }
                continue;
            }
            if (fn.apply(null, [el, e].concat(a)) === false) { e.preventDefault(); }
        }
    }

    // Phase 4 (#416): a timer poll on a data-poll element stops once the page
    // has poll-stopped (pageHead sets it on HX-Trigger: stopPolling). A timer
    // poll carries no triggering event; an event trigger on the same element
    // (sse:status) does, and is not cancelled. This replaces an hx-trigger
    // filter, which htmx would evaluate as script.
    document.addEventListener('htmx:confirm', function (e) {
        var el = e.target;
        if (el && el.hasAttribute && el.hasAttribute('data-poll') && !(e.detail && e.detail.triggeringEvent) &&
            document.body.classList.contains('poll-stopped')) {
            e.preventDefault();
        }
    });

    // Deferred project-page panels (GitHub #1088, design 13): a fragment
    // endpoint answers 200 with the panel's error line when its loader fails,
    // but a 403/404 from the scope gate or a dropped connection has no panel
    // to swap in. Then the placeholder says so and keeps its direct link,
    // instead of reading "Loading…" forever. The CSP admits no hx-on, so the
    // handler lives here.
    function panelFailed(e) {
        var el = e.detail && e.detail.elt;
        var ph = el && el.closest ? el.closest('[data-panel-placeholder]') : null;
        if (!ph || ph.hasAttribute('data-panel-failed')) { return; }
        ph.setAttribute('data-panel-failed', '');
        var link = ph.querySelector('a[href]');
        var msg = document.createElement('span');
        msg.textContent = 'Could not load this panel. ';
        if (ph.tagName === 'DETAILS') {
            var note = document.createElement('p');
            note.className = 'px-5 pt-3 text-xs text-rose-700 dark:text-rose-300';
            note.appendChild(msg);
            if (link) { note.appendChild(link.cloneNode(true)); }
            var stale = ph.querySelector('[data-panel-note]');
            if (stale) { stale.remove(); }
            var summary = ph.querySelector('summary');
            if (summary) { summary.insertAdjacentElement('afterend', note); } else { ph.insertBefore(note, ph.firstChild); }
            return;
        }
        ph.textContent = '';
        ph.appendChild(msg);
        if (link) { ph.appendChild(link); }
    }
    document.addEventListener('htmx:responseError', panelFailed);
    document.addEventListener('htmx:sendError', panelFailed);
    // The repair chat (fixit_doctor.html, GitHub #1631): what was sent shows at
    // once and leaves the box; a message that got no answer goes back into it.
    var repairSaid = '';
    document.addEventListener('htmx:beforeSend', function (e) {
        var box = byID('fixit-text');
        if (e.target.id !== 'fixit-message' || !box) { return; }
        var pending = byID('fixit-pending').content.cloneNode(true);
        repairSaid = box.value;
        pending.querySelector('[data-said]').textContent = repairSaid;
        byID('fixit-transcript').appendChild(pending);
        box.value = '';
        grow(box);
        window.scrollTo(0, document.body.scrollHeight);
    });
    document.addEventListener('htmx:afterRequest', function (e) {
        var box = byID('fixit-text'), talk = byID('fixit-transcript');
        if (e.target.id !== 'fixit-message' || !box) { return; }
        var waiting = talk.querySelector('[data-pending]');
        if (waiting) { waiting.remove(); }
        if ((!e.detail.successful || talk.querySelector('[data-unsent]')) && !box.value) { box.value = repairSaid; grow(box); }
        window.scrollTo(0, document.body.scrollHeight);
    });

    // Tables that do not fit a phone become cards (GitHub #1089 slice 3;
    // ui-phone-first-design.md, "The change (2026-12-12, GitHub #1089,
    // slice 3)"). A visible table with a header row that is wider than its
    // box gets a label span per cell (from its column header), explicit ARIA
    // roles and the vk-cards class; phone CSS stacks it. Tables with rowspan,
    // a spanning header, a partial-span body cell, or nesting keep scrolling.
    // A marked table stays marked until the viewport widens past 768 px.
    var phoneQuery = window.matchMedia ? window.matchMedia('(max-width: 767px)') : null;
    function onPhone() { return !!(phoneQuery && phoneQuery.matches); }
    function scrollBoxOf(t) {
        for (var p = t.parentElement; p; p = p.parentElement) {
            var o = getComputedStyle(p).overflowX;
            if (o === 'auto' || o === 'scroll') { return p; }
        }
        return null;
    }
    function cardable(t) {
        if (t.classList.contains('vk-cards') || !t.tHead || t.tHead.rows.length !== 1 || !t.tBodies.length) { return false; }
        if (t.parentElement.closest('table') || t.querySelector('table')) { return false; }
        if (t.querySelector('[rowspan]:not([rowspan="1"])') || t.tHead.querySelector('[colspan]:not([colspan="1"])')) { return false; }
        var cols = 0, hc = t.tHead.rows[0].cells;
        for (var i = 0; i < hc.length; i++) { cols += hc[i].colSpan || 1; }
        for (var b = 0; b < t.tBodies.length; b++) {
            var rows = t.tBodies[b].rows;
            for (var r = 0; r < rows.length; r++) {
                var cs = rows[r].cells;
                for (var c = 0; c < cs.length; c++) {
                    var span = cs[c].colSpan || 1;
                    if (span > 1 && span < cols) { return false; } // a cell spanning some but not all columns: one label cannot name them
                }
            }
        }
        return true;
    }
    function tooWide(t) {
        var r = t.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) { return false; } // zero size: the table is hidden; the observer tests it once it shows
        var box = scrollBoxOf(t);
        if (box) { return box.scrollWidth > box.clientWidth + 1; }
        return Math.max(r.width, t.scrollWidth) > t.parentElement.clientWidth + 1;
    }
    function headerTexts(t) {
        var out = [], hc = t.tHead.rows[0].cells;
        for (var i = 0; i < hc.length; i++) {
            for (var k = 0; k < (hc[i].colSpan || 1); k++) { out.push(hc[i].textContent.trim()); }
        }
        return out;
    }
    function labelRow(row, heads) {
        row.setAttribute('role', 'row');
        var col = 0;
        for (var c = 0; c < row.cells.length; c++) {
            var cell = row.cells[c], span = cell.colSpan || 1;
            cell.setAttribute('role', 'cell');
            var head = span === 1 ? heads[col] : '';
            var own = cell.querySelector(':scope > .vk-cell-label');
            var text = (cell.textContent || '').replace(own ? own.textContent : '', '').trim();
            if (c === 0 && text && !cell.querySelector('input, select, button')) {
                cell.classList.add('vk-card-title');
                if (own) { own.remove(); }
                col += span;
                continue;
            }
            cell.classList.remove('vk-card-title'); // a first cell that no longer qualifies
            if (head && !own) {
                var lab = document.createElement('span');
                lab.className = 'vk-cell-label';
                lab.setAttribute('aria-hidden', 'true');
                lab.textContent = head;
                cell.insertBefore(lab, cell.firstChild);
            }
            col += span;
        }
    }
    function markHead(t) {
        t.setAttribute('role', 'table');
        t.tHead.setAttribute('role', 'rowgroup');
        t.tHead.rows[0].setAttribute('role', 'row');
        var hc = t.tHead.rows[0].cells;
        for (var i = 0; i < hc.length; i++) { hc[i].setAttribute('role', 'columnheader'); }
        var ctl = t.tHead.querySelectorAll('a[href], button, input, select');
        for (var j = 0; j < ctl.length; j++) {
            if (ctl[j].hasAttribute('tabindex') && !ctl[j].hasAttribute('data-vk-marked')) { ctl[j].setAttribute('data-vk-tabindex', ctl[j].getAttribute('tabindex')); }
            if (ctl[j].getAttribute('tabindex') === '-1' && ctl[j].hasAttribute('data-vk-marked')) { continue; }
            ctl[j].setAttribute('data-vk-marked', '');
            ctl[j].setAttribute('tabindex', '-1');
        }
    }
    function markTable(t) {
        markHead(t);
        relabel(t);
        t.classList.add('vk-cards');
        if (cardObserver) { cardObserver.unobserve(t); }
    }
    function relabel(t) { // body rows, and a header a swap replaced, of a carded table
        if (t.classList.contains('vk-cards')) { markHead(t); }
        var heads = headerTexts(t);
        for (var b = 0; b < t.tBodies.length; b++) {
            t.tBodies[b].setAttribute('role', 'rowgroup');
            for (var r = 0; r < t.tBodies[b].rows.length; r++) { labelRow(t.tBodies[b].rows[r], heads); }
        }
    }
    function unmarkTable(t) {
        t.classList.remove('vk-cards');
        var labs = t.querySelectorAll('.vk-cell-label');
        for (var i = 0; i < labs.length; i++) { labs[i].remove(); }
        var titles = t.querySelectorAll('.vk-card-title');
        for (var k = 0; k < titles.length; k++) { titles[k].classList.remove('vk-card-title'); }
        t.removeAttribute('role');
        var roled = t.querySelectorAll('[role]');
        for (var r = 0; r < roled.length; r++) {
            if (roled[r].closest('table') === t && /^(rowgroup|row|columnheader|cell)$/.test(roled[r].getAttribute('role'))) { roled[r].removeAttribute('role'); }
        }
        var ctl = t.tHead ? t.tHead.querySelectorAll('[tabindex="-1"]') : [];
        for (var j = 0; j < ctl.length; j++) {
            var was = ctl[j].getAttribute('data-vk-tabindex');
            if (!ctl[j].hasAttribute('data-vk-marked')) { continue; }
            ctl[j].removeAttribute('data-vk-marked');
            if (was === null) { ctl[j].removeAttribute('tabindex'); } else { ctl[j].setAttribute('tabindex', was); ctl[j].removeAttribute('data-vk-tabindex'); }
        }
        if (cardObserver) { cardObserver.unobserve(t); }
    }
    var cardObserver = window.ResizeObserver ? new ResizeObserver(function (entries) {
        entries.forEach(function (e) {
            var t = e.target;
            if (!t.isConnected || !onPhone()) { cardObserver.unobserve(t); return; } // removed, or no longer a phone
            if (cardable(t) && tooWide(t)) { markTable(t); }
        });
    }) : null;
    function tablesIn(root) {
        var list = root && root.querySelectorAll ? Array.prototype.slice.call(root.querySelectorAll('table')) : [];
        if (root && root.tagName === 'TABLE') { list.unshift(root); }
        var owner = root && root.closest ? root.closest('table') : null;
        if (owner && list.indexOf(owner) < 0) { list.unshift(owner); }
        return list;
    }
    function cardsRun(root) {
        var tables = tablesIn(root || document);
        tables.forEach(function (t) {
            if (!onPhone()) { if (t.classList.contains('vk-cards')) { unmarkTable(t); } return; }
            if (t.classList.contains('vk-cards')) { relabel(t); return; }
            if (!cardable(t)) { return; }
            if (tooWide(t)) { markTable(t); } else if (cardObserver) { cardObserver.observe(t); }
        });
    }
    function cardsStart() {
        cardsRun(document);
        if (document.fonts && document.fonts.ready) { document.fonts.ready.then(function () { cardsRun(document); }); }
    }
    if (document.readyState === 'loading') { document.addEventListener('DOMContentLoaded', cardsStart); } else { cardsStart(); }
    document.addEventListener('htmx:afterSettle', function (e) { cardsRun((e.detail && e.detail.elt) || e.target); });
    if (phoneQuery) {
        var onChange = function () { cardsRun(document); };
        if (phoneQuery.addEventListener) { phoneQuery.addEventListener('change', onChange); } else if (phoneQuery.addListener) { phoneQuery.addListener(onChange); }
    }

    // A press on Send leaves the focus in the box. Without it the phone's bottom
    // bar comes back and moves the button away before the press ends, so the
    // first press sent nothing. The keyboard's way to the button is as before.
    document.addEventListener('mousedown', function (e) {
        if (e.target.closest && e.target.closest('.chat-send')) { e.preventDefault(); }
    });

    ['click', 'change', 'input', 'submit', 'keydown'].forEach(function (type) {
        document.addEventListener(type, dispatch);
    });
    // Frozen at DOMContentLoaded, or at once when this script runs after the
    // document has been parsed (review 8beb N5): late registration is refused
    // however console.js was loaded.
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', function () { frozen = true; });
    } else {
        frozen = true;
    }

    // names lists the registered actions (read-only; the tests and a
    // debugging operator read it).
    window.Vornik = Object.freeze({ action: register, names: function () { return Object.keys(actions); } });
})();

// Autonomy next-eval countdown (web UI design, "The overview answers...", §D):
// every .autonomy-eta-label[data-next-eval-iso] on a page (the overview and
// Projects) ticks once a second while the tab is visible, and reads "due now"
// once its deadline passes. Shared here so neither page needs an inline script.
(function () {
    function fmt(deltaSec) {
        if (deltaSec <= 0) return "due now";
        if (deltaSec < 60) return "in " + deltaSec + "s";
        var m = Math.floor(deltaSec / 60), s = deltaSec % 60;
        if (m < 60) return "in " + m + "m " + (s < 10 ? "0" : "") + s + "s";
        var h = Math.floor(m / 60), mm = m % 60;
        return "in " + h + "h " + (mm < 10 ? "0" : "") + mm + "m";
    }
    function tick() {
        if (document.hidden) return;
        var now = Date.now();
        document.querySelectorAll(".autonomy-eta-label[data-next-eval-iso]").forEach(function (el) {
            var when = Date.parse(el.getAttribute("data-next-eval-iso") || "");
            if (isNaN(when)) return;
            el.textContent = fmt(Math.floor((when - now) / 1000));
        });
    }
    // Once when the page is ready, then every second.
    if (document.readyState === "loading") {
        document.addEventListener("DOMContentLoaded", tick);
    } else {
        tick();
    }
    setInterval(tick, 1000);
    document.addEventListener("visibilitychange", function () {
        if (!document.hidden) tick();
    });
})();

// Disclosures and what they hide (#748, web-ui-design.md "Progressive
// disclosure across the console", B1). A field inside a closed <details> still
// posts, but the browser cannot focus it to report it invalid, and an anchor
// to a section inside one lands on nothing visible. Both open the <details>
// first. Both listeners act on every page console.js loads, not only the
// settings form: any closed <details> around an invalid field or an anchor
// target opens (review-20261113-700d).
(function () {
    function openAncestors(el) {
        for (var d = el && el.closest ? el.closest('details') : null; d; d = d.parentElement && d.parentElement.closest('details')) {
            d.open = true;
        }
    }
    document.addEventListener('invalid', function (e) { openAncestors(e.target); }, true);
    function openHash() {
        var id;
        try { id = decodeURIComponent((location.hash || '').slice(1)); } catch (err) { return; }
        var el = id ? document.getElementById(id) : null;
        if (!el) return;
        // The browser then scrolls to the fragment itself (measured in
        // Chromium: the scroll lands after the section opens).
        openAncestors(el);
    }
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', openHash);
    } else {
        openHash();
    }
    window.addEventListener('hashchange', openHash);
})();

// No pinch zoom of the page (web-chat-design.md §7, operator 2026-11-15): iOS
// Safari ignores the viewport's user-scalable=no for pinch, so cancel Safari's
// gesture events and any touch move with two or more fingers. One finger
// still scrolls. passive:false so preventDefault takes.
(function () {
    if (window.__vornikNoPinch) { return; }
    window.__vornikNoPinch = true;
    var stop = function (e) { e.preventDefault(); };
    document.addEventListener('gesturestart', stop, { passive: false });
    document.addEventListener('gesturechange', stop, { passive: false });
    document.addEventListener('touchmove', function (e) {
        if (e.touches && e.touches.length > 1) { e.preventDefault(); }
    }, { passive: false });
})();

/* GitHub #1162: the restart banner's "Restart now" button. The daemon can
   restart itself (POST /api/v1/setup/apply) when its unit declares it, so an
   admin without a shell, as on a managed instance, applies pending
   configuration from the console. */
(function () {
  function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }
  // The boot id of the daemon that answers ready, '' when none does.
  async function readyBoot() { try { var r = await fetch('/readyz', { cache: 'no-store' }); return r.ok ? (r.headers.get('X-Vornik-Boot-Id') || 'none') : ''; } catch (e) { return ''; } }
  document.addEventListener('click', async function (ev) {
    var btn = ev.target.closest && ev.target.closest('[data-restart-now]');
    if (!btn || btn.disabled) return;
    btn.disabled = true;
    btn.textContent = 'Restarting\u2026';
    var r = await fetch('/api/v1/setup/apply', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }).catch(function () { return null; });
    if (!r || r.status !== 202) {
      var why = 'Vornik could not restart now.';
      try { var b = await r.json(); if (b && b.error && b.error.message) why = b.error.message; } catch (e) {}
      btn.textContent = 'Restart now';
      btn.disabled = false;
      window.alert(why);
      return;
    }
    // Back when a daemon other than the one that took the apply answers
    // ready (GitHub #1176; setup.js waits by the same rule).
    var start = Date.now(), oldBoot = r.headers.get('X-Vornik-Boot-Id'), down = false;
    while (Date.now() - start < 300000) {
      var boot = await readyBoot();
      if (!boot) down = true;
      if (boot && (oldBoot ? boot !== oldBoot : down)) { location.reload(); return; }
      await sleep(2000);
    }
    btn.textContent = 'Still restarting; reload later';
  });
})();
