// Tags page: the edit dialog. [data-tag-edit] (data-id name description tag-color, and
// data-default for the Default Room tag) fills #tag-dialog; #tag-dialog[data-open-on-load]
// opens it for ?edit=<id>. The stored colour stays editable, shown as an 8px swatch.
(function () {
  'use strict';

  var doc = document;
  var dialog = doc.getElementById('tag-dialog');
  if (!dialog) return;
  function $(sel, root) { return (root || doc).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || doc).querySelectorAll(sel)); }
  function closest(el, sel) { return el && el.closest ? el.closest(sel) : null; }

  var form = $('[data-tag-form]', dialog);
  var name = $('#tag-name', dialog);
  var lock = $('[data-name-lock]', dialog);
  var desc = $('#tag-desc', dialog);
  var color = $('#tag-color', dialog);
  var preview = $('[data-color-preview]', dialog);

  function paint() {
    var v = color.value;
    if (/^#[0-9a-fA-F]{6}$/.test(v)) preview.style.setProperty('--sw', v); else preview.style.removeProperty('--sw');
  }
  // setColor(hex): pick the list colour, or add the stored one as "Current · #hex" when it
  // is not on the list (older tags keep their colour until it is changed here).
  function setColor(hex) {
    $$('option[data-other]', color).forEach(function (o) { o.parentNode.removeChild(o); });
    var want = String(hex || '').toLowerCase();
    var match = $$('option', color).filter(function (o) { return o.value.toLowerCase() === want; })[0];
    if (!match && hex) {
      match = doc.createElement('option');
      match.value = hex;
      match.textContent = (color.getAttribute('data-other-label') || '') + ' · ' + hex;
      match.setAttribute('data-other', '');
      color.insertBefore(match, color.firstChild);
    }
    if (match) color.value = match.value;
    paint();
  }

  function open(btn) {
    form.reset();
    form.action = '/admin/tags/edit/' + btn.getAttribute('data-id');
    name.value = btn.getAttribute('data-name') || '';
    desc.value = btn.getAttribute('data-description') || '';
    var isDefault = btn.hasAttribute('data-default');
    name.readOnly = isDefault;
    lock.hidden = !isDefault;
    setColor(btn.getAttribute('data-tag-color') || '');
    window.Lucio.dialog.open(dialog);
    (isDefault ? desc : name).focus();
  }

  doc.addEventListener('click', function (e) {
    var btn = closest(e.target, '[data-tag-edit]');
    if (btn) { e.preventDefault(); open(btn); }
  });
  color.addEventListener('change', paint);

  function init() {
    var id = dialog.getAttribute('data-open-on-load');
    if (!id) return;
    var btn = $('[data-tag-edit][data-id="' + id + '"]');
    if (btn) open(btn);
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', init); else init();
})();
