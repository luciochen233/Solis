// The item page, owner view (item_view.html). Behaviour for:
//   [data-item-move="id"]            Move to… (Solis.moveTo), then the item's new page with Undo
//   button[data-item-status]         a status from the menu (Solis.setStatus), Undo; without
//                                    script the menu's buttons post #status-form instead
//   form[data-item-lifecycle]        archive / remove / restore, then back to this page (the
//                                    server's flash toast shows here, not on the list)
//   [data-item-copy="text"]          copies, and says so in the page's language
//   a[data-lightbox]                 the photo in #photo-dialog
// The status menu, two-step confirms and dialogs are lucio.js's; Print label is solis.js's
// [data-print-items] (labels.js listens for solis:print-labels).
(function () {
  'use strict';

  var doc = document;
  var page = doc.querySelector('.item-page');
  if (!page) return;

  var itemID = Number(page.getAttribute('data-item'));
  var itemURL = page.getAttribute('data-item-url') || location.pathname;
  var itemName = page.getAttribute('data-item-name') || '';
  var locationID = Number(page.getAttribute('data-location')) || null;

  function t(key) { return window.Solis ? Solis.t.apply(null, arguments) : key; }
  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }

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
      title: t('item.js.move_title', itemName),
      quiet: true
    }).then(function (res) {
      if (!res) return;
      var m = (res.moved || [])[0] || {};
      var undoable = res.op && res.op.moves && res.op.moves.length > 0;
      goWith(m.href, undoable ? res.op : { toast: res.op.title });
    });
  }

  // Undo of a move made here: the item is back at its old place, whose URL differs.
  doc.addEventListener('solis:moved', function (e) {
    var d = e.detail || {};
    if (!d.undo || !d.answer) return;
    var m = (d.answer.moved || []).filter(function (x) { return x.id === itemID; })[0];
    if (!m || !m.href) return;
    e.preventDefault();
    goWith(m.href, { toast: t('js.moved_back') });
  });

  // ---- status
  function setStatus(button) {
    var value = button.getAttribute('data-item-status');
    Solis.setStatus([itemID], value, { reload: true });
  }

  // ---- lifecycle: post the form, then come back here (the list is where the server sends it)
  function lifecycle(form) {
    var fields = {};
    Array.prototype.forEach.call(form.elements, function (el) {
      if (el.name && el.name !== 'csrf_token') fields[el.name] = el.value;
    });
    var buttons = form.querySelectorAll('button');
    Array.prototype.forEach.call(buttons, function (b) { b.disabled = true; });
    var body = new URLSearchParams(fields);
    var token = Lucio.csrfToken();
    body.set('csrf_token', token);
    // The server answers a done change with a redirect (to the list); that is all we need
    // to know, so the redirect is not followed. A lost session answers 401 (JSON).
    fetch(form.getAttribute('action'), {
      method: 'POST', credentials: 'same-origin', body: body, redirect: 'manual',
      headers: { 'Accept': 'application/json', 'X-CSRF-Token': token }
    }).then(function (res) {
      if (res.type === 'opaqueredirect' || (res.status >= 200 && res.status < 400)) {
        // The server queued its toast (flash cookie) with the answer; this page shows it.
        location.replace(itemURL);
        return;
      }
      fail(res.status === 401 ? t('api.signed_out') : '');
    }, function () { fail(t('js.unknown')); });
    function fail(why) {
      Array.prototype.forEach.call(buttons, function (b) { b.disabled = false; });
      Lucio.toast(t('item.js.failed'), 'danger', why);
    }
  }

  // ---- copy, with the page's own words
  function copy(button) {
    var text = button.getAttribute('data-item-copy');
    var label = button.querySelector('.txt');
    Lucio.copy(text).then(function (ok) {
      if (!label) { Lucio.toast(t(ok ? 'item.js.copied' : 'item.js.copy_failed'), ok ? 'success' : 'warning', ok ? text : ''); return; }
      if (button._itemLabel == null) button._itemLabel = label.textContent;
      label.textContent = t(ok ? 'item.js.copied' : 'item.js.copy_failed');
      clearTimeout(button._itemTimer);
      button._itemTimer = setTimeout(function () { label.textContent = button._itemLabel; button._itemLabel = null; }, 2000);
      if (!ok) {
        var input = doc.getElementById('item-short-url');
        if (input && input.value === text) { input.focus(); input.select(); }
      }
    });
  }

  // ---- photo
  function showPhoto(link) {
    var dialog = doc.getElementById('photo-dialog');
    var img = dialog && dialog.querySelector('[data-photo-full]');
    if (!img) return false;
    img.src = link.getAttribute('href');
    Lucio.dialog.open(dialog);
    return true;
  }

  doc.addEventListener('click', function (e) {
    var el;
    if ((el = closest(e.target, '[data-item-move]'))) { e.preventDefault(); move(); return; }
    if ((el = closest(e.target, 'button[data-item-status]'))) {
      if (el.disabled) return;
      e.preventDefault();
      setStatus(el);
      return;
    }
    if ((el = closest(e.target, '[data-item-copy]'))) { e.preventDefault(); copy(el); return; }
    if ((el = closest(e.target, 'a[data-lightbox]'))) {
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      if (showPhoto(el)) e.preventDefault();
    }
  });

  doc.addEventListener('submit', function (e) {
    var form = e.target;
    if (!form || !form.hasAttribute('data-item-lifecycle') || e.defaultPrevented) return;
    e.preventDefault();
    lifecycle(form);
  });
})();
