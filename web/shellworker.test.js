// node --test web/shellworker.test.js — the local inbox's service worker
// (internal/web/templates/shell-worker.js, docs/phone-local.md "As built:
// 1b") run against small fakes of Cache Storage, fetch, its registration
// and its events: what it answers, what it lets through unread, and what
// it does when its version isn't whole.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { createHash, webcrypto } = require('node:crypto');

const SRC = fs.readFileSync(path.join(__dirname, '../internal/web/templates/shell-worker.js'), 'utf8');
const ORIGIN = 'https://host.tailnet-example.ts.net:7321';
const sha = (s) => createHash('sha256').update(s).digest('hex');

const DOC = '<!doctype html><title>pneu</title><script src="/phone/app/shell.js?v=x"></script>';
const CSS = 'body { margin: 0; }';
const JS = '(function () { document.title = "shell"; })();';
const DOC_URL = ORIGIN + '/phone/app/';
const CSS_URL = ORIGIN + '/phone/app/shell.css?v=' + sha(CSS);
const JS_URL = ORIGIN + '/phone/app/shell.js?v=' + sha(JS);
const DOC_HEADERS = [['Cache-Control', 'no-store'], ['Content-Security-Policy', "default-src 'none'"], ['Pneu-Policy', 'phone-shell']];
const SHELL = {
  version: 'v1',
  document: { url: '/phone/app/', sha256: sha(DOC), type: 'text/html; charset=utf-8', headers: DOC_HEADERS },
  files: [
    { url: '/phone/app/shell.css?v=' + sha(CSS), sha256: sha(CSS), type: 'text/css; charset=utf-8' },
    { url: '/phone/app/shell.js?v=' + sha(JS), sha256: sha(JS), type: 'text/javascript; charset=utf-8' },
  ],
};
const CACHE = 'pneu-shell-v1';
const GOOD = () => new Map([[DOC_URL, { body: DOC }], [CSS_URL, { body: CSS }], [JS_URL, { body: JS }]]);

// world is one worker: the script with SHELL in its place, run against
// fakes. server maps a URL to {status, body, type, redirected} or 'throw';
// anything else is a 404.
function world(server = GOOD()) {
  const src = SRC.replace('/*SHELL*/null', JSON.stringify(SHELL));
  assert.notEqual(src, SRC, 'the manifest has its place');
  const on = {};
  const store = new Map();
  const log = { fetched: [], passed: [], unregistered: 0, updated: 0, skipWaiting: 0, claimed: 0, putFails: false };
  let registered = true;
  const caches = {
    async open(name) {
      if (!store.has(name)) store.set(name, new Map());
      const c = store.get(name);
      return {
        async put(url, res) {
          if (log.putFails) throw new Error('quota');
          c.set(url, new Uint8Array(await res.arrayBuffer()));
        },
      };
    },
    async match(url, opts) {
      const c = store.get(opts && opts.cacheName);
      if (!c || !c.has(url)) return undefined;
      return new Response(c.get(url), { headers: { 'Content-Type': 'text/html', 'X-From-Cache': '1' } });
    },
    async keys() { return [...store.keys()]; },
    async delete(name) { return store.delete(name); },
  };
  async function fetch(input, init) {
    if (typeof input !== 'string') {
      log.passed.push(input);
      return new Response('from the network, as it was');
    }
    log.fetched.push({ url: input, init });
    const a = server.get(input) || { status: 404, body: 'not found' };
    if (a === 'throw') throw new TypeError('Load failed');
    return {
      status: a.status ?? 200, type: a.type ?? 'basic', redirected: !!a.redirected,
      async arrayBuffer() { return new TextEncoder().encode(a.body).buffer; },
    };
  }
  const self = {
    location: { origin: ORIGIN },
    addEventListener(type, f) { on[type] = f; },
    registration: {
      async unregister() { log.unregistered++; registered = false; return true; },
      async update() { log.updated++; if (!registered) throw new TypeError('uninstalling'); },
    },
    async skipWaiting() { log.skipWaiting++; },
    clients: { async claim() { log.claimed++; } },
  };
  vm.runInThisContext('(function (self, caches, fetch, crypto, Response) {\n' + src + '\n})')(self, caches, fetch, webcrypto, Response);
  assert.deepEqual(Object.keys(on).sort(), ['activate', 'fetch', 'install']);

  async function lifecycle(type) {
    const waits = [];
    on[type]({ waitUntil(p) { waits.push(p); } });
    assert.equal(waits.length, 1);
    return waits[0];
  }
  // request is a GET navigation to the launch unless said otherwise; the
  // properties the worker reads of it are recorded.
  function request(url, over = {}) {
    const r = { url, method: 'GET', mode: 'navigate', destination: 'document', headers: {}, body: null, ...over };
    const read = new Set();
    return { read, req: new Proxy(r, { get(t, k) { read.add(k); return t[k]; } }) };
  }
  // dispatch is one fetch event: what respondWith got (null for nothing),
  // its waitUntil promises, and what it read of the request.
  function dispatch(url, over) {
    const { read, req } = request(url, over);
    let answer = null;
    const waits = [];
    on.fetch({ request: req, respondWith(p) { assert.equal(answer, null); answer = Promise.resolve(p); }, waitUntil(p) { waits.push(p); } });
    const seen = new Set(read);
    return { answer, waits, read: seen, settled: () => Promise.all(waits) };
  }
  return { store, log, server, lifecycle, dispatch, install: () => lifecycle('install') };
}

