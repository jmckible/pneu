// The browser shared by scripts/ctaeval.mjs and scripts/trackeval.mjs
// (docs/actions.md, "Evaluating it"): a local server that serves a fixed
// set of routes to its own Host only, and headless Chromium driven over
// the DevTools pipe with all network blocked.
//
// Bodies never go over HTTP: each is handed to the page over the DevTools
// pipe, as an argument to a function call. The local server serves only
// the page and the scripts it is given, and only to its own Host.
//
// Rendering real mail must never reach the network, so nothing can: every
// request the page makes goes through a DevTools request filter that fails
// anything not for the local server, every name resolves to nothing, and
// every non-loopback connection goes to a dead proxy. DevTools is spoken
// over a pipe, not a port, so no other local process can attach to the
// session.
//
// Chromium runs in its own process group, which is killed on exit, on a
// signal and on an uncaught error, and waited for, so the caller can
// remove the profile.
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

// staticFile is a route serving a shipping script from web/static, read
// on each request.
export const staticFile = (name) => ({ type: 'text/javascript', file: path.join(repo, 'web/static', name) });

// createServer serves routes ({ path: { type, body } or { type, file } })
// and nothing else: no route reads the temp dir. A request whose Host isn't
// the server's own address (a rebinding page in another browser) gets 403.
export function createServer(routes) {
  const server = http.createServer((req, res) => {
    const a = server.address();
    if (!a || req.headers.host !== `127.0.0.1:${a.port}`) { res.writeHead(403); res.end(); return; }
    if (req.method !== 'GET') { res.writeHead(405); res.end(); return; }
    const u = req.url.split('?')[0];
    if (!Object.hasOwn(routes, u)) { res.writeHead(404); res.end(); return; }
    const r = routes[u];
    res.writeHead(200, { 'Content-Type': r.type, 'Cache-Control': 'no-store' });
    res.end(r.file ? fs.readFileSync(r.file) : r.body);
  });
  return server;
}

