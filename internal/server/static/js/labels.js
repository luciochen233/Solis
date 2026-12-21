// Print dialog for a label service (label_dialog.html).
//
// Solis does not know what a label looks like: the label service draws it.
// This dialog sends the choices made here (which items, note, style, printer)
// to Solis, shows the bitmap the service returned for them, and after Print
// follows the print jobs until the service says how they ended.
//
// Two rules shape the code:
//   - A print is never repeated by this script. Every press of Print is the
//     person's own; when it is unclear whether a request arrived, the next
//     press reuses the same request id, which the service prints only once.
//   - "unconfirmed" is not a failure: the label has very likely printed.
(function () {
    var dialog = document.getElementById('label-dialog');
    if (!dialog || typeof dialog.showModal !== 'function') return;

    var text = JSON.parse(document.getElementById('label-text').textContent);
    var $ = function (id) { return document.getElementById(id); };
    var el = {
        title: $('label-dialog-title'), paper: $('label-paper'), sheet: $('label-sheet'),
        placeholder: $('label-placeholder'), size: $('label-size'), pager: $('label-pager'),
        page: $('label-page'), prev: $('label-prev'), next: $('label-next'), onPage: $('label-on-page'),
        warnings: $('label-warnings'), targetGroup: $('label-target-group'), target: $('label-target'),
        styleGroup: $('label-style-group'), style: $('label-style'), noteGroup: $('label-note-group'),
        note: $('label-note'), noteHint: $('label-note-hint'), copies: $('label-copies'),
        printer: $('label-printer'), status: $('label-status'), print: $('label-print')
    };

    var PREVIEW_DELAY = 400;    // ms after the last change before asking for a new preview
    var POLL_EVERY = 1000;      // ms between looks at a print job
    var POLL_FOR = 90 * 1000;   // ms after which the dialog stops watching a job

    // What is being printed and what the service last said about it.
    var state = {
        items: [],          // item ids, in print order
        service: null,      // the chosen target's describe answer
        noteTouched: false, // the note field was edited, so it overrides the item's own
        pages: [], entries: [], pageIndex: 0,
        previewSeq: 0, previewTimer: null,
        requestId: null,    // kept until the service has clearly answered this print
        printStatus: false, // the status lines are about a print, not about the preview
        watching: 0         // print jobs still being followed
    };

    function say(key, values) {
        return (text[key] || key).replace(/\{(\w+)\}/g, function (_, name) {
            return values && values[name] != null ? values[name] : '';
        });
    }

    function csrf() {
        var meta = document.querySelector('meta[name="csrf-token"]');
        return meta ? meta.getAttribute('content') : '';
    }

    // call talks to Solis and always resolves to {ok, ...}. A sign-in page in
    // place of JSON means the session ended; a network failure is reported as
    // "unreachable", like a label service that does not answer.
    function call(method, path, body) {
        var options = { method: method, headers: { 'Accept': 'application/json' }, credentials: 'same-origin' };
        if (body) {
            options.headers['Content-Type'] = 'application/json';
            options.headers['X-CSRF-Token'] = csrf();
            options.body = JSON.stringify(body);
        }
        return fetch(path, options).then(function (response) {
            var type = response.headers.get('Content-Type') || '';
            if (type.indexOf('application/json') !== 0) return { ok: false, error: { kind: 'session' } };
            return response.json();
        }).catch(function () {
            return { ok: false, error: { kind: 'unreachable' } };
        });
    }

    function failureText(error) {
        if (error.kind === 'refused') {
            var specific = 'err_' + error.code;
            return say(text[specific] ? specific : 'err_refused', { message: error.message });
        }
        if (text['err_' + error.kind]) return say('err_' + error.kind);
        return error.message || say('err_bad_answer');
    }

    // Status lines are either about getting a preview or about a print. News
    // of a print stays until the next print or a changed input; a preview
    // that works again only clears a preview's own complaint.
    function setStatus(lines, aboutPrint) {
        state.printStatus = !!aboutPrint && lines.length > 0;
        el.status.textContent = '';
        lines.forEach(function (line) {
            var p = document.createElement('p');
            p.className = line.tone ? 'is-' + line.tone : '';
            p.textContent = line.text;
            el.status.appendChild(p);
        });
    }

    function fillSelect(select, options, chosen) {
        select.textContent = '';
        options.forEach(function (option) {
            var node = document.createElement('option');
            node.value = option.id;
            node.textContent = option.name || option.id;
            node.selected = option.id === chosen;
            select.appendChild(node);
        });
    }

    // ---- opening and the service's description ----

    function open(itemIds) {
        state.items = itemIds;
        state.noteTouched = false;
        state.requestId = null;
        el.note.value = '';
        el.copies.value = 1;
        el.title.textContent = itemIds.length === 1 ? say('title_one') : say('title_many', { n: itemIds.length });
        setStatus([]);
        clearPreview(say('loading'));
        dialog.showModal();
        describe(null, false);
    }

    function describe(targetId, fresh) {
        el.print.disabled = true;
        var query = [];
        if (targetId) query.push('target=' + encodeURIComponent(targetId));
        if (fresh) query.push('fresh=1');
        call('GET', '/admin/labels/describe' + (query.length ? '?' + query.join('&') : '')).then(function (answer) {
            if (answer.targets) {
                fillSelect(el.target, answer.targets, answer.target);
                el.targetGroup.hidden = answer.targets.length < 2;
            }
            if (!answer.ok) {
                state.service = null;
                el.styleGroup.hidden = el.noteGroup.hidden = true;
                el.printer.textContent = '';
                el.printer.className = 'label-printer';
                clearPreview(say('no_preview'));
                setStatus([{ tone: 'error', text: failureText(answer.error) }]);
                return;
            }
            state.service = answer.service;
            showService(answer);
            if (!state.printStatus) setStatus([]);
            preview();
        });
    }

    function showService(answer) {
        var service = answer.service;
        var styles = service.styles || [];
        var chosen = (styles.filter(function (s) { return s.default; })[0] || styles[0] || {}).id;
        fillSelect(el.style, styles, chosen);
        el.styleGroup.hidden = styles.length < 2;

        var hasNote = (service.fields || []).some(function (f) { return f.name === 'note'; });
        el.noteGroup.hidden = !hasNote;
        el.note.hidden = state.items.length !== 1;
        el.noteHint.textContent = state.items.length === 1 ? say('note_from_' + answer.note_from) : say('note_many');

        var maxCopies = (service.limits && service.limits.maxCopies) || 1;
        el.copies.max = maxCopies;
        if (Number(el.copies.value) > maxCopies) el.copies.value = maxCopies;

        var printer = service.printer || {};
        el.printer.textContent = '';
        el.printer.className = 'label-printer' + (printer.online ? '' : ' is-offline');
        var line = document.createElement('div');
        line.textContent = printer.online
            ? say('printer_line', { model: printer.model || '', paper: (printer.paper && printer.paper.name) || '' })
            : say('printer_offline');
        el.printer.appendChild(line);
        if (!printer.online) {
            var again = document.createElement('button');
            again.type = 'button';
            again.className = 'btn btn-secondary';
            again.textContent = say('check_again');
            again.addEventListener('click', function () { describe(el.target.value, true); });
            el.printer.appendChild(again);
        }
    }

    // ---- preview ----

    function order() {
        var note = state.items.length === 1 && state.noteTouched ? el.note.value : null;
        return {
            target: el.target.value,
            style: el.style.value,
            copies: Math.max(1, parseInt(el.copies.value, 10) || 1),
            items: state.items.map(function (id) {
                return note === null ? { id: id } : { id: id, note: note };
            })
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
        el.warnings.textContent = '';
    }

    // changed: the inputs no longer match what was last sent, so the next
    // press of Print is a new request, not a repeat of the last one.
    function changed() {
        state.requestId = null;
        if (state.watching) return;
        el.print.textContent = say('print');
        if (state.printStatus) setStatus([]);
    }

    function previewSoon() {
        changed();
        el.paper.classList.add('is-stale');
        clearTimeout(state.previewTimer);
        state.previewTimer = setTimeout(preview, PREVIEW_DELAY);
    }

    function preview() {
        clearTimeout(state.previewTimer);
        if (!state.service) return;
        var seq = ++state.previewSeq;
        el.paper.classList.add('is-stale');
        call('POST', '/admin/labels/preview', order()).then(function (answer) {
            if (seq !== state.previewSeq || !dialog.open) return; // a newer preview is on its way
            el.paper.classList.remove('is-stale');
            if (!answer.ok) {
                clearPreview(say('no_preview'));
                el.print.disabled = true;
                setStatus([{ tone: 'error', text: failureText(answer.error) }]);
                return;
            }
            if (!state.printStatus) setStatus([]);
            showRendering(answer);
            el.print.disabled = state.watching > 0;
        });
    }

    function showRendering(answer) {
        state.pages = answer.pages || [];
        state.entries = answer.entries || [];
        state.pageIndex = Math.min(state.pageIndex, Math.max(state.pages.length - 1, 0));
        // The note field starts as what was actually sent for the item.
        if (state.items.length === 1 && !state.noteTouched && state.entries[0]) {
            el.note.value = state.entries[0].note || '';
        }
        showPage();
        showWarnings(answer.warnings || []);
    }

    function showPage() {
        var page = state.pages[state.pageIndex];
        if (!page) {
            clearPreview(say('no_preview'));
            return;
        }
        // Whole-number scaling keeps every printer dot a square of screen
        // pixels; only a screen too narrow for 1:1 gets a smoothed image.
        var room = el.paper.clientWidth - 40;
        var scale = Math.max(1, Math.min(Math.floor(room / page.px[0]), Math.floor(360 / page.px[1])));
        showStickers(page, scale);
        el.placeholder.hidden = true;
        el.size.textContent = say('size', { w: page.mm[0], h: page.mm[1] });

        el.pager.hidden = state.pages.length < 2;
        el.page.textContent = say('page', { n: state.pageIndex + 1, total: state.pages.length });
        el.prev.disabled = state.pageIndex === 0;
        el.next.disabled = state.pageIndex === state.pages.length - 1;
        var names = (page.entries || []).map(function (i) { return (state.entries[i] || {}).name; }).filter(Boolean);
        el.onPage.textContent = state.items.length > 1 && names.length ? say('on_page', { names: names.join(', ') }) : '';
    }

    // How many stickers one page is shown as: the printer's paper says how many
    // labels a cut holds. A style that puts one item on the whole strip (its
    // entriesPerPage is fewer than that, e.g. "Big label") is one piece, and so
    // is a page that does not split evenly.
    function stickersOn(page) {
        var service = state.service || {};
        var printer = service.printer || {};
        var n = (printer.paper && printer.paper.labelsPerPage) || 1;
        var style = (service.styles || []).filter(function (s) { return s.id === page.style; })[0];
        if (style && style.entriesPerPage && style.entriesPerPage < n) return 1;
        return n > 1 && page.px[1] % n === 0 ? n : 1;
    }

    // Each sticker is a white box on the grey backing, the page's bitmap shifted
    // up inside it, so the sticker edges show even on a white screen. Sizes are
    // in percent of the sticker: on a narrow screen it shrinks as a whole.
    function showStickers(page, scale) {
        var n = stickersOn(page);
        var w = page.px[0], h = page.px[1] / n;
        el.sheet.textContent = '';
        for (var i = 0; i < n; i++) {
            var sticker = document.createElement('div');
            sticker.className = 'label-sticker';
            sticker.style.maxWidth = (w * scale) + 'px';
            sticker.style.aspectRatio = w + ' / ' + h;
            var img = document.createElement('img');
            img.alt = '';
            img.src = 'data:image/png;base64,' + page.png;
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
            var values = { item: entry.name || '', field: text['field_' + w.field] || fieldNames[w.field] || w.field };
            return text['warn_' + w.code] ? say('warn_' + w.code, values) : w.message;
        });
        state.entries.forEach(function (entry) {
            if (entry.long_link) lines.push(say('warn_long_link', { item: entry.name }));
        });
        el.warnings.textContent = '';
        lines.forEach(function (line) {
            var li = document.createElement('li');
            li.textContent = line;
            el.warnings.appendChild(li);
        });
    }

    // ---- printing ----

    function newRequestId() {
        if (window.crypto && crypto.randomUUID) return crypto.randomUUID();
        return 'r' + Date.now().toString(36) + Math.random().toString(36).slice(2);
    }

    function print() {
        var body = order();
        state.requestId = state.requestId || newRequestId();
        body.request_id = state.requestId;
        el.print.disabled = true;
        setStatus([{ text: say('job_sending') }], true);
        call('POST', '/admin/labels/print', body).then(function (answer) {
            if (!answer.ok) {
                var unsure = answer.error.kind === 'unreachable' || answer.error.kind === 'bad_answer';
                // Only an unclear outcome keeps the request id, so that the
                // next press cannot print a second copy of this one.
                if (!unsure) state.requestId = null;
                setStatus([{ tone: 'error', text: unsure ? say('err_print_unsure') : failureText(answer.error) }], true);
                el.print.disabled = false;
                if (answer.error.kind === 'offline') describe(el.target.value, true);
                return;
            }
            state.requestId = null;
            showRendering(answer);
            watch(el.target.value, answer.jobs || []);
        });
    }

    // watch follows the jobs of one print until each has ended, and only
    // reports: whatever happens, nothing is sent to the printer from here.
    function watch(target, jobs) {
        var lines = jobs.map(function () { return { text: say('job_queued') }; });
        var started = Date.now();
        state.watching = jobs.length;

        function show() {
            setStatus(lines.map(function (line, i) {
                var prefix = jobs.length > 1 ? say('job_page', { n: i + 1 }) : '';
                return { tone: line.tone, text: prefix + line.text };
            }), true);
        }
        function finish(i, line) {
            lines[i] = line;
            show();
            state.watching--;
            if (state.watching === 0) {
                el.print.textContent = say('print_again');
                el.print.disabled = false;
            }
        }
        function look(i, misses) {
            if (!dialog.open) { state.watching = 0; return; }
            call('GET', '/admin/labels/job?target=' + encodeURIComponent(target) + '&id=' + encodeURIComponent(jobs[i].id)).then(function (answer) {
                var late = Date.now() - started > POLL_FOR;
                if (!answer.ok) {
                    if (late || misses >= 5) return finish(i, { tone: 'warn', text: say('job_lost') });
                    return setTimeout(function () { look(i, misses + 1); }, POLL_EVERY);
                }
                var job = answer.job;
                switch (job.status) {
                case 'done': return finish(i, { tone: 'ok', text: say('job_done') });
                case 'unconfirmed': return finish(i, { tone: 'warn', text: say('job_unconfirmed') });
                case 'failed': return finish(i, { tone: 'error', text: say('job_failed', { error: job.error || '' }) });
                }
                if (late) return finish(i, { tone: 'warn', text: say('job_slow') });
                lines[i] = { text: job.status === 'printing' ? say('job_printing', { n: job.progress || 0 }) : say('job_queued') };
                show();
                setTimeout(function () { look(i, 0); }, POLL_EVERY);
            });
        }

        show();
        if (!jobs.length) { el.print.disabled = false; return; }
        jobs.forEach(function (_, i) { setTimeout(function () { look(i, 0); }, POLL_EVERY); });
    }

    // ---- wiring ----

    el.target.addEventListener('change', function () {
        changed();
        clearPreview(say('loading'));
        describe(el.target.value, false);
    });
    el.style.addEventListener('change', previewSoon);
    el.note.addEventListener('input', function () { state.noteTouched = true; previewSoon(); });
    // Copies repeat the whole run; the picture of one run stays the same.
    el.copies.addEventListener('input', changed);
    el.prev.addEventListener('click', function () { state.pageIndex--; showPage(); });
    el.next.addEventListener('click', function () { state.pageIndex++; showPage(); });
    el.print.addEventListener('click', print);
    dialog.addEventListener('click', function (e) {
        // A click on the backdrop lands on the dialog element itself, outside its box.
        var box = dialog.getBoundingClientRect();
        var outside = e.target === dialog &&
            (e.clientX < box.left || e.clientX > box.right || e.clientY < box.top || e.clientY > box.bottom);
        if (outside || e.target.closest('[data-label-close]')) dialog.close();
    });
    dialog.addEventListener('close', function () {
        clearTimeout(state.previewTimer);
        state.previewSeq++;
        state.pageIndex = 0;
        el.print.textContent = say('print');
    });

    // The item page's button.
    document.querySelectorAll('[data-print-label]').forEach(function (button) {
        button.addEventListener('click', function () { open([Number(button.getAttribute('data-print-label'))]); });
    });

    // The list: tick items, then print the ticked ones in list order.
    var printSelected = $('label-print-selected');
    if (printSelected) {
        var all = $('label-select-all');
        var count = $('label-selected-count');
        var boxes = function () { return Array.prototype.slice.call(document.querySelectorAll('.label-select')); };
        var ticked = function () { return boxes().filter(function (b) { return b.checked; }); };
        var refresh = function () {
            var n = ticked().length;
            printSelected.disabled = n === 0;
            count.hidden = n === 0;
            count.textContent = say('selected', { n: n });
            all.checked = n > 0 && n === boxes().length;
            all.indeterminate = n > 0 && n < boxes().length;
        };
        all.addEventListener('change', function () {
            boxes().forEach(function (b) { b.checked = all.checked; });
            refresh();
        });
        document.addEventListener('change', function (e) {
            if (e.target.classList && e.target.classList.contains('label-select')) refresh();
        });
        printSelected.addEventListener('click', function () {
            open(ticked().map(function (b) { return Number(b.value); }));
        });
        refresh(); // a reload may bring ticked boxes back
    }

    // The label card on an item's page: hidden when the service cannot draw it.
    Array.prototype.forEach.call(document.querySelectorAll('[data-label-sticker]'), function (img) {
        var card = img.closest('[data-label-card]');
        function failed() { if (card) card.hidden = true; }
        if (img.complete && img.naturalWidth === 0) failed();
        else img.addEventListener('error', failed);
    });
})();
