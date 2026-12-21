// The finder's page (item_public.html). Everything works without this file;
// it only adds:
//   - "Add where I am now": asks the browser for the finder's location when
//     the button is pressed (never on load) and puts it in the form's hidden
//     gps_* fields. The button stays hidden where there is no geolocation.
//   - A sent form disables its button and says "Sending…", so a double tap
//     does not send twice; coming back with the Back button undoes that.
//   - After a post, the thanks line takes focus so a screen reader reads it.
(function () {
  'use strict';

  function attr(el, name) { return el.getAttribute(name) || ''; }

  // ---- location
  var wrap = document.querySelector('[data-found-locate-wrap]');
  if (wrap && navigator.geolocation) {
    wrap.hidden = false;
    var button = wrap.querySelector('[data-found-locate]');
    var label = wrap.querySelector('[data-found-locate-label]');
    var status = wrap.querySelector('[data-found-locate-status]');
    var form = wrap.closest('form');
    var say = function (text, kind) {
      status.textContent = text;
      if (kind) status.setAttribute('data-kind', kind); else status.removeAttribute('data-kind');
    };
    var located = function () {
      label.textContent = attr(button, 'data-done-label');
      button.disabled = true;
      button.setAttribute('aria-pressed', 'true');
      say(attr(button, 'data-located'), 'ok');
    };
    // A form that came back (bad email, a limit, a stale page) still holds
    // the location shared before: say so instead of offering it again.
    var latField = form.querySelector('[data-found-gps="lat"]');
    if (latField && latField.value) located();
    button.addEventListener('click', function () {
      button.disabled = true;
      say(attr(button, 'data-locating'), '');
      navigator.geolocation.getCurrentPosition(function (pos) {
        var set = function (which, value) {
          var input = form.querySelector('[data-found-gps="' + which + '"]');
          if (input) input.value = value;
        };
        set('lat', pos.coords.latitude);
        set('lon', pos.coords.longitude);
        set('accuracy', Math.round(pos.coords.accuracy));
        located();
      }, function () {
        button.disabled = false;
        say(attr(button, 'data-denied'), 'warn');
      }, { enableHighAccuracy: true, timeout: 15000, maximumAge: 0 });
    });
  }

  // ---- one send per tap
  document.addEventListener('submit', function (e) {
    var f = e.target;
    if (!f.matches || !f.matches('form[data-found-form]')) return;
    var submit = f.querySelector('button[type="submit"]');
    if (!submit) return;
    if (submit.disabled) { e.preventDefault(); return; }
    // Disable after the browser has taken the form's data.
    setTimeout(function () {
      submit.setAttribute('data-label', submit.textContent);
      submit.textContent = attr(submit, 'data-sending');
      submit.disabled = true;
    }, 0);
  });

  window.addEventListener('pageshow', function (e) {
    if (!e.persisted) return;
    var buttons = document.querySelectorAll('form[data-found-form] button[type="submit"][data-label]');
    for (var i = 0; i < buttons.length; i++) {
      buttons[i].textContent = buttons[i].getAttribute('data-label');
      buttons[i].removeAttribute('data-label');
      buttons[i].disabled = false;
    }
  });

  // ---- after a post: the field in error first, else the thanks line
  var invalid = document.querySelector('form[data-found-form] [aria-invalid="true"]');
  var focus = document.querySelector('[data-found-focus]');
  if (invalid) {
    invalid.focus();
    invalid.scrollIntoView({ block: 'center' });
  } else if (focus && /[?&]reported=/.test(location.search)) {
    focus.focus({ preventScroll: true });
  }
})();
