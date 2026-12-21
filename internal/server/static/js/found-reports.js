// The owner's Found reports page (found_reports.html). Without this file
// each report shows its time in UTC; with it, the time is local and a
// relative "3 weeks ago" follows. Delete's two-step confirm is lucio.js's
// (data-confirm).
(function () {
  'use strict';

  var lang = document.documentElement.lang || undefined;
  var full = new Intl.DateTimeFormat(lang, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  var rel = typeof Intl.RelativeTimeFormat === 'function' ? new Intl.RelativeTimeFormat(lang, { numeric: 'auto' }) : null;

  function ago(date) {
    if (!rel) return '';
    var s = (date.getTime() - Date.now()) / 1000;
    var steps = [[60, 'second'], [60, 'minute'], [24, 'hour'], [7, 'day'], [4.345, 'week'], [12, 'month'], [Infinity, 'year']];
    for (var i = 0; i < steps.length; i++) {
      if (Math.abs(s) < steps[i][0]) return rel.format(Math.round(s), steps[i][1]);
      s /= steps[i][0];
    }
    return '';
  }

  var times = document.querySelectorAll('time[data-found-time]');
  for (var i = 0; i < times.length; i++) {
    var t = times[i];
    var d = new Date(t.getAttribute('datetime'));
    if (isNaN(d)) continue;
    t.title = t.textContent;                 // the UTC text stays as a tooltip
    t.textContent = full.format(d);
    var a = t.parentNode.querySelector('[data-found-ago]');
    if (a) a.textContent = ago(d);
  }
})();
