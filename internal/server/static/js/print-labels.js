// Labels page (print_labels.html): filters that work as you type, ticking
// items, and the two actions on the ticked ones. Without JS the same form
// filters on the server and the sheet button prints what is listed.
(function () {
  'use strict';
  var doc = document;
  var S = window.Solis;

  // The sheet: its Print button (no inline onclick under the strict CSP).
  var printPage = doc.querySelector('[data-print-page]');
  if (printPage) printPage.addEventListener('click', function () { window.print(); });

  var form = doc.querySelector('[data-labels-form]');
  if (!form) return;

  var hide = doc.querySelectorAll('[data-js-hide]');
  for (var i = 0; i < hide.length; i++) hide[i].hidden = true;

  var rows = Array.prototype.slice.call(form.querySelectorAll('tr[data-label-row]'));
  var all = form.querySelector('[data-label-select-all]');
  var count = form.querySelector('[data-label-count]');
  var batch = form.querySelector('[data-label-batch]');
  var sheet = form.querySelector('[data-label-sheet]');
  var none = form.querySelector('[data-labels-none]');
  var q = form.querySelector('#labels-q');
  var loc = form.querySelector('#labels-location');
  var tag = form.querySelector('#labels-tag');
  var tw = form.querySelector('.tw');

  function boxOf(row) { return row.querySelector('[data-label-item]'); }
  function visible() { return rows.filter(function (r) { return !r.hidden; }); }
  function ticked() { return visible().map(boxOf).filter(function (b) { return b.checked; }); }

  function refresh() {
    var shown = visible();
    var n = ticked().length;
    if (all) {
      all.checked = n > 0 && n === shown.length;
      all.indeterminate = n > 0 && n < shown.length;
      all.disabled = shown.length === 0;
    }
    count.textContent = n ? S.tn('print.selected', n) : S.tn('print.count', shown.length);
    if (batch) batch.disabled = n === 0;
    sheet.disabled = n === 0;
    if (none) none.hidden = shown.length > 0;
    if (tw) tw.hidden = shown.length === 0;
  }

  // Filters: name contains the text; location is the place or anything under it.
  function filter() {
    var needle = (q && q.value || '').trim().toLowerCase();
    var place = loc && loc.value;
    var tagID = tag && tag.value;
    rows.forEach(function (r) {
      var ok = (!needle || (r.getAttribute('data-name') || '').indexOf(needle) !== -1) &&
        (!place || (' ' + r.getAttribute('data-places') + ' ').indexOf(' ' + place + ' ') !== -1) &&
        (!tagID || (' ' + r.getAttribute('data-tags') + ' ').indexOf(' ' + tagID + ' ') !== -1);
      r.hidden = !ok;
      // A hidden row is not part of the selection: what is printed is what is seen.
      if (!ok) boxOf(r).checked = false;
    });
    refresh();
    var clearBar = form.querySelector('[data-labels-clear-bar]');
    if (clearBar) clearBar.hidden = !(needle || place || tagID);
    // Keep the address in step, so a reload or "Back to labels" keeps the filters.
    var params = new URLSearchParams();
    if (needle) params.set('q', q.value.trim());
    if (place) params.set('location', place);
    if (tagID) params.set('tag', tagID);
    var s = params.toString();
    history.replaceState(null, '', '/admin/print' + (s ? '?' + s : ''));
  }

  form.addEventListener('input', function (e) { if (e.target === q) filter(); });
  form.addEventListener('change', function (e) {
    var t = e.target;
    if (t === loc || t === tag) { filter(); return; }
    if (t === all) {
      visible().forEach(function (r) { boxOf(r).checked = all.checked; });
      refresh();
      return;
    }
    if (t.hasAttribute && t.hasAttribute('data-label-item')) refresh();
  });

  // Enter in the search box filters here; only the sheet button submits.
  form.addEventListener('submit', function (e) {
    var by = e.submitter;
    if (!by || !by.hasAttribute('data-label-sheet')) { e.preventDefault(); return; }
    // Keep the sheet's address short: leave out empty filters.
    [q, loc, tag].forEach(function (f) {
      if (f && !f.value) { f.disabled = true; setTimeout(function () { f.disabled = false; }, 0); }
    });
  });

  if (batch) {
    batch.addEventListener('click', function () {
      var ids = ticked().map(function (b) { return Number(b.value); });
      if (ids.length) doc.dispatchEvent(new CustomEvent('solis:print-labels', { detail: { ids: ids } }));
    });
  }

  // "Clear filters" without leaving the page.
  doc.addEventListener('click', function (e) {
    var clear = e.target.closest && e.target.closest('[data-labels-clear]');
    if (!clear) return;
    e.preventDefault();
    if (q) q.value = '';
    if (loc) loc.value = '';
    if (tag) tag.value = '';
    filter();
  });

  filter(); // a reload may bring ticked boxes and typed filters back
})();
