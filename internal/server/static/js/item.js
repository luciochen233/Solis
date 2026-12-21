// The item page, owner view (item_view.html). Behaviour for:
//   [data-item-move="id"]            Move to… (Solis.moveTo), then the item's new page with Undo.
//                                    Without script the head's link opens the edit form instead,
//                                    and the inline "Move" button (hidden in the markup) stays hidden.
//   button[data-item-status]         a status from the menu (Solis.setStatus), Undo; without
//                                    script the menu's buttons post #status-form instead
//   [data-item-copy="text"]          copies, and says so on the button in the page's language
//   a[data-lightbox]                 the photo in #photo-dialog
// Archive, Remove, Restore and Delete forever are plain form posts that come back to this
// page (next=<this page>); the status menu, two-step confirms and dialogs are lucio.js's;
// Print label is solis.js's [data-print-items] (labels.js listens for solis:print-labels);
// when that print ends (solis:labels-printed) the "Last printed" line is refreshed. Its
// Clear is a plain form post.
(function () {
  'use strict';

  var doc = document;
  var page = doc.querySelector('.item-page');
  if (!page || !window.Solis || !window.Lucio) return;

  var itemID = Number(page.getAttribute('data-item'));
  var itemName = page.getAttribute('data-item-name') || '';
  var locationID = Number(page.getAttribute('data-location')) || null;

  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }

  // With script, "Move to…" opens the dialog: it is a button, and the inline one may show.
  Array.prototype.forEach.call(page.querySelectorAll('[data-item-move]'), function (el) {
    if (el.tagName === 'A') el.setAttribute('role', 'button');
    el.hidden = false;
  });

  // Go to an item URL (its location slug may have changed) and show a toast there.
  // The new address replaces the old one, so Back never returns to a stale URL.
  function goWith(url, pending) {
    if (url && url !== location.pathname) history.replaceState(null, '', url);
    Solis.reloadWithUndo(pending);
  }

  // ---- Move to…
  function move() {
    Solis.moveTo([itemID], {
      current: locationID ? [locationID] : null,
      title: Solis.t('item.js.move_title', itemName),
      quiet: true
    }).then(function (res) {
      if (!res) return;
      var m = (res.moved || [])[0] || {};
      var undoable = res.op && res.op.moves && res.op.moves.length > 0;
      goWith(m.href, undoable ? res.op : { toast: res.op && res.op.title });
    });
  }

  // ---- "Last printed": after a print of this item on the label printer ends, the line in
  // the label card is replaced by the server's (fresh page, same markup), so it shows
  // the new date, or the old one again when the print failed.
  doc.addEventListener('solis:labels-printed', function (e) {
    var ids = (e.detail && e.detail.ids) || [];
    if (ids.indexOf(itemID) === -1) return;
    var old = page.querySelector('[data-item-printed]');
    if (!old) return;
    fetch(location.pathname, { credentials: 'same-origin', headers: { Accept: 'text/html' } })
      .then(function (res) { return res.ok ? res.text() : null; })
      .then(function (html) {
        if (!html) return;
        var fresh = new DOMParser().parseFromString(html, 'text/html').querySelector('[data-item-printed]');
        if (fresh) old.replaceWith(doc.importNode(fresh, true));
      })
      .catch(function () {});
  });

  // Undo of a move made here: the item is back at its old place, whose URL differs.
  doc.addEventListener('solis:moved', function (e) {
    var d = e.detail || {};
    if (!d.undo || !d.answer) return;
    var m = (d.answer.moved || []).filter(function (x) { return x.id === itemID; })[0];
    if (!m || !m.href) return;
    e.preventDefault();
    goWith(m.href, { toast: Solis.t('js.moved_back') });
  });

  // ---- copy, with the page's own words; where the clipboard refuses, the text is selected
  function copy(button) {
    var text = button.getAttribute('data-item-copy');
    var label = button.querySelector('.txt');
    Lucio.copy(text).then(function (ok) {
      var word = Solis.t(ok ? 'item.js.copied' : 'item.js.copy_failed');
      if (label) {
        if (button._itemLabel == null) button._itemLabel = label.textContent;
        label.textContent = word;
        clearTimeout(button._itemTimer);
        button._itemTimer = setTimeout(function () { label.textContent = button._itemLabel; button._itemLabel = null; }, 2000);
      } else {
        Lucio.toast(word, ok ? 'success' : 'warning', ok ? text : '');
      }
      if (!ok) {
        var shown = button.parentNode && button.parentNode.querySelector('.item-short, .mono');
        var sel = window.getSelection && window.getSelection();
        if (shown && sel) { var range = doc.createRange(); range.selectNodeContents(shown); sel.removeAllRanges(); sel.addRange(range); }
      }
    });
  }

  // ---- photo: the picture at its own size in a dialog (the link opens the file without script)
  function showPhoto(link) {
    var dialog = doc.getElementById('photo-dialog');
    var img = dialog && dialog.querySelector('[data-photo-full]');
    if (!img) return false;
    if (img.getAttribute('src') !== link.getAttribute('href')) img.src = link.getAttribute('href');
    Lucio.dialog.open(dialog);
    return true;
  }

  // The head's "Move to…" is a link that acts as a button: Space presses it too.
  doc.addEventListener('keydown', function (e) {
    if (e.key !== ' ' || e.defaultPrevented) return;
    var el = closest(e.target, 'a[data-item-move]');
    if (el) { e.preventDefault(); move(); }
  });

  doc.addEventListener('click', function (e) {
    var el;
    if ((el = closest(e.target, '[data-item-move]'))) { e.preventDefault(); move(); return; }
    if ((el = closest(e.target, 'button[data-item-status]'))) {
      if (el.disabled) return;
      e.preventDefault();
      Solis.setStatus([itemID], el.getAttribute('data-item-status'), { reload: true });
      return;
    }
    if ((el = closest(e.target, '[data-item-copy]'))) { e.preventDefault(); copy(el); return; }
    if ((el = closest(e.target, 'a[data-lightbox]'))) {
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      if (showPhoto(el)) e.preventDefault();
    }
  });
})();
