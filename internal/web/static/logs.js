// Logs page: live router log in a table, filtered by the search box.
// Loaded before app.js, whose live() loop refreshes window.M5_FEEDS just
// after every router poll.
(function () {
  'use strict';
  var q = '', sent = '', seq = 0, wrap, body, timer;
  function $(id) { return document.getElementById(id); }
  function api(text) { return '/api/logs?q=' + encodeURIComponent(text); }
  function headH() { return wrap.querySelector('thead').offsetHeight; }
  function viewTop() { return wrap.getBoundingClientRect().top + headH(); }
  function row(l) {
    var tr = document.createElement('tr');
    tr.setAttribute('data-id', l.id);
    if (l.level) { tr.className = 'lv-' + l.level; }
    [[l.time, 'lg-t'], [l.topics, 'lg-tp'], [l.message, 'lg-msg']].forEach(function (c) {
      var td = document.createElement('td');
      td.className = c[1];
      td.textContent = c[0];
      tr.appendChild(td);
    });
    return tr;
  }
  // first row not hidden under the sticky header, and its offset
  function anchor() {
    var top = viewTop(), rows = body.rows;
    for (var i = 0; i < rows.length; i++) {
      var r = rows[i].getBoundingClientRect();
      if (r.bottom > top) { return { id: rows[i].getAttribute('data-id'), off: r.top - top }; }
    }
    return null;
  }
  function find(id) {
    var rows = body.rows;
    for (var i = 0; i < rows.length; i++) { if (rows[i].getAttribute('data-id') === id) { return rows[i]; } }
    return null;
  }
  function render(d, jump) {
    wrap = $('logs-wrap'); body = $('logs-body');
    $('logs-banner').hidden = true;
    // follow the newest line unless the user scrolled up to read older ones
    var bottom = jump || wrap.scrollTop + wrap.clientHeight >= wrap.scrollHeight - 4;
    var a = bottom ? null : anchor();
    var f = document.createDocumentFragment();
    d.logs.forEach(function (l) { f.appendChild(row(l)); });
    body.replaceChildren(f);
    var e = $('logs-empty');
    e.hidden = d.logs.length > 0;
    e.textContent = q ? 'No matching logs' : 'No logs';
    $('logs-count').textContent = q ? d.logs.length + ' / ' + d.total : String(d.total);
    if (bottom) { wrap.scrollTop = wrap.scrollHeight; return; }
    var t = a && find(a.id);
    if (t) { wrap.scrollTop += t.getBoundingClientRect().top - viewTop() - a.off; }
  }
  function fail(e) {
    $('logs-msg').textContent = e && e.status === 502 ? 'router unreachable' : (e && e.message) || 'error';
    $('logs-banner').hidden = false;
  }
  function feedURL() { sent = q; return api(q); }
  // drop a periodic response made for a search text that has changed since
  function onData(d) { if (sent === q) { render(d, false); } }
  function search() {
    var my = ++seq;
    fetch(api(q), { credentials: 'same-origin' }).then(function (r) {
      if (r.status === 401) { window.location = '/login'; }
      if (!r.ok) { var x = new Error('HTTP ' + r.status); x.status = r.status; throw x; }
      return r.json();
    }).then(function (d) { if (my === seq) { render(d, true); } }).catch(function (e) { if (my === seq) { fail(e); } });
  }
  document.addEventListener('input', function (ev) {
    if (ev.target.id !== 'logs-search') { return; }
    clearTimeout(timer);
    timer = setTimeout(function () {
      var v = ev.target.value.trim();
      if (v !== q) { q = v; search(); }
    }, 300);
  });
  window.M5_FEEDS = [[feedURL, onData, fail]];
})();
