// Units: bit rates use 1000-based Kbps/Mbps/Gbps; byte sizes use 1024-based KB/MB/GB/TB.
(function () {
  'use strict';

  var SVGNS = 'http://www.w3.org/2000/svg';
  var POLL_MS = Math.max(+document.body.getAttribute('data-poll-ms') || 5000, 100); // POLL_INTERVAL
  var POINTS = Math.min(600, Math.max(2, Math.round(120000 / POLL_MS))); // ring buffer: 2 minutes of polls
  var COLORS = { cpu: '#38bdf8', mem: '#34d399', disk: '#fb923c', total: '#a78bfa', totalTx: '#f472b6', rx: '#38bdf8', tx: '#34d399' };

  function scale(v, units, base) {
    var i = 0;
    v = v || 0;
    while (v >= base && i < units.length - 1) { v /= base; i++; }
    return [i === 0 ? String(Math.round(v)) : v.toFixed(v >= 100 ? 0 : v >= 10 ? 1 : 2), units[i]];
  }
  function fmtBps(v) { return scale(v, ['bps', 'Kbps', 'Mbps', 'Gbps'], 1000).join(' '); }
  function fmtBytes(v) { return scale(v, ['B', 'KB', 'MB', 'GB', 'TB'], 1024).join(' '); }

  function $(id) { return document.getElementById(id); }
  function setText(id, text) { var el = $(id); if (el) { el.textContent = text; } }
  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) { e.className = cls; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }
  function svg(tag, attrs) {
    var e = document.createElementNS(SVGNS, tag);
    for (var k in attrs) { if (attrs.hasOwnProperty(k)) { e.setAttribute(k, attrs[k]); } }
    return e;
  }
  // number with small muted unit, e.g. 41.0 <small>Mbps</small>
  function setValUnit(id, v) {
    var e = $(id);
    if (!e) { return; }
    var p = scale(v, ['bps', 'Kbps', 'Mbps', 'Gbps'], 1000);
    e.textContent = p[0] + ' ';
    e.appendChild(el('small', '', p[1]));
  }

  function httpErr(msg, status) { var e = new Error(msg); e.status = status; return e; }
  function check(r) {
    if (r.status === 401) { window.location = '/login'; throw httpErr('unauthorized', 401); }
    return r;
  }
  function getJSON(url, ms) {
    var ac = ms && window.AbortController ? new AbortController() : null;
    if (ac) { setTimeout(function () { ac.abort(); }, ms); }
    return fetch(url, { credentials: 'same-origin', signal: ac ? ac.signal : undefined }).then(check).then(function (r) {
      if (!r.ok) { throw httpErr('HTTP ' + r.status, r.status); }
      return r.json();
    });
  }
  function poll(url, render, ms, onErr) {
    function tick() { getJSON(url).then(render).catch(function (e) { if (onErr) { onErr(e); } }); }
    tick();
    setInterval(tick, ms);
  }
  // Live data: feeds[0] is /api/dashboard, whose nextRefreshMs says when the
  // backend's next router poll lands, so every cycle shows fresh data.
  function live(feeds) {
    function cycle() {
      var next = POLL_MS;
      Promise.all(feeds.map(function (f, i) {
        return getJSON(typeof f[0] === 'function' ? f[0]() : f[0], Math.max(10000, 2 * POLL_MS)).then(function (d) {
          if (!i && d.nextRefreshMs > 0) { next = Math.min(d.nextRefreshMs, 2 * POLL_MS); }
          f[1](d);
        }).catch(function (e) { if (f[2]) { f[2](e); } });
      })).then(function () { setTimeout(cycle, next); });
    }
    cycle();
  }

  function pad(n) { return (n < 10 ? '0' : '') + n; }
  function hms(d) { return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds()); }

  // ---- 270 degree tick gauge ----
  var TICKS = 34;
  function buildGauge(g) {
    var s = g.querySelector('svg');
    var ticks = [];
    for (var i = 0; i < TICKS; i++) {
      var a = (135 + 270 * i / (TICKS - 1)) * Math.PI / 180;
      var c = Math.cos(a), n = Math.sin(a);
      var t = svg('line', {
        x1: (60 + 41 * c).toFixed(2), y1: (60 + 41 * n).toFixed(2),
        x2: (60 + 53 * c).toFixed(2), y2: (60 + 53 * n).toFixed(2),
        stroke: '#1b2740', 'stroke-width': 4, 'stroke-linecap': 'round'
      });
      s.appendChild(t);
      ticks.push(t);
    }
    g.ticks = ticks;
  }
  function setGauge(kind, pct) {
    var g = document.querySelector('.gauge[data-kind="' + kind + '"]');
    if (!g) { return; }
    if (!g.ticks) { buildGauge(g); }
    var on = Math.round(Math.max(0, Math.min(100, pct)) / 100 * TICKS);
    g.ticks.forEach(function (t, i) {
      var lit = i < on;
      t.setAttribute('stroke', lit ? COLORS[kind] : '#1b2740');
      t.setAttribute('opacity', lit ? (0.45 + 0.55 * (i + 1) / Math.max(on, 1)).toFixed(2) : '1');
    });
  }

  // ---- traffic chart ----
  var buf = [];
  function niceMax(v) {
    if (v < 1000) { return 1000; }
    var p = Math.pow(10, Math.floor(Math.log(v) / Math.LN10));
    var steps = [1, 2, 2.5, 4, 5, 8, 10];
    for (var i = 0; i < steps.length; i++) { if (steps[i] * p >= v) { return steps[i] * p; } }
    return 10 * p;
  }
  function pathFor(pts) {
    // smooth curve through points using midpoint quadratic segments
    var d = 'M' + pts[0][0].toFixed(1) + ' ' + pts[0][1].toFixed(1);
    for (var i = 1; i < pts.length; i++) {
      var mx = (pts[i - 1][0] + pts[i][0]) / 2, my = (pts[i - 1][1] + pts[i][1]) / 2;
      d += 'Q' + pts[i - 1][0].toFixed(1) + ' ' + pts[i - 1][1].toFixed(1) + ' ' + mx.toFixed(1) + ' ' + my.toFixed(1);
    }
    var last = pts[pts.length - 1];
    return d + 'L' + last[0].toFixed(1) + ' ' + last[1].toFixed(1);
  }
  function label(s, x, y, anchor, text) {
    var t = svg('text', { x: x, y: y, 'text-anchor': anchor });
    t.textContent = text;
    s.appendChild(t);
  }
  function gradients(s, list) {
    var defs = svg('defs', {});
    list.forEach(function (g) {
      var lg = svg('linearGradient', { id: g[0], x1: 0, y1: 0, x2: 0, y2: 1 });
      lg.appendChild(svg('stop', { offset: '0', 'stop-color': g[1], 'stop-opacity': 0.32 }));
      lg.appendChild(svg('stop', { offset: '1', 'stop-color': g[1], 'stop-opacity': 0.02 }));
      defs.appendChild(lg);
    });
    s.appendChild(defs);
  }
  function yGrid(s, L, xr, T, ih, max, fmt) {
    for (var i = 0; i <= 4; i++) {
      var y = T + ih - ih * i / 4;
      s.appendChild(svg('line', { x1: L, x2: xr, y1: y, y2: y, 'class': 'grid' }));
      label(s, L - 10, y + 4, 'end', fmt(max * i / 4));
    }
  }
  function drawChart() {
    var box = $('chart');
    if (!box) { return; }
    var W = box.clientWidth, H = box.clientHeight;
    if (!W || !H) { return; }
    var L = 78, R = 8, T = 10, B = 26, iw = W - L - R, ih = H - T - B;
    var hasWan = buf.some(function (p) { return p.rx !== null; });
    var max = 0;
    buf.forEach(function (p) { max = Math.max(max, p.total, p.totalTx || 0, p.rx || 0, p.tx || 0); });
    max = niceMax(max * 1.1);
    var s = svg('svg', { viewBox: '0 0 ' + W + ' ' + H, width: W, height: H });
    gradients(s, [['gt', COLORS.total], ['gr', COLORS.rx], ['gx', COLORS.tx]]);
    yGrid(s, L, W - R, T, ih, max, fmtBps);
    var step = iw / (POINTS - 1), off = POINTS - buf.length;
    function X(i) { return L + (i + off) * step; }
    function Y(v) { return T + ih - ih * Math.min(v, max) / max; }
    var lp = Math.max(1, Math.round(30000 / POLL_MS)); // points per 30 s
    var every = step * lp >= 80 ? lp : 2 * lp; // avoid overlapping time labels on narrow screens
    for (var k = POINTS - 1; k >= 0; k -= every) {
      var bi = k - off;
      var x = L + k * step;
      s.appendChild(svg('line', { x1: x, x2: x, y1: T, y2: T + ih, 'class': 'grid' }));
      if (bi >= 0) {
        label(s, x, H - 6, k === POINTS - 1 ? 'end' : 'middle', hms(buf[bi].t));
      }
    }
    function series(key, color, grad, width) {
      if (buf.length < 2) { return; }
      var pts = buf.map(function (p, i) { return [X(i), Y(p[key] || 0)]; });
      var line = pathFor(pts);
      if (grad) {
        s.appendChild(svg('path', { d: line + 'L' + pts[pts.length - 1][0].toFixed(1) + ' ' + (T + ih) + 'L' + pts[0][0].toFixed(1) + ' ' + (T + ih) + 'Z', fill: 'url(#' + grad + ')' }));
      }
      s.appendChild(svg('path', { d: line, fill: 'none', stroke: color, 'stroke-width': width, 'stroke-linejoin': 'round', 'stroke-linecap': 'round' }));
      var lp = pts[pts.length - 1];
      s.appendChild(svg('circle', { cx: lp[0], cy: lp[1], r: 3.5, fill: color }));
    }
    series('total', COLORS.total, hasWan ? null : 'gt', hasWan ? 1.5 : 2);
    series('totalTx', COLORS.totalTx, null, 1.5);
    if (hasWan) {
      series('tx', COLORS.tx, 'gx', 2);
      series('rx', COLORS.rx, 'gr', 2);
    }
    box.textContent = '';
    box.appendChild(s);
  }

  function setBars(d) {
    var w = d.wan;
    if (!w || !$('dl-bar')) { return; }
    var peak = 1;
    buf.forEach(function (p) { peak = Math.max(peak, p.rx || 0, p.tx || 0); });
    [['dl', w.rxBps], ['ul', w.txBps]].forEach(function (b) {
      var pct = Math.round(100 * b[1] / peak);
      $(b[0] + '-bar').style.height = pct + '%';
      setText(b[0] + '-pct', pct + '% of peak');
      setValUnit(b[0] + '-val', b[1]);
    });
  }

  // ---- resource history ----
  var lastHist;
  // local-time x ticks: 4 h / 1 day / 5 days
  function histTicks(x0, x1, step) {
    var P = step > 1800 ? 432e3 : step > 300 ? 864e2 : 144e2, out = [];
    // per-tick tz offset keeps ticks on local boundaries across DST
    function o(t) { return new Date(t * 1e3).getTimezoneOffset() * 60; }
    for (var u = Math.ceil((x0 - o(x0)) / P) * P, t; (t = u + o(u)) <= x1; u += P) {
      var d = new Date((t + (P > 144e2 ? 7200 : 0)) * 1e3);
      out.push([t, P < 864e2 ? pad(d.getHours()) + ':00' : P > 864e2 ? pad(d.getDate()) + '.' + pad(d.getMonth() + 1) : d.toString().slice(0, 3)]);
    }
    return out;
  }
  // lines: [{pts, key, color, fill, dash, w}]; o: {smooth, L (left margin), empty}
  function drawHistory(boxId, se, lines, maxY, fmtY, o) {
    var box = $(boxId), W = box.clientWidth, H = box.clientHeight, last = 0;
    lines.forEach(function (ln) { if (ln.pts.length) { last = Math.max(last, ln.pts[ln.pts.length - 1].t); } });
    if (!last) { box.textContent = ''; box.appendChild(el('p', 'empty', o.empty || 'Collecting data…')); return; }
    if (!W || !H) { return; }
    var L = o.L || 58, R = 8, T = 10, Y0 = H - 26, ih = Y0 - T, step = se.step, now = Date.now() / 1e3 | 0;
    if (W - L - R < 20) { return; }
    var x1 = Math.max(now - now % step, last), x0 = x1 - se.window;
    function X(t) { return L + (W - L - R) * Math.max(0, t - x0) / (x1 - x0); }
    function f(v) { return v.toFixed(1); }
    var s = svg('svg', { viewBox: '0 0 ' + W + ' ' + H, width: W, height: H }), gid = 'g-' + boxId + '-';
    gradients(s, lines.map(function (ln, i) { return [gid + i, ln.color]; }).filter(function (g, i) { return lines[i].fill; }));
    yGrid(s, L, W - R, T, ih, maxY, fmtY);
    var ticks = histTicks(x0, x1, step), skip = Math.ceil(44 * (x1 - x0) / (W - L - R) / (ticks.length > 1 ? ticks[1][0] - ticks[0][0] : 1e9));
    ticks.forEach(function (tk, j) {
      var x = X(tk[0]);
      s.appendChild(svg('line', { x1: x, x2: x, y1: T, y2: Y0, 'class': 'grid' }));
      if (j % skip || x < L + 14 || x > W - R - 14) { return; }
      label(s, x, H - 6, 'middle', tk[1]);
    });
    // lines broken at gaps > 1.5 steps; smooth like the home chart when o.smooth
    lines.forEach(function (ln, i) {
      var segs = [], cur, pts = ln.pts;
      pts.forEach(function (p, k) {
        if (!k || p.t - pts[k - 1].t > 1.5 * step) { segs.push(cur = []); }
        cur.push([X(p.t), Y0 - ih * Math.min(p[ln.key], maxY) / maxY]);
      });
      segs.forEach(function (g) {
        var d = o.smooth ? pathFor(g) : 'M' + g.map(function (q) { return f(q[0]) + ' ' + f(q[1]); }).join('L'), e = g[g.length - 1];
        if (ln.fill) {
          s.appendChild(svg('path', { d: d + 'L' + f(e[0]) + ' ' + Y0 + 'L' + f(g[0][0]) + ' ' + Y0 + 'Z', fill: 'url(#' + gid + i + ')' }));
        }
        var a = { d: d, fill: 'none', stroke: ln.color, 'stroke-width': ln.w || 1.6 };
        if (o.smooth) { a['stroke-linejoin'] = 'round'; a['stroke-linecap'] = 'round'; }
        if (ln.dash) { a['stroke-dasharray'] = '5 4'; }
        s.appendChild(svg('path', a));
        if (g.length < 2 || g === cur) { s.appendChild(svg('circle', { cx: f(e[0]), cy: f(e[1]), r: o.smooth ? 3.5 : 2.5, fill: ln.color })); }
      });
    });
    box.textContent = '';
    box.appendChild(s);
  }
  function summary(pts, key, total) {
    var n = pts.length, max = 0, sum = 0;
    pts.forEach(function (p) { max = Math.max(max, p[key]); sum += p[key]; });
    function f(v) {
      return !n ? '–' : key === 'cpu' ? Math.round(v * 10) / 10 + '%' : fmtBytes(v) + (total > 0 ? ' (' + Math.round(v * 100 / total) + '%)' : '');
    }
    return 'Max: ' + f(max) + '; Average: ' + f(sum / n) + '; Current: ' + f(n && pts[n - 1][key]);
  }
  function renderSystem(d) {
    d = lastHist = d || lastHist;
    if (!d) { return; }
    [['cpu', 0], ['mem', d.memTotal], ['disk', d.diskTotal]].forEach(function (m) {
      ['daily', 'weekly', 'monthly'].forEach(function (per) {
        var se = d[per], k = m[0], id = 'hist-' + k + '-' + per, max = k === 'cpu' ? 100 : m[1];
        if (!(max > 0)) { max = 1; se.points.forEach(function (p) { max = Math.max(max, p[k] * 1.1); }); }
        drawHistory(id, se, [{ pts: se.points, key: k, color: COLORS[k], fill: true }], max,
          k === 'cpu' ? function (v) { return Math.round(v) + '%'; } : fmtBytes, {});
        setText(id + '-sum', summary(se.points, k, m[1]));
      });
    });
  }

  // ---- network history ----
  var NET_COLORS = ['#38bdf8', '#34d399', '#a78bfa', '#f472b6', '#fb923c', '#fbbf24', '#f87171', '#94a3b8'];
  var NET_GRAPHS = ['daily', 'dailyPeak', 'monthly', 'monthlyPeak'], lastNet, netOff = {}; // per graph: name -> hidden
  function renderNetHistory(d) {
    d = lastNet = d || lastNet;
    if (!d) { return; }
    NET_GRAPHS.forEach(function (per) {
      var se = d[per], off = netOff[per] = netOff[per] || {}, tg = $('net-' + per + '-tg'), lines = [], max = 0, any = false;
      var key = se.series.map(function (sr) { return sr.name; }).join();
      if (tg.k !== key) { // rebuild buttons only when the interface list changes (keeps focus)
        tg.k = key;
        tg.textContent = '';
        se.series.forEach(function (sr, i) {
          var b = el('button', 'tog');
          b.type = 'button';
          b.style.color = NET_COLORS[i % NET_COLORS.length];
          b.appendChild(el('i', 'sw'));
          b.appendChild(document.createTextNode(sr.name + ' IN'));
          b.appendChild(el('i', 'sw dash'));
          b.appendChild(document.createTextNode('OUT'));
          b.addEventListener('click', function () { off[sr.name] = !off[sr.name]; renderNetHistory(); });
          tg.appendChild(b);
        });
      }
      se.series.forEach(function (sr, i) {
        var c = NET_COLORS[i % NET_COLORS.length];
        tg.children[i].setAttribute('aria-pressed', String(!off[sr.name]));
        any = any || sr.points.length > 0;
        if (off[sr.name]) { return; }
        sr.points.forEach(function (p) { max = Math.max(max, p.in, p.out); });
        lines.push({ pts: sr.points, key: 'in', color: c, fill: true, w: 2 }, { pts: sr.points, key: 'out', color: c, dash: true, w: 1.5 });
      });
      drawHistory('net-' + per, se, lines, niceMax(max * 1.1), fmtBps,
        { smooth: true, L: 78, empty: !lines.length && any ? 'No interface selected' : 'Collecting data…' });
    });
  }

  // ---- renderers ----
  function renderPill(d) {
    setText('identity', d.identity || '-');
    var pill = $('router-pill');
    if (!pill) { return; }
    pill.classList.toggle('stale', !!d.stale);
    pill.title = d.stale ? 'Stale: ' + (d.lastError || 'no recent data') : 'Connected, updated ' + (d.updatedAt || '');
  }

  function renderInfo(d) {
    var info = $('device-info');
    if (!info) { return; }
    info.textContent = '';
    [['', d.identity], ['', d.board], ['ROS ', d.version], ['', d.cpuCount + '×CPU'], ['', fmtBytes(d.memory.total) + ' RAM']].forEach(function (p) {
      var sp = el('span', '', p[0]);
      sp.appendChild(el('b', '', p[1]));
      info.appendChild(sp);
    });
  }

  function fmtDur(sec) {
    var u = [[86400, 'd'], [3600, 'h'], [60, 'm'], [1, 's']], i = 0;
    sec = Math.max(0, Math.floor(sec || 0));
    while (i < 3 && sec < u[i][0]) { i++; }
    var a = Math.floor(sec / u[i][0]), s = a + u[i][1];
    return i < 3 ? s + ' ' + Math.floor(sec % u[i][0] / u[i + 1][0]) + u[i + 1][1] : s;
  }
  function fmtDate(s) {
    var d = new Date(s || NaN);
    return isNaN(d) ? '' : d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function renderWANStatus(list) {
    var box = $('wan-list');
    if (!box) { return; }
    box.textContent = '';
    list.forEach(function (w) {
      var it = el('div', 'wan-item'), h = el('div', 'wan-head');
      var on = w.state === 'online', off = w.state === 'offline';
      h.appendChild(el('b', 'mono', w.name));
      h.appendChild(el('span', 'chip ' + (on ? 'ok' : off ? 'bad' : 'off'), on ? 'Online' : off ? 'Offline' : 'Unknown'));
      it.appendChild(h);
      var rows = on ? [['Uptime', fmtDur(w.forSec)], ['Last down', fmtDate(w.lastDown) || 'none in 30 days'], ['Outages', w.outages]] :
        off ? [w.reason && ['Reason', w.reason], ['Downtime', fmtDur(w.forSec)], ['Last up', fmtDate(w.lastUp) || 'unknown'], ['Outages', w.outages]] : [];
      if (!on && !off) { it.appendChild(el('p', 'wan-row muted', 'Not found on router')); }
      rows.filter(Boolean).forEach(function (r) {
        var p = el('p', 'wan-row');
        p.appendChild(el('small', '', r[0]));
        p.appendChild(el('span', 'mono', String(r[1])));
        it.appendChild(p);
      });
      box.appendChild(it);
    });
  }

  function renderDashboard(d) {
    renderPill(d);
    setText('cpu', d.cpu + '%');
    setText('cpu-sub', d.cpuCount + ' core' + (d.cpuCount === 1 ? '' : 's'));
    setText('mem', d.memory.pct + '%');
    setText('mem-sub', fmtBytes(d.memory.used) + ' / ' + fmtBytes(d.memory.total));
    setText('disk', d.disk.pct + '%');
    setText('disk-sub', fmtBytes(d.disk.used) + ' / ' + fmtBytes(d.disk.total));
    setGauge('cpu', d.cpu);
    setGauge('mem', d.memory.pct);
    setGauge('disk', d.disk.pct);
    var t = $('temp');
    if (t) {
      var tc = d.temperatureC;
      var lvl = tc === null ? '' : tc >= 75 ? ' hot' : tc >= 60 ? ' warm' : '';
      t.className = 'temp mono' + (tc === null ? ' na' : lvl);
      t.textContent = tc === null ? 'n/a' : tc.toFixed(0);
      if (tc !== null) { t.appendChild(el('small', '', '°C')); }
      $('temp-fill').className = 'temp-fill' + lvl;
      $('temp-fill').style.width = (tc === null ? 0 : Math.max(0, Math.min(100, tc))) + '%';
    }
    setText('uptime', d.uptime);
    setText('total-rx', fmtBps(d.totalRxBps));
    setText('total-tx', fmtBps(d.totalTxBps));
    var last = buf[buf.length - 1];
    if (d.updatedAt && (!last || last.u !== d.updatedAt)) { // one point per router poll
      buf.push({ u: d.updatedAt, t: new Date(d.updatedAt), total: d.totalRxBps, totalTx: d.totalTxBps, rx: d.wan ? d.wan.rxBps : null, tx: d.wan ? d.wan.txBps : null });
      if (buf.length > POINTS) { buf.shift(); }
    }
    var on = !!d.wan;
    ['wan-section', 'wan-status', 'wan-legend', 'wan-legend-tx', 'wan-chip'].forEach(function (id) { var e = $(id); if (e) { e.hidden = !on; } });
    if (on) {
      setText('wan-rx', fmtBps(d.wan.rxBps));
      setText('wan-tx', fmtBps(d.wan.txBps));
      var txt = d.wan.interfaces.join(' · ') || '-';
      if (d.wan.unknown.length) { txt += ' (unknown: ' + d.wan.unknown.join(', ') + ')'; }
      setText('wan', txt);
      setBars(d);
      renderWANStatus(d.wan.status || []);
    }
    if (d.clients) {
      setText('clients-wired', String(d.clients.wired));
      setText('clients-wireless', String(d.clients.wireless));
    }
    drawChart();
    renderInfo(d);
    var banner = $('stale-banner');
    if (banner) { banner.hidden = !d.stale; setText('stale-msg', d.lastError); }
  }

  function td(cls, text) { return el('td', cls, text); }

  function renderInterfaces(list) {
    var body = document.querySelector('#ifaces tbody');
    if (!body) { return; }
    body.textContent = '';
    var tot = [0, 0, 0, 0];
    list.forEach(function (i) {
      var tr = el('tr', i.physical ? 'phys' : 'virt');
      var name = td('');
      var wrap = el('span', 'name');
      var dot = el('i', 'dot' + (i.running ? '' : ' down'));
      dot.title = i.running ? 'running' : 'not running';
      wrap.appendChild(dot);
      wrap.appendChild(document.createTextNode(i.name));
      name.appendChild(wrap);
      tr.appendChild(name);
      var tc = td('');
      tc.appendChild(el('span', 'chip' + (i.physical ? '' : ' off'), i.type));
      tr.appendChild(tc);
      tr.appendChild(td('num rx', fmtBps(i.rxBps)));
      tr.appendChild(td('num tx', fmtBps(i.txBps)));
      tr.appendChild(td('num vol', fmtBytes(i.rx30d)));
      tr.appendChild(td('num vol', fmtBytes(i.tx30d)));
      body.appendChild(tr);
      if (i.physical) { tot[0] += i.rxBps; tot[1] += i.txBps; tot[2] += i.rx30d; tot[3] += i.tx30d; }
    });
    var foot = document.querySelector('#ifaces tfoot');
    foot.textContent = '';
    var fr = el('tr');
    var lbl = td('', 'Physical total');
    lbl.colSpan = 2;
    fr.appendChild(lbl);
    fr.appendChild(td('num rx', fmtBps(tot[0])));
    fr.appendChild(td('num tx', fmtBps(tot[1])));
    fr.appendChild(td('num vol', fmtBytes(tot[2])));
    fr.appendChild(td('num vol', fmtBytes(tot[3])));
    foot.appendChild(fr);
    var phys = list.filter(function (i) { return i.physical; }).length;
    setText('iface-count', list.length + ' interfaces · ' + phys + ' physical');
  }

  function dash(v) { return v === null || v === undefined || v === '' ? '-' : String(v); }

  function lines(p, main, sub, mcls, scls) {
    var b = p.appendChild(el('div'));
    b.appendChild(el('div', mcls, main));
    b.appendChild(el('div', 'sub ' + scls, sub));
    return b;
  }

  // clientCells builds the cells of one client, shared by the Clients table and
  // the client stats tile: [[label, td], ...].
  function clientCells(c, wifi) {
    var v6 = c.ipv6 || [], ago = c.lastSeenAgo, ip = el('div', 'ipcell'), b, out = [];
    function add(lbl, cell) { out.push([lbl, cell]); return cell; }
    lines(add('Client Details', td('')), dash(c.name), dash(c.mac), 'name' + (c.name ? '' : ' unnamed'), 'mono');
    lines(ip, dash(c.ip), v6[0] || 'No IPv6', 'mono', v6.length ? 'mono' : '').lastChild.title = v6.join('\n');
    b = ip.appendChild(el('span', 'chip ' + (c.dhcp ? 'dhcp' : 'static'), c.dhcp ? 'DHCP' : 'Static'));
    b.title = c.dhcp ? 'DHCP (' + (c.staticLease ? 'static' : 'dynamic') + ' lease)' : 'Static';
    add('IP', td('')).appendChild(ip);
    b = lines(add('Status', td('')), '', 'Last seen: ' + (ago == null ? '-' : ago < 5 ? 'just now' : fmtDur(ago) + ' ago'), '', '');
    b.firstChild.appendChild(el('span', 'chip ' + (c.active ? 'ok' : 'off'), c.active ? 'Active' : 'Inactive'));
    b.lastChild.title = fmtDate(c.lastSeen);
    var ic = add('Interface', td(''));
    if (c.interface) { ic.appendChild(el('span', 'chip', c.interface)); } else { ic.textContent = '-'; }
    add('VLAN', td('num', dash(c.vlan)));
    if (wifi) { add('Wi-Fi', td('', dash(c.ssid))); }
    add('In Speed', td('num rx', fmtBps(c.rxBps)));
    add('Out Speed', td('num tx', fmtBps(c.txBps)));
    add('Data Received (30 days)', td('num vol', fmtBytes(c.rx30d)));
    add('Data Sent (30 days)', td('num vol', fmtBytes(c.tx30d)));
    return out;
  }

  function renderClientList(id, list, wifi) {
    var body = document.querySelector('#' + id + '-clients tbody');
    if (!body) { return; }
    body.textContent = '';
    list.forEach(function (c) {
      var tr = el('tr', 'link'), href = '/client_stats/' + c.id;
      tr.tabIndex = 0;
      tr.dataset.href = href;
      clientCells(c, wifi).forEach(function (cell) { tr.appendChild(cell[1]); });
      var name = tr.querySelector('.name'), a = el('a', '', name.textContent);
      a.href = href;
      name.textContent = '';
      name.appendChild(a);
      body.appendChild(tr);
    });
    $(id + '-clients').hidden = !list.length;
    $(id + '-empty').hidden = !!list.length;
    setText(id + '-count', String(list.length));
  }

  // initClientRows makes the rows of one clients table open the client page;
  // the listeners sit on the tbody, which survives the per-poll row rebuilds.
  function initClientRows(id) {
    var body = document.querySelector('#' + id + '-clients tbody');
    if (!body) { return; }
    body.addEventListener('click', function (ev) {
      var tr = ev.target.closest('tr.link'), sel = window.getSelection && window.getSelection();
      if (!tr || ev.target.closest('a') || ev.button !== 0 || ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.altKey) { return; }
      if (sel && sel.toString()) { return; } // copying e.g. a MAC must not navigate
      window.location.href = tr.dataset.href;
    });
    body.addEventListener('keydown', function (ev) {
      var tr = ev.target;
      if (ev.key !== 'Enter' || !tr.classList.contains('link')) { return; }
      ev.preventDefault();
      window.location.href = tr.dataset.href;
    });
  }

  function renderClients(d) {
    renderClientList('wired', d.wired, false);
    renderClientList('wireless', d.wireless, true);
    var banner = $('stale-banner');
    if (banner) { banner.hidden = !d.stale; setText('stale-msg', d.error); }
  }

  // ---- client stats ----
  var lastClientHist;
  function renderClientStats(d) {
    var tile = $('client-tile'), c = d.client;
    if (!tile) { return; }
    setText('client-title', c ? c.name || c.mac : d.mac);
    setText('client-kind', c ? (c.wireless ? 'Wireless' : 'Wired') : 'Not connected now');
    tile.textContent = '';
    (c ? clientCells(c, c.wireless) : [['Client Details', td('mono', d.mac)]]).forEach(function (cell) {
      var b = tile.appendChild(el('div', cell[1].className));
      b.appendChild(el('div', 'lbl', cell[0]));
      while (cell[1].firstChild) { b.appendChild(cell[1].firstChild); }
    });
    var banner = $('stale-banner');
    if (banner) { banner.hidden = !d.stale; setText('stale-msg', d.error); }
  }
  function renderClientHist(d) {
    d = lastClientHist = d || lastClientHist;
    if (!d || !$('client-hist')) { return; }
    var max = 0;
    d.points.forEach(function (p) { max = Math.max(max, p.rx, p.tx); });
    drawHistory('client-hist', d, [{ pts: d.points, key: 'rx', color: COLORS.rx, fill: true, w: 2 },
      { pts: d.points, key: 'tx', color: COLORS.tx, dash: true, w: 1.5 }], niceMax(max * 1.1), fmtBps, { smooth: true, L: 78 });
  }
  // notFound: the client was deleted while the page was open; other errors keep the last data
  function notFound(e) {
    if (e.status !== 404) { return; }
    lastClientHist = null;
    setText('client-kind', '-');
    ['client-tile', 'client-hist'].forEach(function (id) {
      var b = $(id);
      if (b) { b.textContent = ''; b.appendChild(el('p', 'empty', 'Client not found')); }
    });
  }

  // initSettingsForm wires one settings form that posts only its own field.
  function initSettingsForm(o) {
    var form = $(o.form);
    if (!form) { return; }
    var input = $(o.input), msg = $(o.msg), warn = $(o.warn), btn = $(o.btn);
    function show(e, cls, text) { e.className = 'msg ' + cls; e.textContent = text; e.hidden = !text; }
    function showUnknown(u) {
      show(warn, 'warn', u && u.length ? 'Not found on the router: ' + u.join(', ') + '. Check the names in RouterOS (/interface print).' : '');
    }
    getJSON('/api/settings').then(function (s) { showUnknown(s[o.unknown]); }).catch(function () {});
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      btn.disabled = true;
      var payload = {};
      payload[o.field] = input.value;
      fetch('/api/settings', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      }).then(check).then(function (r) {
        return r.json().then(function (j) { return { ok: r.ok, body: j }; });
      }).then(function (res) {
        if (!res.ok) { show(msg, 'err', res.body.error || 'Save failed'); showUnknown([]); return; }
        input.value = res.body[o.field];
        show(msg, 'ok', 'Settings saved.');
        showUnknown(res.body[o.unknown]);
      }).catch(function (e) {
        if (e.message !== 'unauthorized') { show(msg, 'err', 'Save failed: ' + e.message); }
      }).then(function () { btn.disabled = false; });
    });
  }

  function initSettings() {
    initSettingsForm({ form: 'settings-form', input: 'wan-input', msg: 'settings-msg', warn: 'settings-warn',
      btn: 'save-btn', field: 'wanInterfaces', unknown: 'unknown' });
    initSettingsForm({ form: 'wireless-form', input: 'wireless-input', msg: 'wireless-msg', warn: 'wireless-warn',
      btn: 'wireless-save-btn', field: 'wirelessInterfaces', unknown: 'unknownWireless' });
  }

  function initClock() {
    var c = $('clock');
    if (!c) { return; }
    function tick() { c.textContent = hms(new Date()); }
    tick();
    setInterval(tick, 1000);
  }

  var page = document.body.getAttribute('data-page');
  if (!page) { return; }
  initClock();
  var feeds = [['/api/dashboard', page === 'home' ? renderDashboard : renderPill]];
  if (page === 'network') { feeds.push(['/api/interfaces', renderInterfaces]); poll('/api/network/history', renderNetHistory, 60000); }
  if (window.M5_FEEDS) { feeds = feeds.concat(window.M5_FEEDS); }
  if (page === 'clients') { feeds.push(['/api/clients', renderClients]); initClientRows('wired'); initClientRows('wireless'); }
  var cid = encodeURIComponent(document.body.getAttribute('data-client-id') || '');
  if (page === 'client_stats' && cid) {
    feeds.push(['/api/clients/' + cid, renderClientStats, notFound]);
    poll('/api/clients/' + cid + '/history', renderClientHist, 60000, notFound);
  }
  live(feeds);
  if (page === 'settings') { initSettings(); }
  if (page === 'system') { poll('/api/system/history', renderSystem, 60000); }
  var redraw = { home: drawChart, system: renderSystem, network: renderNetHistory, client_stats: renderClientHist }[page], rt;
  if (redraw) {
    window.addEventListener('resize', function () { clearTimeout(rt); rt = setTimeout(function () { redraw(); }, 150); });
  }
})();
