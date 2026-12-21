// Theme contract (Lucio brand): data-theme on <html> is "dark" or "light", chosen from the
// saved choice under localStorage "lucio-theme", then prefers-color-scheme, then dark.
// Load it in <head>, before the stylesheet and without defer, so the page never paints in
// the wrong theme. It also drives the toggle: any element with data-theme-set="dark|light"
// (the two buttons of .theme-toggle) saves that choice when clicked.
// A dark-only product does not load this file: it writes data-theme="dark" in its markup.
(function () {
  'use strict';
  var KEY = 'lucio-theme';
  var OLD_KEYS = ['solis-theme', 'glimmer-theme'];   // read once, then removed
  var root = document.documentElement;
  var query = window.matchMedia ? window.matchMedia('(prefers-color-scheme: light)') : null;

  function valid(t) { return t === 'dark' || t === 'light' ? t : null; }

  function saved() {
    try {
      var t = valid(localStorage.getItem(KEY));
      for (var i = 0; i < OLD_KEYS.length; i++) {
        var old = valid(localStorage.getItem(OLD_KEYS[i]));
        if (old && !t) { t = old; localStorage.setItem(KEY, t); }
        if (localStorage.getItem(OLD_KEYS[i]) !== null) localStorage.removeItem(OLD_KEYS[i]);
      }
      return t;
    } catch (e) { return null; }
  }

  function current() { return saved() || (query && query.matches ? 'light' : 'dark'); }

  function mark() {
    var theme = root.getAttribute('data-theme');
    var buttons = document.querySelectorAll('[data-theme-set]');
    for (var i = 0; i < buttons.length; i++) {
      var on = buttons[i].getAttribute('data-theme-set') === theme;
      buttons[i].setAttribute('aria-checked', on ? 'true' : 'false');
      if (buttons[i].getAttribute('role') === 'radio') buttons[i].tabIndex = on ? 0 : -1;
    }
  }

  function apply() {
    var theme = current();
    if (root.getAttribute('data-theme') !== theme) {
      root.setAttribute('data-theme', theme);
      try { document.dispatchEvent(new CustomEvent('lucio:theme', { detail: { theme: theme } })); } catch (e) {}
    }
    mark();
  }

  function set(theme) {
    if (!valid(theme)) return;
    try { localStorage.setItem(KEY, theme); } catch (e) {}
    apply();
  }

  apply();
  if (query) {
    if (query.addEventListener) query.addEventListener('change', apply);
    else if (query.addListener) query.addListener(apply);
  }
  window.addEventListener('storage', function (e) { if (e.key === KEY || e.key === null) apply(); });
  document.addEventListener('DOMContentLoaded', mark);
  document.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('[data-theme-set]');
    if (b) set(b.getAttribute('data-theme-set'));
  });

  // For charts and canvases, which must read data-theme and never the media query alone:
  // LucioTheme.get(), LucioTheme.set('light'), and the "lucio:theme" event on document.
  window.LucioTheme = { get: function () { return root.getAttribute('data-theme'); }, set: set };
})();
