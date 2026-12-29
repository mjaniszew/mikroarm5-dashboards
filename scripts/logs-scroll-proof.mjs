#!/usr/bin/env node
// Proves the Logs page behaviour in a real (headless) Chrome over CDP:
// follows the newest line, keeps the reader's place when scrolled up, keeps
// header and search visible, filters by message. Optionally saves
// screenshots. Node >= 22 (built-in WebSocket), no dependencies.
//
// Usage: M5_USER=.. M5_PASS=.. node scripts/logs-scroll-proof.mjs \
//          --url http://127.0.0.1:18099 [--search 12.0.0.1] [--shots dir] [--prefix logs] \
//          [--width 1440 --height 900] [--skip-scroll] [--redact name=alias,...]
// Exit status is non-zero when a check fails.
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync, mkdirSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const args = Object.fromEntries(process.argv.slice(2).reduce((a, v, i, all) => {
  if (v.startsWith('--')) { a.push([v.slice(2), all[i + 1] && !all[i + 1].startsWith('--') ? all[i + 1] : true]); }
  return a;
}, []));
const base = args.url || 'http://127.0.0.1:18099';
const search = args.search || '12.0.0.1';
const width = +(args.width || 1440), height = +(args.height || 900);
const prefix = args.prefix || 'logs';
const chrome = process.env.CHROME || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let failed = 0;
const log = (s) => console.log(s);
const check = (ok, what) => { log(`${ok ? 'PASS' : 'FAIL'}: ${what}`); if (!ok) { failed++; } };

const profile = mkdtempSync(join(tmpdir(), 'm5-chrome-'));
const port = 9300 + Math.floor(Math.random() * 500);
const proc = spawn(chrome, ['--headless=new', `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`,
  '--no-first-run', '--no-default-browser-check', '--disable-gpu', '--ignore-certificate-errors', 'about:blank'], { stdio: 'ignore' });
const cleanup = () => { try { proc.kill('SIGKILL'); } catch { /* gone */ } rmSync(profile, { recursive: true, force: true }); };

async function connect() {
  for (let i = 0; i < 50; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
      const page = list.find((t) => t.type === 'page');
      if (page) { return page.webSocketDebuggerUrl; }
    } catch { /* not up yet */ }
    await sleep(200);
  }
  throw new Error('chrome did not start');
}

let ws, id = 0;
const pending = new Map();
function send(method, params = {}) {
  return new Promise((resolve, reject) => {
    const n = ++id;
    pending.set(n, { resolve, reject });
    ws.send(JSON.stringify({ id: n, method, params }));
  });
}
async function js(expr) {
  const r = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true });
  if (r.exceptionDetails) { throw new Error(`${expr}: ${r.exceptionDetails.exception?.description || r.exceptionDetails.text}`); }
  return r.result.value;
}
async function waitFor(expr, ms = 15000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await js(expr)) { return true; }
    await sleep(100);
  }
  return false;
}
async function go(url) {
  await send('Page.navigate', { url });
  await waitFor('document.readyState === "complete"');
}
// --redact: before a screenshot, replace the names given as "from=to,..."
// (case-insensitive, also inside words such as host names) and every MAC
// address in the shown cells (real-router proofs)
const redact = typeof args.redact === 'string' ? args.redact.split(',').map((p) => p.split('=')) : null;
async function scrub() {
  if (!redact) { return; }
  await js(`(() => { const rules = ${JSON.stringify(redact)};
    for (const td of document.querySelectorAll('#logs-body td')) { let t = td.textContent;
      for (const [a, b] of rules) { t = t.split(a).join(b).replace(new RegExp(a, 'gi'), b); }
      td.textContent = t.replace(/([0-9A-F]{2}:){5}[0-9A-F]{2}/gi, '02:00:00:00:00:00'); }
    return true; })()`);
}
async function shot(name) {
  if (!args.shots) { return; }
  mkdirSync(args.shots, { recursive: true });
  await scrub();
  const r = await send('Page.captureScreenshot', { format: 'png' });
  writeFileSync(join(args.shots, name), Buffer.from(r.data, 'base64'));
  log(`screenshot: ${join(args.shots, name)}`);
}
const lastID = 'document.querySelector("#logs-body tr:last-child")?.dataset.id';
const state = `(() => { const w = document.getElementById('logs-wrap');
  return { top: w.scrollTop, client: w.clientHeight, height: w.scrollHeight, rows: document.querySelectorAll('#logs-body tr').length }; })()`;
