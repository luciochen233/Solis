// The drawer grid of a location's page. One behaviour for mouse, touch and keyboard:
//   - the grid is one tab stop; arrow keys, Home/End, PageUp/PageDown move between cells
//   - an empty cell adds a drawer (#drawer-dialog); a drawer opens its menu (#drawer-menu):
//     Open, Edit…, Move…, Remove
//   - Move… (or a drag: 6 px with a mouse, a 450 ms hold on touch) picks another cell;
//     a drawer there swaps places (POST /admin/drawers/move, the grid updates in place)
//   - "Place in grid…" on a sub-location without a cell picks an empty cell for it
//     (POST /admin/drawers/place)
// Needs locations.js (window.SolisLoc), solis.js and lucio.js.
(function () {
  'use strict';

  var doc = document;
  var grid = doc.querySelector('[data-drawer-grid]');
  if (!grid) return;

  function $(sel, root) { return (root || doc).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || doc).querySelectorAll(sel)); }
  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }
  function S() { return window.Solis; }
  function t() { return S().t.apply(null, arguments); }
  function fill() { return window.SolisLoc.fill.apply(null, arguments); }

  var COLS = Number(grid.getAttribute('data-cols')) || 1;
  var status = $('[data-grid-status]');
  var menu = doc.getElementById('drawer-menu');
  var dialog = doc.getElementById('drawer-dialog');
  var labelEmpty = grid.getAttribute('data-label-empty') || '%s';

  function cells() { return $$('.cell', grid); }
  function isDrawer(c) { return c && c.classList.contains('drawer'); }
  function code(c) { return c.getAttribute('data-code'); }
  function say(text, live) {
    if (!status) return;
    status.textContent = text || '';
    status.classList.toggle('is-live', !!(live && text));
  }

  // ------------------------------------------------------------------ roving focus

  function focusCell(c) {
    if (!c) return;
    cells().forEach(function (x) { x.tabIndex = x === c ? 0 : -1; });
    c.focus({ preventScroll: !!(mode && mode.kind === 'place') });
    if (mode) describeTarget(c);
  }
  (function initRoving() {
    var list = cells();
    var first = list.filter(isDrawer)[0] || list[0];
    list.forEach(function (c) { c.tabIndex = c === first ? 0 : -1; });
  })();

  grid.addEventListener('keydown', function (e) {
    var c = closest(e.target, '.cell');
    if (!c) return;
    var list = cells(), i = list.indexOf(c), row = Math.floor(i / COLS), col = i % COLS, n = list.length;
    var next = null;
    switch (e.key) {
      case 'ArrowRight': next = i + 1 < n ? i + 1 : i; break;
      case 'ArrowLeft': next = i > 0 ? i - 1 : 0; break;
      case 'ArrowDown': next = i + COLS < n ? i + COLS : i; break;
      case 'ArrowUp': next = i - COLS >= 0 ? i - COLS : i; break;
      case 'Home': next = e.ctrlKey ? 0 : row * COLS; break;
      case 'End': next = e.ctrlKey ? n - 1 : Math.min(n - 1, row * COLS + COLS - 1); break;
      case 'PageUp': next = col; break;
      case 'PageDown': next = Math.min(n - 1, (Math.ceil(n / COLS) - 1) * COLS + col); break;
      case 'Escape': if (mode) { e.preventDefault(); cancelMode(true); } return;
      default: return;
    }
    e.preventDefault();
    focusCell(list[next]);
  });

  // ------------------------------------------------------------------ the drawer's menu

  var menuCell = null;
  function openMenu(c) {
    closeMenu(false);
    menuCell = c;
    var count = Number(c.getAttribute('data-count') || 0);
    $('[data-dm-name]', menu).textContent = code(c) + ' · ' + c.getAttribute('data-name');
    $('[data-dm-count]', menu).textContent = count ? S().tn('locjs.items', count) : t('locjs.no_items');
    $('[data-dm-names]', menu).textContent = c.getAttribute('data-names') || '';
    $('[data-dm-open]', menu).setAttribute('href', '/' + c.getAttribute('data-drawer-slug'));
    $('[data-dm-remove-form]', menu).setAttribute('action', '/admin/drawers/remove/' + c.getAttribute('data-drawer-id'));
    menu.hidden = false;
    place(c);
    c.setAttribute('aria-expanded', 'true');
    var first = $('.menu-item', menu);
    if (first) first.focus();
  }
  function place(c) {
    var r = c.getBoundingClientRect(), m = menu.getBoundingClientRect();
    var gap = 4, top = r.bottom + gap;
    if (top + m.height > window.innerHeight - 8 && r.top - gap - m.height > 8) top = r.top - gap - m.height;
    var left = Math.min(Math.max(8, r.left), window.innerWidth - m.width - 8);
    menu.style.setProperty('top', Math.round(top) + 'px');
    menu.style.setProperty('left', Math.round(left) + 'px');
  }
  function closeMenu(refocus) {
    if (!menuCell) return;
    var c = menuCell;
    menuCell = null;
    menu.hidden = true;
    c.setAttribute('aria-expanded', 'false');
    if (refocus) focusCell(c);
  }
  doc.addEventListener('click', function (e) {
    if (menuCell && !closest(e.target, '#drawer-menu') && closest(e.target, '.cell') !== menuCell) closeMenu(false);
  });
  doc.addEventListener('keydown', function (e) {
    if (e.key === 'Escape' && menuCell) { e.preventDefault(); closeMenu(true); }
  });
  menu.addEventListener('focusout', function (e) {
    if (menuCell && e.relatedTarget && !menu.contains(e.relatedTarget)) closeMenu(false);
  });
  window.addEventListener('resize', function () { closeMenu(false); });
  window.addEventListener('scroll', function () { if (menuCell) place(menuCell); }, { passive: true });
  $('.drawer-scroll').addEventListener('scroll', function () { closeMenu(false); }, { passive: true });

  menu.addEventListener('click', function (e) {
    if (!menuCell) return;
    var c = menuCell;
    if (closest(e.target, '[data-dm-edit]')) { closeMenu(false); openEdit(c); return; }
    if (closest(e.target, '[data-dm-move]')) { closeMenu(false); startMove(c); }
  });

  // ------------------------------------------------------------------ the drawer dialog

  function dialogParts() {
    var form = $('[data-drawer-form]', dialog);
    return {
      form: form,
      title: $('#drawer-dialog-title', dialog),
      name: $('#drawer-name', dialog),
      nameHelp: $('[data-name-help]', dialog),
      color: $('#drawer-color', dialog),
      preview: $('[data-color-preview]', dialog),
      place: $('[data-drawer-place]', dialog),
      parent: $('#drawer-parent', dialog),
      submit: $('[data-drawer-submit]', dialog),
      row: form.querySelector('input[name="row"]'),
      col: form.querySelector('input[name="col"]')
    };
  }
  function paintPreview(p) {
    var v = p.color.value;
    if (/^#[0-9a-fA-F]{6}$/.test(v)) p.preview.style.setProperty('--sw', v); else p.preview.style.removeProperty('--sw');
    p.preview.hidden = !v;
  }
  function setColor(p, value) {
    $$('option[data-other]', p.color).forEach(function (o) { o.parentNode.removeChild(o); });
    var known = $$('option', p.color).some(function (o) { return o.value.toLowerCase() === String(value || '').toLowerCase(); });
    if (value && !known) {
      var o = doc.createElement('option');
      o.value = value; o.textContent = value; o.setAttribute('data-other', '');
      p.color.insertBefore(o, p.color.options[1] || null);
    }
    $$('option', p.color).forEach(function (o) { if (o.value.toLowerCase() === String(value || '').toLowerCase()) p.color.value = o.value; });
    if (!value) p.color.value = '';
    paintPreview(p);
  }

  function openNew(c) {
    var p = dialogParts();
    p.form.reset();
    p.form.action = '/admin/drawers/new';
    p.title.textContent = fill(dialog.getAttribute('data-title-new'), code(c));
    p.name.value = '';
    p.name.placeholder = fill(dialog.getAttribute('data-default-name'), code(c));
    p.nameHelp.hidden = false;
    p.row.value = c.getAttribute('data-row');
    p.col.value = c.getAttribute('data-col');
    setColor(p, '');
    p.place.hidden = true;
    p.parent.disabled = true;
    p.submit.textContent = p.submit.getAttribute('data-label-new');
    window.Lucio.dialog.open(dialog);
    p.name.focus();
  }
  function openEdit(c) {
    var p = dialogParts();
    p.form.reset();
    p.form.action = '/admin/drawers/edit/' + c.getAttribute('data-drawer-id');
    p.title.textContent = fill(dialog.getAttribute('data-title-edit'), code(c));
    p.name.value = c.getAttribute('data-name') || '';
    p.name.placeholder = '';
    p.nameHelp.hidden = true;
    p.row.value = p.col.value = '';
    setColor(p, c.getAttribute('data-drawer-color') || '');
    var blocked = window.SolisLoc.ids(c.getAttribute('data-descendants'));
    blocked.push(Number(c.getAttribute('data-drawer-id')));
    $$('option', p.parent).forEach(function (o) { o.disabled = blocked.indexOf(Number(o.value)) !== -1; });
    p.parent.value = grid.getAttribute('data-array-id');
    p.parent.disabled = false;
    p.place.hidden = false;
    p.submit.textContent = p.submit.getAttribute('data-label-edit');
    window.Lucio.dialog.open(dialog);
    p.name.focus();
  }
  dialog.addEventListener('change', function (e) {
    if (e.target && e.target.id === 'drawer-color') paintPreview(dialogParts());
  });
  dialog.addEventListener('close', function () { if (lastCell) focusCell(lastCell); });

  // ------------------------------------------------------------------ moving and placing

  // mode: null, or {kind: 'move', source: cell} / {kind: 'place', id, name}
  var mode = null;
  var lastCell = null;

  function startMove(c) {
    cancelMode(false);
    mode = { kind: 'move', source: c };
    grid.classList.add('is-moving');
    c.classList.add('is-source');
    c.setAttribute('aria-pressed', 'true');
    say(t('locjs.moving_drawer', code(c), c.getAttribute('data-name')));
    focusCell(c);
  }
  function startPlace(id, name) {
    cancelMode(false);
    mode = { kind: 'place', id: id, name: name };
    grid.classList.add('is-moving');
    say(t('locjs.placing', name));
    var slot = cells().filter(function (c) { return !isDrawer(c); })[0];
    // The section's top, so the line that says what is going on shows above the grid.
    (closest(grid, 'section') || grid).scrollIntoView({ block: 'start' });
    focusCell(slot || cells()[0]);
  }
  function cancelMode(announce) {
    if (!mode) return;
    if (mode.source) { mode.source.classList.remove('is-source'); mode.source.removeAttribute('aria-pressed'); }
    cells().forEach(function (c) { c.classList.remove('is-target'); });
    grid.classList.remove('is-moving');
    mode = null;
    say(announce ? t('locjs.cancelled') : '');
  }
  function describeTarget(c) {
    if (!mode) return;
    if (mode.kind === 'move') {
      if (c === mode.source) { say(t('locjs.moving_drawer', code(c), c.getAttribute('data-name'))); return; }
      say(isDrawer(c) ? t('locjs.target_swap', code(c), c.getAttribute('data-name')) : t('locjs.target_cell', code(c)), dragging);
    } else {
      say(isDrawer(c) ? t('locjs.place_taken', code(c)) : t('locjs.place_target', mode.name, code(c)));
    }
  }

  // swapCells(a, b): exchange two cells' places in the grid (their DOM order and position data).
  function swapCells(a, b) {
    var mark = doc.createComment('');
    grid.replaceChild(mark, a);
    grid.replaceChild(a, b);
    grid.replaceChild(b, mark);
    ['data-row', 'data-col', 'data-code'].forEach(function (attr) {
      var x = a.getAttribute(attr);
      a.setAttribute(attr, b.getAttribute(attr));
      b.setAttribute(attr, x);
    });
    [a, b].forEach(relabel);
  }
  function relabel(c) {
    var codeEl = $('.cell-code', c);
    if (codeEl) codeEl.textContent = code(c);
    if (isDrawer(c)) {
      var count = $('.cell-count', c);
      c.setAttribute('aria-label', code(c) + ', ' + c.getAttribute('data-name') + ', ' + (count ? count.textContent : ''));
    } else {
      c.setAttribute('aria-label', fill(labelEmpty, code(c)));
    }
  }

  function moveDrawer(source, target, opts) {
    opts = opts || {};
    var id = source.getAttribute('data-drawer-id');
    var fromRow = source.getAttribute('data-row'), fromCol = source.getAttribute('data-col');
    return S().post('/admin/drawers/move', { drawer_id: id, row: target.getAttribute('data-row'), col: target.getAttribute('data-col') }).then(function (answer) {
      var swapped = answer && answer.swapped;
      var toCode = code(target), fromCode = code(source);
      swapCells(source, target);
      cancelMode(false);
      focusCell(source);
      if (opts.back) { window.Lucio.toast(t('locjs.moved_back'), 'success'); return; }
      var title = swapped ? t('locjs.drawer_swapped', fromCode, toCode) : t('locjs.drawer_moved', toCode);
      say('');
      S().actionToast(title, 'success', '', [{ label: t('common.undo'), run: function () {
        var back = $$('.cell', grid).filter(function (c) { return c.getAttribute('data-row') === fromRow && c.getAttribute('data-col') === fromCol; })[0];
        if (back) moveDrawer(source, back, { back: true });
      } }]);
    }, function (err) {
      var body = err && err.data && err.data.error ? err.data.error : (err && err.message) || '';
      window.Lucio.toast(t('locjs.drawer_failed'), 'danger', body);
    });
  }

  function placeInto(c) {
    var m = mode;
    S().post('/admin/drawers/place', { location_id: m.id, row: c.getAttribute('data-row'), col: c.getAttribute('data-col') }).then(function (answer) {
      cancelMode(false);
      window.SolisLoc.reloadWith({ title: t('locjs.placed', (answer && answer.drawer && answer.drawer.cell) || code(c)) });
    }, function (err) {
      var body = err && err.data && err.data.error ? err.data.error : (err && err.message) || '';
      window.Lucio.toast(t('locjs.place_failed'), 'danger', body);
    });
  }

  // ------------------------------------------------------------------ activating a cell

  grid.addEventListener('click', function (e) {
    var c = closest(e.target, '.cell');
    if (!c) return;
    lastCell = c;
    focusCell(c);
    if (mode && mode.kind === 'move') {
      if (c === mode.source) { cancelMode(true); return; }
      moveDrawer(mode.source, c);
      return;
    }
    if (mode && mode.kind === 'place') {
      if (isDrawer(c)) { say(t('locjs.place_taken', code(c))); return; }
      placeInto(c);
      return;
    }
    if (isDrawer(c)) { if (menuCell === c) closeMenu(true); else openMenu(c); } else openNew(c);
  });

  doc.addEventListener('keydown', function (e) {
    if (e.key === 'Escape' && mode && !closest(e.target, '[data-drawer-grid]')) { cancelMode(true); }
  });

  doc.addEventListener('click', function (e) {
    var el = closest(e.target, '[data-place-drawer]');
    if (!el) return;
    e.preventDefault();
    startPlace(Number(el.getAttribute('data-id')), el.getAttribute('data-name') || '');
  });

  // ------------------------------------------------------------------ dragging a drawer

  var dragging = false;
  window.SolisLoc.drag({
    handles: '.cell.drawer',
    status: status,
    begin: function (c) {
      if (mode) return null;
      return { kind: 'drawer', cell: c, label: t('locjs.moving_drawer', code(c), c.getAttribute('data-name')), source: [c] };
    },
    onStart: function (p) { dragging = true; closeMenu(false); grid.classList.add('is-moving'); mode = { kind: 'move', source: p.cell, drag: true }; },
    onEnd: function () { dragging = false; grid.classList.remove('is-moving'); },
    target: function (x, y, p) {
      var c = closest(doc.elementFromPoint(x, y), '.cell');
      return c && grid.contains(c) && c !== p.cell ? c : null;
    },
    describe: function (c) { return isDrawer(c) ? t('locjs.target_swap', code(c), c.getAttribute('data-name')) : t('locjs.target_cell', code(c)); },
    drop: function (p, target) { moveDrawer(p.cell, target); }
  });
  // A drag that ends without a drop leaves the move mode it borrowed.
  doc.addEventListener('pointerup', function () { setTimeout(function () { if (mode && mode.drag && !dragging) cancelMode(false); }, 0); });
  doc.addEventListener('touchend', function () { setTimeout(function () { if (mode && mode.drag && !dragging) cancelMode(false); }, 0); });

})();
