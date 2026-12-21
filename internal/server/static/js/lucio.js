// Lucio web kit: the behaviour that goes with components/web/css. One classic script, one
// global (window.Lucio), no modules and no dependencies, so it loads under a strict
// Content-Security-Policy (script-src 'self') from any of the products.
//
// Most of it works from markup alone:
//   <button data-confirm>                     two-step confirm: first click arms it for 4 s
//   <form data-confirm>                       the same, on the form's submit button
//   <button data-dialog-open="id">            opens <dialog id="id" class="dialog">
//   <button data-dialog-close>                closes the dialog it is in
//   <button data-menu> + <ul class="menu-list" hidden>   inside .menu: a popover menu
//   <div role="tablist"> / <div role="radiogroup">       tabs and segmented controls
//   <button data-sidebar-toggle>              opens the .sidebar drawer on phones
//   <span data-tip="text">                    tooltip on hover and focus
//   <div class="strip" tabindex="0">          uptime strip: arrow keys move the active day
//   <button data-copy="text">                 copies the text and says so
//   <div class="toast"> inside #toasts        server-rendered toasts leave like scripted ones
// and the rest is called: Lucio.api, Lucio.toast, Lucio.copy, Lucio.h, Lucio.fmt.
(function () {
  'use strict';

  var doc = document;
  var SVG_NS = 'http://www.w3.org/2000/svg';

  // ------------------------------------------------------------------ elements

  // h('div', {class: 'row', title: '…', on: {click: fn}, data: {id: 1}, text: '…'}, child, 'text', …)
  function h(tag, props) {
    var el = doc.createElement(tag), k;
    props = props || {};
    for (k in props) {
      if (!Object.prototype.hasOwnProperty.call(props, k)) continue;
      var v = props[k];
      if (v == null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k === 'text') el.textContent = v;
      else if (k === 'on') { for (var ev in v) if (Object.prototype.hasOwnProperty.call(v, ev)) el.addEventListener(ev, v[ev]); }
      else if (k === 'data') { for (var d in v) if (Object.prototype.hasOwnProperty.call(v, d)) el.dataset[d] = v[d]; }
      else if (k in el && k !== 'list' && k !== 'form') el[k] = v;
      else el.setAttribute(k, v === true ? '' : v);
    }
    for (var i = 2; i < arguments.length; i++) append(el, arguments[i]);
    return el;
  }
  function append(el, kid) {
    if (kid == null || kid === false) return;
    if (Array.isArray(kid)) { for (var i = 0; i < kid.length; i++) append(el, kid[i]); return; }
    el.appendChild(typeof kid === 'string' || typeof kid === 'number' ? doc.createTextNode(String(kid)) : kid);
  }

  // The few line icons the kit itself draws (16 grid, 1.5 stroke, as the design system draws them).
  var ICONS = {
    success: ['circle:8,8,6.25', 'M5.3 8.2l1.8 1.8 3.6-3.8'],
    warning: ['M8 2.2l6.2 11H1.8z', 'M8 6.5v3', 'M8 11.4v.1'],
    danger: ['circle:8,8,6.25', 'M8 4.8v3.6', 'M8 10.9v.1'],
    info: ['circle:8,8,6.25', 'M8 7.2v4', 'M8 4.9v.1'],
    neutral: ['M2.5 3h11v3h-11z', 'M3 6v6.5h10V6', 'M6.5 8.8h3'],
    close: ['M3.5 3.5l9 9M12.5 3.5l-9 9']
  };
  function icon(name) {
    var svg = doc.createElementNS(SVG_NS, 'svg');
    svg.setAttribute('viewBox', '0 0 16 16');
    svg.setAttribute('aria-hidden', 'true');
    var parts = ICONS[name] || [];
    for (var i = 0; i < parts.length; i++) {
      var node;
      if (parts[i].indexOf('circle:') === 0) {
        var c = parts[i].slice(7).split(',');
        node = doc.createElementNS(SVG_NS, 'circle');
        node.setAttribute('cx', c[0]); node.setAttribute('cy', c[1]); node.setAttribute('r', c[2]);
      } else {
        node = doc.createElementNS(SVG_NS, 'path');
        node.setAttribute('d', parts[i]);
      }
      svg.appendChild(node);
    }
    return svg;
  }

  function closest(target, selector) {
    return target && target.closest ? target.closest(selector) : null;
  }

  // ------------------------------------------------------------------ requests

  // A refusal keeps its status and whatever the server said about it (code, field, …).
  function ApiError(status, data) {
    data = data || {};
    this.name = 'ApiError';
    this.message = data.error || ('The server answered ' + status + '.');
    this.status = status;
    this.code = data.code || null;
    this.data = data;
    if (Error.captureStackTrace) Error.captureStackTrace(this, ApiError);
  }
  ApiError.prototype = Object.create(Error.prototype);
  ApiError.prototype.constructor = ApiError;

  function csrfToken() {
    var meta = doc.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute('content') || '' : '';
  }

  // api('POST', '/api/items', {name: '…'}) resolves to the JSON answer (null for 204) and
  // rejects with an ApiError. JSON in and out, same-origin cookies, and the page's CSRF
  // token (from <meta name="csrf-token">) on anything that is not a GET.
  function api(method, path, body) {
    method = (method || 'GET').toUpperCase();
    var headers = { 'Accept': 'application/json' };
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    var token = csrfToken();
    if (token && method !== 'GET' && method !== 'HEAD') headers['X-CSRF-Token'] = token;
    return fetch(path, {
      method: method, headers: headers, credentials: 'same-origin',
      body: body === undefined ? undefined : JSON.stringify(body)
    }).then(function (res) {
      var isJSON = (res.headers.get('Content-Type') || '').indexOf('json') !== -1;
      if (res.status === 401) throw new ApiError(401, { error: 'Signed out. Reload the page to sign in again.', code: 'session' });
      if (res.status === 204) return null;
      if (!isJSON) {
        // A sign-in page in place of JSON means the session ended on the way.
        if (res.ok && (res.redirected || (res.headers.get('Content-Type') || '').indexOf('html') !== -1)) {
          throw new ApiError(401, { error: 'Signed out. Reload the page to sign in again.', code: 'session' });
        }
        if (!res.ok) throw new ApiError(res.status, { error: res.statusText });
        return null;
      }
      return res.json().catch(function () { return null; }).then(function (data) {
        if (!res.ok) throw new ApiError(res.status, data || { error: res.statusText });
        return data;
      });
    }, function () {
      throw new ApiError(0, { error: 'The server did not answer. Check the connection.', code: 'unreachable' });
    });
  }

  // ------------------------------------------------------------------ small helpers

  function debounce(fn, ms) {
    var timer = null;
    return function () {
      var self = this, args = arguments;
      clearTimeout(timer);
      timer = setTimeout(function () { fn.apply(self, args); }, ms);
    };
  }

  // The text of a button lives in a .txt span so an icon beside it survives a label change.
  function labelOf(button) {
    var txt = button.querySelector('.txt');
    if (txt) return txt;
    txt = doc.createElement('span');
    txt.className = 'txt';
    var nodes = Array.prototype.slice.call(button.childNodes);
    var placed = false;
    for (var i = 0; i < nodes.length; i++) {
      if (nodes[i].nodeType === 3 && nodes[i].nodeValue.trim()) {
        if (!placed) { button.insertBefore(txt, nodes[i]); placed = true; }
        txt.appendChild(nodes[i]);
      }
    }
    if (!placed) button.appendChild(txt);
    txt.textContent = txt.textContent.trim();
    return txt;
  }

  function flash(button, text, ms) {
    if (!button) return;
    var txt = labelOf(button);
    if (button._lucioLabel == null) button._lucioLabel = txt.textContent;
    txt.textContent = text;
    clearTimeout(button._lucioFlash);
    button._lucioFlash = setTimeout(function () { txt.textContent = button._lucioLabel; button._lucioLabel = null; }, ms || 2000);
  }

  // copy(text, button) puts text on the clipboard and says so on the button. Resolves to
  // true or false; where the clipboard is not available it falls back to a selection.
  function copy(text, button) {
    function done(ok) { flash(button, ok ? 'Copied' : 'Select and copy'); return ok; }
    function fallback() {
      var area = h('textarea', { class: 'visually-hidden', value: text, readOnly: true });
      doc.body.appendChild(area);
      area.select();
      var ok = false;
      try { ok = doc.execCommand('copy'); } catch (e) {}
      doc.body.removeChild(area);
      return ok;
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text).then(function () { return done(true); }, function () { return done(fallback()); });
    }
    return Promise.resolve(done(fallback()));
  }

  // status(el, 'Saved', 'ok' | 'warn' | 'bad') writes a .status-line; no kind means plain.
  function status(el, text, kind) {
    if (!el) return;
    el.textContent = text || '';
    if (kind) el.setAttribute('data-kind', kind); else el.removeAttribute('data-kind');
  }

  // ------------------------------------------------------------------ two-step confirm

  // The first click arms the button: it becomes a danger button reading "Sure?" with a
  // seconds counter, and a second click within 4 s goes through. Otherwise it reverts.
  var ARM_SECONDS = 4;

  function disarm(button) {
    var s = button._lucioArmed;
    if (!s) return;
    clearTimeout(s.timer); clearInterval(s.tick);
    button.className = s.className;
    s.txt.textContent = s.label;
    if (s.count.parentNode) s.count.parentNode.removeChild(s.count);
    button._lucioArmed = null;
  }

  function arm(button) {
    var txt = labelOf(button);
    var count = h('span', { class: 'count', text: ARM_SECONDS + 's' });
    var state = { className: button.className, txt: txt, label: txt.textContent, count: count, left: ARM_SECONDS };
    button._lucioArmed = state;
    button.classList.remove('primary', 'secondary', 'ghost');
    button.classList.add('danger', 'armed');
    button.setAttribute('aria-live', 'polite');
    txt.textContent = button.getAttribute('data-confirm') || 'Sure?';
    button.appendChild(count);
    state.tick = setInterval(function () { state.left -= 1; count.textContent = Math.max(state.left, 0) + 's'; }, 1000);
    state.timer = setTimeout(function () { disarm(button); }, ARM_SECONDS * 1000);
  }

  // Capture phase, so the button's own handlers and the form never see the first click.
  doc.addEventListener('click', function (e) {
    var button = closest(e.target, 'button[data-confirm], a[data-confirm]');
    if (!button || button.disabled) return;
    if (button._lucioArmed) {
      disarm(button);
      if (button.form) button.form._lucioConfirmed = true;
      return;                                    // the second click goes through
    }
    e.preventDefault();
    e.stopPropagation();
    arm(button);
  }, true);

  // <form data-confirm="Delete it?"> arms its submit button instead of asking in a dialog.
  doc.addEventListener('submit', function (e) {
    var form = e.target;
    if (!form || !form.hasAttribute || !form.hasAttribute('data-confirm')) return;
    if (form._lucioConfirmed) { form._lucioConfirmed = false; return; }
    var button = e.submitter || form.querySelector('button[type="submit"], button:not([type])');
    if (!button) return;
    e.preventDefault();
    if (!button.hasAttribute('data-confirm')) button.setAttribute('data-confirm', form.getAttribute('data-confirm') || '');
    if (!button._lucioArmed) arm(button);
  }, true);

  // confirmable(button, action, 'Sure?') for a button made in script: action runs on the second click.
  function confirmable(button, action, question) {
    button.setAttribute('data-confirm', question || '');
    button.addEventListener('click', function (e) { action(e); });
    return button;
  }

  // ------------------------------------------------------------------ toast

  var TOAST_MS = 4000;

  function toastHost() {
    var host = doc.getElementById('toasts');
    if (!host) {
      host = h('div', { id: 'toasts', 'aria-live': 'polite' });
      doc.body.appendChild(host);
    }
    return host;
  }

  function dismissToast(el) {
    if (!el || el._lucioLeaving) return;
    el._lucioLeaving = true;
    clearTimeout(el._lucioTimer);
    el.classList.add('leaving');
    setTimeout(function () { if (el.parentNode) el.parentNode.removeChild(el); }, 260);
  }

  // Success, info, warning and neutral toasts leave after 4 s, pausing while hovered or
  // focused; a danger toast stays until dismissed.
  function watchToast(el) {
    if (el._lucioWatched) return;
    el._lucioWatched = true;
    if (el.classList.contains('s-danger')) return;
    function start() { clearTimeout(el._lucioTimer); el._lucioTimer = setTimeout(function () { dismissToast(el); }, TOAST_MS); }
    function pause() { clearTimeout(el._lucioTimer); }
    el.addEventListener('pointerenter', pause);
    el.addEventListener('pointerleave', start);
    el.addEventListener('focusin', pause);
    el.addEventListener('focusout', start);
    start();
  }

  // toast('Link copied', 'success', 'luci.ooo/k9 is on the clipboard.')
  // kind: success | info | warning | danger | neutral.
  function toast(title, kind, body) {
    kind = ICONS[kind] && kind !== 'close' ? kind : 'neutral';
    var close = h('button', { class: 'x', type: 'button', 'aria-label': 'Dismiss' }, icon('close'));
    var el = h('div', { class: 'toast s-' + kind, role: kind === 'danger' ? 'alert' : 'status' },
      h('span', { class: 'ico' }, icon(kind)),
      h('div', {}, h('p', { class: 'a-title', text: title }), body ? h('p', { class: 't-body', text: body }) : null),
      close);
    close.addEventListener('click', function () { dismissToast(el); });
    toastHost().appendChild(el);
    watchToast(el);
    return el;
  }

  // ------------------------------------------------------------------ dialog

  function dialogOf(ref) { return typeof ref === 'string' ? doc.getElementById(ref) : ref; }
  function openDialog(ref) {
    var d = dialogOf(ref);
    if (d && !d.open && d.showModal) d.showModal();
    return d;
  }
  function closeDialog(ref) {
    var d = dialogOf(ref);
    if (d && d.open) d.close();
    return d;
  }

  // ------------------------------------------------------------------ menu

  function menuParts(button) {
    var wrap = closest(button, '.menu');
    return { wrap: wrap, list: wrap ? wrap.querySelector('.menu-list') : null };
  }
  function closeMenus(except) {
    var open = doc.querySelectorAll('[data-menu][aria-expanded="true"]');
    for (var i = 0; i < open.length; i++) {
      if (open[i] === except) continue;
      open[i].setAttribute('aria-expanded', 'false');
      var list = menuParts(open[i]).list;
      if (list) list.hidden = true;
    }
  }
  function menuItems(list) {
    return Array.prototype.slice.call(list.querySelectorAll('.menu-item:not([disabled])'));
  }
  function toggleMenu(button, focusFirst) {
    var list = menuParts(button).list;
    if (!list) return;
    var opening = button.getAttribute('aria-expanded') !== 'true';
    closeMenus(button);
    button.setAttribute('aria-expanded', opening ? 'true' : 'false');
    list.hidden = !opening;
    if (opening && focusFirst) { var items = menuItems(list); if (items[0]) items[0].focus(); }
  }

  // ------------------------------------------------------------------ tabs and segmented controls

  function selectTab(tab) {
    var list = closest(tab, '[role="tablist"]');
    if (!list) return;
    var tabs = list.querySelectorAll('[role="tab"]');
    for (var i = 0; i < tabs.length; i++) {
      var on = tabs[i] === tab;
      tabs[i].setAttribute('aria-selected', on ? 'true' : 'false');
      tabs[i].tabIndex = on ? 0 : -1;
      var panel = doc.getElementById(tabs[i].getAttribute('aria-controls') || '');
      if (panel) panel.hidden = !on;
    }
    fire(list, 'lucio:change', { value: tab.getAttribute('data-value') || tab.id });
  }

  function selectRadio(radio) {
    var group = closest(radio, '[role="radiogroup"]');
    if (!group) return;
    var radios = group.querySelectorAll('[role="radio"]');
    for (var i = 0; i < radios.length; i++) {
      var on = radios[i] === radio;
      radios[i].setAttribute('aria-checked', on ? 'true' : 'false');
      radios[i].tabIndex = on ? 0 : -1;
    }
    // A hidden input inside the group carries the value in a form post.
    var input = group.querySelector('input[type="hidden"]');
    var value = radio.getAttribute('data-value');
    if (value == null) value = radio.textContent.trim();
    if (input) input.value = value;
    fire(group, 'lucio:change', { value: value });
  }

  function fire(el, name, detail) {
    try { el.dispatchEvent(new CustomEvent(name, { bubbles: true, detail: detail })); } catch (e) {}
  }

  // Roving focus: the group is one tab stop, the arrow keys move inside it.
  function rove(e, groupSelector, itemSelector, select) {
    var item = closest(e.target, itemSelector);
    var group = item && closest(item, groupSelector);
    if (!group) return false;
    var items = Array.prototype.slice.call(group.querySelectorAll(itemSelector)).filter(function (x) { return !x.disabled; });
    var i = items.indexOf(item), next;
    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') next = (i + 1) % items.length;
    else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') next = (i - 1 + items.length) % items.length;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = items.length - 1;
    else return false;
    e.preventDefault();
    items[next].focus();
    if (select) items[next].click();
    return true;
  }

  function initRoving(root) {
    var groups = (root || doc).querySelectorAll('[role="tablist"], [role="radiogroup"]');
    for (var g = 0; g < groups.length; g++) {
      var tab = groups[g].getAttribute('role') === 'tablist';
      var items = groups[g].querySelectorAll(tab ? '[role="tab"]' : '[role="radio"]');
      var attr = tab ? 'aria-selected' : 'aria-checked', any = false, i;
      for (i = 0; i < items.length; i++) if (items[i].getAttribute(attr) === 'true') any = true;
      for (i = 0; i < items.length; i++) {
        var on = items[i].getAttribute(attr) === 'true' || (!any && i === 0);
        items[i].tabIndex = on ? 0 : -1;
        if (tab) {
          var panel = doc.getElementById(items[i].getAttribute('aria-controls') || '');
          if (panel) panel.hidden = items[i].getAttribute(attr) !== 'true';
        }
      }
    }
  }

  // ------------------------------------------------------------------ sidebar drawer

  function sidebarOpen(open) {
    var sidebar = doc.querySelector('.sidebar');
    if (!sidebar) return;
    sidebar.classList.toggle('open', open);
    var toggles = doc.querySelectorAll('[data-sidebar-toggle]');
    for (var i = 0; i < toggles.length; i++) toggles[i].setAttribute('aria-expanded', open ? 'true' : 'false');
    if (open) { var first = sidebar.querySelector('a, button'); if (first) first.focus(); }
  }
  function sidebarIsOpen() {
    var sidebar = doc.querySelector('.sidebar');
    return !!sidebar && sidebar.classList.contains('open');
  }

  // ------------------------------------------------------------------ tooltip and uptime strip

  var tipEl = null;
  function showTip(target, text) {
    if (!text) return hideTip();
    if (!tipEl) { tipEl = h('div', { class: 'tip', role: 'tooltip' }); doc.body.appendChild(tipEl); }
    tipEl.textContent = text;
    tipEl.hidden = false;
    var r = target.getBoundingClientRect();
    var half = tipEl.offsetWidth / 2 + 8;
    var x = Math.min(Math.max(r.left + r.width / 2, half), window.innerWidth - half);
    tipEl.style.left = x + 'px';
    tipEl.style.top = r.top + 'px';
  }
  function hideTip() { if (tipEl) tipEl.hidden = true; }

  function stripDays(strip) { return Array.prototype.slice.call(strip.querySelectorAll('.d')); }
  function stripSet(strip, i) {
    var days = stripDays(strip);
    if (!days.length) return;
    i = Math.min(Math.max(i, 0), days.length - 1);
    for (var k = 0; k < days.length; k++) days[k].classList.toggle('focus', k === i);
    strip._lucioActive = i;
    showTip(days[i], days[i].getAttribute('data-tip'));
  }
  function stripActive(strip) {
    var n = stripDays(strip).length;
    return typeof strip._lucioActive === 'number' ? strip._lucioActive : n - 1;      // today
  }

  // ------------------------------------------------------------------ formats

  // 1 234 567 s -> "14d 6h"; under a day "5h 12m"; under an hour "12m".
  function duration(seconds) {
    var s = Math.max(0, Math.floor(seconds));
    var d = Math.floor(s / 86400), hh = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
    if (d > 0) return d + 'd ' + hh + 'h';
    if (hh > 0) return hh + 'h ' + m + 'm';
    return m + 'm';
  }
  // Uptime: floored to two decimals, "100%" only from 99.995, "—" for no data.
  function pct(p) {
    if (p === null || p === undefined || isNaN(p)) return '\u2014';
    if (p >= 99.995) return '100%';
    return (Math.floor(p * 100) / 100).toFixed(2) + '%';
  }
  function formatter(options) {
    var f = null;
    return function (date) {
      if (!f) f = new Intl.DateTimeFormat(undefined, options);
      return f.format(date instanceof Date ? date : new Date(date));
    };
  }
  var fmt = {
    duration: duration,
    pct: pct,
    day: formatter({ month: 'short', day: 'numeric' }),
    time: formatter({ hour: '2-digit', minute: '2-digit' }),
    dateTime: formatter({ month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
  };

  // ------------------------------------------------------------------ wiring

  doc.addEventListener('click', function (e) {
    var t = e.target, el;

    if ((el = closest(t, '[data-dialog-open]'))) { openDialog(el.getAttribute('data-dialog-open')); return; }
    if ((el = closest(t, '[data-dialog-close]'))) { closeDialog(closest(el, 'dialog')); return; }
    if (t && t.nodeName === 'DIALOG' && t.open) {          // a click on the scrim, outside the panel
      var r = t.getBoundingClientRect();
      if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) t.close();
      return;
    }

    if ((el = closest(t, '[data-menu]'))) { toggleMenu(el, e.detail === 0); return; }
    if (!closest(t, '.menu-list') || closest(t, '.menu-item')) closeMenus(null);

    if ((el = closest(t, '[role="tab"]'))) selectTab(el);
    if ((el = closest(t, '[role="radio"]')) && closest(el, '[role="radiogroup"]')) selectRadio(el);

    if ((el = closest(t, '[data-sidebar-toggle]'))) { sidebarOpen(!sidebarIsOpen()); return; }
    if (closest(t, '.sidebar-backdrop') || closest(t, '.sidebar .nav a')) sidebarOpen(false);

    if ((el = closest(t, '[data-copy]'))) copy(el.getAttribute('data-copy'), el);
    if ((el = closest(t, '.toast .x'))) dismissToast(closest(el, '.toast'));
  });

  doc.addEventListener('keydown', function (e) {
    var t = e.target;
    if (e.key === 'Escape') {
      var openMenu = doc.querySelector('[data-menu][aria-expanded="true"]');
      if (openMenu) { closeMenus(null); openMenu.focus(); return; }
      if (sidebarIsOpen()) { sidebarOpen(false); var toggle = doc.querySelector('[data-sidebar-toggle]'); if (toggle) toggle.focus(); }
      hideTip();
      return;
    }
    if (rove(e, '[role="tablist"]', '[role="tab"]', true)) return;
    if (rove(e, '[role="radiogroup"]', '[role="radio"]', true)) return;
    if (rove(e, '.menu-list', '.menu-item', false)) return;
    var menuButton = closest(t, '[data-menu]');
    if (menuButton && e.key === 'ArrowDown') {
      e.preventDefault();
      if (menuButton.getAttribute('aria-expanded') !== 'true') toggleMenu(menuButton, true);
      else { var items = menuItems(menuParts(menuButton).list); if (items[0]) items[0].focus(); }
      return;
    }
    if (t && t.classList && t.classList.contains('strip')) {
      var i = stripActive(t), n = stripDays(t).length;
      var next = { ArrowLeft: i - 1, ArrowRight: i + 1, Home: 0, End: n - 1 }[e.key];
      if (next === undefined) return;
      e.preventDefault();
      stripSet(t, next);
    }
  });

  doc.addEventListener('pointerover', function (e) {
    var el = closest(e.target, '[data-tip]');
    if (el) showTip(el, el.getAttribute('data-tip'));
  });
  doc.addEventListener('pointerout', function (e) {
    if (!closest(e.target, '[data-tip]')) return;
    var active = doc.activeElement;
    if (active && active.classList && active.classList.contains('strip')) stripSet(active, stripActive(active));
    else hideTip();
  });
  doc.addEventListener('focusin', function (e) {
    var t = e.target;
    if (t && t.classList && t.classList.contains('strip')) { stripSet(t, stripActive(t)); return; }
    var el = closest(t, '[data-tip]');
    if (el) showTip(el, el.getAttribute('data-tip'));
  });
  doc.addEventListener('focusout', function (e) {
    var t = e.target;
    if (t && t.classList && t.classList.contains('strip')) {
      var days = stripDays(t);
      for (var k = 0; k < days.length; k++) days[k].classList.remove('focus');
    }
    hideTip();
  });
  window.addEventListener('scroll', hideTip, { passive: true });

  function init(root) {
    initRoving(root);
    var lists = (root || doc).querySelectorAll('.menu-list');
    for (var i = 0; i < lists.length; i++) {
      var button = lists[i].parentNode.querySelector('[data-menu]');
      if (button && button.getAttribute('aria-expanded') !== 'true') { lists[i].hidden = true; button.setAttribute('aria-expanded', 'false'); }
    }
    var toasts = (root || doc).querySelectorAll('#toasts .toast, .toasts .toast');
    for (var t = 0; t < toasts.length; t++) watchToast(toasts[t]);
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', function () { init(doc); });
  else init(doc);

  window.Lucio = {
    h: h, icon: icon,
    api: api, ApiError: ApiError, csrfToken: csrfToken,
    copy: copy, status: status, debounce: debounce,
    confirmable: confirmable,
    toast: toast, dismissToast: dismissToast,
    dialog: { open: openDialog, close: closeDialog },
    sidebar: { open: function () { sidebarOpen(true); }, close: function () { sidebarOpen(false); } },
    tip: { show: showTip, hide: hideTip },
    fmt: fmt,
    init: init          // call again on markup added later (new tab lists, menus, toasts)
  };
})();
