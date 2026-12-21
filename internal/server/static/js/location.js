// A location's own page (owner view): items moved out with Move to… leave the table in
// place (Undo in the toast), and items can be dragged onto a crumb, a sub-location or a
// drawer. Needs locations.js (window.SolisLoc) and solis.js (window.Solis).
(function () {
  'use strict';

  var doc = document;
  function $(sel, root) { return (root || doc).querySelector(sel); }
  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }
  function S() { return window.Solis; }

  var table = $('.loc-items');

  // ------------------------------------------------------------------ after a move

  // removeRows(ids): the moved items leave this page; the count follows. When the table
  // is empty the page reloads to show its empty state.
  function removeRows(ids) {
    var gone = 0;
    ids.forEach(function (id) {
      var tr = table && table.querySelector('tr[data-item-id="' + id + '"]');
      if (tr) { tr.parentNode.removeChild(tr); gone++; }
    });
    var lines = doc.querySelectorAll('[data-item-count]');   // the head's facts and the Items section
    for (var i = 0; i < lines.length; i++) {
      var n = Math.max(0, Number(lines[i].getAttribute('data-n') || 0) - gone);
      lines[i].setAttribute('data-n', String(n));
      lines[i].textContent = S().tn('locjs.items', n);
    }
    S().syncSelection('items');
    if (table && !table.querySelector('tbody tr')) return false;
    return true;
  }

  // bumpCell(id, n): a drawer or a sub-location card on this page that received n items
  // shows its new count.
  function bumpCell(locId, n) {
    if (!n) return;
    var cell = $('.cell.drawer[data-drawer-id="' + locId + '"]');
    if (cell) {
      var count = Number(cell.getAttribute('data-count') || 0) + n;
      cell.setAttribute('data-count', String(count));
      var text = count ? S().tn('locjs.items', count) : '';
      var el = $('.cell-count', cell);
      if (el && text) el.textContent = text;
      cell.setAttribute('data-names', '');
    }
    var card = $('.loc-card[data-drop-location="' + locId + '"] [data-card-count]');
    if (card) {
      var total = Number(card.getAttribute('data-n') || 0) + n;
      card.setAttribute('data-n', String(total));
      card.textContent = S().tn('locjs.items', total);
    }
  }

  // Move to… from the bulk bar or a row's menu: update the table here instead of reloading.
  doc.addEventListener('solis:moved', function (e) {
    var d = e.detail || {};
    if (d.undo || !d.moved) return;              // Undo reloads the page (default)
    e.preventDefault();
    var away = d.moved.filter(function (m) { return m.to !== m.from; }).map(function (m) { return m.id; });
    if (d.location && d.location.id) bumpCell(d.location.id, away.length);
    if (!removeRows(away)) setTimeout(function () { location.reload(); }, 50);
  });

  // ------------------------------------------------------------------ dragging items

  function ready() {
    if (!window.SolisLoc || !table) return;
    var L = window.SolisLoc;
    L.drag({
      handles: 'tr[data-drag-handle][data-drag-kind="item"]',
      begin: function (row) {
        var id = Number(row.getAttribute('data-id'));
        // A selected row carries the whole selection with it.
        var picked = S().selection('items');
        var list = picked.indexOf(id) !== -1 ? picked : [id];
        var rows = list.map(function (x) { return table.querySelector('tr[data-item-id="' + x + '"]'); }).filter(Boolean);
        var label = list.length === 1
          ? S().t('locjs.drag_item', row.getAttribute('data-name') || '')
          : S().t('locjs.drag_items', list.length);
        return { kind: 'item', ids: list, label: label, source: rows };
      },
      target: function (x, y) { return L.dropTarget(x, y, 'item', null); },
      describe: function (target) { return S().t('locjs.drop_into', target.getAttribute('data-drop-name') || ''); },
      drop: function (p, target) {
        var to = Number(target.getAttribute('data-drop-location'));
        var name = target.getAttribute('data-drop-name') || '';
        window.Lucio.api('POST', '/admin/items/move-many', { moves: p.ids.map(function (id) { return { id: id, location_id: to }; }) }).then(function (answer) {
          var moved = (answer && answer.moved) || [];
          var back = moved.filter(function (m) { return m.from != null && m.from !== m.to; }).map(function (m) { return { id: m.id, location_id: m.from }; });
          var op = { kind: 'move', moves: back, title: S().tn('js.moved', moved.length, name), body: '' };
          bumpCell(to, back.length);
          S().clearSelection('items');
          if (!removeRows(back.map(function (m) { return m.id; }))) { S().reloadWithUndo(op); return; }
          S().undoToast(op);
        }, function (err) {
          var body = err && err.data && err.data.error ? err.data.error : (err && err.message) || '';
          window.Lucio.toast(S().t('js.move_failed'), 'danger', body);
        });
      }
    });
  }

  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', ready); else ready();
})();
