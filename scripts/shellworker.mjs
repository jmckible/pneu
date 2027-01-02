// Drive headless Chromium for TestShellWorkerBrowser (internal/web,
// docs/phone-local.md "As built: 1b") and TestComposeBrowser: the test decides every step and
// every check; this only does what each line on stdin says and answers
// one line on stdout.
//
//   node scripts/shellworker.mjs <origin> <cookie> <spki>
//
// origin is the test's phone listener (https://127.0.0.1:<port>), cookie
// its paired phone's session, spki the base64 SHA-256 of its
// certificate's public key, which Chromium is told to accept (a
// certificate error would refuse the service worker). An empty cookie is
// the desk: no phone session, touch or phone screen, and no spki, as its
// origin is plain HTTP. Every host but
// 127.0.0.1 resolves nowhere. PROFILE is a throwaway profile directory,
// new for this run; the DevTools port is the one this Chromium chose and
// wrote there, never a guessed one.
//
// Every new document records, before its scripts run, each service
// worker call any script makes (register, getRegistration(s),
// unregister, update) in window.__swCalls, by name, and the shell's page
// every state of its list in window.__shellLog (scripts/swcalls.js).
//
// A request is {id, op, ...}: standalone {on} (navigator.standalone true
// in every new document, before its scripts, or not), navigate {url}
// (resolves at the main frame's next load), eval {js} (an expression,
// awaited), loads (main-frame loads since the last navigate began),
// fromWorker (the URLs a service worker answered since then or since the
// last fromWorker, whichever is later), notCached (likewise, why each
// history navigation wasn't restored from the back-forward cache, as
// Chromium's reasons joined by commas),
// screen {width, height, top, left, right} (the screen's size, and its
// top, left and right safe-area insets),
// touch {phase: start | end} (one finger, held until end), key {key, ctrl,
// shift} (one character's key, pressed and let go as a keyboard does: typed,
// or with ctrl the browser's own shortcut), drag {paths, x, y, drop} (files
// from the disk held over a point and, with drop, let go there), quit. The
// answer is {id, ok, value} or {id, ok: false, error}.
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import readline from 'node:readline';

