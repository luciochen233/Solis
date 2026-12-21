// Assets list (items_list.html). Selection, bulk move/status/print, QR and row menus come
// from solis.js and lucio.js through data- attributes; this file adds what is the list's own:
// the phone "Filters" fold, the no-JS Apply button, row highlight, the bulk Move button's
// current place, the selection kept across a reload, and Escape to clear it.
(function () {
  'use strict';
  var doc = document;
  var form = doc.querySelector('[data-items-filter]');
  var main = doc.getElementById('main');
  var KEY = 'solis-items-selection:' + location.pathname + location.search;

  // ---- filter bar
  if (form) {
    form.classList.add('is-js');
    var toggle = form.querySelector('[data-filter-toggle]');
    var more = doc.getElementById('filter-more');
    if (toggle && more) {
      toggle.hidden = false;
      // Open on phones when a hidden filter is set, so what filters the list is visible.
      if (form.querySelector('.filter-more select option:checked:not([value=""]), .filter-more input:checked')) open(true);
      toggle.addEventListener('click', function () { open(toggle.getAttribute('aria-expanded') !== 'true'); });
    }
    // An empty search box adds nothing to the URL.
    form.addEventListener('submit', function () {
      var q = form.querySelector('input[name="search"]');
      if (q && !q.value.trim()) q.disabled = true;
      var sels = form.querySelectorAll('select');
      for (var i = 0; i < sels.length; i++) if (!sels[i].value) sels[i].disabled = true;
    });
  }
  function open(on) {
    toggle.setAttribute('aria-expanded', on ? 'true' : 'false');
    more.classList.toggle('is-open', on);
  }

  // ---- selection: row highlight, bulk Move's current place, kept across reloads
  function rows() { return Array.prototype.slice.call(doc.querySelectorAll('tr[data-item-row]')); }
  function onSelection(ids) {
    var set = {};
    ids.forEach(function (id) { set[id] = true; });
    var locs = [];
    rows().forEach(function (tr) {
      var on = !!set[Number(tr.getAttribute('data-id'))];
      tr.classList.toggle('is-selected', on);
      var loc = tr.getAttribute('data-location-id');
      if (on && loc && locs.indexOf(loc) === -1) locs.push(loc);
    });
    var move = doc.querySelector('[data-bulk-move]');
    if (move) {
      if (locs.length === 1) move.setAttribute('data-move-current', locs[0]);
      else move.removeAttribute('data-move-current');
    }
    if (main) main.classList.toggle('has-bulk', ids.length > 0);
    try {
      if (ids.length) sessionStorage.setItem(KEY, JSON.stringify(ids));
      else sessionStorage.removeItem(KEY);
    } catch (e) { /* private mode: no memory, no harm */ }
  }
  doc.addEventListener('solis:selection', function (e) {
    if (e.detail && e.detail.group === 'items') onSelection(e.detail.ids || []);
  });

  function restore() {
    var ids = [];
    try { ids = JSON.parse(sessionStorage.getItem(KEY) || '[]'); } catch (e) { ids = []; }
    if (!Array.isArray(ids) || !ids.length || !window.Solis) return;
    var any = false;
    ids.forEach(function (id) {
      var box = doc.querySelector('input[data-select="items"][value="' + Number(id) + '"]');
      if (box && !box.disabled) { box.checked = true; any = true; }
    });
    if (any) window.Solis.syncSelection('items');
  }

  // After a move or a status change the page reloads (solis.js); the selection stays.
  // Escape clears the selection when nothing else is open.
  // Capture phase: decide before lucio.js closes an open menu on the same Escape.
  doc.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape' || e.defaultPrevented) return;
    if (doc.querySelector('dialog[open], [data-menu][aria-expanded="true"], .toast .x:focus')) return;
    var t = e.target && e.target.tagName;
    if (t === 'INPUT' && e.target.type !== 'checkbox') return;
    if (t === 'TEXTAREA' || t === 'SELECT') return;
    if (window.Solis && window.Solis.selection('items').length) window.Solis.clearSelection('items');
  }, true);

  // A whole row is a target on phones: a tap outside the link, the box and the menu ticks the box.
  doc.addEventListener('click', function (e) {
    var tr = e.target.closest && e.target.closest('tr[data-item-row]');
    if (!tr || e.target.closest('a, button, input, label, .menu, form')) return;
    if (!window.matchMedia('(max-width: 639px)').matches) return;
    var box = tr.querySelector('input[data-select="items"]');
    if (!box) return;
    box.checked = !box.checked;
    box.dispatchEvent(new Event('change', { bubbles: true }));
  });

  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', restore); else restore();
})();
