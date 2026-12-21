// Home (/admin): the board of places (home.md §4). One deferred script on top of lucio.js
// (window.Lucio) and solis.js (window.Solis); no inline code, so it runs under the strict CSP.
//
// The DOM is the model: a place is a section[data-place] (a card or a nested section) whose own
// list is ul[data-list]; an item is li[data-item] with data-place, data-status and its search
// text. Moves are optimistic: the row moves at once, the request follows through a queue (one
// at a time, in order), a refused move rolls back, an unanswered one is marked "Unconfirmed".
// Every move and status change can be undone (toast button or Ctrl/Cmd+Z, 10 deep).
(function () {
  'use strict';

  var doc = document;
  var L = window.Lucio, S = window.Solis;
  if (!L || !S) return;
  var t = S.t, tn = S.tn;

  function $(sel, root) { return (root || doc).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || doc).querySelectorAll(sel)); }
  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }
  function inField(el) {
    var tag = el && el.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (el && el.isContentEditable);
  }
  function anyDialogOpen() { return !!$('dialog[open]'); }

  // ------------------------------------------------------------------ "New location" dialog
  // (wired before the board check: the empty page has the button too)

  var placeDialog = $('#place-dialog');
  function openPlaceDialog(parentId) {
    if (!placeDialog) return;
    var form = $('[data-place-form]', placeDialog);
    form.reset();
    var sel = $('#place-parent', placeDialog);
    if (sel) sel.value = parentId ? String(parentId) : '';
    L.dialog.open(placeDialog);
    var name = $('#place-name', placeDialog);
    if (name) name.focus();
  }
  doc.addEventListener('click', function (e) {
    var el = closest(e.target, '[data-new-place]');
    if (el) { e.preventDefault(); openPlaceDialog(el.getAttribute('data-new-place')); }
  });

  var board = $('[data-board]');
  if (!board) return;
  S.undoKey = false;                       // this page keeps its own undo stack (moves are optimistic)

  var live = $('[data-live]');
  var selbar = $('[data-selbar]');
  var search = $('[data-search]');
  var tagSel = $('[data-filter-tag]');
  var ghost = $('[data-ghost]');
  var summaryText = $('[data-summary-text]');
  var summaryInitial = summaryText ? summaryText.textContent : '';
  var noMatch = $('[data-no-match]');
  var defaultId = board.getAttribute('data-default') || '';
  var LIMIT_DESKTOP = Number(board.getAttribute('data-limit-desktop')) || 8;
  var LIMIT_PHONE = Number(board.getAttribute('data-limit-phone')) || 5;
  var phone = window.matchMedia('(max-width: 767px)');
  var coarse = window.matchMedia('(pointer: coarse)');
  var reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');

  // ------------------------------------------------------------------ the model

  var places = {};      // id → {id, el, list, parent, depth, top, cells: []}
  var order = [];       // places in DOM order
  $$('section[data-place]', board).forEach(function (el) {
    var id = el.getAttribute('data-place');
    if (places[id]) return;
    var p = {
      id: id, el: el, list: $('[data-list]', el), parent: el.getAttribute('data-parent') || '',
      depth: Number(el.getAttribute('data-depth')) || 0, top: el.classList.contains('home-place'),
      name: el.getAttribute('data-name') || '', path: el.getAttribute('data-path') || '', cells: []
    };
    places[id] = p;
    order.push(p);
  });
  $$('[data-cell]', board).forEach(function (cell) {
    var p = places[cell.getAttribute('data-place')];
    if (p) p.cells.push(cell);
  });
  // A place's own rows: the list's direct children (a nested place has its own list).
  function rowsOf(p) { return p && p.list ? $$(':scope > .home-item', p.list) : []; }
  function allRows() { return $$('.home-item', board); }
  function rowById(id) { return doc.getElementById('item-' + id); }
  function nameOf(row) { var a = $('.home-item-name', row); return a ? a.textContent : ''; }
  function placeIdOf(row) { return row.getAttribute('data-place') || '0'; }
  function placeName(id) { var p = places[id]; return p ? p.name : ''; }
  function placePath(id) { var p = places[id]; return p ? p.path : ''; }
  function limit() { return phone.matches ? LIMIT_PHONE : LIMIT_DESKTOP; }

  // ------------------------------------------------------------------ live region

  var liveTimer = 0;
  function say(text, delay) {
    if (!live) return;
    clearTimeout(liveTimer);
    liveTimer = setTimeout(function () { live.textContent = ''; liveTimer = setTimeout(function () { live.textContent = text; }, 30); }, delay || 0);
  }

  // ------------------------------------------------------------------ counts, limits, chips

  // Shows the first N rows of a list (all of them while it is open or a filter is on).
  function applyLimit(p) {
    if (!p.list) return;
    var rows = rowsOf(p), n = rows.length, lim = limit();
    var over = n > lim;
    rows.forEach(function (row, i) { row.classList.toggle('is-over', over && i >= lim); });
    var more = $(':scope > [data-more]', p.list.parentNode);
    if (!more) return;
    var open = p.list.classList.contains('is-open');
    more.hidden = !over || board.classList.contains('is-searching');
    more.textContent = open ? t('home.show_fewer') : t('home.show_all', n);
    more.setAttribute('aria-expanded', open ? 'true' : 'false');
  }

  // recount(): direct and below counts bottom-up, the "nothing here" lines, the folded lines,
  // list tab stops and the attention chips. Counts are never animated.
  function recount() {
    var direct = {}, below = {};
    order.forEach(function (p) { direct[p.id] = rowsOf(p).length; below[p.id] = direct[p.id]; });
    order.slice().sort(function (a, b) { return b.depth - a.depth; }).forEach(function (p) {
      if (p.parent && below[p.parent] !== undefined) below[p.parent] += below[p.id];
    });
    order.forEach(function (p) {
      var counts = $$(':scope > .home-head > [data-count]', p.el);
      counts.forEach(function (c) {
        var n = c.getAttribute('data-count-mode') === 'below' ? below[p.id] : direct[p.id];
        c.textContent = String(n);
        c.setAttribute('aria-label', tn('home.items_n', n));
      });
      p.cells.forEach(function (cell) {
        var c = $('[data-count]', cell);
        if (c) c.textContent = String(below[p.id]);
        var short = $('.home-cell-name', cell);
        cell.setAttribute('aria-label', (short ? short.textContent : p.name) + ', ' + tn('home.items_n', below[p.id]));
      });
      var none = $(':scope > .home-body > [data-none]', p.el);
      if (none) none.hidden = below[p.id] > 0;
      var note = $(':scope > .home-body > .home-note', p.el);
      if (note) note.hidden = below[p.id] === 0;
      if (p.list) {
        if (direct[p.id] > 0) p.list.setAttribute('tabindex', '0'); else p.list.removeAttribute('tabindex');
      }
      var folded = $(':scope > [data-folded-line]', p.el);
      if (folded) {
        var names = $$('.home-item', p.el).slice(0, 3).map(nameOf);
        var rest = below[p.id] - names.length;
        folded.textContent = names.join(', ') + (rest > 0 ? ', +' + rest : '');
      }
      applyLimit(p);
    });
    recountAttention();
  }

  function recountAttention() {
    var attn = $('[data-attn]');
    if (!attn) return;
    var n = { lost: 0, borrowed: 0, 'default': 0, unplaced: 0, nolink: 0 };
    allRows().forEach(function (row) {
      var st = row.getAttribute('data-status');
      if (st === 'Lost') n.lost++;
      if (st === 'Borrowed') n.borrowed++;
      var pl = placeIdOf(row);
      if (pl === defaultId) n['default']++;
      if (pl === '0') n.unplaced++;
      if (row.getAttribute('data-link') === '0') n.nolink++;
    });
    var keys = { lost: 'home.attn.lost', borrowed: 'home.attn.borrowed', 'default': 'home.attn.default', unplaced: 'home.attn.unplaced', nolink: 'home.attn.nolink' };
    var anyShown = !!$('[data-attn-found]', attn);
    $$('[data-attn-chip]', attn).forEach(function (chip) {
      var k = chip.getAttribute('data-attn-chip');
      var pressed = chip.getAttribute('aria-pressed') === 'true';
      chip.hidden = n[k] === 0 && !pressed;
      if (!chip.hidden) anyShown = true;
      var text = $('[data-attn-text]', chip);
      if (text) text.textContent = tn(keys[k], n[k]);
    });
    attn.hidden = !anyShown;
  }

  // ------------------------------------------------------------------ folding

  var FOLD_KEY = 'solis-home-folded';
  function foldedSet() {
    try { var a = JSON.parse(localStorage.getItem(FOLD_KEY) || '[]'); return Array.isArray(a) ? a.map(String) : []; } catch (e) { return []; }
  }
  function saveFolded() {
    var ids = order.filter(function (p) { return p.top && p.el.classList.contains('is-folded'); }).map(function (p) { return p.id; });
    try { localStorage.setItem(FOLD_KEY, JSON.stringify(ids)); } catch (e) {}
  }
  function setFold(p, folded) {
    if (!p || !p.top) return;
    p.el.classList.toggle('is-folded', folded);
    var btn = $(':scope > .home-head > [data-fold]', p.el);
    if (btn) {
      btn.setAttribute('aria-expanded', folded ? 'false' : 'true');
      btn.setAttribute('aria-label', t(folded ? 'home.unfold' : 'home.fold', p.name));
    }
    var line = $(':scope > [data-folded-line]', p.el);
    if (line) line.hidden = !folded || board.classList.contains('is-searching');
  }
  function syncFoldAll() {
    var btn = $('[data-fold-all]');
    if (!btn) return;
    var tops = order.filter(function (p) { return p.top; });
    var allFolded = tops.length > 0 && tops.every(function (p) { return p.el.classList.contains('is-folded'); });
    btn.textContent = t(allFolded ? 'home.unfold_all' : 'home.fold_all');
    btn.setAttribute('data-fold-all', allFolded ? 'unfold' : 'fold');
  }

  // ------------------------------------------------------------------ filters (live search)

  var filter = { words: [], q: '', st: {}, tag: '', nb: false, nl: false };
  function filterActive() {
    return filter.words.length > 0 || Object.keys(filter.st).length > 0 || filter.tag !== '' || filter.nb || filter.nl;
  }
  function rowMatches(row) {
    var q = row.getAttribute('data-q') || '';
    for (var i = 0; i < filter.words.length; i++) if (q.indexOf(filter.words[i]) === -1) return false;
    if (Object.keys(filter.st).length && !filter.st[row.getAttribute('data-status')]) return false;
    if (filter.tag && (' ' + (row.getAttribute('data-tags') || '') + ' ').indexOf(' ' + filter.tag + ' ') === -1) return false;
    if (filter.nb && row.getAttribute('data-birthday') !== '0') return false;
    if (filter.nl && row.getAttribute('data-link') !== '0') return false;
    return true;
  }

  var drawerOpenBefore = null;   // details[data-drawer-list] states before a search opened them
  function applyFilter(announce) {
    var active = filterActive();
    board.classList.toggle('is-searching', active);
    var matches = 0, placesHit = {};
    allRows().forEach(function (row) {
      var hit = !active || rowMatches(row);
      row.classList.toggle('is-out', !hit);
      if (active && hit) { matches++; placesHit[placeIdOf(row)] = true; }
    });
    order.forEach(function (p) {
      var has = active && !!$('.home-item:not(.is-out)', p.el);
      p.el.classList.toggle('has-match', has);
      p.cells.forEach(function (cell) { cell.classList.toggle('is-dim', active && !has); });
      var line = $(':scope > [data-folded-line]', p.el);
      if (line) line.hidden = !p.el.classList.contains('is-folded') || active;
    });
    // Folded cards with matches open while the filter is on (their stored state is kept).
    order.forEach(function (p) {
      if (p.top) p.el.classList.toggle('is-peek', active && p.el.classList.contains('has-match') && p.el.classList.contains('is-folded'));
    });
    var details = $$('[data-drawer-list]', board);
    if (active) {
      if (!drawerOpenBefore) drawerOpenBefore = details.map(function (d) { return d.open; });
      details.forEach(function (d) { if ($('.home-item:not(.is-out)', d)) d.open = true; });
    } else if (drawerOpenBefore) {
      details.forEach(function (d, i) { d.open = !!drawerOpenBefore[i]; });
      drawerOpenBefore = null;
    }
    order.forEach(applyLimit);

    var nPlaces = Object.keys(placesHit).length;
    if (summaryText) summaryText.textContent = active ? tn('home.match_items', matches) + ' ' + tn('home.match_places', nPlaces) : summaryInitial;
    if (noMatch) {
      noMatch.hidden = !active || matches > 0;
      var text = $('[data-no-match-text]', noMatch);
      if (text) text.textContent = filter.q ? t('home.empty.search', filter.q) : t('home.empty.filters');
    }
    if (announce && active) say(matches ? tn('home.match_items', matches) + ' ' + tn('home.match_places', nPlaces) : (filter.q ? t('home.empty.search', filter.q) : t('home.empty.filters')), 500);
    syncChips();
    updateBar();
  }

  function syncChips() {
    $$('[data-filter-status]').forEach(function (c) { c.setAttribute('aria-pressed', filter.st[c.getAttribute('data-filter-status')] ? 'true' : 'false'); });
    $$('[data-filter-nobirthday]').forEach(function (c) { c.setAttribute('aria-pressed', filter.nb ? 'true' : 'false'); });
    $$('[data-filter-nolink]').forEach(function (c) { c.setAttribute('aria-pressed', filter.nl ? 'true' : 'false'); });
    recountAttention();
  }

  function writeURL() {
    if (!window.history || !history.replaceState) return;
    var params = new URLSearchParams();
    if (filter.q) params.set('q', filter.q);
    var st = Object.keys(filter.st);
    if (st.length) params.set('st', st.join(','));
    if (filter.tag) params.set('tg', filter.tag);
    if (filter.nb) params.set('nb', '1');
    if (filter.nl) params.set('nl', '1');
    var qs = params.toString();
    history.replaceState(history.state, '', location.pathname + (qs ? '?' + qs : '') + location.hash);
  }
  function readURL() {
    var params = new URLSearchParams(location.search);
    filter.q = params.get('q') || '';
    filter.words = filter.q.toLowerCase().split(/\s+/).filter(Boolean);
    filter.st = {};
    (params.get('st') || '').split(',').forEach(function (s) { if (/^(In Use|In Storage|Borrowed|Lost|Disposed)$/.test(s)) filter.st[s] = true; });
    filter.tag = /^\d+$/.test(params.get('tg') || '') ? params.get('tg') : '';
    filter.nb = params.get('nb') === '1';
    filter.nl = params.get('nl') === '1';
    if (search) search.value = filter.q;
    if (tagSel) {
      tagSel.value = filter.tag;
      if (tagSel.value !== filter.tag) filter.tag = '';
    }
  }
  function filterChanged() { applyFilter(true); writeURL(); }
  function clearFilters() {
    filter = { words: [], q: '', st: {}, tag: '', nb: false, nl: false };
    if (search) search.value = '';
    if (tagSel) tagSel.value = '';
    filterChanged();
  }

  var searchFrame = 0;
  if (search) {
    search.addEventListener('input', function () {
      cancelAnimationFrame(searchFrame);
      searchFrame = requestAnimationFrame(function () {
        filter.q = search.value.trim();
        filter.words = filter.q.toLowerCase().split(/\s+/).filter(Boolean);
        filterChanged();
      });
    });
    search.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && search.value) { e.preventDefault(); e.stopPropagation(); search.value = ''; filter.q = ''; filter.words = []; filterChanged(); }
      else if (e.key === 'ArrowDown' || e.key === 'Enter') {
        // From the search box into the first match.
        var first = firstVisibleList();
        if (first && (e.key === 'ArrowDown' || filterActive())) { e.preventDefault(); focusList(first, 'first'); }
      }
    });
  }
  if (tagSel) tagSel.addEventListener('change', function () { filter.tag = tagSel.value; filterChanged(); });

  // ------------------------------------------------------------------ selection

  var selected = {};             // id → true
  var selectMode = false;
  var anchor = null;             // the last row toggled (Shift ranges start here)
  function selIds() { return Object.keys(selected).filter(function (id) { return !!rowById(id); }); }
  function setSel(row, on) {
    var id = row.getAttribute('data-item');
    if (on) selected[id] = true; else delete selected[id];
    row.setAttribute('aria-selected', on ? 'true' : 'false');
  }
  function toggle(row, range) {
    if (range && anchor && anchor !== row && anchor.parentNode === row.parentNode) {
      var rows = visibleRows(row.parentNode, true);
      var a = rows.indexOf(anchor), b = rows.indexOf(row);
      if (a !== -1 && b !== -1) {
        var on = anchor.getAttribute('aria-selected') === 'true';
        rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach(function (r) { setSel(r, on); });
        anchor = row;
        updateBar(true);
        return;
      }
    }
    setSel(row, row.getAttribute('aria-selected') !== 'true');
    anchor = row;
    updateBar(true);
  }
  function clearSelection(keepMode) {
    Object.keys(selected).forEach(function (id) { var r = rowById(id); if (r) r.setAttribute('aria-selected', 'false'); });
    selected = {};
    anchor = null;
    if (!keepMode) setSelectMode(false);
    updateBar(true);
  }
  function setSelection(ids) {
    clearSelection(true);
    ids.forEach(function (id) { var r = rowById(id); if (r) setSel(r, true); });
    updateBar(false);
  }
  function setSelectMode(on) {
    selectMode = !!on;
    board.classList.toggle('is-selecting', selectMode);
    var btn = $('[data-select-mode]');
    if (btn) btn.setAttribute('aria-pressed', selectMode ? 'true' : 'false');
    updateBar(false);
  }
  function updateBar(announce) {
    if (!selbar) return;
    var ids = selIds();
    var n = ids.length;
    var hidden = ids.filter(function (id) { var r = rowById(id); return r && r.classList.contains('is-out'); }).length;
    selbar.hidden = n === 0 && !selectMode;
    doc.body.classList.toggle('has-selbar', !selbar.hidden);
    $('[data-sel-count]', selbar).textContent = n ? tn('home.sel.count', n) : t('home.sel.none');
    $('[data-sel-hidden]', selbar).textContent = hidden ? t('home.sel.hidden', hidden) : '';
    $('[data-sel-clear-text]', selbar).textContent = t(selectMode ? 'home.done' : 'home.clear');
    $$('[data-sel-move], [data-sel-status], [data-sel-print]', selbar).forEach(function (b) { b.disabled = n === 0; });
    if (announce) say(n ? tn('home.sel.count', n) : t('home.sel.count', 0), 400);
  }

  // ------------------------------------------------------------------ keyboard: roving rows

  function visibleRows(list, includeOver) {
    return $$(':scope > .home-item', list).filter(function (r) {
      if (r.classList.contains('is-out')) return false;
      return includeOver || r.offsetParent !== null;
    });
  }
  function visibleLists() {
    return $$('.home-items', board).filter(function (l) { return l.offsetParent !== null && visibleRows(l).length > 0; });
  }
  function firstVisibleList() { return visibleLists()[0] || null; }
  function activeRow(list) {
    var id = list.getAttribute('aria-activedescendant');
    var row = id ? doc.getElementById(id) : null;
    return row && row.parentNode === list ? row : null;
  }
  function setActive(list, row, scroll) {
    var old = activeRow(list);
    if (old && old !== row) old.classList.remove('is-active');
    $$('.home-item.is-active', board).forEach(function (r) { if (r !== row) r.classList.remove('is-active'); });
    if (!row) { list.removeAttribute('aria-activedescendant'); return; }
    row.classList.add('is-active');
    list.setAttribute('aria-activedescendant', row.id);
    if (scroll !== false) row.scrollIntoView({ block: 'nearest' });
  }
  function focusList(list, which) {
    var rows = visibleRows(list);
    if (!rows.length) return;
    var row = which === 'last' ? rows[rows.length - 1] : which && which.nodeType ? which : (activeRow(list) && rows.indexOf(activeRow(list)) !== -1 ? activeRow(list) : rows[0]);
    list.focus({ preventScroll: true });
    setActive(list, row);
  }
  board.addEventListener('focusin', function (e) {
    var list = e.target;
    if (!list.classList || !list.classList.contains('home-items')) return;
    var rows = visibleRows(list);
    var row = activeRow(list);
    if (!row || rows.indexOf(row) === -1) setActive(list, rows[0] || null);
    else setActive(list, row);
  });

  function openList(list, open) {
    list.classList.toggle('is-open', open);
    var p = places[list.getAttribute('data-list')];
    if (p) applyLimit(p);
  }

  function onListKey(e, list) {
    var rows = visibleRows(list);
    var row = activeRow(list);
    var i = row ? rows.indexOf(row) : -1;
    var key = e.key;
    var lists, li;
    if (key === 'ArrowDown') {
      e.preventDefault();
      if (i < rows.length - 1) { setActive(list, rows[i + 1]); return; }
      // The last shown row of a collapsed list: open it.
      if (visibleRows(list, true).length > rows.length) {
        openList(list, true);
        rows = visibleRows(list);
        if (rows[i + 1]) setActive(list, rows[i + 1]);
        return;
      }
      lists = visibleLists(); li = lists.indexOf(list);
      if (li !== -1 && lists[li + 1]) focusList(lists[li + 1], 'first');
    } else if (key === 'ArrowUp') {
      e.preventDefault();
      if (i > 0) { setActive(list, rows[i - 1]); return; }
      lists = visibleLists(); li = lists.indexOf(list);
      if (li > 0) focusList(lists[li - 1], 'last');
    } else if (key === 'ArrowRight' || key === 'ArrowLeft') {
      e.preventDefault();
      var card = closest(list, '.home-place');
      var cards = $$('.home-place', board).filter(function (c) { return c.offsetParent !== null; });
      var ci = cards.indexOf(card), step = key === 'ArrowRight' ? 1 : -1;
      for (var k = ci + step; k >= 0 && k < cards.length; k += step) {
        var target = $$('.home-items', cards[k]).filter(function (l) { return l.offsetParent !== null && visibleRows(l).length; })[0];
        if (target) { focusList(target, 'first'); return; }
      }
    } else if (key === 'Home' || key === 'End') {
      e.preventDefault();
      if (rows.length) setActive(list, key === 'Home' ? rows[0] : rows[rows.length - 1]);
    } else if (key === ' ' || key === 'Spacebar' || ((key === 'x' || key === 'X') && !e.metaKey && !e.ctrlKey)) {
      e.preventDefault();
      if (row) toggle(row, e.shiftKey);
    } else if (key === 'Enter') {
      e.preventDefault();
      if (row) go(row, e.metaKey || e.ctrlKey);
    } else if ((key === 'm' || key === 'M') && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      moveDialog(row);
    } else if ((key === 's' || key === 'S') && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      openStatusMenu(row);
    }
  }

  function go(row, newTab) {
    var href = row.getAttribute('data-href');
    if (!href) return;
    if (newTab) window.open(href, '_blank', 'noopener'); else location.href = href;
  }

  // ------------------------------------------------------------------ clicks

  board.addEventListener('click', function (e) {
    var target = e.target, el;
    if ((el = closest(target, '[data-fold]'))) {
      var p = places[closest(el, 'section[data-place]').getAttribute('data-place')];
      setFold(p, !p.el.classList.contains('is-folded'));
      saveFolded(); syncFoldAll();
      return;
    }
    if ((el = closest(target, '[data-more]'))) {
      var list = $(':scope > .home-items', el.parentNode);
      if (list) openList(list, !list.classList.contains('is-open'));
      return;
    }
    if ((el = closest(target, '[data-cell]'))) {
      var href = el.getAttribute('data-cell-href');
      if (href) location.href = href;
      return;
    }
    if ((el = closest(target, '[data-select-place]'))) {
      var place = places[el.getAttribute('data-select-place')];
      if (!place) return;
      var rows = $$('.home-item', place.el).filter(function (r) { return !r.classList.contains('is-out'); });
      rows.forEach(function (r) { setSel(r, true); });
      updateBar(true);
      return;
    }
    if ((el = closest(target, '[data-move-place]'))) { movePlace(el.getAttribute('data-move-place')); return; }

    var row = closest(target, '.home-item');
    if (!row) return;
    var list = row.parentNode;
    setActive(list, row, false);
    var onTile = !!closest(target, '[data-tile]');
    if (onTile || selectMode || e.metaKey || e.ctrlKey || (e.shiftKey && anchor)) {
      e.preventDefault();
      toggle(row, e.shiftKey);
      return;
    }
    if (closest(target, 'a')) return;      // the name: the browser follows the link
    go(row, false);
  });

  // Middle-click on a row (not the link) opens the item in a new tab.
  board.addEventListener('auxclick', function (e) {
    var row = closest(e.target, '.home-item');
    if (row && e.button === 1 && !closest(e.target, 'a')) { e.preventDefault(); go(row, true); }
  });

  doc.addEventListener('click', function (e) {
    var el;
    if ((el = closest(e.target, '[data-fold-all]'))) {
      var fold = el.getAttribute('data-fold-all') !== 'unfold';
      order.forEach(function (p) { if (p.top) setFold(p, fold); });
      saveFolded(); syncFoldAll();
      return;
    }
    if ((el = closest(e.target, '[data-select-mode]'))) {
      setSelectMode(!selectMode);
      if (selectMode) say(t('home.live.select_mode'));
      return;
    }
    if ((el = closest(e.target, '[data-filter-status]'))) {
      var st = el.getAttribute('data-filter-status');
      if (filter.st[st]) delete filter.st[st]; else filter.st[st] = true;
      filterChanged();
      return;
    }
    if ((el = closest(e.target, '[data-filter-nobirthday]'))) { filter.nb = !filter.nb; filterChanged(); return; }
    if ((el = closest(e.target, '[data-filter-nolink]'))) { filter.nl = !filter.nl; filterChanged(); return; }
    if ((el = closest(e.target, '[data-clear-search]'))) { clearFilters(); if (search) search.focus(); return; }
    if ((el = closest(e.target, '[data-jump]'))) { jump(el.getAttribute('data-jump')); return; }
    if ((el = closest(e.target, '[data-sel-move]'))) { moveDialog(null); return; }
    if ((el = closest(e.target, '[data-set-status]'))) {
      var ids = selIds();
      if (ids.length) setStatus(ids, el.getAttribute('data-set-status'));
      return;
    }
    if ((el = closest(e.target, '[data-sel-print]'))) { if (selIds().length) S.printLabels(selIds().map(Number)); return; }
    if ((el = closest(e.target, '[data-sel-clear]'))) {
      var wasList = lastList;
      clearSelection(false);
      if (wasList && visibleRows(wasList).length) focusList(wasList);
      return;
    }
  });

  var lastList = null;
  board.addEventListener('focusin', function (e) { if (e.target.classList && e.target.classList.contains('home-items')) lastList = e.target; });

  function jump(id) {
    var p = id === 'unplaced' ? places['0'] : places[id];
    if (!p) return;
    if (p.el.classList.contains('is-folded')) { setFold(p, false); saveFolded(); syncFoldAll(); }
    p.el.scrollIntoView({ block: 'start' });
    if (p.list && visibleRows(p.list).length) focusList(p.list, 'first');
  }

  // ------------------------------------------------------------------ global keys

  doc.addEventListener('keydown', function (e) {
    var target = e.target;
    var menuOpen = !!$('[data-menu][aria-expanded="true"]');
    // Ctrl/Cmd+Z: undo the latest op of this page view.
    if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && (e.key === 'z' || e.key === 'Z')) {
      if (inField(target) || anyDialogOpen()) return;
      if (!undoStack.length) return;
      e.preventDefault();
      undo(undoStack.pop());
      return;
    }
    if (e.key === '/' && !inField(target) && !anyDialogOpen() && !e.metaKey && !e.ctrlKey) {
      if (search) { e.preventDefault(); search.focus(); search.select(); }
      return;
    }
    if (e.key === 'Escape') {
      if (menuOpen || anyDialogOpen() || inField(target)) return;   // lucio.js closes menus; dialogs close themselves
      if (selIds().length || selectMode) { clearSelection(false); return; }
      return;
    }
    if (target && target.classList && target.classList.contains('home-items') && !menuOpen) {
      onListKey(e, target);
      return;
    }
    // m and s also work from the selection bar and anywhere outside a field while rows are selected.
    if (!inField(target) && !anyDialogOpen() && !menuOpen && !e.metaKey && !e.ctrlKey && !e.altKey && selIds().length) {
      if (e.key === 'm' || e.key === 'M') { e.preventDefault(); moveDialog(null); }
      else if (e.key === 's' || e.key === 'S') { e.preventDefault(); openStatusMenu(null); }
    }
  }, true);

  function openStatusMenu(row) {
    if (!selIds().length && row) { setSel(row, true); anchor = row; updateBar(true); }
    if (!selIds().length) return;
    var btn = $('[data-sel-status]', selbar);
    if (!btn) return;
    if (btn.getAttribute('aria-expanded') !== 'true') {
      // Open it as a keyboard user would: lucio.js focuses the first item when detail is 0.
      btn.focus();
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 0 }));
    }
  }

  // ------------------------------------------------------------------ moving

  var queue = Promise.resolve();
  var blocked = false;           // an unanswered request: later ops wait until a reload
  var undoStack = [];

  function enqueue(fn) {
    var run = queue.then(fn);
    queue = run.catch(function () {});
    return run;
  }

  // Puts a row into a place's list in name order (the server sorts the same way).
  function placeRow(row, toId) {
    var p = places[toId];
    if (!p || !p.list) return false;
    var oldList = row.parentNode;
    if (oldList && oldList.getAttribute('aria-activedescendant') === row.id) oldList.removeAttribute('aria-activedescendant');
    row.classList.remove('is-active');
    var name = nameOf(row);
    var before = null;
    var rows = rowsOf(p);
    for (var i = 0; i < rows.length; i++) {
      if (rows[i] === row) continue;
      if (nameOf(rows[i]).localeCompare(name, undefined, { sensitivity: 'base', numeric: true }) > 0) { before = rows[i]; break; }
    }
    p.list.insertBefore(row, before);
    row.setAttribute('data-place', toId);
    return true;
  }

  var newTimers = {};
  function markNew(row) {
    var id = row.getAttribute('data-item');
    clearTimeout(newTimers[id]);
    row.classList.remove('is-settling');
    row.classList.add('is-new');
    newTimers[id] = setTimeout(function () {
      if (!reducedMotion.matches) row.classList.add('is-settling');
      row.classList.remove('is-new');
      newTimers[id] = setTimeout(function () { row.classList.remove('is-settling'); }, 1000);
    }, 1200);
  }

  function relayout() { recount(); applyFilter(false); }

  function fromText(ids) {
    var names = [];
    ids.forEach(function (id) { var n = placeName(id) || (id === '0' ? t('home.unplaced.title') : ''); if (n && names.indexOf(n) === -1) names.push(n); });
    if (!names.length) return '';
    var text = names.length > 3 ? t('home.toast.and_more', names.slice(0, 3).join(', '), names.length - 3) : names.join(', ');
    return t('home.toast.from', text);
  }

  // A row whose move or status change got no answer: the word "Unconfirmed" with a ring dot.
  function markUnconfirmed(row) {
    row.classList.add('is-unconfirmed');
    if ($('.home-unconfirmed', row)) return;
    row.appendChild(L.h('span', { class: 'word s-warning home-unconfirmed' }, L.h('span', { class: 'dot ring' }), t('home.unconfirmed')));
  }

  function unknownToast() {
    S.actionToast(t('home.toast.unknown'), 'warning', '', [{ label: t('common.reload'), run: function () { location.reload(); } }]);
  }

  var RECENT = 'solis-recent-places';
  function rememberPlace(id) {
    id = Number(id);
    if (!id) return;
    var ids = [];
    try { ids = JSON.parse(localStorage.getItem(RECENT) || '[]').filter(function (x) { return typeof x === 'number' && x !== id; }); } catch (e) {}
    ids.unshift(id);
    try { localStorage.setItem(RECENT, JSON.stringify(ids.slice(0, 3))); } catch (e) {}
  }

  // move(ids, toId, {focus}): the optimistic move (home.md §4.4).
  function move(ids, toId, opts) {
    opts = opts || {};
    toId = String(toId);
    if (!places[toId] || toId === '0') return Promise.resolve(null);
    var entries = ids.map(String).map(function (id) {
      var row = rowById(id);
      return row ? { id: id, from: placeIdOf(row), to: toId, row: row } : null;
    }).filter(function (e) { return e && e.from !== e.to; });
    if (!entries.length) return Promise.resolve(null);
    if (blocked) { unknownToast(); return Promise.resolve(null); }

    var wasSelected = selIds();
    entries.forEach(function (e) { placeRow(e.row, e.to); markNew(e.row); e.row.classList.add('is-arrived'); e.row.classList.remove('is-dragging'); });
    clearSelection(false);
    relayout();
    if (opts.focus) followFocus(entries[0].row);
    rememberPlace(toId);

    return enqueue(function () {
      return L.api('POST', '/admin/items/move-many', { moves: entries.map(function (e) { return { id: Number(e.id), location_id: Number(e.to) }; }) });
    }).then(function (answer) {
      var moved = (answer && answer.moved) || [];
      var serverFrom = {};
      moved.forEach(function (m) {
        serverFrom[String(m.id)] = m.from == null ? null : String(m.from);
        var row = rowById(m.id);
        if (row && m.href) {
          row.setAttribute('data-href', m.href);
          var a = $('.home-item-name', row);
          if (a) a.setAttribute('href', m.href);
        }
      });
      // Undo puts each item back where the server says it was, when that is still a place.
      var back = entries.map(function (e) {
        var from = Object.prototype.hasOwnProperty.call(serverFrom, e.id) ? serverFrom[e.id] : e.from;
        return { id: e.id, from: e.to, to: from };
      }).filter(function (e) { return e.to && places[e.to] && e.to !== '0'; });
      var n = entries.length;
      var op = { kind: 'move', back: back, title: tn('home.toast.moved', n, placePath(toId)) };
      if (back.length) pushUndo(op);
      toastDone(op, fromText(entries.map(function (e) { return e.from; })));
      return answer;
    }, function (err) {
      if (err && (err.status === 0 || err.status === 401)) {
        blocked = true;
        entries.forEach(function (e) { markUnconfirmed(e.row); });
        unknownToast();
        return null;
      }
      entries.forEach(function (e) { if (placeIdOf(e.row) === e.to) placeRow(e.row, e.from); });
      relayout();
      setSelection(wasSelected);
      var msg = tn('home.toast.failed', entries.length);
      L.toast(msg, 'danger', err && err.message ? err.message : '');
      return null;
    });
  }

  function followFocus(row) {
    var list = row.parentNode;
    if (!list || !list.classList.contains('home-items')) return;
    var p = places[list.getAttribute('data-list')];
    // Show the row even if its card is folded or the row is past the limit.
    var card = closest(list, '.home-place');
    if (card && card.classList.contains('is-folded')) { setFold(places[card.getAttribute('data-place')], false); saveFolded(); syncFoldAll(); }
    var det = closest(list, 'details');
    if (det) det.open = true;
    if (row.classList.contains('is-over')) openList(list, true);
    if (p && row.offsetParent !== null) focusList(list, row);
  }

  function pushUndo(op) {
    undoStack.push(op);
    if (undoStack.length > 10) undoStack.shift();
  }

  // The success toast with Undo; a newer one replaces it (older ops stay on Ctrl/Cmd+Z).
  var lastToast = null;
  function toastDone(op, body) {
    if (lastToast && lastToast.parentNode) L.dismissToast(lastToast);
    var undoable = op.kind === 'move' ? op.back.length > 0 : op.back.length > 0;
    lastToast = S.actionToast(op.title, 'success', body, undoable ? [{ label: t('common.undo'), run: function () {
      var i = undoStack.indexOf(op);
      if (i !== -1) undoStack.splice(i, 1);
      undo(op);
    } }] : []);
  }

  function undo(op) {
    if (!op) return;
    if (lastToast && lastToast.parentNode) L.dismissToast(lastToast);
    if (blocked) { unknownToast(); return; }
    if (op.kind === 'move') {
      var entries = op.back.map(function (b) { var row = rowById(b.id); return row ? { id: b.id, from: placeIdOf(row), to: b.to, row: row } : null; })
        .filter(function (e) { return e && e.from !== e.to; });
      if (!entries.length) return;
      entries.forEach(function (e) { placeRow(e.row, e.to); markNew(e.row); });
      relayout();
      enqueue(function () {
        return L.api('POST', '/admin/items/move-many', { moves: entries.map(function (e) { return { id: Number(e.id), location_id: Number(e.to) }; }) });
      }).then(function (answer) {
        ((answer && answer.moved) || []).forEach(function (m) {
          var row = rowById(m.id);
          if (row && m.href) { row.setAttribute('data-href', m.href); var a = $('.home-item-name', row); if (a) a.setAttribute('href', m.href); }
        });
        lastToast = S.actionToast(t('home.toast.back'), 'success', '', []);
      }, function (err) {
        if (err && (err.status === 0 || err.status === 401)) {
          blocked = true;
          entries.forEach(function (e) { markUnconfirmed(e.row); });
          unknownToast();
          return;
        }
        entries.forEach(function (e) { if (placeIdOf(e.row) === e.to) placeRow(e.row, e.from); });
        relayout();
        L.toast(t('home.toast.back_failed'), 'danger', err && err.message ? err.message : '');
      });
    } else if (op.kind === 'status') {
      var changes = op.back.map(function (b) { var row = rowById(b.id); return row ? { id: b.id, from: row.getAttribute('data-status'), to: b.to, row: row } : null; })
        .filter(function (c) { return c && c.from !== c.to; });
      if (!changes.length) return;
      changes.forEach(function (c) { setRowStatus(c.row, c.to); });
      relayout();
      enqueue(function () {
        return L.api('POST', '/admin/items/status-many', { changes: changes.map(function (c) { return { id: Number(c.id), status: c.to }; }) });
      }).then(function () {
        lastToast = S.actionToast(t('home.toast.status_back'), 'success', '', []);
      }, function (err) {
        if (err && (err.status === 0 || err.status === 401)) { blocked = true; unknownToast(); return; }
        changes.forEach(function (c) { setRowStatus(c.row, c.from); });
        relayout();
        L.toast(t('home.toast.failed_status'), 'danger', err && err.message ? err.message : '');
      });
    }
  }

  // ------------------------------------------------------------------ status

  var STATUS_CLASS = { 'In Use': 's-success', 'In Storage': 's-info', 'Borrowed': 's-warning', 'Lost': 's-danger', 'Disposed': 's-neutral' };
  function setRowStatus(row, status) {
    row.setAttribute('data-status', status);
    var word = $('.word:not(.home-unconfirmed)', row);
    if (status === 'In Use') { if (word) word.parentNode.removeChild(word); return; }
    if (!word) {
      word = L.h('span', { class: 'word' }, L.h('span', { class: 'dot' }), L.h('span', {}));
      row.insertBefore(word, $('.home-unconfirmed', row));
    }
    word.className = 'word ' + (STATUS_CLASS[status] || 's-neutral');
    word.setAttribute('data-status', status);
    // The word is the text after the dot.
    while (word.childNodes.length > 1) word.removeChild(word.lastChild);
    word.appendChild(doc.createTextNode(S.statusWord(status)));
  }

  function setStatus(ids, status) {
    if (!STATUS_CLASS[status]) return;
    var changes = ids.map(String).map(function (id) {
      var row = rowById(id);
      return row ? { id: id, from: row.getAttribute('data-status'), to: status, row: row } : null;
    }).filter(function (c) { return c && c.from !== c.to; });
    if (!changes.length) { clearSelection(false); return; }
    if (blocked) { unknownToast(); return; }
    var wasSelected = selIds();
    changes.forEach(function (c) { setRowStatus(c.row, c.to); });
    clearSelection(false);
    relayout();
    enqueue(function () {
      return L.api('POST', '/admin/items/status-many', { changes: changes.map(function (c) { return { id: Number(c.id), status: c.to }; }) });
    }).then(function (answer) {
      var server = {};
      ((answer && answer.changed) || []).forEach(function (c) { server[String(c.id)] = c.from; });
      var back = changes.map(function (c) { return { id: c.id, to: server[c.id] || c.from }; });
      var op = { kind: 'status', back: back, title: tn('home.toast.status', changes.length, S.statusWord(status).toLowerCase()) };
      pushUndo(op);
      toastDone(op, '');
    }, function (err) {
      if (err && (err.status === 0 || err.status === 401)) {
        blocked = true;
        changes.forEach(function (c) { markUnconfirmed(c.row); });
        unknownToast();
        return;
      }
      changes.forEach(function (c) { if (c.row.getAttribute('data-status') === c.to) setRowStatus(c.row, c.from); });
      relayout();
      setSelection(wasSelected);
      L.toast(t('home.toast.failed_status'), 'danger', err && err.message ? err.message : '');
    });
  }

  // ------------------------------------------------------------------ the Move-to dialog

  // moveDialog(row): the selection, or the given (active) row when nothing is selected.
  function moveDialog(row) {
    var ids = selIds();
    if (!ids.length && row) ids = [row.getAttribute('data-item')];
    if (!ids.length) return;
    var opener = doc.activeElement;
    var from = {};
    ids.forEach(function (id) { var r = rowById(id); if (r) from[placeIdOf(r)] = true; });
    var current = Object.keys(from);
    S.pickPlace({ title: tn('move.title', ids.length), current: current.length === 1 && current[0] !== '0' ? [Number(current[0])] : [] }).then(function (place) {
      if (!place || !place.id) { if (opener && opener.focus) opener.focus({ preventScroll: true }); return; }
      if (!places[String(place.id)]) {
        // A place the board does not show (made in another tab): move without the optimistic step.
        L.api('POST', '/admin/items/move-many', { moves: ids.map(function (id) { return { id: Number(id), location_id: place.id }; }) })
          .then(function () { location.reload(); }, function (err) { L.toast(tn('home.toast.failed', ids.length), 'danger', err && err.message ? err.message : ''); });
        return;
      }
      move(ids, place.id, { focus: true });
    });
  }

  // "Move location to…": not optimistic (the board's structure changes and the server checks
  // for cycles); the page reloads and shows the toast with Undo.
  var PLACE_KEY = 'solis-home-placemove';
  function movePlace(id) {
    var p = places[id];
    if (!p) return;
    var fromParent = p.parent || '';
    S.pickPlace({ title: t('move.title_place', p.name), current: [fromParent ? Number(fromParent) : 0], excludeBelow: Number(id), allowTop: true }).then(function (place) {
      if (!place) return;
      var to = place.id ? String(place.id) : '';
      if (to === fromParent) return;
      S.post('/admin/locations/move', { location_id: id, parent_id: to }).then(function () {
        try { sessionStorage.setItem(PLACE_KEY, JSON.stringify({ id: id, name: p.name, from: fromParent, to: to, toName: place.id ? place.path || place.name : '' })); } catch (e) {}
        location.reload();
      }, function (err) {
        L.toast(t('home.toast.place_failed', p.name), 'danger', err && err.message ? err.message : '');
      });
    });
  }
  function showPlaceMoveToast() {
    var raw = null;
    try { raw = sessionStorage.getItem(PLACE_KEY); sessionStorage.removeItem(PLACE_KEY); } catch (e) {}
    if (!raw) return;
    var op;
    try { op = JSON.parse(raw); } catch (e) { return; }
    if (!op || !op.id) return;
    var title = op.to ? t('home.toast.place_moved', op.name, op.toName) : t('home.toast.place_top', op.name);
    S.actionToast(title, 'success', '', op.undone ? [] : [{ label: t('common.undo'), run: function () {
      S.post('/admin/locations/move', { location_id: op.id, parent_id: op.from }).then(function () {
        try { sessionStorage.setItem(PLACE_KEY, JSON.stringify({ id: op.id, name: op.name, from: op.to, to: op.from, toName: placePath(op.from), undone: true })); } catch (e) {}
        location.reload();
      }, function (err) { L.toast(t('home.toast.place_failed', op.name), 'danger', err && err.message ? err.message : ''); });
    } }]);
  }

  // ------------------------------------------------------------------ drag and drop (fine pointers)

  var drag = null;      // {ids, from: {placeId: true}, n}
  var dropZone = null;
  var scrollY = null, scrollFrame = 0;

  function allowDrag(on) {
    allRows().forEach(function (row) { if (on) row.setAttribute('draggable', 'true'); else row.removeAttribute('draggable'); });
  }

  board.addEventListener('dragstart', function (e) {
    var row = closest(e.target, '.home-item');
    if (!row || !e.dataTransfer) return;
    var ids = row.getAttribute('aria-selected') === 'true' ? selIds() : [row.getAttribute('data-item')];
    var from = {};
    ids.forEach(function (id) { var r = rowById(id); if (r) { from[placeIdOf(r)] = true; r.classList.add('is-dragging'); } });
    drag = { ids: ids, from: from, n: ids.length };
    e.dataTransfer.effectAllowed = 'move';
    try {
      e.dataTransfer.setData('application/x-solis-items', ids.join(','));
      e.dataTransfer.setData('text/plain', ids.map(function (id) { return nameOf(rowById(id)); }).join('\n'));
    } catch (err) {}
    if (ghost) {
      ghost.textContent = ids.length === 1 ? nameOf(row) : tn('home.drag_items', ids.length);
      try { e.dataTransfer.setDragImage(ghost, 12, 12); } catch (err) {}
    }
  });

  function zoneFor(target) {
    var zone = closest(target, '[data-drop]');
    if (!zone || !drag) return null;
    var id = zone.getAttribute('data-place');
    var keys = Object.keys(drag.from);
    if (keys.length === 1 && keys[0] === id) return null;     // everything is there already
    return zone;
  }
  function setDropZone(zone) {
    if (zone === dropZone) return;
    if (dropZone) {
      dropZone.classList.remove('is-drop');
      var oldHint = $(':scope > [data-drop-hint]', dropZone);
      if (oldHint) oldHint.hidden = true;
    }
    dropZone = zone;
    if (zone) {
      zone.classList.add('is-drop');
      var hint = $(':scope > [data-drop-hint]', zone);
      if (hint) { hint.textContent = tn('home.drop_here', drag.n); hint.hidden = false; }
    }
  }

  doc.addEventListener('dragover', function (e) {
    if (!drag) return;
    scrollY = e.clientY;
    startAutoScroll();
    var zone = zoneFor(e.target);
    setDropZone(zone);
    if (zone) {
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
    } else if (e.dataTransfer) {
      e.dataTransfer.dropEffect = 'none';
    }
  });
  doc.addEventListener('dragleave', function (e) {
    if (drag && !e.relatedTarget) { setDropZone(null); scrollY = null; }
  });
  doc.addEventListener('drop', function (e) {
    if (!drag) return;
    var zone = zoneFor(e.target);
    e.preventDefault();
    var ids = drag.ids;
    endDrag();
    if (zone) move(ids, zone.getAttribute('data-place'), {});
  });
  doc.addEventListener('dragend', function () { if (drag) endDrag(); });

  function endDrag() {
    $$('.home-item.is-dragging', board).forEach(function (r) { r.classList.remove('is-dragging'); });
    setDropZone(null);
    drag = null;
    scrollY = null;
    cancelAnimationFrame(scrollFrame);
    scrollFrame = 0;
  }

  // Auto-scroll near the viewport's top and bottom edge (64px band, 4 to 24px a frame).
  function startAutoScroll() {
    if (scrollFrame) return;
    var step = function () {
      scrollFrame = 0;
      if (!drag || scrollY == null) return;
      var h = window.innerHeight, band = 64, v = 0;
      if (scrollY < band) v = -Math.round(4 + 20 * (band - Math.max(scrollY, 0)) / band);
      else if (scrollY > h - band) v = Math.round(4 + 20 * (scrollY - (h - band)) / band);
      if (v) { window.scrollBy(0, v); scrollFrame = requestAnimationFrame(step); }
    };
    scrollFrame = requestAnimationFrame(step);
  }

  // ------------------------------------------------------------------ start

  function setupPointer() { allowDrag(!coarse.matches); }
  if (coarse.addEventListener) {
    coarse.addEventListener('change', setupPointer);
    phone.addEventListener('change', function () { order.forEach(applyLimit); });
  }

  var folded = foldedSet();
  order.forEach(function (p) { if (p.top && folded.indexOf(p.id) !== -1) setFold(p, true); });
  syncFoldAll();
  setupPointer();
  readURL();
  recount();
  applyFilter(false);
  updateBar(false);
  showPlaceMoveToast();

  // For tests and the console: the same paths the interface uses.
  window.SolisHome = { move: move, setStatus: setStatus, undo: function () { if (undoStack.length) undo(undoStack.pop()); }, select: setSelection };
})();