async function installed(server) {
  const w = world(server);
  await w.install();
  assert.deepEqual([...w.store.keys()], [CACHE]);
  w.log.fetched = [];
  return w;
}

const text = async (res) => new TextDecoder().decode(await res.arrayBuffer());
const tamper = (w, url, body) => w.store.get(CACHE).set(url, new TextEncoder().encode(body));

test('only the exact launch navigation and the listed files get respondWith; the rest is let through unread', async () => {
  const w = await installed();
  assert.notEqual(w.dispatch(DOC_URL).answer, null);
  for (const u of [CSS_URL, JS_URL]) {
    for (const mode of ['no-cors', 'cors', 'same-origin']) assert.notEqual(w.dispatch(u, { mode, destination: 'script' }).answer, null, u + ' ' + mode);
  }
  const passed = [
    [DOC_URL, { method: 'POST' }],
    [DOC_URL, { method: 'HEAD' }],
    [DOC_URL, { mode: 'cors', destination: '' }],
    [DOC_URL, { mode: 'same-origin', destination: '' }],
    [DOC_URL, { destination: 'iframe' }],
    [DOC_URL + '?x=1', {}],
    [DOC_URL + '?', {}],
    [DOC_URL + '#top', {}],
    [ORIGIN + '/phone/app/index.html', {}],
    [ORIGIN + '/phone/app/sub', {}],
    [ORIGIN + '/phone/app/sub/', {}],
    [ORIGIN + '/phone/app', {}],
    [ORIGIN + '/', {}],
    [ORIGIN + '/thread/abc', {}],
    [JS_URL, {}],                                      // a navigation to a file
    [CSS_URL, { destination: 'style', mode: 'navigate' }],
    [ORIGIN + '/phone/app/shell.js', { mode: 'no-cors', destination: 'script' }],
    [ORIGIN + '/phone/app/shell.js?v=' + sha('other'), { mode: 'no-cors', destination: 'script' }],
    [JS_URL + '&x', { mode: 'no-cors', destination: 'script' }],
    [JS_URL, { method: 'POST', mode: 'cors', destination: '' }],
    ['https://other.example/phone/app/', {}],
    ['https://other.example/phone/app/shell.js?v=' + sha(JS), { mode: 'no-cors', destination: 'script' }],
    [ORIGIN + '/phone/notify/state', { mode: 'cors', destination: '' }],
    // The shell's own requests, from the page the worker controls: they
    // reach its fetch handler whatever their path, and pass because it
    // returns before respondWith for anything not on its list.
    [ORIGIN + '/phone/checkin', { mode: 'cors', destination: '' }],
    [ORIGIN + '/phone/snapshot', { mode: 'cors', destination: '' }],
    [ORIGIN + '/tag', { method: 'POST', mode: 'cors', destination: '' }],
  ];
  for (const [u, over] of passed) {
    const d = w.dispatch(u, over);
    assert.equal(d.answer, null, u + ' ' + JSON.stringify(over));
    assert.equal(d.waits.length, 0);
    for (const k of d.read) assert.ok(['method', 'url', 'mode', 'destination'].includes(k), u + ' read ' + String(k));
    if (over.method && over.method !== 'GET') assert.deepEqual([...d.read], ['method']);
  }
  assert.deepEqual(w.log.fetched, []);
  assert.deepEqual(w.log.passed, []);
});

