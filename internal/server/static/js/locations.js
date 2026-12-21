// Locations: the location dialog (new, edit, new inside), moving a location (Move to… and
// pointer drag), and the tree of the Locations page. Loaded on /admin/locations and on a
// location's own page (before location.js and drawers.js, which use window.SolisLoc).
// No inline code anywhere: everything is wired from data- attributes (strict CSP).
//
//   [data-loc-new] [data-parent="5"]          opens #loc-dialog to create (inside 5)
//   [data-loc-edit] data-id name parent description rows cols slug descendants [data-default]
//                                              opens #loc-dialog to edit
//   #loc-dialog[data-open-on-load="5"]          opens the edit dialog of 5 on load (?edit=5)
//   [data-loc-move] data-id name parent         Move to… (Solis.pickPlace), then POST /admin/locations/move
//   [data-drag-handle][data-drag-kind="location"|"item"] onto [data-drop-location][data-drop-accepts]
//                                              pointer drag (6 px with a mouse, a 450 ms hold on touch)
//   [data-caret], [data-tree-expand-all]       the tree's carets (localStorage solis-loc-tree)
(function () {
  'use strict';

  var doc = document;
  function $(sel, root) { return (root || doc).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || doc).querySelectorAll(sel)); }
  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }
  function t() { return window.Solis.t.apply(null, arguments); }
  function tn() { return window.Solis.tn.apply(null, arguments); }
  // fill("New drawer · %s", "A2"): a template string from a data- attribute.
  function fill(text) {
    var args = Array.prototype.slice.call(arguments, 1), i = 0;
    return String(text || '').replace(/%[sd]/g, function (m) { return i < args.length ? String(args[i++]) : m; });
  }
  function ids(text) {
    return String(text || '').split(/[\s,]+/).map(Number).filter(function (x) { return x > 0; });
  }

  // ------------------------------------------------------------------ status line and toasts

  function statusEl() { return doc.getElementById('loc-status'); }
  function say(text, live, el) {
    el = el || statusEl();
    if (!el) return;
    el.textContent = text || '';
    el.classList.toggle('is-live', !!(live && text));
  }

  // A toast that survives the reload that follows a change (with Undo for a location move).
  var PENDING = 'solis-loc-pending';
  function reloadWith(note) {
    try { sessionStorage.setItem(PENDING, JSON.stringify(note)); } catch (e) {}
    location.reload();
  }
  function showPending() {
    var raw = null;
    try { raw = sessionStorage.getItem(PENDING); sessionStorage.removeItem(PENDING); } catch (e) {}
    if (!raw) return;
    var note;
    try { note = JSON.parse(raw); } catch (e) { return; }
    if (note.undoLocation) {
      window.Solis.actionToast(note.title, 'success', note.body || '', [{ label: t('common.undo'), run: function () {
        moveLocation(note.undoLocation.id, note.undoLocation.parent, { back: true });
      } }]);
    } else if (note.title) {
      window.Lucio.toast(note.title, note.kind || 'success', note.body || '');
    }
  }

  function failed(key, err) {
    var body = err && err.data && err.data.error ? err.data.error : (err && err.message ? err.message : '');
    window.Lucio.toast(t(key), 'danger', body);
  }

  // ------------------------------------------------------------------ moving a location

  // moveLocation(id, parentId): parentId 0 is the top level. Reloads the page with a toast
  // that can undo the move.
  function moveLocation(id, parentId, opts) {
    opts = opts || {};
    return window.Solis.post('/admin/locations/move', { location_id: id, parent_id: parentId || 0 }).then(function (answer) {
      var loc = (answer && answer.location) || {};
      var parts = String(loc.path || '').split(' / ');
      var name = parts.pop() || '';
      openPath(parentId);
      var note = opts.back
        ? { title: t('locjs.moved_back') }
        : {
            title: parentId ? t('locjs.moved_loc', name, parts.join(' / ')) : t('locjs.moved_loc_top', name),
            undoLocation: { id: id, parent: answer && answer.from ? answer.from : 0 }
          };
      reloadWith(note);
      return answer;
    }, function (err) {
      failed('locjs.move_failed', err);
      return null;
    });
  }

  function askMove(btn) {
    var id = Number(btn.getAttribute('data-id'));
    var parent = Number(btn.getAttribute('data-parent') || 0);
    window.Solis.pickPlace({
      title: t('locjs.move_title', btn.getAttribute('data-name') || ''),
      current: [parent],
      excludeBelow: id,
      allowTop: true
    }).then(function (place) {
      if (!place || place.id === parent) return;
      moveLocation(id, place.id);
    });
  }

  // ------------------------------------------------------------------ the location dialog

  var dialog = doc.getElementById('loc-dialog');

  function dialogParts() {
    var form = $('[data-loc-form]', dialog);
    return {
      form: form,
      title: $('#loc-dialog-title', dialog),
      submit: $('[data-loc-submit]', dialog),
      name: $('#loc-name', dialog),
      nameLock: $('[data-name-lock]', dialog),
      parent: $('#loc-parent', dialog),
      parentLock: $('[data-parent-lock]', dialog),
      desc: $('#loc-desc', dialog),
      grid: $('[data-grid-toggle]', dialog),
      gridFields: $('[data-grid-fields]', dialog),
      rows: $('#loc-rows', dialog),
      cols: $('#loc-cols', dialog),
      web: $('[data-web-address]', dialog),
      slug: $('[data-web-slug]', dialog)
    };
  }

  function syncGrid(p) {
    var on = p.grid.checked;
    p.gridFields.hidden = !on;
    p.rows.required = p.cols.required = on;
  }

  function resetDialog(p) {
    p.form.reset();
    $$('option', p.parent).forEach(function (o) { o.disabled = false; });
    p.parent.disabled = false;
    p.name.readOnly = false;
    p.nameLock.hidden = p.parentLock.hidden = true;
    p.web.hidden = true;
    p.rows.value = p.cols.value = '4';
  }

  function optionText(select, value) {
    var o = select.querySelector('option[value="' + value + '"]');
    return o ? o.textContent : '';
  }

  function openNew(parentId) {
    if (!dialog) return;
    var p = dialogParts();
    resetDialog(p);
    p.form.action = '/admin/locations/new';
    var inside = parentId && optionText(p.parent, parentId);
    p.parent.value = inside ? String(parentId) : '';
    p.title.textContent = inside ? fill(dialog.getAttribute('data-title-sub'), inside.split(' / ').pop()) : dialog.getAttribute('data-title-new');
    p.submit.textContent = dialog.getAttribute('data-submit-new');
    syncGrid(p);
    window.Lucio.dialog.open(dialog);
    p.name.focus();
  }

  function openEdit(btn) {
    if (!dialog) return;
    var p = dialogParts();
    resetDialog(p);
    var id = btn.getAttribute('data-id');
    var isDefault = btn.hasAttribute('data-default');
    p.form.action = '/admin/locations/edit/' + id;
    p.title.textContent = fill(dialog.getAttribute('data-title-edit'), btn.getAttribute('data-name') || '');
    p.submit.textContent = dialog.getAttribute('data-submit-edit');
    p.name.value = btn.getAttribute('data-name') || '';
    p.desc.value = btn.getAttribute('data-description') || '';
    // A location cannot go inside itself or anything inside it.
    var blocked = ids(btn.getAttribute('data-descendants'));
    blocked.push(Number(id));
    $$('option', p.parent).forEach(function (o) { if (blocked.indexOf(Number(o.value)) !== -1) o.disabled = true; });
    var parent = btn.getAttribute('data-parent') || '0';
    p.parent.value = parent !== '0' && optionText(p.parent, parent) ? parent : '';
    var rows = Number(btn.getAttribute('data-rows') || 0), cols = Number(btn.getAttribute('data-cols') || 0);
    p.grid.checked = rows > 0 && cols > 0;
    if (p.grid.checked) { p.rows.value = String(rows); p.cols.value = String(cols); }
    syncGrid(p);
    if (isDefault) {
      p.name.readOnly = true;
      p.parent.disabled = true;
      p.nameLock.hidden = p.parentLock.hidden = false;
    }
    var slug = btn.getAttribute('data-slug');
    if (slug && !isDefault) { p.slug.textContent = '/' + slug; p.web.hidden = false; }
    window.Lucio.dialog.open(dialog);
    (isDefault ? p.desc : p.name).focus();
  }

  if (dialog) {
    dialog.addEventListener('change', function (e) {
      if (e.target && e.target.hasAttribute('data-grid-toggle')) syncGrid(dialogParts());
    });
    // A new or moved location shows after the reload: its parents open in the tree.
    dialog.addEventListener('submit', function () {
      openPath(dialogParts().parent.value);
    });
  }

  // ------------------------------------------------------------------ pointer drag

  // drag(opts) wires a pointer drag (mouse: after 6 px; touch: after a 450 ms hold) from
  // opts.handles (a selector) to whatever opts.target(x, y, payload) answers.
  //   opts.begin(handle, event) -> payload ({label, source}) or null
  //   opts.target(x, y, payload) -> element or null
  //   opts.describe(target, payload) -> status text while over a target
  //   opts.drop(payload, target)
  //   opts.status -> the status element (default #loc-status)
  function drag(opts) {
    var state = null;          // {payload, handle, x, y, started, timer, target, pointerId, touch}
    var suppressClick = false;
    var raf = 0, lastY = 0;

    function interactive(el, handle) {
      var hit = closest(el, 'input, label, button, select, textarea, .menu, [data-no-drag]');
      if (hit && handle.contains(hit) && hit !== handle) return true;
      return false;
    }

    function setTarget(el) {
      if (state.target === el) return;
      if (state.target) state.target.classList.remove('is-target');
      state.target = el;
      if (el) el.classList.add('is-target');
      say(el ? opts.describe(el, state.payload) : state.payload.label, true, opts.status);
    }

    function start() {
      state.started = true;
      doc.body.classList.add('is-dragging');
      if (state.payload.source) state.payload.source.forEach(function (s) { s.classList.add('is-source'); });
      if (opts.onStart) opts.onStart(state.payload);
      say(state.payload.label, true, opts.status);
    }

    function move(x, y) {
      lastY = y;
      if (!raf) raf = requestAnimationFrame(autoscroll);
      setTarget(opts.target(x, y, state.payload));
    }
    function autoscroll() {
      raf = 0;
      if (!state || !state.started) return;
      var edge = 64, step = 0;
      if (lastY < edge) step = -12; else if (lastY > window.innerHeight - edge) step = 12;
      if (step) { window.scrollBy(0, step); raf = requestAnimationFrame(autoscroll); }
    }

    function end(drop) {
      if (!state) return;
      var s = state;
      state = null;
      clearTimeout(s.timer);
      if (!s.started) return;
      suppressClick = true;
      setTimeout(function () { suppressClick = false; }, 400);
      doc.body.classList.remove('is-dragging');
      if (s.payload.source) s.payload.source.forEach(function (el) { el.classList.remove('is-source'); });
      if (s.target) s.target.classList.remove('is-target');
      if (opts.onEnd) opts.onEnd(s.payload);
      say('', false, opts.status);
      if (drop && s.target) opts.drop(s.payload, s.target);
    }

    // Mouse and pen: pointer events, 6 px threshold.
    doc.addEventListener('pointerdown', function (e) {
      if (e.pointerType === 'touch' || e.button !== 0) return;
      var handle = closest(e.target, opts.handles);
      if (!handle || interactive(e.target, handle)) return;
      var payload = opts.begin(handle, e);
      if (!payload) return;
      state = { payload: payload, handle: handle, x: e.clientX, y: e.clientY, started: false, target: null };
    });
    doc.addEventListener('pointermove', function (e) {
      if (!state || state.touch) return;
      if (!state.started) {
        if (Math.abs(e.clientX - state.x) + Math.abs(e.clientY - state.y) < 6) return;
        start();
      }
      e.preventDefault();
      move(e.clientX, e.clientY);
    });
    doc.addEventListener('pointerup', function (e) { if (state && !state.touch) end(true); });
    doc.addEventListener('pointercancel', function () { if (state && !state.touch) end(false); });
    // A drag does not start a native drag of the link or the text under it.
    doc.addEventListener('dragstart', function (e) { if (closest(e.target, opts.handles)) e.preventDefault(); });

    // Touch: a 450 ms hold without moving starts the drag; moving first is a scroll.
    doc.addEventListener('touchstart', function (e) {
      if (e.touches.length !== 1) { end(false); return; }
      var handle = closest(e.target, opts.handles);
      if (!handle || interactive(e.target, handle)) return;
      var touch = e.touches[0];
      var payload = opts.begin(handle, e);
      if (!payload) return;
      state = { payload: payload, handle: handle, x: touch.clientX, y: touch.clientY, started: false, target: null, touch: true };
      state.timer = setTimeout(function () { if (state && !state.started) start(); }, 450);
    }, { passive: true });
    doc.addEventListener('touchmove', function (e) {
      if (!state || !state.touch) return;
      var touch = e.touches[0];
      if (!state.started) {
        if (Math.abs(touch.clientX - state.x) + Math.abs(touch.clientY - state.y) > 8) { clearTimeout(state.timer); state = null; }
        return;
      }
      e.preventDefault();          // the page does not scroll under a drag
      move(touch.clientX, touch.clientY);
    }, { passive: false });
    doc.addEventListener('touchend', function (e) {
      if (!state || !state.touch) return;
      if (state.started) e.preventDefault();   // no click after a drop
      end(true);
    });
    doc.addEventListener('touchcancel', function () { if (state && state.touch) end(false); });
    // A long press must not open the browser's link menu while it starts a drag.
    doc.addEventListener('contextmenu', function (e) { if (state && closest(e.target, opts.handles)) e.preventDefault(); });

    doc.addEventListener('keydown', function (e) { if (e.key === 'Escape' && state && state.started) { e.preventDefault(); end(false); say(t('locjs.cancelled'), false, opts.status); } });
    doc.addEventListener('click', function (e) {
      if (!suppressClick) return;
      suppressClick = false;
      e.preventDefault();
      e.stopPropagation();
    }, true);

    return { active: function () { return !!(state && state.started); }, cancel: function () { end(false); } };
  }

  // dropTarget(x, y, kind, blocked): the [data-drop-location] under the point that takes
  // this kind ("location" | "item") and is not one of the blocked ids.
  function dropTarget(x, y, kind, blocked) {
    var el = doc.elementFromPoint(x, y);
    var target = closest(el, '[data-drop-location]');
    if (!target) return null;
    var accepts = (target.getAttribute('data-drop-accepts') || '').split(/\s+/);
    if (accepts.indexOf(kind) === -1) return null;
    if (blocked && blocked.indexOf(Number(target.getAttribute('data-drop-location'))) !== -1) return null;
    return target;
  }

  // Dragging a location (a tree row's grip or a sub-location card) onto another location.
  function locationDrag() {
    drag({
      handles: '[data-drag-handle][data-drag-kind="location"]',
      begin: function (handle) {
        var id = Number(handle.getAttribute('data-id'));
        var blocked = ids(handle.getAttribute('data-descendants'));
        blocked.push(id);
        var source = closest(handle, '.loc-row, .loc-card') || handle;
        return { kind: 'location', id: id, blocked: blocked, label: t('locjs.drag_location', handle.getAttribute('data-name') || ''), source: [source] };
      },
      onStart: function () { var top = $('[data-drop-top]'); if (top) top.hidden = false; },
      onEnd: function () { var top = $('[data-drop-top]'); if (top) top.hidden = true; },
      target: function (x, y, p) { return dropTarget(x, y, 'location', p.blocked); },
      describe: function (target) {
        var id = Number(target.getAttribute('data-drop-location'));
        return id ? t('locjs.drop_into', target.getAttribute('data-drop-name') || '') : t('locjs.drop_top');
      },
      drop: function (p, target) {
        moveLocation(p.id, Number(target.getAttribute('data-drop-location')));
      }
    });
  }

  // ------------------------------------------------------------------ the tree (Locations page)

  var TREE = 'solis-loc-tree';
  var tree = $('[data-loc-tree]');

  // openPath(id): remember a location and its parents as open, so it shows after a reload.
  function openPath(id) {
    if (!id || !tree) return;
    var st = treeState();
    for (var li = tree.querySelector('li[data-loc-id="' + id + '"]'); li; li = li.parentElement ? closest(li.parentElement, 'li[data-loc-id]') : null) {
      st[li.getAttribute('data-loc-id')] = true;
    }
    saveTreeState(st);
  }
  function treeState() {
    try { return JSON.parse(localStorage.getItem(TREE) || '{}') || {}; } catch (e) { return {}; }
  }
  function saveTreeState(s) {
    try { localStorage.setItem(TREE, JSON.stringify(s)); } catch (e) {}
  }
  function setOpen(caret, open) {
    caret.setAttribute('aria-expanded', open ? 'true' : 'false');
    var kids = doc.getElementById(caret.getAttribute('aria-controls'));
    if (kids) kids.hidden = !open;
  }
  function depthOf(el) {
    var d = 0;
    for (var p = el.parentElement; p && p !== tree; p = p.parentElement) if (p.classList.contains('loc-kids')) d++;
    return d;
  }
  function syncExpandAll() {
    var btn = $('[data-tree-expand-all]');
    if (!btn) return;
    var carets = $$('[data-caret]', tree);
    btn.hidden = carets.length === 0;
    var anyClosed = carets.some(function (c) { return c.getAttribute('aria-expanded') !== 'true'; });
    btn.textContent = btn.getAttribute(anyClosed ? 'data-label-expand' : 'data-label-collapse');
  }

  function initTree() {
    if (!tree) return;
    // Open by default: the top level (so every top location shows what is inside it).
    // Each caret's last state is remembered.
    var s = treeState();
    $$('[data-caret]', tree).forEach(function (c) {
      var id = c.getAttribute('data-caret');
      var open = Object.prototype.hasOwnProperty.call(s, id) ? !!s[id] : depthOf(c) === 0;
      setOpen(c, open);
    });
    syncExpandAll();
    tree.addEventListener('click', function (e) {
      var c = closest(e.target, '[data-caret]');
      if (!c) return;
      var open = c.getAttribute('aria-expanded') !== 'true';
      setOpen(c, open);
      var st = treeState();
      st[c.getAttribute('data-caret')] = open;
      saveTreeState(st);
      syncExpandAll();
    });
    var all = $('[data-tree-expand-all]');
    if (all) all.addEventListener('click', function () {
      var carets = $$('[data-caret]', tree);
      var open = carets.some(function (c) { return c.getAttribute('aria-expanded') !== 'true'; });
      var st = {};
      carets.forEach(function (c) { setOpen(c, open); st[c.getAttribute('data-caret')] = open; });
      saveTreeState(st);
      syncExpandAll();
    });
  }

  // ------------------------------------------------------------------ wiring

  doc.addEventListener('click', function (e) {
    var el;
    if ((el = closest(e.target, '[data-loc-new]'))) { e.preventDefault(); openNew(Number(el.getAttribute('data-parent') || 0)); return; }
    if ((el = closest(e.target, '[data-loc-edit]'))) { e.preventDefault(); openEdit(el); return; }
    if ((el = closest(e.target, '[data-loc-move]'))) { e.preventDefault(); askMove(el); return; }
  });

  function init() {
    initTree();
    locationDrag();
    showPending();
    if (dialog && dialog.hasAttribute('data-open-on-load')) {
      var btn = $('[data-loc-edit][data-id="' + dialog.getAttribute('data-open-on-load') + '"]');
      if (btn) openEdit(btn);
    }
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', init); else init();

  window.SolisLoc = { drag: drag, dropTarget: dropTarget, moveLocation: moveLocation, reloadWith: reloadWith, say: say, fill: fill, ids: ids };
})();