// inBrowser starts server (not yet listening) and Chromium with its profile
// in <dir>/profile, loads the server's / and calls fn({ call, dead }):
// call(value, ms, what) runs the page's evalOne on value and resolves to
// its result (an exception in the page is 'page error'); dead() says
// whether Chromium has gone, after which every call fails. It resolves to
// the number of requests the filter blocked, once Chromium's group is gone.
// Chromium's stderr is dropped unless opts.debug (ctaeval's CTAEVAL_DEBUG).
export async function inBrowser(dir, server, fn, opts = {}) {
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const origin = `http://127.0.0.1:${server.address().port}`;

  let id = 0, buf = '';
  const pending = new Map(), listeners = [];
  const chrome = spawn(process.env.CHROMIUM || 'chromium', [
    '--headless=new', '--remote-debugging-pipe', `--user-data-dir=${path.join(dir, 'profile')}`,
    '--no-first-run', '--no-default-browser-check', '--disable-background-networking', '--disable-component-update',
    '--disable-sync', '--disable-default-apps', '--disable-extensions', '--disable-gpu', '--mute-audio',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
    '--proxy-server=http://127.0.0.1:9', '--window-size=1000,800',
    'about:blank',
  ], {
    // Its own process group, so its helpers go with it (killGroup).
    detached: true,
    stdio: ['ignore', 'ignore', opts.debug ? 'inherit' : 'ignore', 'pipe', 'pipe'],
    // Chromium's singleton socket goes in TMPDIR: the private dir, unless
    // its path would overflow a socket path.
    env: { ...process.env, TMPDIR: dir.length < 60 ? dir : process.env.XDG_RUNTIME_DIR || '/tmp' },
  });
  const pgid = chrome.pid;
  // Once the group is seen gone its id is never signalled again: it could
  // be reused.
  let reaped = false;
  const killGroup = () => { if (!reaped) try { process.kill(-pgid, 'SIGKILL'); } catch { reaped = true; } };
  const groupGone = () => { try { process.kill(-pgid, 0); return false; } catch { reaped = true; return true; } };
  process.on('exit', killGroup); // uncaught errors included
  let exited = null;
  chrome.on('error', () => { exited = 'chromium did not start'; });
  chrome.on('exit', (code, sig) => {
    exited = 'chromium exited (' + (sig || code) + ')';
    for (const p of pending.values()) p.reject(new Error(exited));
    pending.clear();
  });
  // stop kills Chromium's group and waits (five seconds at most) until
  // every process in it has gone, so the caller can remove its profile.
  const stop = async () => {
    server.close();
    killGroup();
    for (let i = 0; i < 100 && !groupGone(); i++) await new Promise((r) => setTimeout(r, 50));
  };
  for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => { stop().then(() => process.exit(130)); });

  // DevTools over the pipe: JSON messages, each ended by a NUL.
  const toChrome = chrome.stdio[3], fromChrome = chrome.stdio[4];
  toChrome.on('error', () => {});
  fromChrome.on('error', () => {});
  fromChrome.on('data', (d) => {
    buf += d.toString('utf8');
    let i;
    while ((i = buf.indexOf('\0')) >= 0) {
      const m = JSON.parse(buf.slice(0, i));
      buf = buf.slice(i + 1);
      if (m.id && pending.has(m.id)) {
        const p = pending.get(m.id);
        pending.delete(m.id);
        if (m.error) p.reject(new Error('devtools error')); else p.resolve(m.result);
      } else if (m.method) listeners.forEach((f) => f(m));
    }
  });
  const send = (method, params = {}, sessionId) => new Promise((resolve, reject) => {
    if (exited) { reject(new Error(exited)); return; }
    const n = ++id;
    pending.set(n, { resolve, reject });
    toChrome.write(JSON.stringify({ id: n, method, params, sessionId }) + '\0');
  });
  const within = (p, ms, what) => {
    let t;
    const late = new Promise((_, rej) => { t = setTimeout(() => rej(new Error(what + ': timed out')), ms); });
    return Promise.race([p, late]).finally(() => clearTimeout(t));
  };

  let blocked = 0;
  try {
    const { targetId } = await within(send('Target.createTarget', { url: 'about:blank' }), 30000, 'chromium');
    const { sessionId } = await send('Target.attachToTarget', { targetId, flatten: true });
    // The request filter: only the local server, everything else failed.
    listeners.push((m) => {
      if (m.method !== 'Fetch.requestPaused' || m.sessionId !== sessionId) return;
      const ours = m.params.request.url === origin || m.params.request.url.startsWith(origin + '/');
      if (ours) send('Fetch.continueRequest', { requestId: m.params.requestId }, sessionId).catch(() => {});
      else { blocked++; send('Fetch.failRequest', { requestId: m.params.requestId, errorReason: 'BlockedByClient' }, sessionId).catch(() => {}); }
    });
    await send('Fetch.enable', { patterns: [{ urlPattern: '*' }] }, sessionId);
    await send('Page.enable', {}, sessionId);
    const loaded = new Promise((r) => listeners.push((m) => { if (m.method === 'Page.loadEventFired' && m.sessionId === sessionId) r(); }));
    await send('Page.navigate', { url: origin + '/' }, sessionId);
    await within(loaded, 30000, 'eval page');
    // The page's global object: each body is an argument to evalOne on it.
    const { result: global } = await send('Runtime.evaluate', { expression: 'window' }, sessionId);
    const call = async (value, ms, what) => {
      const got = await within(send('Runtime.callFunctionOn', {
        objectId: global.objectId, functionDeclaration: 'function (v) { return evalOne(v); }',
        arguments: [{ value }], awaitPromise: true, returnByValue: true,
      }, sessionId), ms, what);
      if (got.exceptionDetails) throw new Error('page error');
      return got.result.value;
    };
    await fn({ call, dead: () => !!exited });
    return blocked;
  } finally {
    await stop();
  }
}