const [origin, cookie, spki] = process.argv.slice(2);
const profile = process.env.PROFILE;
if (!profile || !path.isAbsolute(profile)) throw new Error('PROFILE must be an absolute path');
const portFile = path.join(profile, 'DevToolsActivePort');
fs.rmSync(portFile, { force: true });
const chrome = spawn(process.env.CHROMIUM || 'chromium', ['--headless=new', '--remote-debugging-port=0', `--user-data-dir=${profile}`,
  '--no-first-run', '--no-default-browser-check', '--disable-background-networking', '--disable-component-update', '--disable-sync',
  `--ignore-certificate-errors-spki-list=${spki}`, '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1', 'about:blank'], {
  stdio: ['ignore', 'ignore', process.env.SHELLWORKER_DEBUG ? 'inherit' : 'ignore'],
  env: { ...process.env, TMPDIR: process.env.XDG_RUNTIME_DIR || '/tmp' },
});
let exited = null;
chrome.on('exit', (code, signal) => { exited = signal || String(code); });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const out = (m) => process.stdout.write(JSON.stringify(m) + '\n');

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
    try { const t = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === 'page'); if (t) ws = t.webSocketDebuggerUrl; } catch {}
    if (!ws) await sleep(100);
  }
  if (!ws) throw new Error('chromium: no page target on its DevTools port');
  const sock = new WebSocket(ws);
  let id = 0;
  const pend = new Map();
  let loads = 0;
  let loadWaiters = [];
  let fromWorker = [];
  let notCached = [];
  sock.onmessage = ({ data }) => {
    const m = JSON.parse(data);
    if (m.id && pend.has(m.id)) { pend.get(m.id)(m); pend.delete(m.id); return; }
    if (m.method === 'Network.responseReceived' && m.params.response.fromServiceWorker) fromWorker.push(m.params.response.url);
    if (m.method === 'Page.backForwardCacheNotUsed') notCached.push(m.params.notRestoredExplanations.map((e) => e.reason).join(', '));
    if (m.method === 'Page.loadEventFired') {
      loads++;
      loadWaiters.forEach((f) => f());
      loadWaiters = [];
    }
  };
  await new Promise((r) => (sock.onopen = r));
  let lost = null;
  const lose = (why) => { lost = why; for (const [, r] of pend) r({ error: { message: why } }); pend.clear(); };
  sock.onclose = () => lose('the DevTools connection closed');
  chrome.on('exit', () => lose('chromium exited (' + exited + ')'));
  const send = (method, params = {}) => new Promise((resolve) => {
    if (lost) { resolve({ error: { message: lost } }); return; }
    const n = ++id;
    pend.set(n, resolve);
    sock.send(JSON.stringify({ id: n, method, params }));
  });
  const must = async (method, params) => {
    const m = await send(method, params);
    if (m.error) throw new Error(method + ': ' + m.error.message);
    return m.result;
  };
  await must('Page.enable');
  await must('Runtime.enable');
  await must('Network.enable');
  if (cookie) {
    await must('Network.setCookie', { name: '__Host-pneu-phone', value: cookie, url: origin + '/', secure: true, httpOnly: true, sameSite: 'Strict', path: '/' });
    await must('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
    await must('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 3, mobile: true });
  }

  await must('Page.addScriptToEvaluateOnNewDocument', { source: fs.readFileSync(new URL('./swcalls.js', import.meta.url), 'utf8') });

  let standalone = null;
  const ops = {
    async standalone({ on }) {
      if (standalone) { await must('Page.removeScriptToEvaluateOnNewDocument', { identifier: standalone }); standalone = null; }
      if (on) {
        standalone = (await must('Page.addScriptToEvaluateOnNewDocument', {
          source: "Object.defineProperty(Navigator.prototype, 'standalone', { get() { return true; }, configurable: true });",
        })).identifier;
      }
    },
    async navigate({ url }) {
      loads = 0;
      fromWorker = [];
      notCached = [];
      const loaded = new Promise((resolve, reject) => {
        const t = setTimeout(() => reject(new Error('no load within 60s')), 60000);
        loadWaiters.push(() => { clearTimeout(t); resolve(); });
      });
      const r = await must('Page.navigate', { url });
      if (r.errorText) { loaded.catch(() => {}); return { errorText: r.errorText }; }
      await loaded;
      return {};
    },
    async eval({ js }) {
      const r = await must('Runtime.evaluate', { expression: js, returnByValue: true, awaitPromise: true });
      if (r.exceptionDetails) throw new Error('eval: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
      return r.result.value === undefined ? null : r.result.value;
    },
    async screen({ width, height, top = 0, left = 0, right = 0, desk = false }) {
      await must('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: desk ? 1 : 3, mobile: !desk });
      if (desk) return;
      const m = await send('Emulation.setSafeAreaInsetsOverride', { insets: { top, topMax: top, bottom: 0, bottomMax: 0, left, leftMax: left, right, rightMax: right } });
      if (m.error && (top || left || right)) throw new Error('insets: ' + m.error.message);
    },
    async loads() { return loads; },
    async notCached() { const out = notCached; notCached = []; return out; },
    async fromWorker() { const out = fromWorker; fromWorker = []; return out; },
    async touch({ phase, x = 195, y = 24 }) {
      const type = { start: 'touchStart', move: 'touchMove', end: 'touchEnd' }[phase];
      await must('Input.dispatchTouchEvent', { type, touchPoints: phase === 'end' ? [] : [{ x, y }] });
    },
    async drag({ paths, x, y, drop }) {
      const data = { items: [], files: paths, dragOperationsMask: 1 };
      for (const type of ['dragEnter', 'dragOver', ...(drop ? ['drop'] : [])]) await must('Input.dispatchDragEvent', { type, x, y, data });
    },
    async key({ key, ctrl, shift }) {
      // A letter's code is its capital's; "." by the same rule is Delete.
      const code = /^[a-z0-9]$/i.test(key) ? key.toUpperCase().charCodeAt(0) : 0;
      const plain = !ctrl && key.length === 1; // Escape types nothing
      const p = { key, windowsVirtualKeyCode: code, modifiers: (ctrl ? 2 : 0) | (shift ? 8 : 0) };
      await must('Input.dispatchKeyEvent', { ...p, type: plain ? 'keyDown' : 'rawKeyDown', ...(plain ? { text: key } : {}) });
      await must('Input.dispatchKeyEvent', { ...p, type: 'keyUp' });
    },
  };

  out({ ready: true });
  const rl = readline.createInterface({ input: process.stdin });
  for await (const line of rl) {
    const req = JSON.parse(line);
    if (req.op === 'quit') { out({ id: req.id, ok: true, value: null }); break; }
    try {
      if (!ops[req.op]) throw new Error('no op ' + req.op);
      out({ id: req.id, ok: true, value: (await ops[req.op](req)) ?? null });
    } catch (e) {
      out({ id: req.id, ok: false, error: String(e && e.message || e) });
    }
  }
  sock.close();
} catch (e) {
  out({ ok: false, error: String(e && e.message || e) });
} finally {
  chrome.kill();
  await new Promise((r) => (exited !== null ? r() : chrome.on('exit', r)));
}
