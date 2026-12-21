// The print dialog for a label service (label_dialog.html), and the
// "solis:print-labels" event every page uses to open it:
//
//   document.dispatchEvent(new CustomEvent('solis:print-labels', {detail: {ids: [3, 4]}}))
//
// When a print has ended (every job done, unconfirmed, failed or given up on)
// it fires "solis:labels-printed" {ids, statuses} on document, so a page can
// show the items' new "Last printed".
//
// Solis does not know what a label looks like: the label service draws it.
// This dialog sends the choices made here (items, note, style, printer, copies)
// to Solis, shows the bitmap the service returned, and after Print follows the
// print jobs until the service says how they ended.
//
// Rules that shape the code (lucio's):
//   - A print is never repeated by this script. Every print is a press of the
//     button. When it is unclear whether a request arrived, the next press
//     reuses the same request id, which the service prints only once.
//   - "unconfirmed" is not a failure: the label has very likely printed. After
//     an unconfirmed, lost or still-running job the Print button stays off
//     until the person ticks "I looked: it did not print".
//   - Closing the dialog does not stop watching a print: its end is reported
//     in a toast.
(function () {
  'use strict';
  if (window.SolisLabels) return; // the template was included twice
  var doc = document;
  var L = window.Lucio;
  var S = window.Solis;
  var t = function () { return S ? S.t.apply(null, arguments) : arguments[0]; };

  var dialog = doc.getElementById('label-dialog');
  var usable = !!(dialog && typeof dialog.showModal === 'function');

  var api = window.SolisLabels = {
    // Timings in ms; a test may shorten them from the console.
    timing: { preview: 400, poll: 1000, slowAfter: 90 * 1000, slowPoll: 5000, giveUp: 10 * 60 * 1000, misses: 5, unsureFor: 9 * 60 * 1000 },
    open: open
  };

  // ------------------------------------------------------------------ the event

  doc.addEventListener('solis:print-labels', function (e) {
    var d = e.detail || {};
    var ids = (d.ids || d.items || []).map(Number).filter(function (n) { return n > 0; });
    if (!ids.length) return;
    if (!usable) {
      if (L) L.toast(t('labels.off'), 'info', t('labels.off_body'));
      return;
    }
    open(ids);
  });

  // Older markup: <button data-print-label="<id>"> on an item.
  doc.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('[data-print-label]');
    if (!b) return;
    e.preventDefault();
    doc.dispatchEvent(new CustomEvent('solis:print-labels', { detail: { ids: [Number(b.getAttribute('data-print-label'))] } }));
  });

  if (!usable) return;

  // ------------------------------------------------------------------ elements and state

  var $ = function (id) { return doc.getElementById(id); };
  var el = {
    title: $('label-dialog-title'), paper: $('label-paper'), sheet: $('label-sheet'),
    placeholder: $('label-placeholder'), size: $('label-size'), pager: $('label-pager'),
    page: $('label-page'), prev: $('label-prev'), next: $('label-next'), onPage: $('label-on-page'),
    warnings: $('label-warnings'), warningList: $('label-warning-list'),
    targetGroup: $('label-target-group'), target: $('label-target'),
    styleGroup: $('label-style-group'), style: $('label-style'), noteGroup: $('label-note-group'),
    note: $('label-note'), noteHint: $('label-note-hint'), copies: $('label-copies'), copiesHelp: $('label-copies-help'),
    printer: $('label-printer'), status: $('label-status'), print: $('label-print'), printText: $('label-print-text')
  };

  var state = {
    items: [], key: '',
    service: null,       // the chosen target's describe answer (service part)
    online: false,
    noteTouched: false,
    pages: [], entries: [], pageIndex: 0,
    previewSeq: 0, previewTimer: null, previewOk: false,
    overLimit: false,
    sending: false,
    requestId: null,     // kept only while the outcome of a print is unclear
    unsureAt: 0,         // when that unclear answer came
    notice: null,        // a message that is not about a run (preview, describe, print refusal)
    blocked: false       // signed out: nothing more can be done here
  };
  // The last print: survives closing the dialog, so its end can be reported
  // and the guard still holds when the dialog opens again for the same items.
  var run = null;

  function keyOf(ids) { return ids.join(','); }

  // call talks to Solis and always resolves to {ok, ...}.
  function call(method, path, body) {
    return L.api(method, path, body).then(function (data) {
      return data && typeof data === 'object' ? data : { ok: false, error: { kind: 'bad_answer' } };
    }, function (e) {
      if (e.status === 401 || (e.data && e.data.code === 'session')) return { ok: false, error: { kind: 'session' } };
      if (e.status === 0) return { ok: false, error: { kind: 'unreachable' } };
      if (e.data && e.data.error && typeof e.data.error === 'object') return e.data; // "invalid" comes as HTTP 400
      return { ok: false, error: { kind: 'bad_answer' } };
    });
  }

  function failureText(error) {
    if (error.kind === 'refused') {
      var specific = 'labels.err.' + error.code;
      return t(t(specific) !== specific ? specific : 'labels.err.refused', error.message || '');
    }
    var key = 'labels.err.' + error.kind;
    if (t(key) !== key) return t(key);
    return error.message || t('labels.err.bad_answer');
  }

  function h(tag, attrs) {
    var args = Array.prototype.slice.call(arguments, 2);
    return L.h.apply(null, [tag, attrs || {}].concat(args));
  }

  function fillSelect(select, options, chosen) {
    select.textContent = '';
    options.forEach(function (o) {
      select.appendChild(h('option', { value: o.id, text: o.name || o.id, selected: o.id === chosen ? 'selected' : null }));
    });
    if (chosen != null) select.value = chosen;
  }

  // ------------------------------------------------------------------ opening

  function open(ids) {
    var key = keyOf(ids);
    state.items = ids;
    state.key = key;
    state.noteTouched = false;
    state.requestId = null;
    state.unsureAt = 0;
    state.notice = null;
    state.sending = false;
    state.blocked = false;
    state.overLimit = false;
    state.previewOk = false;
    state.pageIndex = 0;
    el.note.value = '';
    el.copies.value = 1;
    el.title.textContent = ids.length === 1 ? t('labels.title') : t('labels.title_many', ids.length);
    // A print of other items that has ended is history; one still running,
    // or one of these items that needs a look at the paper, stays.
    if (run && run.key !== key && !inFlight()) run = null;
    if (run) run.background = false;
    clearPreview(t('labels.loading'));
    render();
    L.dialog.open(dialog);
    describe(null, false);
    var first = !el.styleGroup.hidden ? el.style : el.print;
    if (first && !first.disabled) first.focus();
  }

  function describe(targetId, fresh) {
    state.previewOk = false;
    render();
    var q = [];
    if (targetId) q.push('target=' + encodeURIComponent(targetId));
    if (fresh) q.push('fresh=1');
    call('GET', '/admin/labels/describe' + (q.length ? '?' + q.join('&') : '')).then(function (answer) {
      if (!dialog.open) return;
      if (answer.targets) {
        fillSelect(el.target, answer.targets, answer.target);
        el.targetGroup.hidden = answer.targets.length < 2;
      }
      if (!answer.ok) {
        state.service = null;
        state.online = false;
        el.styleGroup.hidden = el.noteGroup.hidden = true;
        showPrinter(null, answer.error);
        clearPreview(t('labels.no_preview'));
        setNotice(answer.error.kind === 'session' ? sessionNotice() : { line: 'bad', text: failureText(answer.error) });
        return;
      }
      state.service = answer.service;
      showService(answer);
      if (state.notice && state.notice.fromDescribe) setNotice(null);
      var max = limits().maxEntries;
      state.overLimit = max > 0 && state.items.length > max;
      if (state.overLimit) {
        clearPreview(t('labels.no_preview'));
        setNotice({ line: 'warn', text: t('labels.over_limit', state.items.length, max), fromDescribe: true });
        return;
      }
      preview();
    });
  }

  function limits() { return (state.service && state.service.limits) || {}; }

  function showService(answer) {
    var service = answer.service;
    var styles = service.styles || [];
    var chosen = (styles.filter(function (s) { return s.default; })[0] || styles[0] || {}).id;
    fillSelect(el.style, styles, chosen);
    el.styleGroup.hidden = styles.length < 2;

    var hasNote = (service.fields || []).some(function (f) { return f.name === 'note'; });
    el.noteGroup.hidden = !hasNote;
    var one = state.items.length === 1;
    el.note.hidden = !one;
    el.noteHint.textContent = one ? t('labels.note_from.' + (answer.note_from || 'public_note')) : t('labels.note_many');

    var maxCopies = limits().maxCopies || 1;
    el.copies.max = maxCopies;
    if (Number(el.copies.value) > maxCopies) el.copies.value = maxCopies;
    el.copiesHelp.textContent = t('labels.copies_max', maxCopies);

    var printer = service.printer || {};
    state.online = !!printer.online;
    showPrinter(printer, null);
    // The printer line now says it is offline (or back): the print's own
    // offline notice would only repeat it.
    if (state.notice && state.notice.offline) setNotice(null);
  }

  // The printer line: "● Online  B21 · T50*15/2R", or an alert when it is off.
  function showPrinter(printer, error) {
    el.printer.textContent = '';
    if (printer && printer.online) {
      var paper = (printer.paper && printer.paper.name) || '';
      el.printer.appendChild(h('p', { class: 'label-printer-line' },
        h('span', { class: 'word s-success' }, h('span', { class: 'dot' }), t('labels.state.online')),
        h('span', { class: 'data', text: printer.model && paper ? t('labels.printer_line', printer.model, paper) : (printer.model || paper) })));
      return;
    }
    var again = h('button', { type: 'button', class: 'btn secondary compact', text: t('labels.check_again') });
    again.addEventListener('click', function () { describe(el.target.value, true); });
    if (printer) {
      el.printer.appendChild(h('div', { class: 'alert s-danger', role: 'status' },
        h('span', { class: 'ico' }, L.icon('danger')),
        h('div', null, h('p', { class: 'a-title', text: t('labels.state.printer_offline') }),
          h('p', { class: 'a-body', text: t('labels.printer_offline') }), h('p', { class: 'label-again' }, again))));
    } else if (error && error.kind !== 'session') {
      el.printer.appendChild(h('p', { class: 'label-again' }, again));
    }
  }

  // ------------------------------------------------------------------ preview

  function order() {
    var note = state.items.length === 1 && state.noteTouched ? el.note.value : null;
    return {
      target: el.target.value,
      style: el.style.value,
      copies: Math.max(1, Math.min(parseInt(el.copies.value, 10) || 1, Number(el.copies.max) || 1)),
      items: state.items.map(function (id) { return note === null ? { id: id } : { id: id, note: note }; })
    };
  }

  function clearPreview(message) {
    state.pages = [];
    state.entries = [];
    el.sheet.hidden = true;
    el.sheet.textContent = '';
    el.placeholder.hidden = false;
    el.placeholder.textContent = message;
    el.size.textContent = '';
    el.pager.hidden = true;
    el.onPage.textContent = '';
    el.warnings.hidden = true;
    el.warningList.textContent = '';
    el.paper.classList.remove('is-stale');
  }

  // changed: the inputs no longer match what was last sent, so the next press
  // of Print is a new request. A guard (look at the paper) stays.
  function changed() {
    state.requestId = null;
    state.unsureAt = 0;
    if (state.notice && state.notice.aboutPrint) setNotice(null);
    if (run && !inFlight() && !run.guard) run = null;
    render();
  }

  function previewSoon() {
    changed();
    el.paper.classList.add('is-stale');
    clearTimeout(state.previewTimer);
    state.previewTimer = setTimeout(preview, api.timing.preview);
  }

  function preview() {
    clearTimeout(state.previewTimer);
    if (!state.service || state.overLimit) return;
    var seq = ++state.previewSeq;
    state.previewOk = false;
    render();
    el.paper.classList.add('is-stale');
    call('POST', '/admin/labels/preview', order()).then(function (answer) {
      if (seq !== state.previewSeq || !dialog.open) return; // a newer preview is on its way
      el.paper.classList.remove('is-stale');
      if (!answer.ok) {
        clearPreview(t('labels.no_preview'));
        setNotice(answer.error.kind === 'session' ? sessionNotice() : { line: 'bad', text: failureText(answer.error), fromDescribe: true });
        return;
      }
      if (state.notice && state.notice.fromDescribe) setNotice(null);
      showRendering(answer);
      state.previewOk = true;
      render();
    });
  }

  function showRendering(answer) {
    state.pages = answer.pages || [];
    state.entries = answer.entries || [];
    state.pageIndex = Math.min(state.pageIndex, Math.max(state.pages.length - 1, 0));
    // The note field starts as what was actually sent for the item.
    if (state.items.length === 1 && !state.noteTouched && state.entries[0]) el.note.value = state.entries[0].note || '';
    showPage();
    showWarnings(answer.warnings || []);
  }

  function showPage() {
    var page = state.pages[state.pageIndex];
    if (!page) { clearPreview(t('labels.no_preview')); return; }
    // Whole-number scaling keeps every printer dot a square of screen pixels;
    // only a screen too narrow for 1:1 gets a smoothed image.
    var room = el.paper.clientWidth - 40;
    var scale = Math.max(1, Math.min(Math.floor(room / page.px[0]), Math.floor(360 / page.px[1])));
    showStickers(page, scale);
    el.placeholder.hidden = true;
    el.size.textContent = t('labels.size', page.mm[0], page.mm[1]);

    var total = state.pages.length;
    el.pager.hidden = total < 2;
    el.page.textContent = t('labels.page', state.pageIndex + 1, total);
    el.prev.disabled = state.pageIndex === 0;
    el.next.disabled = state.pageIndex === total - 1;
    var names = (page.entries || []).map(function (i) { return (state.entries[i] || {}).name; }).filter(Boolean);
    el.onPage.textContent = state.items.length > 1 && names.length ? t('labels.on_page', names.join(', ')) : '';
    el.sheet.setAttribute('aria-label', total > 1 || names.length
      ? t('labels.preview_page', state.pageIndex + 1, total, names.join(', '))
      : t('labels.preview_alt'));
  }

  // How many stickers one page is shown as: the printer's paper says how many
  // labels a cut holds. A style that puts one item on the whole strip (its
  // entriesPerPage is fewer than that) is one piece, and so is a page that
  // does not split evenly.
  function stickersOn(page) {
    var service = state.service || {};
    var printer = service.printer || {};
    var n = (printer.paper && printer.paper.labelsPerPage) || 1;
    var style = (service.styles || []).filter(function (s) { return s.id === page.style; })[0];
    if (style && style.entriesPerPage && style.entriesPerPage < n) return 1;
    return n > 1 && page.px[1] % n === 0 ? n : 1;
  }

  // Each sticker is a white piece on the grey backing, the page's bitmap
  // shifted up inside it. Sizes are in percent of the sticker, so on a narrow
  // screen it shrinks as a whole. (Style set through the CSSOM: allowed by a
  // strict CSP.)
  function showStickers(page, scale) {
    var n = stickersOn(page);
    var w = page.px[0], hgt = page.px[1] / n;
    el.sheet.textContent = '';
    for (var i = 0; i < n; i++) {
      var sticker = h('div', { class: 'label-sticker' });
      sticker.style.maxWidth = (w * scale) + 'px';
      sticker.style.aspectRatio = w + ' / ' + hgt;
      var img = h('img', { alt: '', src: 'data:image/png;base64,' + page.png });
      img.style.height = (n * 100) + '%';
      img.style.top = (-i * 100) + '%';
      sticker.appendChild(img);
      el.sheet.appendChild(sticker);
    }
    el.sheet.hidden = false;
  }

  function showWarnings(warnings) {
    var fieldNames = {};
    ((state.service && state.service.fields) || []).forEach(function (f) { fieldNames[f.name] = f.label; });
    var lines = warnings.map(function (w) {
      var entry = state.entries[w.entry] || {};
      var fkey = 'labels.field.' + w.field;
      var field = t(fkey) !== fkey ? t(fkey) : (fieldNames[w.field] || w.field);
      var key = 'labels.warn.' + w.code;
      if (t(key) === key) return w.message;
      if (w.code === 'unknown_field') return t(key, field);
      if (w.code === 'unknown_style') return t(key, entry.name || '');
      return t(key, entry.name || '', field);
    });
    state.entries.forEach(function (entry) { if (entry.long_link) lines.push(t('labels.warn.long_link', entry.name)); });
    el.warningList.textContent = '';
    lines.forEach(function (line) { el.warningList.appendChild(h('li', { text: line })); });
    el.warnings.hidden = lines.length === 0;
  }

  // ------------------------------------------------------------------ printing

  function newRequestId() {
    if (window.crypto && crypto.randomUUID) return crypto.randomUUID();
    return 'r' + Date.now().toString(36) + Math.random().toString(36).slice(2);
  }

  function inFlight() { return !!run && run.jobs.some(function (j) { return !j.final; }); }

  function print() {
    if (el.print.disabled) return;
    var body = order();
    // An unclear answer older than the service's memory of request ids (10 min)
    // is no longer deduplicated: then it needs a look at the paper first,
    // which the guard has already asked for.
    if (state.requestId && Date.now() - state.unsureAt > api.timing.unsureFor) state.requestId = null;
    state.requestId = state.requestId || newRequestId();
    body.request_id = state.requestId;
    if (run && !inFlight()) run = null;
    state.sending = true;
    setNotice(null);
    render();
    call('POST', '/admin/labels/print', body).then(function (answer) {
      state.sending = false;
      if (!answer.ok) {
        var kind = answer.error.kind;
        var unsure = kind === 'unreachable' || kind === 'bad_answer';
        if (unsure) {
          // The one safe one-click retry: the same request id, which the
          // service prints once however often it arrives.
          if (!state.unsureAt) state.unsureAt = Date.now();
          setNotice({ alert: 'warning', title: t('labels.state.not_sure'), body: t('labels.err.print_unsure'), aboutPrint: true });
        } else {
          state.requestId = null;
          state.unsureAt = 0;
          if (kind === 'session') setNotice(sessionNotice());
          else if (kind === 'offline') {
            setNotice({ alert: 'danger', title: t('labels.state.printer_offline'), body: t('labels.err.offline'), aboutPrint: true, offline: true });
            describe(el.target.value, true);
          } else setNotice({ alert: 'danger', title: t('labels.state.not_printed'), body: failureText(answer.error), aboutPrint: true });
        }
        render();
        return;
      }
      state.requestId = null;
      state.unsureAt = 0;
      if (dialog.open) showRendering(answer);
      watch(el.target.value, answer.jobs || [], body.items.map(function (it) { return it.id; }));
    });
  }

  // watch follows the jobs of one print until each has ended, and only
  // reports: nothing is ever sent to the printer from here.
  function watch(target, jobs, ids) {
    var r = run = {
      key: state.key, target: target, ids: ids || [], started: Date.now(), background: !dialog.open, looked: false, guard: false,
      jobs: jobs.map(function (j, i) { return { id: j.id, page: (j.page != null ? j.page : i), status: j.status || 'queued', progress: j.progress || 0, error: '', final: false, slow: false, misses: 0 }; })
    };
    render();
    r.jobs.forEach(function (job) { setTimeout(function () { look(r, job); }, api.timing.poll); });
    if (!r.jobs.length) finished(r);
  }

  function look(r, job) {
    call('GET', '/admin/labels/job?target=' + encodeURIComponent(r.target) + '&id=' + encodeURIComponent(job.id)).then(function (answer) {
      var age = Date.now() - r.started;
      if (!answer.ok) {
        job.misses++;
        if (job.misses >= api.timing.misses || age > api.timing.giveUp) return end(r, job, 'lost');
        return again(r, job, age);
      }
      job.misses = 0;
      var j = answer.job || {};
      job.progress = j.progress || 0;
      if (j.status === 'done' || j.status === 'unconfirmed') return end(r, job, j.status);
      if (j.status === 'failed') { job.error = j.error || ''; return end(r, job, 'failed'); }
      job.status = j.status === 'printing' ? 'printing' : 'queued';
      if (age > api.timing.giveUp) return end(r, job, 'lost');
      job.slow = age > api.timing.slowAfter;
      update(r);
      again(r, job, age);
    });
  }

  function again(r, job, age) {
    setTimeout(function () { look(r, job); }, age > api.timing.slowAfter ? api.timing.slowPoll : api.timing.poll);
  }

  function end(r, job, status) {
    job.status = status;
    job.final = true;
    job.slow = false;
    if (status === 'unconfirmed' || status === 'lost') r.guard = true;
    if (r.jobs.every(function (j) { return j.final; })) finished(r);
    else update(r);
  }

  function finished(r) {
    // Pages that show "Last printed" refresh it (the server has recorded the
    // print, and put the old value back for a failed page).
    doc.dispatchEvent(new CustomEvent('solis:labels-printed', {
      detail: { ids: r.ids.slice(), statuses: r.jobs.map(function (j) { return j.status; }) }
    }));
    var shown = r === run && dialog.open && !r.background && r.key === state.key;
    if (!shown) {
      // The dialog was closed, or is open for other items: say how it ended.
      var o = outcome(r);
      L.toast(o.title, o.kind, o.toastBody);
      if (r === run && !r.guard && r.key !== state.key) run = null;
      if (r === run && !r.guard && !dialog.open) run = null;
    }
    render();
  }

  function update(r) { if (r === run) render(); }

  // The worst outcome of a run: failed > unconfirmed/lost > still printing > printed.
  function outcome(r) {
    var by = function (s) { return r.jobs.filter(function (j) { return j.status === s; }); };
    var failed = by('failed'), unconfirmed = by('unconfirmed'), lost = by('lost');
    if (failed.length) return { kind: 'danger', title: t('labels.state.failed'), body: t('labels.job.failed', failed[0].error || ''), toastBody: t('labels.job.failed', failed[0].error || '') };
    if (unconfirmed.length) return { kind: 'warning', title: t('labels.state.unconfirmed'), body: t('labels.job.unconfirmed'), toastBody: t('labels.job.unconfirmed') };
    if (lost.length) return { kind: 'warning', title: t('labels.state.unknown'), body: t('labels.job.lost'), toastBody: t('labels.job.lost') };
    return { kind: 'success', title: t('labels.state.printed'), body: '', toastBody: t('labels.bg_printed') };
  }

  // ------------------------------------------------------------------ the status area and the button

  function sessionNotice() {
    state.blocked = true;
    return { alert: 'danger', title: t('labels.state.signed_out'), body: t('labels.err.session') };
  }

  function setNotice(n) { state.notice = n; render(); }

  // What a job looks like in a row: [word class, dot class, word].
  function jobWord(job, many) {
    switch (job.status) {
    case 'done': return ['s-success', 'dot', t('labels.state.printed')];
    case 'unconfirmed': return ['s-warning', 'dot ring', t(many ? 'labels.state.unconfirmed_short' : 'labels.state.unconfirmed')];
    case 'lost': return ['s-warning', 'dot ring', t(many ? 'labels.state.unknown_short' : 'labels.state.unknown')];
    case 'failed': return ['s-danger', 'dot', t('labels.state.failed')];
    case 'printing': return job.slow ? ['s-warning', 'dot half', t('labels.state.still_printing')] : ['s-info', 'dot half', t('labels.state.printing')];
    }
    return ['s-info', 'dot half', t('labels.state.queued')];
  }

  function jobRow(job, many) {
    var w = jobWord(job, many);
    var right = h('span', { class: 'data label-job-data' });
    if (many) right.appendChild(doc.createTextNode(t('labels.job.page', job.page + 1)));
    var progress = h('span', { class: 'label-progress', 'aria-hidden': 'true', 'data-job': job.id });
    if (job.status === 'printing') progress.textContent = (many ? ' · ' : '') + job.progress + ' %';
    right.appendChild(progress);
    return h('div', { class: 'list-row label-job' }, h('span', { class: 'word ' + w[0] }, h('span', { class: w[1] }), w[2]), right);
  }

  function alertBox(kind, title, body, extra) {
    var icon = { warning: 'warning', danger: 'danger', success: 'success', info: 'info' }[kind] || 'info';
    var inner = h('div', null, h('p', { class: 'a-title', text: title }));
    if (body) inner.appendChild(h('p', { class: 'a-body', text: body }));
    (extra || []).forEach(function (x) { if (x) inner.appendChild(x); });
    return h('div', { class: 'alert s-' + kind, role: kind === 'danger' ? 'alert' : 'status' }, h('span', { class: 'ico' }, L.icon(icon)), inner);
  }

  var lastSignature = '';

  // render rebuilds the status area only when what it says changes, so a
  // screen reader hears a change once; progress numbers update in place.
  function render() {
    var r = run && run.key === state.key ? run : (inFlight() ? run : null);
    var sig = JSON.stringify({
      n: state.notice && [state.notice.line, state.notice.alert, state.notice.title, state.notice.text, state.notice.body],
      s: state.sending,
      r: r && [r.key === state.key, r.guard, r.looked, r.jobs.map(function (j) { return j.status + (j.slow ? '!' : ''); })]
    });
    if (sig !== lastSignature) {
      lastSignature = sig;
      el.status.textContent = '';
      if (state.notice) {
        var n = state.notice;
        if (n.line) el.status.appendChild(h('p', { class: 'status-line', 'data-kind': n.line, text: n.text }));
        else el.status.appendChild(alertBox(n.alert, n.title, n.body));
      }
      if (state.sending) {
        el.status.appendChild(h('div', { class: 'list-row label-job' },
          h('span', { class: 'word s-info' }, h('span', { class: 'dot half' }), t('labels.state.sending'))));
      } else if (r) {
        el.status.appendChild(runBlock(r));
      }
    } else if (r) {
      r.jobs.forEach(function (job) {
        var p = el.status.querySelector('.label-progress[data-job="' + job.id + '"]');
        if (p && job.status === 'printing') p.textContent = (r.jobs.length > 1 ? ' · ' : '') + job.progress + ' %';
      });
    }
    button(r);
  }

  function runBlock(r) {
    var many = r.jobs.length > 1;
    var rows = r.jobs.map(function (j) { return jobRow(j, many); });
    var running = r.jobs.some(function (j) { return !j.final; });
    var slow = r.jobs.some(function (j) { return j.slow && !j.final; });
    if (running && !slow) {
      return h.apply(null, ['div', { class: 'label-run' }].concat(rows));
    }
    if (running && slow) {
      return alertBox('warning', t('labels.state.still_printing'), t('labels.job.slow'), [many ? listOf(rows) : null]);
    }
    var o = outcome(r);
    if (o.kind === 'success') return h.apply(null, ['div', { class: 'label-run' }].concat(rows));
    var extra = [many ? listOf(rows) : null];
    if (r.guard) {
      var box = h('input', { type: 'checkbox', 'data-label-looked': '' });
      box.checked = r.looked;
      box.addEventListener('change', function () { r.looked = box.checked; render(); });
      extra.push(h('label', { class: 'check label-looked' }, box, checkBox(), t('labels.looked')));
    }
    return alertBox(o.kind, o.title, o.body, extra);
  }

  // The kit checkbox's box (partials' "check-box"), drawn here.
  function checkBox() {
    var NS = 'http://www.w3.org/2000/svg';
    var svg = doc.createElementNS(NS, 'svg');
    svg.setAttribute('viewBox', '0 0 12 12');
    svg.setAttribute('aria-hidden', 'true');
    var path = doc.createElementNS(NS, 'path');
    path.setAttribute('d', 'M2.5 6.2l2.3 2.3 4.7-5');
    svg.appendChild(path);
    return h('span', { class: 'box' }, svg);
  }

  function listOf(rows) { return h.apply(null, ['div', { class: 'label-run' }].concat(rows)); }

  function button(r) {
    var guarded = r && r.key === state.key && r.guard && !r.looked;
    var running = inFlight();
    el.print.disabled = state.blocked || state.sending || running || guarded || state.overLimit ||
      !state.previewOk || !state.service || !state.online;
    var ended = r && r.key === state.key && !running && r.jobs.every(function (j) { return j.final; }) &&
      !r.jobs.some(function (j) { return j.status === 'failed'; });
    el.printText.textContent = ended ? t('labels.print_again') : t('labels.print');
  }

  // ------------------------------------------------------------------ wiring

  el.target.addEventListener('change', function () {
    changed();
    clearPreview(t('labels.loading'));
    describe(el.target.value, false);
  });
  el.style.addEventListener('change', previewSoon);
  el.note.addEventListener('input', function () { state.noteTouched = true; previewSoon(); });
  // Copies repeat the whole run; the picture of one run stays the same.
  el.copies.addEventListener('input', changed);
  el.prev.addEventListener('click', function () { if (state.pageIndex > 0) { state.pageIndex--; showPage(); } });
  el.next.addEventListener('click', function () { if (state.pageIndex < state.pages.length - 1) { state.pageIndex++; showPage(); } });
  el.print.addEventListener('click', print);

  // While a print is being sent or watched, a stray click on the scrim does
  // not close the dialog (the kit closes on it otherwise). Esc and the
  // buttons still do; watching goes on in the background.
  dialog.addEventListener('click', function (e) {
    if (e.target !== dialog || !(state.sending || inFlight())) return;
    var b = dialog.getBoundingClientRect();
    if (e.clientX < b.left || e.clientX > b.right || e.clientY < b.top || e.clientY > b.bottom) e.stopPropagation();
  });
  dialog.addEventListener('close', function () {
    clearTimeout(state.previewTimer);
    state.previewSeq++;
    if (run) {
      if (inFlight()) run.background = true;
      else if (!run.guard) run = null;
    }
  });
})();
