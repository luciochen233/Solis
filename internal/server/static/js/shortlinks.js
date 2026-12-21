// Shortlinks page (shortener.html): the new/edit dialog and the kind filter.
// Copy (data-copy), QR (data-qr), menus (data-menu), two-step delete
// (data-confirm) and "Show removed" (data-autosubmit) are the kit's and solis.js's.
(function () {
  'use strict';
  var doc = document;
  var dialog = doc.getElementById('link-dialog');
  if (!dialog) return;

  var form = dialog.querySelector('[data-link-form]');
  var slugInput = doc.getElementById('link-slug');
  var urlInput = doc.getElementById('link-url');
  var swaps = dialog.querySelectorAll('[data-new][data-edit]');

  // mode: "new" or "edit"; texts come from the data-new / data-edit pairs.
  function setMode(mode) {
    for (var i = 0; i < swaps.length; i++) swaps[i].textContent = swaps[i].getAttribute('data-' + mode);
    slugInput.required = mode === 'edit';
  }

  function openNew() {
    form.action = '/admin/shortener/new';
    setMode('new');
    slugInput.value = '';
    urlInput.value = '';
    Lucio.dialog.open(dialog);
    slugInput.focus();
  }

  function openEdit(row) {
    form.action = '/admin/shortener/edit/' + encodeURIComponent(row.getAttribute('data-id'));
    setMode('edit');
    slugInput.value = row.getAttribute('data-slug') || '';
    urlInput.value = row.getAttribute('data-url') || '';
    Lucio.dialog.open(dialog);
    urlInput.focus();
  }

  doc.addEventListener('click', function (e) {
    var t = e.target;
    if (!t || !t.closest) return;
    if (t.closest('[data-link-new]')) { e.preventDefault(); openNew(); return; }
    var edit = t.closest('[data-link-edit]');
    if (edit) {
      e.preventDefault();
      var row = edit.closest('tr[data-id]');
      if (row) openEdit(row);
    }
  });

  // /s/ looks slugs up in lower case, and the server saves them that way:
  // show it while typing, so what is saved is what was seen.
  slugInput.addEventListener('input', function () {
    var lower = slugInput.value.toLowerCase();
    if (lower !== slugInput.value) {
      var at = slugInput.selectionStart;
      slugInput.value = lower;
      try { slugInput.setSelectionRange(at, at); } catch (err) { /* number-like inputs */ }
    }
  });

  // After a refused form the server opens the dialog again (?new=1, ?edit=<id>).
  if (dialog.hasAttribute('data-open-on-load')) {
    Lucio.dialog.open(dialog);
    (slugInput.required ? urlInput : slugInput).focus();
  }

  // Kind filter: All / Items / Redirects, client-side only.
  var filter = doc.querySelector('[data-link-filter]');
  if (filter) {
    filter.hidden = false;
    filter.addEventListener('lucio:change', function (e) {
      var kind = (e.detail && e.detail.value) || 'all';
      var rows = doc.querySelectorAll('tbody tr[data-kind]');
      for (var i = 0; i < rows.length; i++) {
        rows[i].hidden = kind !== 'all' && rows[i].getAttribute('data-kind') !== kind;
      }
    });
  }
})();
