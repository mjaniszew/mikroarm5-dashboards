// Units: bit rates use 1000-based Kbps/Mbps/Gbps; byte sizes use 1024-based KB/MB/GB/TB.
(function () {
  'use strict';

  function fmtBps(v) {
    var units = ['bps', 'Kbps', 'Mbps', 'Gbps'];
    var i = 0;
    while (v >= 1000 && i < units.length - 1) { v /= 1000; i++; }
    return (i === 0 ? Math.round(v) : v.toFixed(v >= 100 ? 0 : 1)) + ' ' + units[i];
  }

  function fmtBytes(v) {
    var units = ['B', 'KB', 'MB', 'GB', 'TB'];
    var i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return (i === 0 ? Math.round(v) : v.toFixed(v >= 100 ? 0 : 1)) + ' ' + units[i];
  }

  function $(id) { return document.getElementById(id); }
  function setText(id, text) { var el = $(id); if (el) { el.textContent = text; } }

  function getJSON(url) {
    return fetch(url, { credentials: 'same-origin' }).then(function (r) {
      if (r.status === 401) { window.location = '/login'; throw new Error('unauthorized'); }
      if (!r.ok) { throw new Error('HTTP ' + r.status); }
      return r.json();
    });
  }

  function renderDashboard(d) {
    setText('identity', d.identity);
    setText('cpu', d.cpu + '% (' + d.cpuCount + ' cores)');
    setText('mem', d.memory.pct + '% (' + fmtBytes(d.memory.used) + ' / ' + fmtBytes(d.memory.total) + ')');
    setText('disk', d.disk.pct + '% (' + fmtBytes(d.disk.used) + ' / ' + fmtBytes(d.disk.total) + ')');
    setText('temp', d.temperatureC === null ? 'n/a' : d.temperatureC.toFixed(0) + ' °C');
    setText('total-rx', fmtBps(d.totalRxBps));
    var wan = $('wan-section');
    if (wan) {
      if (d.wan) {
        wan.hidden = false;
        setText('wan-rx', fmtBps(d.wan.rxBps));
        setText('wan-tx', fmtBps(d.wan.txBps));
        var txt = d.wan.interfaces.join(', ');
        if (d.wan.unknown.length) { txt += ' (unknown: ' + d.wan.unknown.join(', ') + ')'; }
        setText('wan', txt || '-');
      } else {
        wan.hidden = true;
      }
    }
    setText('device-info', [d.board, 'RouterOS ' + d.version, 'uptime ' + d.uptime].join(' | '));
    var banner = $('stale-banner');
    if (banner) { banner.hidden = !d.stale; setText('stale-msg', d.lastError); }
  }

  function renderInterfaces(list) {
    var body = document.querySelector('#ifaces tbody');
    if (!body) { return; }
    body.textContent = '';
    list.forEach(function (i) {
      var tr = document.createElement('tr');
      [i.name, i.type, fmtBps(i.rxBps), fmtBps(i.txBps), fmtBytes(i.rx30d), fmtBytes(i.tx30d)].forEach(function (t) {
        var td = document.createElement('td');
        td.textContent = t;
        tr.appendChild(td);
      });
      body.appendChild(tr);
    });
  }

  function poll(url, render) {
    function tick() { getJSON(url).then(render).catch(function () {}); }
    tick();
    setInterval(tick, 5000);
  }

  function initSettings() {
    var form = $('settings-form');
    if (!form) { return; }
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      var msg = $('settings-msg');
      fetch('/api/settings', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ wanInterfaces: $('wan-input').value })
      }).then(function (r) {
        if (r.status === 401) { window.location = '/login'; throw new Error('unauthorized'); }
        return r.json().then(function (j) { return { ok: r.ok, body: j }; });
      }).then(function (res) {
        if (!res.ok) { msg.textContent = res.body.error || 'Save failed'; return; }
        $('wan-input').value = res.body.wanInterfaces;
        msg.textContent = 'Saved.' + (res.body.unknown.length ? ' Unknown interfaces: ' + res.body.unknown.join(', ') : '');
      }).catch(function () {});
    });
  }

  var page = document.body.getAttribute('data-page');
  if (page === 'home') { poll('/api/dashboard', renderDashboard); }
  if (page === 'network') { poll('/api/interfaces', renderInterfaces); }
  if (page === 'settings') { initSettings(); }
})();
