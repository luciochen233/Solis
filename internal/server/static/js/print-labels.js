// Labels page (print_labels.html): filters that work as you type, ticking
// items, the two actions on the ticked ones, and "Last printed" (clearing it,
// and showing the new value when a print ends). Without JS the same form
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
  var unp = form.querySelector('#labels-unprinted');
  var clearPrinted = form.querySelector('[data-label-clear-printed]');
  var tw = form.querySelector('.tw');

  function boxOf(row) { return row.querySelector('[data-label-item]'); }
  function rowOf(box) { return box.closest('tr[data-label-row]'); }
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
    if (clearPrinted) clearPrinted.hidden = !ticked().some(function (b) { return !!rowOf(b).getAttribute('data-printed'); });
    sheet.disabled = n === 0;
    if (none) none.hidden = shown.length > 0;
    if (tw) tw.hidden = shown.length === 0;
  }

  // Filters: name contains the text; location is the place or anything under it.
  function filter() {
    var needle = (q && q.value || '').trim().toLowerCase();
    var place = loc && loc.value;
    var tagID = tag && tag.value;
    var onlyNew = !!(unp && unp.checked);
    rows.forEach(function (r) {
      var ok = (!needle || (r.getAttribute('data-name') || '').indexOf(needle) !== -1) &&
        (!place || (' ' + r.getAttribute('data-places') + ' ').indexOf(' ' + place + ' ') !== -1) &&
        (!tagID || (' ' + r.getAttribute('data-tags') + ' ').indexOf(' ' + tagID + ' ') !== -1) &&
        (!onlyNew || !r.getAttribute('data-printed'));
      r.hidden = !ok;
      // A hidden row is not part of the selection: what is printed is what is seen.
      if (!ok) boxOf(r).checked = false;
    });
    refresh();
    var clearBar = form.querySelector('[data-labels-clear-bar]');
    if (clearBar) clearBar.hidden = !(needle || place || tagID || onlyNew);
    // Keep the address in step, so a reload or "Back to labels" keeps the filters.
    var params = new URLSearchParams();
    if (needle) params.set('q', q.value.trim());
    if (place) params.set('location', place);
    if (tagID) params.set('tag', tagID);
    if (onlyNew) params.set('unprinted', '1');
    var s = params.toString();
    history.replaceState(null, '', '/admin/print' + (s ? '?' + s : ''));
  }

  form.addEventListener('input', function (e) { if (e.target === q) filter(); });
  form.addEventListener('change', function (e) {
    var t = e.target;
    if (t === loc || t === tag || t === unp) { filter(); return; }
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
    if (unp) unp.checked = false;
    filter();
  });

  // ---- "Last printed"

  // setPrinted shows a row's new value: cell is the server's cell for it, or
  // null for "Never".
  function setPrinted(row, iso, cell) {
    row.setAttribute('data-printed', iso || '');
    var td = row.querySelector('[data-label-printed]');
    if (!td) return;
    if (cell) {
      td.replaceChildren.apply(td, Array.prototype.map.call(cell.childNodes, function (n) { return doc.importNode(n, true); }));
    } else {
      td.replaceChildren(window.Lucio.h('span', { class: 'muted', text: S.t('print.never') }));
    }
  }

  // Clear the selected rows' "Last printed" (the button shows only when one has a value).
  if (clearPrinted) {
    clearPrinted.addEventListener('click', function () {
      var boxes = ticked().filter(function (b) { return !!rowOf(b).getAttribute('data-printed'); });
      if (!boxes.length) return;
      clearPrinted.disabled = true;
      S.post('/admin/items/label-printed/clear', { id: boxes.map(function (b) { return b.value; }) }).then(function (answer) {
        clearPrinted.disabled = false;
        var n = (answer && answer.cleared) || 0;
        boxes.forEach(function (b) { setPrinted(rowOf(b), '', null); });
        window.Lucio.toast(n ? S.tn('print.cleared', n) : S.t('print.cleared_none'), n ? 'success' : 'info');
        filter();
      }, function () {
        clearPrinted.disabled = false;
        window.Lucio.toast(S.t('print.clear_failed'), 'danger');
      });
    });
  }

  // After a print on the label printer has ended, read the rows' values from the
  // server (a failed page keeps its old value) and show them. With "Not printed
  // yet" on, the printed rows leave the list, and with it the selection.
  doc.addEventListener('solis:labels-printed', function (e) {
    var ids = ((e.detail && e.detail.ids) || []).map(String);
    if (!ids.length) return;
    fetch('/admin/print', { credentials: 'same-origin', headers: { Accept: 'text/html' } })
      .then(function (res) { return res.ok ? res.text() : null; })
      .then(function (html) {
        if (!html) return;
        var fresh = new DOMParser().parseFromString(html, 'text/html');
        rows.forEach(function (row) {
          var id = boxOf(row).value;
          if (ids.indexOf(id) === -1) return;
          var box = fresh.querySelector('tr[data-label-row] [data-label-item][value="' + id + '"]');
          var other = box && box.closest('tr[data-label-row]');
          if (!other) return;
          setPrinted(row, other.getAttribute('data-printed'), other.getAttribute('data-printed') ? other.querySelector('[data-label-printed]') : null);
        });
        filter();
      })
      .catch(function () {});
  });

  filter(); // a reload may bring ticked boxes and typed filters back
})();
