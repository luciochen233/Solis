// Solis: behaviour shared by every signed-in page, on top of lucio.js (window.Lucio).
// One classic deferred script, one global (window.Solis), no inline code anywhere, so it
// runs under the strict Content-Security-Policy. FOUNDATION.md documents every part.
//
// From markup alone:
//   <select data-autosubmit>                    submits its form on change
//   <button data-qr="slug" data-qr-name="Name">  opens the QR dialog (#qr-dialog)
//   <input type="checkbox" data-select="g" value="12">, <input data-select-all="g">,
//   <div class="bulkbar" data-bulkbar="g" hidden> with [data-bulk-count] and [data-bulk-clear]
//                                               bulk selection; fires "solis:selection"
//   <span data-color="#aabbcc">                 paints an 8px swatch (--sw)
//   <button data-move-items="3,4" | "selection:g" [data-move-current="5"]>
//                                               the Move-to dialog, then reload (unless a
//                                               "solis:moved" listener calls preventDefault())
//   <button data-status-items="3,4" | "selection:g" data-status="Lost">
//                                               bulk status change with Undo, then reload
//                                               (unless "solis:status-changed" is prevented)
//   <button data-print-items="3,4" | "selection:g">
//                                               asks for the label dialog ("solis:print-labels")
// From script: Solis.t, Solis.tn, Solis.post, Solis.moveTo, Solis.pickPlace, Solis.setStatus,
// Solis.undoToast, Solis.undo, Solis.reloadWithUndo, Solis.reloadWithToast, Solis.selection,
// Solis.clearSelection, Solis.printLabels.
(function () {
  'use strict';

  var doc = document;

  function closest(t, sel) { return t && t.closest ? t.closest(sel) : null; }
  function L() { return window.Lucio; }

  // ------------------------------------------------------------------ strings

  var strings = null;
  function loadStrings() {
    strings = {};
    var blocks = doc.querySelectorAll('script[type="application/json"][data-i18n]');
    for (var i = 0; i < blocks.length; i++) {
      try {
        var d = JSON.parse(blocks[i].textContent || '{}');
        for (var k in d) if (Object.prototype.hasOwnProperty.call(d, k)) strings[k] = d[k];
      } catch (e) { /* a broken block is skipped */ }
    }
  }
  function format(text, args) {
    var i = 0;
    return String(text).replace(/%[ds]/g, function (m) { return i < args.length ? String(args[i++]) : m; });
  }
  // t('js.moved', 3, 'Box') → "Moved 3 items to Box". A missing key comes back as the key.
  function t(key) {
    if (!strings) loadStrings();
    var text = Object.prototype.hasOwnProperty.call(strings, key) ? strings[key] : key;
    return format(text, Array.prototype.slice.call(arguments, 1));
  }
  // tn('move.title', 1) → "Move 1 item" (key_one when n is 1 and it exists), else t(key, n, …).
  function tn(key, n) {
    if (!strings) loadStrings();
    var rest = Array.prototype.slice.call(arguments, 2);
    if (n === 1 && Object.prototype.hasOwnProperty.call(strings, key + '_one')) return format(strings[key + '_one'], rest);
    return t.apply(null, [key, n].concat(rest));
  }
  function statusWord(status) {
    var keys = { 'In Use': 'status.in_use', 'In Storage': 'status.in_storage', 'Borrowed': 'status.borrowed', 'Lost': 'status.lost', 'Disposed': 'status.disposed' };
    return keys[status] ? t(keys[status]) : status;
  }

  // ------------------------------------------------------------------ requests

  // post('/admin/items/move', {item_id: 3, location_id: 5}): a form-encoded POST with the
  // page's CSRF token. Resolves to the parsed JSON (or the text), rejects with Lucio.ApiError.
  function post(path, fields) {
    var body = new URLSearchParams();
    fields = fields || {};
    for (var k in fields) {
      if (!Object.prototype.hasOwnProperty.call(fields, k)) continue;
      var v = fields[k];
      if (Array.isArray(v)) v.forEach(function (x) { body.append(k, x == null ? '' : String(x)); });
      else body.append(k, v == null ? '' : String(v));
    }
    var token = L().csrfToken();
    body.set('csrf_token', token);
    return fetch(path, {
      method: 'POST', credentials: 'same-origin', body: body,
      headers: { 'Accept': 'application/json', 'X-CSRF-Token': token }
    }).then(function (res) {
      var type = res.headers.get('Content-Type') || '';
      if (res.status === 401) throw new (L().ApiError)(401, { error: t('api.signed_out'), code: 'session' });
      if (res.ok && res.redirected && type.indexOf('html') !== -1) throw new (L().ApiError)(401, { error: t('api.signed_out'), code: 'session' });
      var read = type.indexOf('json') !== -1 ? res.json().catch(function () { return null; }) : res.text();
      return read.then(function (data) {
        if (!res.ok) throw new (L().ApiError)(res.status, (data && typeof data === 'object') ? data : { error: (data || res.statusText || '').toString().trim() });
        return data;
      });
    }, function () {
      throw new (L().ApiError)(0, { error: t('js.unknown'), code: 'unreachable' });
    });
  }

  function api(method, path, body) { return L().api(method, path, body); }

  // ------------------------------------------------------------------ toasts with an action

  var UNDO_MS = 10000;
  var lastUndo = null;          // the most recent undoable op, for Ctrl/Cmd+Z

  // actionToast(title, kind, body, [{label, run}]): a kit toast with buttons under the text.
  // Success and info toasts stay 10 s (paused while hovered or focused); danger and warning
  // stay until dismissed.
  function actionToast(title, kind, body, actions) {
    var lucio = L();
    var close = lucio.h('button', { class: 'x', type: 'button', 'aria-label': t('common.dismiss') }, lucio.icon('close'));
    var acts = null;
    if (actions && actions.length) {
      acts = lucio.h('div', { class: 't-actions' });
      actions.forEach(function (a) {
        var b = lucio.h('button', { class: 'link-button', type: 'button', text: a.label });
        b.addEventListener('click', function () { lucio.dismissToast(el); a.run(); });
        acts.appendChild(b);
      });
    }
    var el = lucio.h('div', { class: 'toast s-' + kind, role: kind === 'danger' || kind === 'warning' ? 'alert' : 'status' },
      lucio.h('span', { class: 'ico' }, lucio.icon(kind)),
      lucio.h('div', {}, lucio.h('p', { class: 'a-title', text: title }), body ? lucio.h('p', { class: 't-body', text: body }) : null, acts),
      close);
    close.addEventListener('click', function () { lucio.dismissToast(el); });
    var host = doc.getElementById('toasts');
    if (!host) { host = lucio.h('div', { id: 'toasts' }); doc.body.appendChild(host); }   // each toast is its own live region
    host.appendChild(el);
    el._lucioWatched = true;   // lucio.js leaves its timing to us
    if (kind === 'success' || kind === 'info') {
      var start = function () { clearTimeout(el._lucioTimer); el._lucioTimer = setTimeout(function () { lucio.dismissToast(el); }, UNDO_MS); };
      var pause = function () { clearTimeout(el._lucioTimer); };
      el.addEventListener('pointerenter', pause);
      el.addEventListener('pointerleave', start);
      el.addEventListener('focusin', pause);
      el.addEventListener('focusout', start);
      start();
    }
    return el;
  }

  // An undoable operation is data, so it survives a page reload:
  //   {kind: 'move',     moves:   [{id, location_id}], title, body}
  //   {kind: 'status',   changes: [{id, status}],      title, body}
  //   {kind: 'location', id, parent, title, body}      a location moved under another
  //                                                    (parent 0 = top level); undo reloads
  function runUndo(op) {
    if (!op) return Promise.resolve(null);
    if (lastUndo === op) lastUndo = null;
    if (op.kind === 'location') {
      return post('/admin/locations/move', { location_id: op.id, parent_id: op.parent || 0 }).then(function (answer) {
        reloadWithToast(t('js.location_back'));
        return answer;
      }, function (err) {
        failToast('js.location_back_failed', err);
        return null;
      });
    }
    var req = op.kind === 'move'
      ? api('POST', '/admin/items/move-many', { moves: op.moves })
      : api('POST', '/admin/items/status-many', { changes: op.changes });
    return req.then(function (answer) {
      var title = t(op.kind === 'move' ? 'js.moved_back' : 'js.status_back');
      var reload = fire(op.kind === 'move' ? 'solis:moved' : 'solis:status-changed', { undo: true, answer: answer, ids: idsOf(op) }, null);
      if (reload) reloadWithToast(title); else L().toast(title, 'success');
      return answer;
    }, function (err) {
      failToast(op.kind === 'move' ? 'js.move_back_failed' : 'js.status_failed', err);
      return null;
    });
  }
  function idsOf(op) { return (op.moves || op.changes || []).map(function (x) { return x.id; }); }

  // undoToast(op): the success toast of an op, with Undo (also Ctrl/Cmd+Z while it is the latest).
  function undoToast(op) {
    lastUndo = op;
    return actionToast(op.title, 'success', op.body, [{ label: t('common.undo'), run: function () { runUndo(op); } }]);
  }

  function failToast(key, err) {
    if (err && err.status === 0) {
      actionToast(t('js.unknown'), 'warning', t('js.unknown_body'), [{ label: t('common.reload'), run: function () { location.reload(); } }]);
      return;
    }
    L().toast(t(key), 'danger', err && err.message ? err.message : '');
  }

  // After a reload the op's toast comes back, still undoable.
  var PENDING = 'solis-pending-undo';
  function reloadWithUndo(op) {
    try { sessionStorage.setItem(PENDING, JSON.stringify(op)); } catch (e) {}
    location.reload();
  }
  // reloadWithToast(title, kind, body): reloads the page and shows the toast after it.
  function reloadWithToast(title, kind, body) {
    try { sessionStorage.setItem(PENDING, JSON.stringify({ toast: title, kind: kind || 'success', body: body || '' })); } catch (e) {}
    location.reload();
  }
  function showPendingUndo() {
    var raw = null;
    try { raw = sessionStorage.getItem(PENDING); sessionStorage.removeItem(PENDING); } catch (e) {}
    if (!raw) return;
    try {
      var op = JSON.parse(raw);
      if (op.toast) L().toast(String(op.toast), op.kind || 'success', op.body ? String(op.body) : ''); else undoToast(op);
    } catch (e) {}
  }

  // fire(name, detail, fallback): dispatches a cancelable event on document; runs fallback
  // (usually a reload) unless a page listener called preventDefault().
  function fire(name, detail, fallback) {
    var ev = new CustomEvent(name, { detail: detail, cancelable: true });
    var go = doc.dispatchEvent(ev);
    if (go && fallback) fallback();
    return go;
  }

  // ------------------------------------------------------------------ places (tree.json)

  var places = null;   // the last tree.json answer: {byId, list, defaultId}
  function loadPlaces() {
    return api('GET', '/admin/locations/tree.json').then(function (data) {
      var list = (data && data.locations) || [];
      var byId = {};
      list.forEach(function (p) { byId[p.id] = p; });
      places = { list: list, byId: byId, defaultId: data && data.default_id };
      return places;
    });
  }
  function placeName(id) {
    var p = places && places.byId[id];
    return p ? p.name : '';
  }

  var RECENT = 'solis-recent-places';
  function recentIds() {
    try { return JSON.parse(localStorage.getItem(RECENT) || '[]').filter(function (x) { return typeof x === 'number'; }); } catch (e) { return []; }
  }
  function rememberPlace(id) {
    if (!id) return;
    var ids = recentIds().filter(function (x) { return x !== id; });
    ids.unshift(id);
    try { localStorage.setItem(RECENT, JSON.stringify(ids.slice(0, 3))); } catch (e) {}
  }

  // ------------------------------------------------------------------ the Move-to dialog

  // pickPlace({title, current: [ids], exclude: [ids], excludeBelow: id, allowTop})
  // opens #move-dialog and resolves to the chosen place ({id, name, path, …}; id 0 is
  // "Top level") or null when it was closed. current: places every item is in already
  // (shown with the word "Current", not choosable). excludeBelow: a location id whose
  // whole subtree cannot be chosen (moving a location: no cycles).
  function pickPlace(opts) {
    opts = opts || {};
    var dialog = doc.getElementById('move-dialog');
    if (!dialog) return Promise.resolve(null);
    var lucio = L();
    var title = doc.getElementById('move-title');
    var find = doc.getElementById('move-find');
    var list = doc.getElementById('move-list');
    var recent = doc.getElementById('move-recent');
    var recentLabel = doc.getElementById('move-recent-label');
    var none = doc.getElementById('move-none');
    var status = doc.getElementById('move-status');
    var go = doc.getElementById('move-go');
    var form = dialog.querySelector('[data-move-form]');

    title.textContent = opts.title || t('move.go');
    find.value = '';
    list.textContent = '';
    recent.textContent = '';
    recent.hidden = recentLabel.hidden = true;
    none.hidden = true;
    go.disabled = true;
    lucio.status(status, t('move.loading'));

    var chosen = null, active = null, options = [];
    var submitNow = null;   // set once the dialog is open
    function submit() { if (submitNow) submitNow(); }
    var current = {}, blocked = {};
    (opts.current || []).forEach(function (id) { if (id != null) current[Number(id)] = true; });
    (opts.exclude || []).forEach(function (id) { blocked[Number(id)] = true; });

    function setActive(li) {
      if (active) active.classList.remove('is-active');
      active = li;
      if (li) { li.classList.add('is-active'); find.setAttribute('aria-activedescendant', li.id); li.scrollIntoView({ block: 'nearest' }); }
      else find.removeAttribute('aria-activedescendant');
    }
    function choose(li) {
      if (!li || li.getAttribute('aria-disabled') === 'true') return;
      options.forEach(function (o) { o.setAttribute('aria-selected', o.getAttribute('data-id') === li.getAttribute('data-id') ? 'true' : 'false'); });
      chosen = li._place;
      go.disabled = false;
      setActive(li);
    }
    function option(p, idPrefix) {
      var disabled = blocked[p.id] || current[p.id];
      var li = lucio.h('li', { class: 'move-option', role: 'option', id: idPrefix + p.id, 'aria-selected': 'false', data: { id: String(p.id) } },
        lucio.h('span', { class: 'name', text: p.name, title: p.path }),
        current[p.id] ? lucio.h('span', { class: 'cur', text: t('move.current') }) : null,
        p.id ? lucio.h('span', { class: 'count', text: String(p.items), 'aria-label': tn('move.items_n', p.items) }) : null);
      if (disabled) li.setAttribute('aria-disabled', 'true');
      li.style.setProperty('--depth', String(p.depth || 0));
      li._place = p;
      return li;
    }

    function build(data) {
      lucio.status(status, '');
      var all = data.list.slice();
      if (opts.excludeBelow != null) {
        var root = Number(opts.excludeBelow), inside = false, rootDepth = 0;
        all.forEach(function (p) {
          if (p.id === root) { inside = true; rootDepth = p.depth; blocked[p.id] = true; return; }
          if (inside && p.depth > rootDepth) blocked[p.id] = true; else inside = false;
        });
      }
      if (opts.allowTop) all.unshift({ id: 0, name: t('move.top'), path: t('move.top'), depth: 0, items: 0 });
      all.forEach(function (p) { list.appendChild(option(p, 'move-opt-')); });
      var rec = recentIds().map(function (id) { return data.byId[id]; }).filter(function (p) { return p && !blocked[p.id]; });
      rec.forEach(function (p) { var li = option(p, 'move-rec-'); li.style.setProperty('--depth', '0'); recent.appendChild(li); });
      recent.hidden = recentLabel.hidden = rec.length === 0;
      options = Array.prototype.slice.call(dialog.querySelectorAll('.move-option'));
    }

    function visibleOptions() {
      // Arrow keys walk the matches; parents shown for context are skipped (still clickable).
      return options.filter(function (o) { return !o.hidden && o.offsetParent !== null && o.getAttribute('aria-disabled') !== 'true' && !o.classList.contains('is-context'); });
    }

    function filter() {
      var q = find.value.trim().toLowerCase();
      var words = q ? q.split(/\s+/) : [];
      var searching = words.length > 0;
      recent.hidden = recentLabel.hidden = searching || recent.children.length === 0;
      var items = Array.prototype.slice.call(list.children);
      var shown = 0;
      // A match keeps its parents visible (dimmed) for context.
      var keep = {};
      items.forEach(function (li) {
        var p = li._place, text = (p.name + ' ' + p.path).toLowerCase();
        var hit = !searching || words.every(function (w) { return text.indexOf(w) !== -1; });
        li._hit = hit;
        if (hit) {
          shown++;
          keep[p.id] = true;
          var parent = p.parent_id;
          while (parent != null && places.byId[parent] && !keep[parent]) { keep[parent] = 'context'; parent = places.byId[parent].parent_id; }
        }
      });
      items.forEach(function (li) {
        var k = keep[li._place.id];
        li.hidden = searching && !k;
        li.classList.toggle('is-context', searching && k === 'context' && !li._hit);
      });
      none.hidden = shown > 0;
      if (!shown) none.querySelector('[data-move-none-text]').textContent = t('move.none', find.value.trim());
      if (active && active.hidden) setActive(null);
    }

    function onKey(e) {
      var vis = visibleOptions();
      var i = active ? vis.indexOf(active) : -1;
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        if (!vis.length) return;
        i = e.key === 'ArrowDown' ? Math.min(i + 1, vis.length - 1) : Math.max(i - 1, 0);
        setActive(vis[i]);
      } else if (e.key === 'Enter') {
        e.preventDefault();
        if (active) choose(active);
        if (chosen) submit();
      }
    }
    function onClick(e) {
      var li = closest(e.target, '.move-option');
      if (li) choose(li);
    }
    function onDbl(e) {
      var li = closest(e.target, '.move-option');
      if (li && li.getAttribute('aria-disabled') !== 'true') { choose(li); submit(); }
    }

    return new Promise(function (resolve) {
      var done = false;
      function finish(value) {
        if (done) return;
        done = true;
        find.removeEventListener('input', filter);
        find.removeEventListener('keydown', onKey);
        dialog.removeEventListener('click', onClick);
        dialog.removeEventListener('dblclick', onDbl);
        dialog.removeEventListener('close', onClose);
        form.removeEventListener('submit', onSubmit);
        resolve(value);
      }
      submitNow = function () {
        if (!chosen) return;
        var value = chosen;
        finish(value);
        lucio.dialog.close(dialog);
      };
      function onSubmit(e) { e.preventDefault(); submit(); }
      function onClose() { finish(null); }
      find.addEventListener('input', filter);
      find.addEventListener('keydown', onKey);
      dialog.addEventListener('click', onClick);
      dialog.addEventListener('dblclick', onDbl);
      dialog.addEventListener('close', onClose);
      form.addEventListener('submit', onSubmit);
      lucio.dialog.open(dialog);
      find.focus();
      loadPlaces().then(function (data) { if (!done) { build(data); filter(); } }, function (err) {
        if (!done) lucio.status(status, t('move.load_failed') + (err && err.message ? ' ' + err.message : ''), 'bad');
      });
    });
  }

  // moveTo(ids, {current, title}) asks where the items go (the Move-to dialog), posts the
  // move to /admin/items/move-many and raises the Undo toast. Resolves to
  // {moved, location, undo} (moved: the server's list; location: the place; undo(): moves
  // them back) or null when the dialog was closed or the move failed (the toast says so).
  // current: the location id(s) the items are in now; a place holding all of them is shown
  // as "Current". Pass {reload: true} to reload the page with the toast kept.
  function moveTo(ids, opts) {
    opts = opts || {};
    ids = (ids || []).map(Number).filter(function (x) { return x > 0; });
    if (!ids.length) return Promise.resolve(null);
    var current = opts.current == null ? [] : [].concat(opts.current);
    var distinctCurrent = current.filter(function (x, i) { return current.indexOf(x) === i; });
    return pickPlace({ title: opts.title || tn('move.title', ids.length), current: distinctCurrent.length === 1 ? distinctCurrent : [] }).then(function (place) {
      if (!place || !place.id) return null;
      return api('POST', '/admin/items/move-many', { moves: ids.map(function (id) { return { id: id, location_id: place.id }; }) }).then(function (answer) {
        rememberPlace(place.id);
        var moved = (answer && answer.moved) || [];
        var back = moved.filter(function (m) { return m.from != null && m.from !== m.to; }).map(function (m) { return { id: m.id, location_id: m.from }; });
        var froms = [];
        moved.forEach(function (m) { var n = placeName(m.from); if (n && froms.indexOf(n) === -1 && m.from !== m.to) froms.push(n); });
        var fromText = froms.length > 3 ? t('js.and_more', froms.slice(0, 3).join(', '), froms.length - 3) : froms.join(', ');
        var op = { kind: 'move', moves: back, title: tn('js.moved', moved.length, place.path || place.name), body: fromText ? t('js.from', fromText) : '' };
        var result = { moved: moved, location: place, op: op, undo: function () { return runUndo(op); } };
        announce(op, opts);
        return result;
      }, function (err) {
        failToast('js.move_failed', err);
        return null;
      });
    });
  }

  // setStatus(ids, status, {reload}) posts to /admin/items/status-many and raises the Undo
  // toast. Resolves to {changed, undo} or null on failure (the toast says why).
  function setStatus(ids, status, opts) {
    opts = opts || {};
    ids = (ids || []).map(Number).filter(function (x) { return x > 0; });
    if (!ids.length) return Promise.resolve(null);
    return api('POST', '/admin/items/status-many', { changes: ids.map(function (id) { return { id: id, status: status }; }) }).then(function (answer) {
      var changed = (answer && answer.changed) || [];
      var back = changed.filter(function (c) { return c.from !== c.to; }).map(function (c) { return { id: c.id, status: c.from }; });
      var op = { kind: 'status', changes: back, title: tn('js.status', changed.length, statusWord(status)), body: '' };
      announce(op, opts);
      return { changed: changed, op: op, undo: function () { return runUndo(op); } };
    }, function (err) {
      failToast('js.status_failed', err);
      return null;
    });
  }

  // announce(op, {reload, quiet}): the op's toast (with Undo when there is something to undo),
  // after a reload when reload is set; nothing when quiet is set (the caller decides).
  function announce(op, opts) {
    if (opts.quiet) return;
    var undoable = (op.moves || op.changes || []).length > 0;
    if (opts.reload) { if (undoable) reloadWithUndo(op); else location.reload(); return; }
    if (undoable) undoToast(op); else L().toast(op.title, 'success');
  }

  // printLabels(ids): asks the label dialog (labels.js) to open for these items.
  function printLabels(ids) {
    ids = (ids || []).map(Number).filter(function (x) { return x > 0; });
    if (!ids.length) return;
    doc.dispatchEvent(new CustomEvent('solis:print-labels', { detail: { ids: ids, items: ids } }));
  }

  // ------------------------------------------------------------------ bulk selection

  function boxes(group) {
    return Array.prototype.slice.call(doc.querySelectorAll('input[type="checkbox"][data-select="' + group + '"]'));
  }
  function selection(group) {
    return boxes(group).filter(function (b) { return b.checked && !b.disabled; }).map(function (b) { return Number(b.value); });
  }
  function syncSelection(group) {
    var all = boxes(group).filter(function (b) { return !b.disabled; });
    var ids = selection(group);
    var heads = doc.querySelectorAll('[data-select-all="' + group + '"]');
    for (var i = 0; i < heads.length; i++) {
      heads[i].checked = all.length > 0 && ids.length === all.length;
      heads[i].indeterminate = ids.length > 0 && ids.length < all.length;
    }
    var bars = doc.querySelectorAll('[data-bulkbar="' + group + '"]');
    for (var j = 0; j < bars.length; j++) {
      bars[j].hidden = ids.length === 0;
      var counts = bars[j].querySelectorAll('[data-bulk-count]');
      for (var c = 0; c < counts.length; c++) counts[c].textContent = tn('bulk.selected', ids.length);
    }
    doc.dispatchEvent(new CustomEvent('solis:selection', { detail: { group: group, ids: ids } }));
  }
  function clearSelection(group) {
    boxes(group).forEach(function (b) { b.checked = false; });
    syncSelection(group);
  }

  // "3,4" → [3, 4]; "selection:items" → the checked ids of group "items".
  function idsFrom(spec) {
    spec = String(spec || '');
    if (spec.indexOf('selection:') === 0) return selection(spec.slice(10));
    return spec.split(',').map(function (x) { return Number(x.trim()); }).filter(function (x) { return x > 0; });
  }

  // ------------------------------------------------------------------ QR dialog

  function openQR(slug, name) {
    var dialog = doc.getElementById('qr-dialog');
    if (!dialog || !slug) return;
    var src = '/admin/qr/' + encodeURIComponent(slug);
    doc.getElementById('qr-img').src = src;
    doc.getElementById('qr-img').alt = name || slug;
    doc.getElementById('qr-link').textContent = '/s/' + slug;
    var dl = doc.getElementById('qr-download');
    dl.href = src;
    dl.setAttribute('download', (name || slug).replace(/[\\/:*?"<>|]+/g, ' ').trim() + '_QR.png');
    L().dialog.open(dialog);
  }

  // ------------------------------------------------------------------ swatches

  function paintSwatches(root) {
    var els = (root || doc).querySelectorAll('[data-color]');
    for (var i = 0; i < els.length; i++) {
      var c = (els[i].getAttribute('data-color') || '').trim();
      if (/^#[0-9a-fA-F]{6}$/.test(c)) els[i].style.setProperty('--sw', c);
    }
  }

  // ------------------------------------------------------------------ wiring

  doc.addEventListener('change', function (e) {
    var el = e.target;
    if (!el) return;
    if (el.hasAttribute && el.hasAttribute('data-autosubmit') && el.form) {
      if (el.form.requestSubmit) el.form.requestSubmit(); else el.form.submit();
      return;
    }
    if (el.matches && el.matches('input[data-select-all]')) {
      var group = el.getAttribute('data-select-all');
      boxes(group).forEach(function (b) { if (!b.disabled) b.checked = el.checked; });
      syncSelection(group);
      return;
    }
    if (el.matches && el.matches('input[data-select]')) syncSelection(el.getAttribute('data-select'));
  });

  doc.addEventListener('click', function (e) {
    var t0 = e.target, el;
    if ((el = closest(t0, '[data-qr]'))) { e.preventDefault(); openQR(el.getAttribute('data-qr'), el.getAttribute('data-qr-name')); return; }
    if ((el = closest(t0, '[data-bulk-clear]'))) {
      var bar = closest(el, '[data-bulkbar]');
      if (bar) clearSelection(bar.getAttribute('data-bulkbar'));
      return;
    }
    if ((el = closest(t0, '[data-move-items]'))) {
      e.preventDefault();
      var ids = idsFrom(el.getAttribute('data-move-items'));
      var cur = el.getAttribute('data-move-current');
      moveTo(ids, { current: cur ? cur.split(',').map(Number) : null, quiet: true }).then(function (res) {
        if (!res) return;
        // A page that updates itself calls preventDefault(); otherwise the page reloads,
        // keeping the Undo toast.
        var reload = fire('solis:moved', { ids: ids, moved: res.moved, location: res.location, undo: res.undo }, null);
        announce(res.op, { reload: reload });
      });
      return;
    }
    if ((el = closest(t0, '[data-status-items]'))) {
      e.preventDefault();
      var sids = idsFrom(el.getAttribute('data-status-items'));
      setStatus(sids, el.getAttribute('data-status'), { quiet: true }).then(function (res) {
        if (!res) return;
        var reload = fire('solis:status-changed', { ids: sids, status: el.getAttribute('data-status'), changed: res.changed, undo: res.undo }, null);
        announce(res.op, { reload: reload });
      });
      return;
    }
    if ((el = closest(t0, '[data-print-items]'))) { e.preventDefault(); printLabels(idsFrom(el.getAttribute('data-print-items'))); return; }
  });

  // ------------------------------------------------------------------ toasts above bottom bars

  // A toast must not cover a bar pinned to the bottom of the screen (the bulk bar, Home's
  // selection bar, the Labels bar and the form's save bar on phones, or anything marked
  // data-toast-avoid): while toasts show, the stack is lifted above whichever bar it would
  // overlap. Inline style set from script is allowed by the strict CSP (CSSOM, not markup).
  var BOTTOM_BARS = '.bulkbar, .home-selbar, .labels-bar, .form-savebar, [data-toast-avoid]';
  var liftFrame = 0;
  function liftToasts() {
    liftFrame = 0;
    var host = doc.getElementById('toasts');
    if (!host) return;
    host.style.removeProperty('bottom');
    if (!host.children.length) return;
    var vh = window.innerHeight;
    var hr = host.getBoundingClientRect();
    var top = vh;
    var bars = doc.querySelectorAll(BOTTOM_BARS);
    for (var i = 0; i < bars.length; i++) {
      var b = bars[i];
      if (b.hidden || closest(b, '[hidden]') || getComputedStyle(b).display === 'none') continue;
      var r = b.getBoundingClientRect();
      if (!r.height || r.top >= vh || r.bottom < vh - 200) continue;   // not at the bottom of the screen
      if (r.right <= hr.left || r.left >= hr.right) continue;            // beside the toasts, not under them
      top = Math.min(top, r.top);
    }
    if (top >= vh) return;
    var need = vh - top + 8;
    if (need > (parseFloat(getComputedStyle(host).bottom) || 0)) host.style.setProperty('bottom', need + 'px');
  }
  function liftSoon() { if (!liftFrame) liftFrame = requestAnimationFrame(liftToasts); }
  doc.addEventListener('solis:selection', liftSoon);
  doc.addEventListener('click', liftSoon);
  window.addEventListener('scroll', liftSoon, { passive: true });
  window.addEventListener('resize', liftSoon);
  function watchToasts() {
    var host = doc.getElementById('toasts');
    if (host && window.MutationObserver) new MutationObserver(liftSoon).observe(host, { childList: true });
    liftSoon();
  }

  // Ctrl/Cmd+Z undoes the latest undoable op, outside text fields.
  doc.addEventListener('keydown', function (e) {
    if (!Solis.undoKey || !(e.ctrlKey || e.metaKey) || e.shiftKey || e.altKey || (e.key !== 'z' && e.key !== 'Z')) return;
    var tag = e.target && e.target.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target && e.target.isContentEditable)) return;
    if (!lastUndo) return;
    e.preventDefault();
    runUndo(lastUndo);
  });

  function init() {
    paintSwatches(doc);
    var groups = {};
    var all = doc.querySelectorAll('[data-select], [data-select-all], [data-bulkbar]');
    for (var i = 0; i < all.length; i++) {
      var g = all[i].getAttribute('data-select') || all[i].getAttribute('data-select-all') || all[i].getAttribute('data-bulkbar');
      if (g) groups[g] = true;
    }
    for (var k in groups) syncSelection(k);
    showPendingUndo();
    watchToasts();
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', init); else init();

  var Solis = window.Solis = {
    t: t, tn: tn, statusWord: statusWord,
    post: post,
    pickPlace: pickPlace, moveTo: moveTo, setStatus: setStatus, loadPlaces: loadPlaces,
    undoToast: undoToast, undo: function () { return runUndo(lastUndo); }, actionToast: actionToast,
    reloadWithUndo: reloadWithUndo, reloadWithToast: reloadWithToast,
    printLabels: printLabels,
    selection: selection, clearSelection: clearSelection, syncSelection: syncSelection,
    openQR: openQR, paintSwatches: paintSwatches,
    undoKey: true      // set false on a page that binds Ctrl/Cmd+Z itself
  };
})();