test('install: whole or nothing, every URL fetched past the HTTP cache and hashed', async () => {
  const w = await installed();
  assert.deepEqual([...w.store.get(CACHE).keys()].sort(), [CSS_URL, DOC_URL, JS_URL].sort());
  assert.equal(w.log.skipWaiting, 1);

  const fresh = world();
  await fresh.install();
  for (const f of fresh.log.fetched) assert.deepEqual(f.init, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual' });
  assert.deepEqual(fresh.log.fetched.map((f) => f.url).sort(), [CSS_URL, DOC_URL, JS_URL].sort());

  const bad = [
    ['other bytes', { body: JS + ' ' }],
    ['a 404', { status: 404, body: JS }],
    ['a 403', { status: 403, body: JS }],
    ['a redirect', { status: 0, type: 'opaqueredirect', body: '' }],
    ['redirected', { redirected: true, body: JS }],
    ['opaque', { type: 'opaque', status: 0, body: JS }],
    ['unreachable', 'throw'],
  ];
  for (const [what, a] of bad) {
    const server = GOOD();
    server.set(JS_URL, a);
    const v = world(server);
    await assert.rejects(v.install(), what);
    assert.deepEqual([...v.store.keys()], [], what + ': a cache was left');
    assert.equal(v.log.skipWaiting, 0, what);
  }
  // A write that fails part way: the cache it was filling goes too.
  const v = world();
  v.log.putFails = true;
  await assert.rejects(v.install());
  assert.deepEqual([...v.store.keys()], []);
  assert.equal(v.log.skipWaiting, 0);
});

test('activate deletes only its own prefix\'s other caches, then claims', async () => {
  const w = await installed();
  w.store.set('pneu-shell-old', new Map());
  w.store.set('someone-else', new Map());
  await w.lifecycle('activate');
  assert.deepEqual([...w.store.keys()].sort(), [CACHE, 'someone-else']);
  assert.equal(w.log.claimed, 1);
});

test('a whole version launches from the phone, with the script\'s headers, and asks for an update', async () => {
  const w = await installed();
  const d = w.dispatch(DOC_URL);
  const res = await d.answer;
  assert.equal(await text(res), DOC);
  assert.equal(res.headers.get('Content-Type'), SHELL.document.type);
  for (const [k, v] of DOC_HEADERS) assert.equal(res.headers.get(k), v);
  assert.equal(res.headers.get('X-From-Cache'), null);
  await d.settled();
  assert.equal(w.log.updated, 1);
  assert.deepEqual(w.log.fetched, []);
  assert.deepEqual(w.log.passed, []);
  // A file: the cache's bytes, the script's headers.
  const f = await w.dispatch(JS_URL, { mode: 'no-cors', destination: 'script' }).answer;
  assert.equal(await text(f), JS);
  assert.equal(f.headers.get('Content-Type'), SHELL.files[1].type);
  assert.equal(f.headers.get('X-Content-Type-Options'), 'nosniff');
  assert.equal(f.headers.get('X-From-Cache'), null);
});

test('a cache entry with wrong bytes is never answered', async () => {
  // A file: the server's listed bytes, put back; the server's other bytes
  // too: an error.
  let w = await installed();
  tamper(w, JS_URL, 'document.title = "tampered";');
  let f = await w.dispatch(JS_URL, { mode: 'no-cors', destination: 'script' }).answer;
  assert.equal(await text(f), JS);
  assert.equal(new TextDecoder().decode(w.store.get(CACHE).get(JS_URL)), JS);
  tamper(w, JS_URL, 'document.title = "tampered";');
  w.server.set(JS_URL, { body: 'document.title = "tampered";' });
  f = await w.dispatch(JS_URL, { mode: 'no-cors', destination: 'script' }).answer;
  assert.equal(f.type, 'error');
  w.server.set(JS_URL, 'throw');
  f = await w.dispatch(JS_URL, { mode: 'no-cors', destination: 'script' }).answer;
  assert.equal(f.type, 'error');

  // The document: never the tampered bytes, from the cache or as served.
  for (const server of ['good', 'tampered', 'throw']) {
    w = await installed();
    tamper(w, DOC_URL, '<!doctype html><title>tampered</title>');
    if (server === 'tampered') w.server.set(DOC_URL, { body: '<!doctype html><title>tampered</title>' });
    if (server === 'throw') w.server.set(DOC_URL, 'throw');
    const d = w.dispatch(DOC_URL);
    const res = await d.answer;
    await d.settled();
    if (server === 'good') {
      assert.equal(await text(res), DOC);
      assert.equal(w.log.passed.length, 0);
    } else {
      assert.equal(await text(res), 'from the network, as it was', server);
      assert.equal(w.log.passed.length, 1, server);
    }
  }
  // A launch with the script's entry tampered and the server answering
  // other bytes: never the document that would run it.
  w = await installed();
  tamper(w, JS_URL, 'document.title = "tampered";');
  w.server.set(JS_URL, { body: 'document.title = "tampered";' });
  const res = await w.dispatch(DOC_URL).answer;
  assert.equal(await text(res), 'from the network, as it was');
});

test('repair: a missing entry is fetched, checked and put back before the launch is answered from the phone', async () => {
  const w = await installed();
  w.store.get(CACHE).delete(JS_URL);
  let d = w.dispatch(DOC_URL);
  assert.equal(await text(await d.answer), DOC);
  await d.settled();
  assert.deepEqual(w.log.fetched.map((f) => f.url), [JS_URL]);
  assert.equal(new TextDecoder().decode(w.store.get(CACHE).get(JS_URL)), JS);
  assert.equal(w.log.unregistered, 0);

  // Caches emptied (Clear-Site-Data), the server up: the whole version
  // again, then offline it still launches.
  w.store.clear();
  w.log.fetched = [];
  d = w.dispatch(DOC_URL);
  assert.equal(await text(await d.answer), DOC);
  await d.settled();
  assert.deepEqual(w.log.fetched.map((f) => f.url).sort(), [CSS_URL, DOC_URL, JS_URL].sort());
  for (const u of [CSS_URL, DOC_URL, JS_URL]) w.server.set(u, 'throw');
  w.log.fetched = [];
  assert.equal(await text(await w.dispatch(DOC_URL).answer), DOC);
  assert.deepEqual(w.log.fetched, []);

  // A file fetched past an empty cache is written back.
  w.store.clear();
  for (const u of [CSS_URL, DOC_URL, JS_URL]) w.server.set(u, GOOD().get(u));
  assert.equal(await text(await w.dispatch(CSS_URL, { mode: 'no-cors', destination: 'style' }).answer), CSS);
  assert.equal(new TextDecoder().decode(w.store.get(CACHE).get(CSS_URL)), CSS);
  w.server.set(CSS_URL, 'throw');
  assert.equal(await text(await w.dispatch(CSS_URL, { mode: 'no-cors', destination: 'style' }).answer), CSS);
  assert.equal(w.log.unregistered, 0);
});

test('the server unreachable: the launch goes to the network as it was, and the worker stays', async () => {
  const w = await installed();
  w.store.get(CACHE).delete(JS_URL);
  w.store.get(CACHE).delete(CSS_URL);
  w.server.set(JS_URL, 'throw');
  w.server.set(CSS_URL, 'throw');
  let d = w.dispatch(DOC_URL);
  assert.equal(await text(await d.answer), 'from the network, as it was');
  await d.settled();
  assert.equal(w.log.passed.length, 1);
  assert.equal(w.log.passed[0].url, DOC_URL);
  assert.equal(w.log.unregistered, 0);
  assert.equal(w.log.updated, 1);
  // One unreachable and one repaired: still not whole, still kept; the one
  // repaired is put back.
  w.server.set(CSS_URL, { body: CSS });
  d = w.dispatch(DOC_URL);
  assert.equal(await text(await d.answer), 'from the network, as it was');
  await d.settled();
  assert.equal(w.log.unregistered, 0);
  assert.ok(w.store.get(CACHE).has(CSS_URL));
  assert.equal(w.store.get(CACHE).has(JS_URL), false);
});

test('the server answering anything but the listed bytes retires the worker and passes the launch on', async () => {
  const answers = [
    ['a later build: 404', { status: 404, body: 'not found' }],
    ['no session: 403', { status: 403, body: 'forbidden' }],
    ['other bytes', { body: JS + '\n// later' }],
    ['a 500', { status: 500, body: JS }],
    ['a redirect', { status: 0, type: 'opaqueredirect', body: '' }],
  ];
  for (const [what, a] of answers) {
    for (const missing of [JS_URL, DOC_URL]) {
      const w = await installed();
      w.store.get(CACHE).delete(missing);
      w.server.set(missing, a);
      const d = w.dispatch(DOC_URL);
      assert.equal(await text(await d.answer), 'from the network, as it was', what);
      await d.settled();
      assert.equal(w.log.unregistered, 1, what);
      assert.equal(w.log.passed.length, 1, what);
      assert.equal(w.log.updated, 1, what + ': the update is asked for, its error swallowed');
    }
  }
  // Wrong for one, unreachable for another: the server answered, so the
  // worker retires.
  const w = await installed();
  w.store.get(CACHE).delete(JS_URL);
  w.store.get(CACHE).delete(CSS_URL);
  w.server.set(JS_URL, { status: 404, body: '' });
  w.server.set(CSS_URL, 'throw');
  await w.dispatch(DOC_URL).answer;
  assert.equal(w.log.unregistered, 1);
});
