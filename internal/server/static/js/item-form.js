// Item form, new and edit (item_form.html): unsaved-changes bar and leave guard, file checks
// and previews, the public-note counter, "Today", field errors on submit, the custom-field
// check and, on a new item, the catalog picker with its quick-add path. Strings: Solis.t.
(function () {
  'use strict';
  var doc = document;
  var form = doc.getElementById('item-form');
  if (!form) return;
  var S = window.Solis;
  function t() { return S ? S.t.apply(S, arguments) : arguments[0]; }
  function $(sel, root) { return (root || doc).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || doc).querySelectorAll(sel)); }
  function h(tag, attrs, text) {
    var el = doc.createElement(tag);
    for (var k in attrs || {}) if (attrs[k] != null) el.setAttribute(k, attrs[k]);
    if (text != null) el.textContent = text;
    return el;
  }

  // ------------------------------------------------------------------ #birthday target
  function target() {
    if (location.hash !== '#birthday') return;
    var bd = doc.getElementById('birthday');
    if (!bd) return;
    var f = bd.closest('.field');
    if (f) f.classList.add('is-target');
    bd.focus({ preventScroll: true });
    bd.scrollIntoView({ block: 'center' });
  }
  target();
  window.addEventListener('hashchange', target);

  // ------------------------------------------------------------------ dirty state
  var savebar = doc.getElementById('savebar');
  var submitting = false;
  function snapshot() {
    var parts = [];
    $$('input, select, textarea', form).forEach(function (el) {
      if (!el.name || el.name === 'csrf_token') return;
      if (el.type === 'file') parts.push(el.name + '=' + (el.files && el.files.length ? el.files[0].name + el.files[0].size : ''));
      else if (el.type === 'checkbox' || el.type === 'radio') parts.push(el.name + '=' + el.value + ':' + el.checked);
      else parts.push(el.name + '=' + el.value);
    });
    return parts.join('&');
  }
  var initial = snapshot();
  function dirty() { return !submitting && snapshot() !== initial; }
  function syncDirty() {
    var d = dirty();
    form.classList.toggle('is-dirty', d);
    if (savebar) {
      savebar.hidden = !d;
      if (!d) unguard();
    }
  }
  form.addEventListener('input', syncDirty);
  form.addEventListener('change', syncDirty);

  window.addEventListener('beforeunload', function (e) {
    if (dirty()) { e.preventDefault(); e.returnValue = ''; }
  });

  // An in-app link while dirty: the first click points at the save bar, a second one within 4 s leaves.
  var guardTimer = null, guardedHref = null;
  var msg = savebar ? $('[data-savebar-msg]', savebar) : null;
  var msgText = msg ? msg.textContent : '';
  function unguard() {
    clearTimeout(guardTimer); guardTimer = null; guardedHref = null;
    if (savebar) savebar.classList.remove('guard');
    if (msg) msg.textContent = msgText;
  }
  doc.addEventListener('click', function (e) {
    var a = e.target.closest && e.target.closest('a[href]');
    if (!a || !dirty() || e.defaultPrevented || e.metaKey || e.ctrlKey || e.shiftKey || a.target === '_blank') return;
    if (a.getAttribute('href').charAt(0) === '#') return;
    // Cancel is a deliberate leave.
    if (a.closest('.form-head .actions') || a.closest('#savebar')) { submitting = true; return; }
    if (guardedHref === a.href) { submitting = true; unguard(); return; }
    e.preventDefault();
    guardedHref = a.href;
    savebar.hidden = false;
    savebar.classList.add('guard');
    if (msg) msg.textContent = t('assets.formjs.leave');
    var save = $('[data-save]', savebar);
    if (save) save.focus();
    clearTimeout(guardTimer);
    guardTimer = setTimeout(unguard, 4000);
  });

  // ------------------------------------------------------------------ files
  function fmtSize(n) {
    if (n >= 1048576) return (n / 1048576).toFixed(1) + ' MB';
    return Math.max(1, Math.round(n / 1024)) + ' KB';
  }
  function extOf(name) {
    var m = /\.([a-z0-9]{1,8})$/i.exec(name || '');
    return m ? m[1].toUpperCase() : '';
  }
  $$('input[type="file"][data-file]', form).forEach(function (input) {
    var kind = input.getAttribute('data-file');           // photo | receipt
    var info = doc.getElementById(input.id + '-info');
    var err = doc.getElementById(input.id + '-err');
    var undo = $('[data-file-undo="' + input.id + '"]', form);
    var remove = $('[data-remove-file="' + input.id + '"]', form);
    var preview = kind === 'photo' ? doc.getElementById('photo-preview') : null;
    var current = kind === 'photo' ? $('[data-photo-current]', form) : null;
    var accept = (input.getAttribute('accept') || '').split(',').map(function (x) { return x.trim(); });
    var maxMB = Number(input.getAttribute('data-max-mb')) || 0;
    var label = $('label[for="' + input.id + '"] [data-file-label]', form);
    var labelText = label ? label.textContent : '';
    var empty = kind === 'receipt' ? $('[data-receipt-empty]', form) : null;

    function reset() {
      input.value = '';
      if (info) { info.hidden = true; info.textContent = ''; }
      if (undo) undo.hidden = true;
      if (preview) { preview.hidden = true; preview.removeAttribute('src'); }
      if (current) current.hidden = false;
      if (label) label.textContent = labelText;
      if (empty) empty.hidden = false;
    }
    function fail(text) {
      reset();
      if (err) { err.textContent = text; err.hidden = false; }
      var field = input.closest('.file-card');
      if (field) field.classList.add('error');
    }
    input.addEventListener('change', function () {
      if (err) { err.hidden = true; err.textContent = ''; }
      var field = input.closest('.file-card');
      if (field) field.classList.remove('error');
      var file = input.files && input.files[0];
      if (!file) { reset(); syncDirty(); return; }
      if (file.type ? accept.indexOf(file.type) === -1 : true) {
        var type = extOf(file.name) || file.type || '?';
        fail(t(kind === 'photo' ? 'assets.formjs.err_type' : 'assets.formjs.err_type_receipt', type));
        syncDirty();
        return;
      }
      if (maxMB && file.size > maxMB * 1048576) { fail(t('assets.formjs.err_size', maxMB)); syncDirty(); return; }
      if (remove) remove.checked = false;
      if (info) { info.textContent = t('assets.formjs.file_info', file.name, fmtSize(file.size)); info.hidden = false; }
      if (undo) undo.hidden = false;
      if (label) label.textContent = label.getAttribute('data-replace') || label.textContent;
      if (empty) empty.hidden = true;
      if (preview && file.size <= 8 * 1048576 && window.FileReader) {
        var reader = new FileReader();
        reader.onload = function () {
          if (input.files[0] !== file) return;
          preview.src = reader.result;            // a data: URL (the CSP allows data:, not blob:)
          preview.hidden = false;
          if (current) current.hidden = true;
        };
        reader.readAsDataURL(file);
      } else if (preview && info) {
        info.textContent += ' · ' + t('assets.formjs.no_preview');
      }
      syncDirty();
    });
    if (undo) undo.addEventListener('click', function () { reset(); syncDirty(); input.focus(); });
    if (remove) remove.addEventListener('change', function () { if (remove.checked && input.value) reset(); });
  });

  // ------------------------------------------------------------------ public note counter, Today
  var note = doc.getElementById('public_note');
  var counter = $('[data-counter-of="public_note"]', form);
  function count() {
    if (!note || !counter) return;
    var n = Array.from(note.value).length;
    counter.textContent = n + ' / 300';
    var near = n >= 280;
    counter.classList.toggle('near', near);
    if (near) counter.setAttribute('aria-live', 'polite'); else counter.removeAttribute('aria-live');
  }
  if (note) { note.addEventListener('input', count); count(); }

  var today = $('[data-fill-today]', form);
  if (today) today.addEventListener('click', function () {
    var d = new Date();
    var v = d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0');
    var bd = doc.getElementById('birthday');
    bd.value = v;
    bd.dispatchEvent(new Event('input', { bubbles: true }));
  });

  // ------------------------------------------------------------------ custom fields check
  var custom = doc.getElementById('custom_fields');
  var dropped = $('[data-custom-dropped]', form);
  function checkCustom() {
    if (!custom || !dropped) return;
    var bad = [], keys = {}, dup = [];
    custom.value.split('\n').forEach(function (line) {
      var l = line.trim();
      if (!l) return;
      var i = l.indexOf(':');
      var k = i === -1 ? '' : l.slice(0, i).trim(), v = i === -1 ? '' : l.slice(i + 1).trim();
      if (!k || !v) { bad.push(l.length > 24 ? l.slice(0, 24) + '…' : l); return; }
      if (keys[k] && dup.indexOf(k) === -1) dup.push(k);
      keys[k] = true;
    });
    var text = [];
    if (bad.length) text.push(t('assets.formjs.dropped', bad.join(', ')));
    if (dup.length) text.push(t('assets.formjs.duplicate', dup.join(', ')));
    dropped.textContent = text.join(' ');
    dropped.hidden = !text.length;
  }
  if (custom) {
    var tmr = null;
    custom.addEventListener('input', function () { clearTimeout(tmr); tmr = setTimeout(checkCustom, 300); });
    checkCustom();
  }

  // ------------------------------------------------------------------ submit
  function setErr(field, input, text) {
    field.classList.add('error');
    input.setAttribute('aria-invalid', 'true');
    var p = $('.help.err[data-js-err]', field);
    if (!p) {
      p = h('p', { class: 'help err', 'data-js-err': '', id: input.id + '-jserr' });
      field.appendChild(p);
    }
    p.textContent = text;
    input.setAttribute('aria-describedby', p.id);
  }
  function clearErrs() {
    $$('[data-js-err]', form).forEach(function (p) {
      var field = p.closest('.field');
      p.remove();
      if (field && !$('.help.err', field)) field.classList.remove('error');
    });
    $$('[aria-invalid="true"]', form).forEach(function (el) { el.removeAttribute('aria-invalid'); });
  }
  form.addEventListener('submit', function (e) {
    if (submitting) { e.preventDefault(); return; }
    clearErrs();
    var first = null;
    $$('input, select, textarea', form).forEach(function (el) {
      if (el.type === 'hidden' || el.type === 'file' || !el.willValidate || el.checkValidity()) return;
      var field = el.closest('.field');
      if (!field) return;
      var text = el.validity.valueMissing ? t('assets.formjs.required') : el.validationMessage;
      if (el.id === 'name' && el.validity.valueMissing) text = t('assets.formjs.required');
      setErr(field, el, text);
      if (!first) first = el;
    });
    var name = doc.getElementById('name');
    if (name && !name.value.trim() && name !== first) {
      setErr(name.closest('.field'), name, t('assets.formjs.required'));
      first = first || name;
    }
    if (first) {
      e.preventDefault();
      var det = first.closest('details');
      if (det) det.open = true;
      first.focus();
      if (window.Lucio) window.Lucio.toast(t('assets.formjs.fix'), 'danger');
      return;
    }
    submitting = true;
    unguard();
    $$('[data-save]').forEach(function (b) {
      b.setAttribute('aria-disabled', 'true');
      b.textContent = t('assets.formjs.saving');
    });
  });
  // The browser's back/forward cache may bring the page back after a submit.
  window.addEventListener('pageshow', function (e) { if (e.persisted) location.reload(); });

  // ------------------------------------------------------------------ catalog picker (new item)
  var picker = $('[data-catalog-picker]');
  if (!picker) return;
  var data = [];
  try { data = JSON.parse(($('#catalog-data') || {}).textContent || '[]') || []; } catch (err) { data = []; }
  if (!data.length) return;
  picker.hidden = false;

  var state = { cat: null, item: null, brand: null };
  var suggested = '';
  var nameInput = doc.getElementById('name');
  var catField = $('[data-catalog-category]', form);
  var quick = doc.getElementById('quick-add-form');
  var rowsEl = { cat: $('[data-picker-row="cat"]', picker), item: $('[data-picker-row="item"]', picker), brand: $('[data-picker-row="brand"]', picker) };
  var chipsEl = { cat: $('[data-chips="cat"]', picker), item: $('[data-chips="item"]', picker), brand: $('[data-chips="brand"]', picker) };
  var foot = $('[data-picker-foot]', picker);
  var summary = $('[data-picker-summary]', picker);
  var useName = $('[data-use-name]', picker);
  var resetBtn = $('[data-picker-reset]', picker);

  function quickField(name) { return quick.querySelector('input[name="' + name + '"]'); }
  function catById(id) { for (var i = 0; i < data.length; i++) if (data[i].id === id) return data[i]; return null; }
  function itemOf(cat, name) { var its = (cat && cat.items) || []; for (var i = 0; i < its.length; i++) if (its[i].name === name) return its[i]; return null; }

  function chip(label, value, pressed) {
    var b = h('button', { type: 'button', class: 'chip', 'aria-pressed': pressed ? 'true' : 'false', 'data-value': value, tabindex: '-1' }, label);
    return b;
  }
  function fill(row, list, selected) {
    var box = chipsEl[row];
    box.textContent = '';
    list.forEach(function (x) { box.appendChild(chip(x.label, x.value, x.value === selected)); });
    var chips = $$('.chip', box);
    var on = chips.filter(function (c) { return c.getAttribute('aria-pressed') === 'true'; })[0] || chips[0];
    if (on) on.tabIndex = 0;
  }
  function render() {
    fill('cat', data.map(function (c) { return { label: c.name, value: c.id }; }), state.cat && state.cat.id);
    rowsEl.item.hidden = !state.cat;
    if (state.cat) fill('item', state.cat.items.map(function (i) { return { label: i.name, value: i.name }; }), state.item && state.item.name);
    rowsEl.brand.hidden = !state.item;
    if (state.item) fill('brand', (state.item.brands || []).map(function (b) { return { label: b, value: b }; }), state.brand);
    foot.hidden = !state.cat;
    resetBtn.hidden = !state.cat;
    summary.textContent = [state.cat && state.cat.name, state.item && state.item.name, state.brand].filter(Boolean).join(' / ');
    apply();
  }
  function nameFor() {
    if (state.item && state.brand) return state.brand + ' ' + state.item.name;
    if (state.item) return state.item.name;
    return '';
  }
  function apply() {
    // Quick add sends the picks; the server makes the name the same way.
    if (quick) {
      // By name: form.elements.item is the collection's item() method, not the field.
      quickField('category').value = state.cat ? state.cat.id : '';
      quickField('item').value = state.item ? state.item.name : '';
      quickField('brand').value = state.brand || '';
    }
    // The category's tag: tick it when it exists, else the server makes it on save.
    if (catField) catField.value = '';
    if (state.cat) {
      var box = null;
      $$('input[name="tag_ids"]', form).forEach(function (cb) {
        var lbl = cb.closest('label');
        if (lbl && lbl.textContent.trim() === state.cat.name) box = cb;
      });
      if (box) { if (!box.checked) { box.checked = true; box.dispatchEvent(new Event('change', { bubbles: true })); } }
      else if (catField) catField.value = state.cat.id;
    }
    var next = nameFor();
    useName.hidden = true;
    if (next && nameInput) {
      var cur = nameInput.value.trim();
      if (!cur || cur === suggested) {
        nameInput.value = next;
        nameInput.dispatchEvent(new Event('input', { bubbles: true }));
        suggested = next;
      } else if (cur !== next) {
        useName.hidden = false;
        useName.textContent = t('assets.formjs.name_from', next);
      }
    }
    syncDirty();
  }
  function choose(row, value) {
    if (row === 'cat') { var c = catById(value); state = { cat: c === state.cat ? null : c, item: null, brand: null }; }
    else if (row === 'item') { var it = itemOf(state.cat, value); state.item = it === state.item ? null : it; state.brand = null; }
    else if (row === 'brand') { state.brand = value === state.brand ? null : value; }
    render();
    var focusRow = row === 'cat' && state.cat ? 'item' : row === 'item' && state.item ? 'brand' : row;
    var target = $('.chip[tabindex="0"]', chipsEl[focusRow]);
    if (target) target.focus();
  }
  picker.addEventListener('click', function (e) {
    var c = e.target.closest('.chip');
    if (!c) return;
    var row = c.parentNode.getAttribute('data-chips');
    choose(row, c.getAttribute('data-value'));
  });
  // One tab stop per row; arrows move along it.
  picker.addEventListener('keydown', function (e) {
    var c = e.target.closest && e.target.closest('.chip');
    if (!c) return;
    var chips = $$('.chip', c.parentNode), i = chips.indexOf(c), j = -1;
    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') j = Math.min(chips.length - 1, i + 1);
    else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') j = Math.max(0, i - 1);
    else if (e.key === 'Home') j = 0;
    else if (e.key === 'End') j = chips.length - 1;
    if (j === -1) return;
    e.preventDefault();
    chips.forEach(function (x) { x.tabIndex = -1; });
    chips[j].tabIndex = 0;
    chips[j].focus();
  });
  useName.addEventListener('click', function () {
    var next = nameFor();
    if (!next) return;
    nameInput.value = next;
    suggested = next;
    nameInput.dispatchEvent(new Event('input', { bubbles: true }));
    useName.hidden = true;
  });
  resetBtn.addEventListener('click', function () {
    state = { cat: null, item: null, brand: null };
    if (nameInput && nameInput.value.trim() === suggested) { nameInput.value = ''; nameInput.dispatchEvent(new Event('input', { bubbles: true })); }
    suggested = '';
    render();
    var first = $('.chip', chipsEl.cat);
    if (first) first.focus();
  });
  if (quick) quick.addEventListener('submit', function () {
    var loc = doc.getElementById('location_id');
    quickField('location_id').value = loc ? loc.value : '';
    submitting = true;
  });

  // Search across items and brands: "nikon" → "Nikon Cameras", "Nikon Lenses".
  var q = doc.getElementById('picker-q');
  var results = doc.getElementById('picker-results');
  var hits = [], active = -1;
  function index() {
    var out = [];
    data.forEach(function (c) {
      (c.items || []).forEach(function (it) {
        out.push({ cat: c, item: it, brand: null, text: (it.name + ' ' + c.name).toLowerCase(), label: it.name, sub: c.name });
        (it.brands || []).forEach(function (b) {
          out.push({ cat: c, item: it, brand: b, text: (b + ' ' + it.name + ' ' + c.name).toLowerCase(), label: b + ' ' + it.name, sub: c.name });
        });
      });
    });
    return out;
  }
  var all = index();
  function closeResults() { results.hidden = true; q.setAttribute('aria-expanded', 'false'); q.removeAttribute('aria-activedescendant'); active = -1; }
  function showResults() {
    var words = q.value.toLowerCase().split(/\s+/).filter(Boolean);
    results.textContent = '';
    if (!words.length) { closeResults(); return; }
    hits = all.filter(function (x) { return words.every(function (w) { return x.text.indexOf(w) !== -1; }); }).slice(0, 30);
    if (!hits.length) results.appendChild(h('li', { class: 'none', role: 'presentation' }, t('assets.formjs.no_results')));
    hits.forEach(function (x, i) {
      var li = h('li', { class: 'menu-item', role: 'option', id: 'picker-hit-' + i, 'data-i': String(i), 'aria-selected': 'false' });
      li.appendChild(h('span', null, x.label));
      li.appendChild(h('span', { class: 'sub' }, x.sub));
      results.appendChild(li);
    });
    results.hidden = false;
    q.setAttribute('aria-expanded', 'true');
    setActive(hits.length ? 0 : -1);
  }
  function setActive(i) {
    active = i;
    $$('[role="option"]', results).forEach(function (li, k) { li.setAttribute('aria-selected', k === i ? 'true' : 'false'); });
    if (i >= 0) { q.setAttribute('aria-activedescendant', 'picker-hit-' + i); var el = doc.getElementById('picker-hit-' + i); if (el) el.scrollIntoView({ block: 'nearest' }); }
  }
  function pick(i) {
    var x = hits[i];
    if (!x) return;
    state = { cat: x.cat, item: x.item, brand: x.brand };
    q.value = '';
    closeResults();
    render();
  }
  q.addEventListener('input', showResults);
  q.addEventListener('keydown', function (e) {
    if (results.hidden) return;
    if (e.key === 'ArrowDown') { e.preventDefault(); setActive(Math.min(hits.length - 1, active + 1)); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); setActive(Math.max(0, active - 1)); }
    else if (e.key === 'Enter') { e.preventDefault(); if (active >= 0) pick(active); }
    else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); closeResults(); }
  });
  // The picker's own search must never submit the item form.
  q.addEventListener('keydown', function (e) { if (e.key === 'Enter') e.preventDefault(); });
  results.addEventListener('mousedown', function (e) { e.preventDefault(); });
  results.addEventListener('click', function (e) {
    var li = e.target.closest('[role="option"]');
    if (li) pick(Number(li.getAttribute('data-i')));
  });
  q.addEventListener('blur', function () { setTimeout(closeResults, 100); });

  render();
})();