const atBottom = (s) => s.top + s.client >= s.height - 4;
// first row below the sticky header, with its offset from the header's bottom
const anchor = `(() => { const w = document.getElementById('logs-wrap'), top = w.getBoundingClientRect().top + w.querySelector('thead').offsetHeight;
  for (const r of document.querySelectorAll('#logs-body tr')) { const b = r.getBoundingClientRect();
    if (b.bottom > top) { return { id: r.dataset.id, off: Math.round((b.top - top) * 10) / 10, text: r.cells[0].textContent + ' ' + r.cells[2].textContent }; } }
  return null; })()`;
// waits until the newest row changes, i.e. one more live refresh landed
async function nextRefresh(prev, ms = 20000) {
  const ok = await waitFor(`${lastID} !== ${JSON.stringify(prev)}`, ms);
  return ok ? js(lastID) : prev;
}

try {
  ws = new WebSocket(await connect());
  await new Promise((r) => { ws.onopen = r; });
  ws.onmessage = (ev) => {
    const m = JSON.parse(ev.data);
    if (m.id && pending.has(m.id)) { const p = pending.get(m.id); pending.delete(m.id); m.error ? p.reject(new Error(m.error.message)) : p.resolve(m.result); }
  };
  await send('Page.enable');
  await send('Runtime.enable');
  await send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 1, mobile: width < 600 });
  log(`== logs page proof: ${base}, viewport ${width}x${height}, ${new Date().toISOString()}`);
  if (redact) { log(`screenshots redacted: user names (${redact.map((r) => r[1]).join(', ')}) and MAC addresses replaced in the shown cells`); }

  await go(`${base}/login`);
  await js(`(() => { document.querySelector('[name=username]').value = ${JSON.stringify(process.env.M5_USER || 'admin')};
    document.querySelector('[name=password]').value = ${JSON.stringify(process.env.M5_PASS || '')};
    document.querySelector('form').submit(); return true; })()`);
  await waitFor('location.pathname === "/"');
  await go(`${base}/logs`);
  check(await waitFor('document.querySelectorAll("#logs-body tr").length > 0'), 'logs rows rendered');
  await sleep(300);

  const api = await js(`fetch('/api/logs?q=').then(r => r.json()).then(d => ({ n: d.logs.length, total: d.total, first: d.logs[0], last: d.logs[d.logs.length - 1] }))`);
  const rows = await js(`[...document.querySelectorAll('#logs-body tr')].map(r => [...r.cells].map(c => c.textContent))`);
  log(`api: ${api.n} entries (router total ${api.total}); first ${JSON.stringify(api.first)}; last ${JSON.stringify(api.last)}`);
  log(`table: first row ${JSON.stringify(rows[0])}; last row ${JSON.stringify(rows[rows.length - 1])}`);
  check(rows.length >= api.n - 3 && rows.length <= api.n + 3, `table shows all entries (${rows.length} rows, api ${api.n})`);
  check(rows.every((r, i) => i === 0 || r[0] >= rows[i - 1][0]), 'rows ordered oldest (top) to newest (bottom)');
  check(rows[0].length === 3 && /, /.test(rows[0][1]), 'columns Time | Topics | Message, topics WinBox style');
  let s = await js(state);
  check(atBottom(s), `scrolled to the bottom on load (${JSON.stringify(s)})`);

  const page = await js(`(() => { const h = document.querySelector('#logs-table th').getBoundingClientRect(), q = document.getElementById('logs-search').getBoundingClientRect(),
    t = document.querySelector('.topbar').getBoundingClientRect(), w = document.getElementById('logs-wrap').getBoundingClientRect();
    return { docScroll: document.scrollingElement.scrollHeight - innerHeight, head: [h.top, h.bottom], search: [q.top, q.bottom], topbar: t.bottom, wrapBottom: w.bottom, inner: innerHeight }; })()`);
  log(`layout: ${JSON.stringify(page)}`);
  check(page.docScroll <= 1, 'page itself does not scroll, only the logs table');
  check(page.head[0] >= page.topbar && page.head[1] <= page.inner && page.search[0] >= 0 && page.search[1] <= page.inner, 'table header and search box visible');
  check(page.wrapBottom >= page.inner - 40, 'table fills the available height');
  await shot(`${prefix}.png`);
  if (args.shots && width >= 600) { // the menu with the Logs icon, enlarged
    const m = await js(`(() => { const r = document.querySelector('.menu').getBoundingClientRect(); return { x: r.x, y: r.y, width: r.width, height: r.height }; })()`);
    const r = await send('Page.captureScreenshot', { format: 'png', clip: { ...m, scale: 3 } });
    writeFileSync(join(args.shots, `${prefix}-menu.png`), Buffer.from(r.data, 'base64'));
    log(`screenshot: ${join(args.shots, `${prefix}-menu.png`)}`);
  }

  if (!args['skip-scroll']) {
    let last = await js(lastID);
    last = await nextRefresh(last);
    last = await nextRefresh(last);
    s = await js(state);
    check(atBottom(s) && last === (await js(lastID)), `still at the bottom after 2 refreshes with new lines (newest ${last})`);

    await js(`(() => { const w = document.getElementById('logs-wrap'); w.scrollTop = Math.round(w.scrollHeight / 2); return true; })()`);
    await sleep(200);
    const before = await js(anchor), topBefore = (await js(state)).top;
    log(`scrolled up to row ${before.id} at offset ${before.off}px (scrollTop ${topBefore}): ${before.text}`);
    const firstBefore = await js('document.querySelector("#logs-body tr").dataset.id');
    last = await nextRefresh(last);
    last = await nextRefresh(last);
    const after = await js(anchor), topAfter = (await js(state)).top;
    const firstAfter = await js('document.querySelector("#logs-body tr").dataset.id');
    log(`after 2 refreshes: row ${after.id} at offset ${after.off}px (scrollTop ${topAfter}); oldest row ${firstBefore} -> ${firstAfter}`);
    check(after.id === before.id && Math.abs(after.off - before.off) <= 1, 'stays in place when scrolled up (same row, same offset)');
    check(!atBottom(await js(state)), 'not pulled back to the bottom');
    await shot(`${prefix}-scrolled.png`);
  }

  await js(`(() => { const i = document.getElementById('logs-search'); i.focus(); return true; })()`);
  await send('Input.insertText', { text: search });
  const filtered = await waitFor(`[...document.querySelectorAll('#logs-body .lg-msg')].every(c => c.textContent.includes(${JSON.stringify(search)}))`, 8000);
  await sleep(300);
  const msgs = await js(`[...document.querySelectorAll('#logs-body .lg-msg')].map(c => c.textContent)`);
  const count = await js('document.getElementById("logs-count").textContent');
  const empty = await js('document.getElementById("logs-empty").hidden ? "" : document.getElementById("logs-empty").textContent');
  log(`search "${search}": ${msgs.length} rows, count "${count}"${empty ? `, "${empty}"` : ''}; last: ${msgs[msgs.length - 1] || '-'}`);
  check(filtered && (msgs.length > 0 || empty === 'No matching logs'), `every shown message contains "${search}"`);
  check(atBottom(await js(state)), 'search result scrolled to the bottom');
  await shot(`${prefix}-search.png`);
} catch (e) {
  console.error(e);
  failed++;
} finally {
  ws?.close();
  cleanup();
}
log(failed ? `RESULT: ${failed} check(s) failed` : 'RESULT: all checks passed');
process.exit(failed ? 1 : 0);
