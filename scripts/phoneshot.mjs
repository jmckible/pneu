// Drive headless Chromium as a phone for scripts/phoneshot: a touch
// screen at the shot's size and 3x, mobile, the phone cookie set, the
// preview name mapped to loopback, iOS's insets emulated.
//
//   node scripts/phoneshot.mjs <origin> <cookie> <outdir> <shots.json>
//
// shots.json is a list of {name, path, size: "WxH", scheme: "light" |
// "dark", steps}; a step is {wait: ms}, {tap: selector}, {tapAt: [x, y]},
// {hold: selector} (a touch held 700ms), {drag: selector, by: [dx, dy]} (a
// finger down on it and taken that far, still down as the shot is made,
// or lifted there with lift: true), {scroll: px} or {js: expression}. A shot's init
// is a script run in each new document ahead of the page's own (a
// stand-in for a browser API headless Chromium lacks). Each shot
// writes <outdir>/<name>.png. PROFILE is a throwaway profile directory,
// new for this run.
//
// The DevTools port is the one this Chromium chose (port 0) and wrote
// to DevToolsActivePort in this run's own profile: never a guessed
// port, where another browser could be listening.
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
const [origin, cookie, outdir, specPath] = process.argv.slice(2);
const shots = JSON.parse(fs.readFileSync(specPath, 'utf8'));
const host = new URL(origin).hostname;
const profile = process.env.PROFILE;
if (!profile || !path.isAbsolute(profile)) throw new Error('PROFILE must be an absolute path');
const portFile = path.join(profile, 'DevToolsActivePort');
fs.rmSync(portFile, { force: true });
const chrome = spawn('chromium', ['--headless=new', '--remote-debugging-port=0', `--user-data-dir=${profile}`,
  '--no-first-run', '--ignore-certificate-errors', `--host-resolver-rules=MAP ${host} 127.0.0.1`, 'about:blank'], {
  stdio: ['ignore', 'ignore', process.env.SCREENSHOT_DEBUG ? 'inherit' : 'ignore'],
  env: { ...process.env, TMPDIR: process.env.XDG_RUNTIME_DIR || '/tmp' },
});
let exited = null;
chrome.on('exit', (code, signal) => { exited = signal || String(code); });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
try {
  let port = 0;
  for (let i = 0; i < 300 && !port; i++) {
    if (exited !== null) throw new Error('chromium exited (' + exited + ') before DevTools was up');
    try {
      const m = /^(\d{1,5})\n/.exec(fs.readFileSync(portFile, 'utf8'));
      if (m && +m[1] > 0 && +m[1] < 65536) port = +m[1];
    } catch {}
    if (!port) await sleep(100);
  }
  if (!port) throw new Error('chromium: no DevToolsActivePort after 30s');
  let ws;
  for (let i = 0; i < 100 && !ws; i++) {
    if (exited !== null) throw new Error('chromium exited (' + exited + ')');
    try { const t = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === 'page'); if (t) ws = t.webSocketDebuggerUrl; } catch {}
    if (!ws) await sleep(100);
  }
  if (!ws) throw new Error('chromium: no page target on its DevTools port');
  const sock = new WebSocket(ws); let id = 0; const pend = new Map();
  sock.onmessage = ({ data }) => { const m = JSON.parse(data); if (m.id && pend.has(m.id)) { pend.get(m.id)(m); pend.delete(m.id); } };
  await new Promise((r) => (sock.onopen = r));
  // Chromium gone mid-run fails the run rather than hanging it.
  let lost = null;
  const lose = (why) => { lost = why; for (const [, r] of pend) r({ error: { message: why } }); pend.clear(); };
  sock.onclose = () => lose('the DevTools connection closed');
  chrome.on('exit', () => lose('chromium exited (' + exited + ')'));
  const send = (method, params = {}) => new Promise((r, j) => {
    if (lost) { j(new Error(lost)); return; }
    const n = ++id; pend.set(n, (m) => (m.error && lost ? j(new Error(lost)) : r(m))); sock.send(JSON.stringify({ id: n, method, params }));
  });
  const evaluate = async (expression) => (await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })).result?.result?.value;
  const center = async (sel) => {
    const r = await evaluate(`(() => { const e = document.querySelector(${JSON.stringify(sel)}); if (!e) return null; const b = e.getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; })()`);
    if (!r) throw new Error('no element ' + sel);
    return r;
  };
  const touch = (type, p) => send('Input.dispatchTouchEvent', { type, touchPoints: type === 'touchEnd' ? [] : [{ x: p.x, y: p.y }] });
  await send('Page.enable');
  await send('Runtime.enable');
  await send('Network.enable');
  await send('Network.setCookie', { name: '__Host-pneu-phone', value: cookie, url: origin + '/', secure: true, httpOnly: true, sameSite: 'Strict', path: '/' });
  await send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
  for (const s of shots) {
    const [W, H] = (s.size || '390x844').split('x').map(Number);
    await send('Emulation.setDeviceMetricsOverride', { width: W, height: H, deviceScaleFactor: 3, mobile: true });
    // An iPhone in portrait: the status bar's band and the home indicator's.
    const ins = await send('Emulation.setSafeAreaInsetsOverride', { insets: { top: 59, topMax: 59, bottom: 34, bottomMax: 34, left: 0, leftMax: 0, right: 0, rightMax: 0 } });
    if (ins.error && !s.quiet) console.error('note: no safe-area emulation:', ins.error.message);
    await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: s.scheme || 'light' }] });
    let init = null;
    if (s.init) init = (await send('Page.addScriptToEvaluateOnNewDocument', { source: s.init })).result?.identifier;
    if (s.path) {
      await send('Page.navigate', { url: origin + s.path });
      await sleep(s.load || 1800);
    }
    for (const st of s.steps || []) {
      if (st.wait) await sleep(st.wait);
      else if (st.tap || st.tapAt) { const p = st.tap ? await center(st.tap) : { x: st.tapAt[0], y: st.tapAt[1] }; await touch('touchStart', p); await sleep(60); await touch('touchEnd', p); await sleep(400); }
      else if (st.hold) { const p = await center(st.hold); await touch('touchStart', p); await sleep(700); await touch('touchEnd', p); await sleep(400); }
      else if (st.drag) {
        const p = await center(st.drag);
        await touch('touchStart', p);
        for (let i = 1; i <= 10; i++) { await sleep(16); await touch('touchMove', { x: p.x + st.by[0] * i / 10, y: p.y + st.by[1] * i / 10 }); }
        if (st.lift) await touch('touchEnd', p);
        await sleep(300);
      }
      else if (st.scroll) { await evaluate(`window.scrollBy(0, ${Number(st.scroll)})`); await sleep(300); }
      else if (st.js) { const v = await evaluate(st.js); if (v !== undefined) console.log(s.name + ':', JSON.stringify(v)); }
    }
    if (init) await send('Page.removeScriptToEvaluateOnNewDocument', { identifier: init });
    const r = await send('Page.captureScreenshot', { format: 'png' });
    fs.writeFileSync(`${outdir}/${s.name}.png`, Buffer.from(r.result.data, 'base64'));
    console.log(`${outdir}/${s.name}.png`);
    if ((s.steps || []).some((st) => st.drag && !st.lift)) await send('Input.dispatchTouchEvent', { type: 'touchCancel', touchPoints: [] });
  }
  sock.close();
} finally { chrome.kill(); }
