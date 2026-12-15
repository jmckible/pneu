// node --test web/shell.test.js — the shell's check-in (web/static/shell.js,
// docs/phone-local.md "As built: 1c"): which answers are read and what the
// shell does with each, as pure functions (exported under node), and the
// whole script run in a page made of fakes: its admission, its worker
// registration, the check-in's timing and flight, the copy's database and
// retiring.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const S = require('./static/shell.js');

const SRC = fs.readFileSync(path.join(__dirname, 'static/shell.js'), 'utf8');
const N = S.SHELL_NUMBER;
const M = 'a1b2c3d4e5f60718.3';
const OTHER = 'a1b2c3d4e5f60718.2';

// seen is an answer as the shell reads one: a 200 of the server's JSON
// unless told otherwise.
function seen(over = {}) {
  const text = 'text' in over ? over.text : `{"version":1,"session":true,"reset":"${M}","oldest":1}`;
  return {
    type: 'basic', redirected: false, status: 200, instance: 'abc123', ctype: 'application/json',
    bytes: typeof text === 'string' ? Buffer.byteLength(text) : 0, text, ...over,
  };
}
const body = (text) => seen({ text });
const withReset = (r) => body(`{"version":1,"session":true,"reset":${JSON.stringify(r)},"oldest":1}`);

test('the server exports its number and nothing runs under node', () => {
  assert.equal(N, 1);
  assert.deepEqual(Object.keys(S).sort(), ['GONE', 'SHELL_NUMBER', 'UNREAD', 'decide', 'readAnswer', 'workerGone']);
});

test('the two shapes are read', () => {
  assert.deepEqual(S.readAnswer(seen()), { session: true, reset: M, oldest: 1 });
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":false}')), { session: false });
  // Key order and the media type's parameters don't matter; the bound does.
  assert.deepEqual(S.readAnswer(body('{"oldest":2,"reset":"0000000000000000.0","session":true,"version":1}')),
    { session: true, reset: '0000000000000000.0', oldest: 2 });
  assert.deepEqual(S.readAnswer(seen({ ctype: 'Application/JSON; charset=utf-8' })), { session: true, reset: M, oldest: 1 });
  for (const mark of ['ffffffffffffffff.9999999', '0000000000000000.0', '0123456789abcdef.1']) {
    assert.deepEqual(S.readAnswer(withReset(mark)), { session: true, reset: mark, oldest: 1 }, mark);
  }
  // The snapshot's hash, or none, is read past.
  for (const sum of ['', 'a'.repeat(64), '0123456789abcdef'.repeat(4)]) {
    assert.deepEqual(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"snapshot":"${sum}"}`)), { session: true, reset: M, oldest: 1 }, sum);
  }
  for (const sum of ['"' + 'A'.repeat(64) + '"', '"' + 'a'.repeat(63) + '"', '"' + 'a'.repeat(65) + '"', 'null', '0', '"g' + 'a'.repeat(63) + '"']) {
    assert.equal(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"snapshot":${sum}}`)), null, sum);
  }
  const pad = '{"version":1,"session":false}' + ' '.repeat(512 - 29);
  assert.deepEqual(S.readAnswer(body(pad)), { session: false });
  // A 404 from pneu is GONE, whatever its body.
  assert.equal(S.readAnswer(seen({ status: 404, ctype: 'text/plain', text: null, bytes: 0 })), S.GONE);
  // The largest oldest is read, and retires this shell.
  const big = S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":${Number.MAX_SAFE_INTEGER}}`));
  assert.deepEqual(big, { session: true, reset: M, oldest: Number.MAX_SAFE_INTEGER });
  assert.equal(S.decide(big, false, M, N), 'retire');
});

test('numbers and keys are judged as JSON.parse reads them', () => {
  assert.deepEqual(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1.0}`)), { session: true, reset: M, oldest: 1 });
  assert.deepEqual(S.readAnswer(body(`{"version":1,"session":true,"reset":"${M}","oldest":1e0}`)), { session: true, reset: M, oldest: 1 });
  assert.deepEqual(S.readAnswer(body('{"version":1.0,"session":false}')), { session: false });
  assert.deepEqual(S.readAnswer(body('{"version":1,"session":true,"session":false}')), { session: false });
  assert.deepEqual(S.readAnswer(body(`{"version":1,"session":false,"session":true,"reset":"${OTHER}","reset":"${M}","oldest":1}`)),
    { session: true, reset: M, oldest: 1 });
});

test('anything else is not an answer', () => {
  const bad = {
    'not basic': seen({ type: 'opaqueredirect', status: 0 }),
    'cors': seen({ type: 'cors' }),
    'redirected': seen({ redirected: true }),
    'no instance': seen({ instance: null }),
    'an empty instance': seen({ instance: '' }),
    'a 404 without instance': seen({ status: 404, instance: null }),
    'a 404 not basic': seen({ status: 404, type: 'cors' }),
    'a 500': seen({ status: 500 }),
    'a 403': seen({ status: 403 }),
    'a 204': seen({ status: 204 }),
    'a 302': seen({ status: 302 }),
    'text/plain': seen({ ctype: 'text/plain' }),
    'no type': seen({ ctype: null }),
    'json-ish type': seen({ ctype: 'application/jsonx' }),
    'unread body': seen({ text: null }),
    'over 512 bytes': body('{"version":1,"session":false}' + ' '.repeat(512 - 28)),
    'not JSON': body('{"version":1,'),
    'empty': body(''),
    'null': body('null'),
    'an array': body('[1]'),
    'a string': body('"x"'),
    'a number': body('1'),
    'version 2': body('{"version":2,"session":false}'),
    'version "1"': body('{"version":"1","session":false}'),
    'version 1.5': body('{"version":1.5,"session":false}'),
    'no version': body('{"session":false}'),
    'session "false"': body('{"version":1,"session":"false"}'),
    'session 0': body('{"version":1,"session":0}'),
    'session 1': body(`{"version":1,"session":1,"reset":"${M}","oldest":1}`),
    'session "true"': body(`{"version":1,"session":"true","reset":"${M}","oldest":1}`),
    'session {}': body(`{"version":1,"session":{},"reset":"${M}","oldest":1}`),
    'session false with reset': body(`{"version":1,"session":false,"reset":"${M}"}`),
    'session false with oldest': body(`{"version":1,"session":false,"reset":"${M}","oldest":1}`),
    'session true alone': body('{"version":1,"session":true}'),
    'session true without oldest': body(`{"version":1,"session":true,"reset":"${M}"}`),
    'session true without reset': body('{"version":1,"session":true,"oldest":1}'),
    'a wrong key for reset': body(`{"version":1,"session":true,"rest":"${M}","oldest":1}`),
    'a wrong key for oldest': body(`{"version":1,"session":true,"reset":"${M}","olde":1}`),
    'a wrong key for session': body('{"version":1,"sesion":false}'),
    'an extra key': body(`{"version":1,"session":true,"reset":"${M}","oldest":1,"x":1}`),
    'an extra key, no session': body('{"version":1,"session":false,"x":1}'),
    'oldest 0': body(`{"version":1,"session":true,"reset":"${M}","oldest":0}`),
    'oldest -1': body(`{"version":1,"session":true,"reset":"${M}","oldest":-1}`),
    'oldest 1.5': body(`{"version":1,"session":true,"reset":"${M}","oldest":1.5}`),
    'oldest "1"': body(`{"version":1,"session":true,"reset":"${M}","oldest":"1"}`),
    'oldest past safe': body(`{"version":1,"session":true,"reset":"${M}","oldest":9007199254740992}`),
    '__proto__': body('{"version":1,"session":false,"__proto__":{}}'),
  };
  const h = 'a1b2c3d4e5f60718';
  const marks = [3, '3', h, h + '.', '.3', h + '.2.3', h + '.-2', ' ' + h + '.2', h + '.2 ', h + '.12345678', h.slice(1) + '.2', h + '0.2',
    h.toUpperCase() + '.2', h.slice(1) + 'g.2', h.slice(1) + '１.2', '1797300000.3', '0.0', h + '.1e3', null, [1], { a: 1 }, '', h + '.2\n',
    true, 1.5];
  for (const mark of marks) bad['reset ' + JSON.stringify(mark)] = withReset(mark);
  bad['reset missing its quotes'] = body(`{"version":1,"session":true,"reset":${M},"oldest":1}`);
  for (const [name, s] of Object.entries(bad)) {
    assert.equal(S.readAnswer(s), null, name);
    assert.equal(S.decide(S.readAnswer(s), true, undefined, N), 'nothing', name);
  }
  assert.equal(S.readAnswer(null), null);
  assert.equal(S.readAnswer(undefined), null);
});

test('what the shell does with each answer', () => {
  const ok = (reset, oldest = 1) => ({ session: true, reset, oldest });
  const rows = [
    ['session, the shell older than the oldest', ok(M, N + 1), M, 'retire'],
    ['session, the shell older, none recorded', ok(M, N + 1), undefined, 'retire'],
    ['session, the shell older, unreadable', ok(M, N + 1), S.UNREAD, 'retire'],
    ['session, none recorded', ok(M), undefined, 'record'],
    ['session, the same mark', ok(M), M, 'current'],
    ['session, the same mark, all zeros', ok('0000000000000000.0'), '0000000000000000.0', 'current'],
    ['session, another count recorded', ok(M), 'a1b2c3d4e5f60718.4', 'retire'],
    ['session, another pairing recorded', ok(M), 'b1b2c3d4e5f60718.3', 'retire'],
    ['session, a number recorded', ok('0000000000000003.0'), 3, 'retire'],
    ['session, null recorded', ok(M), null, 'retire'],
    ['session, unreadable', ok(M), S.UNREAD, 'nothing'],
    ['session, the shell exactly the oldest', ok(M, N), M, 'current'],
    ['no session', { session: false }, M, 'retire'],
    ['no session, none recorded', { session: false }, undefined, 'retire'],
    ['no session, unreadable', { session: false }, S.UNREAD, 'retire'],
    ['nothing read', null, M, 'nothing'],
  ];
  for (const [name, a, recorded, want] of rows) {
    assert.equal(S.decide(a, false, recorded, N), want, name);
  }
  // The rollback takes two 404s from pneu: the check-in's and the
  // worker script's.
  const gone = (over) => seen({ status: 404, ctype: 'text/plain', text: null, bytes: 0, ...over });
  assert.equal(S.workerGone(gone()), true);
  for (const [name, w] of Object.entries({
    'the script answers': seen({ ctype: 'text/javascript' }),
    'a 404 without instance': gone({ instance: null }),
    'a 404 not basic': gone({ type: 'cors' }),
    'a redirect': seen({ type: 'opaqueredirect', status: 0 }),
    'redirected': gone({ redirected: true }),
    'a 500': gone({ status: 500 }),
    'none': null,
  })) {
    assert.equal(S.workerGone(w), false, name);
    assert.equal(S.decide(S.GONE, S.workerGone(w), M, N), 'nothing', name);
  }
  assert.equal(S.decide(S.GONE, true, M, N), 'retire');
  assert.equal(S.decide(S.GONE, true, undefined, N), 'retire');
  assert.equal(S.decide(S.readAnswer(gone()), S.workerGone(gone()), M, N), 'retire');
});

// ---- the whole script, in a page of fakes ----------------------------------

const ORIGIN = 'https://host.tailnet-example.ts.net:7321';
const SHELL_SCOPE = ORIGIN + '/phone/app/';
const PUSH_SCOPE = ORIGIN + '/phone/push/';
const CHECKIN_INIT = { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: {} };
const PROBE_INIT = { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: { 'Service-Worker': 'script' } };

function deferred() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}

// once is a hook that acts on its first call alone.
function once(f) {
  let used = false;
  return (...a) => (used ? undefined : (used = true, f(...a)));
}

async function flush() {
  for (let i = 0; i < 60; i++) await new Promise((r) => setImmediate(r));
}

// An answer as the fake server gives one: from pneu (Pneu-Instance) unless
// instance is null.
const answer = (status, ctype, text, over = {}) => ({ status, ctype, body: text, instance: 'i1', ...over });
const sessionAnswer = (mark, oldest = 1) => answer(200, 'application/json', `{"version":1,"session":true,"reset":"${mark}","oldest":${oldest}}`);

function defaultServer(st, url) {
  if (url === '/phone/checkin') return sessionAnswer(st.mark);
  if (url === '/phone/app/worker.js') return answer(200, 'text/javascript', '//');
  return answer(404, 'text/plain', 'not found');
}

// phone is what outlives one launch: the registrations, Cache Storage, the
// copy's database, the server, and a log of every effect in order (st.log).
// Hooks (st.hooks) hold or change one kind of call: each is called with
// the call and returns undefined for the default. registerSlot is the
// slot a registration register() makes holds its worker in.
function phone(over = {}) {
  const st = {
    mark: M, standalone: true, referrer: '', controller: true, registerSlot: 'active',
    caches: new Set(['pneu-shell-v1']), regs: [], idb: new Map([['reset', M]]), dbExists: true,
    log: [], hooks: {}, server: defaultServer, ...over,
  };
  if (!over.regs) st.regs = [registration(st, '/phone/app/', '/phone/app/worker.js'), registration(st, '/phone/push/', '/phone/push/worker.js')];
  return st;
}

// registration is one with its worker in slot alone.
function registration(st, scope, script, slot = 'active') {
  const r = {
    scope: ORIGIN + scope, active: null, waiting: null, installing: null,
    unregister() {
      st.log.push('unregister ' + this.scope);
      if (st.hooks.unregister) {
        const r = st.hooks.unregister(this);
        if (r !== undefined) return r;
      }
      drop(st, this);
      return Promise.resolve(true);
    },
    update() {
      st.log.push('update');
      return (st.hooks.update && st.hooks.update()) || Promise.resolve();
    },
  };
  r[slot] = { scriptURL: ORIGIN + script };
  return r;
}

function drop(st, r) {
  st.regs = st.regs.filter((x) => x !== r);
}

const shellRegs = (st) => st.regs.filter((r) => r.scope === SHELL_SCOPE);
const effects = (st) => st.log.filter((e) => /^(unregister|delete cache|delete reset|put reset|replace|reload)/.test(e));

// Every page launched in a test, so that each test ends by finding none
// collected an exception: from a handler the page added, a frame or timer
// callback, or a fake the page misused. A test whose subject is one says
// so with L.expectErrors().
let pages = [];
test.afterEach(() => {
  const all = pages;
  pages = [];
  for (const L of all) {
    if (!L.errorsExpected) assert.deepEqual(L.errors, [], 'an exception the harness collected');
  }
});

// launch runs the whole script as an admitted Home Screen launch (unless
// st says otherwise) over st, and returns the page.
function launch(st, opts = {}) {
  const attrs = new Map();
  const docOn = {};
  const winOn = {};
  const line = { textContent: '' };
  const L = { fetches: [], frames: [], sw: [], swOn: {}, moves: [], idbOpens: 0, errors: [], attrs, line, docOn, winOn, errorsExpected: false };
  L.expectErrors = () => { L.errorsExpected = true; };
  pages.push(L);
  // misuse records a call no browser would accept, and throws as one would.
  const misuse = (ok, what, E = TypeError) => {
    if (ok) return;
    const e = new E(what);
    L.errors.push(e);
    throw e;
  };
  const guarded = (f) => (...a) => {
    try { return f(...a); } catch (e) { L.errors.push(e); return undefined; }
  };
  const doc = {
    readyState: opts.readyState || 'interactive',
    visibilityState: opts.hidden ? 'hidden' : 'visible',
    referrer: st.referrer,
    documentElement: {
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
    },
    addEventListener(t, f) { (docOn[t] ||= []).push(f); },
    getElementById(id) { return id === 'launch' ? line : null; },
  };
  const win = { addEventListener(t, f) { (winOn[t] ||= []).push(f); } };
  const sw = {
    controller: st.controller ? { scriptURL: ORIGIN + '/phone/app/worker.js' } : null,
    getRegistrations() {
      L.sw.push('getRegistrations');
      const h = st.hooks.getRegistrations && st.hooks.getRegistrations();
      return (h || Promise.resolve()).then(() => st.regs.slice());
    },
    register(script, o) {
      L.sw.push('register');
      st.log.push('register');
      const make = () => {
        let r = st.regs.find((x) => x.scope === ORIGIN + o.scope);
        if (!r) st.regs.push(r = registration(st, o.scope, script, st.registerSlot));
        return r;
      };
      const h = st.hooks.register && st.hooks.register();
      return (h || Promise.resolve()).then(make);
    },
    addEventListener(t, f) { L.sw.push('addEventListener'); L.swOn[t] = f; },
  };
  let listings = 0;
  const caches = {
    keys() {
      listings++;
      const h = st.hooks.cacheKeys && st.hooks.cacheKeys(listings);
      return (h || Promise.resolve()).then(() => [...st.caches]);
    },
    delete(name) {
      st.log.push('delete cache ' + name);
      const h = st.hooks.cacheDelete && st.hooks.cacheDelete(name);
      return Promise.resolve(h !== undefined ? h : st.caches.delete(name));
    },
  };
  // The copy's database as IndexedDB runs one: a write in a readonly
  // transaction throws; a transaction's requests succeed first, each
  // request's result set then, and the transaction completes after, the
  // hook st.hooks.tx(mode, ops) able to hold it between or end it in
  // 'fail' (a request's error: the transaction's error, then its abort)
  // or 'abort' (aborted after its requests succeeded: abort alone, no
  // error); its writes reach st.idb only on completion.
  function database() {
    return {
      close() {},
      createObjectStore(name) { misuse(name === 'meta', 'store ' + name); st.log.push('create meta'); },
      transaction(name, mode) {
        misuse(name === 'meta', 'store ' + name, Error);
        misuse(mode === 'readonly' || mode === 'readwrite', 'mode ' + mode);
        const tx = { mode, error: null };
        const ops = [];
        tx.objectStore = (n) => {
          misuse(n === 'meta', 'store ' + n, Error);
          const request = (op, k, v) => {
            if (op !== 'get' && mode !== 'readwrite') {
              const e = new Error('a ' + op + ' in a readonly transaction');
              e.name = 'ReadOnlyError';
              throw e;
            }
            const req = { result: undefined, error: null, op, key: k };
            ops.push([op, k, v, req]);
            return req;
          };
          return {
            get(k) { return request('get', k); },
            put(v, k) { return request('put', k, v); },
            delete(k) { return request('delete', k); },
          };
        };
        setImmediate(async () => {
          const view = new Map(st.idb);
          for (const [op, k, v, req] of ops) {
            if (op === 'get') req.result = view.get(k);
            if (op === 'put') { view.set(k, v); req.result = k; }
            if (op === 'delete') view.delete(k);
            if (req.onsuccess) guarded(req.onsuccess)();
          }
          const outcome = st.hooks.tx && await st.hooks.tx(mode, ops);
          if (outcome === 'fail') {
            tx.error = new Error('the transaction failed');
            if (tx.onerror) guarded(tx.onerror)();
            if (tx.onabort) guarded(tx.onabort)();
            return;
          }
          if (outcome === 'abort') {
            if (tx.onabort) guarded(tx.onabort)();
            return;
          }
          for (const [op, k, v] of ops) {
            if (op === 'put') st.idb.set(k, v);
            if (op === 'delete') st.idb.delete(k);
            if (op !== 'get') st.log.push(op + ' ' + k);
          }
          if (tx.oncomplete) guarded(tx.oncomplete)();
        });
        return tx;
      },
    };
  }
  const indexedDB = {
    open(name, version) {
      misuse(name === 'pneu-local' && version === 1, 'open ' + name + ' ' + version);
      L.idbOpens++;
      const req = { result: undefined, error: null };
      setImmediate(() => {
        if (st.hooks.open && st.hooks.open() === 'fail') {
          req.error = new Error('the database could not be opened');
          if (req.onerror) guarded(req.onerror)();
          return;
        }
        req.result = database();
        if (!st.dbExists) {
          st.dbExists = true;
          guarded(req.onupgradeneeded)();
        }
        guarded(req.onsuccess)();
      });
      return req;
    },
  };
  function fetch(url, init) {
    if (st.hooks.fetchThrow && st.hooks.fetchThrow(url)) throw new TypeError('refused at once');
    L.fetches.push({ url, init });
    return Promise.resolve(st.server(st, url, init)).then((a) => {
      if (a === 'throw') throw new TypeError('Load failed');
      const h = { 'content-type': a.ctype ?? null, 'pneu-instance': a.instance ?? null };
      return {
        type: a.type ?? 'basic', redirected: !!a.redirected, status: a.status ?? 200,
        headers: { get(k) { return h[k.toLowerCase()] ?? null; } },
        async arrayBuffer() { return new TextEncoder().encode(a.body ?? '').buffer; },
      };
    });
  }
  const location = {
    origin: ORIGIN,
    reload() { L.moves.push('reload'); st.log.push('reload'); },
    replace(u) { L.moves.push('replace ' + u); st.log.push('replace ' + u); },
  };
  const navigator = { standalone: st.standalone, serviceWorker: sw };
  const run = vm.runInThisContext('(function (window, document, navigator, location, caches, indexedDB, fetch, requestAnimationFrame, setTimeout, TextDecoder, URL) {\n' +
    (opts.src || SRC) + '\n})');
  run(win, doc, navigator, location, caches, indexedDB, fetch, (f) => { L.frames.push(f); }, (f) => setImmediate(guarded(f)), TextDecoder, URL);

  const fire = (list, ev) => {
    for (const f of list || []) guarded(f)(ev);
  };
  L.frame = () => { for (const f of L.frames.splice(0)) guarded(f)(); };
  L.show = () => { doc.visibilityState = 'visible'; fire(docOn.visibilitychange, {}); };
  L.hide = () => { doc.visibilityState = 'hidden'; fire(docOn.visibilitychange, {}); };
  L.pageshow = (persisted) => fire(winOn.pageshow, { persisted });
  L.touch = (type, n) => fire(winOn[type], { touches: { length: n } });
  L.controllerchange = () => fire([L.swOn.controllerchange], {});
  L.checkin = () => attrs.get('data-checkin') ?? null;
  L.checkins = () => L.fetches.filter((f) => f.url === '/phone/checkin').length;
  return L;
}

// launched is a launch past its first frame, with everything it started
// settled.
async function launched(st, opts) {
  const L = launch(st, opts);
  await flush();
  L.frame();
  await flush();
  return L;
}

// retired: the shell's registration, its caches and the recorded mark gone,
// the push registration and any other cache kept, and one move, to /.
function assertRetired(st, L, otherCaches = []) {
  assert.deepEqual(st.regs.map((r) => r.scope), [PUSH_SCOPE]);
  assert.deepEqual([...st.caches], otherCaches);
  assert.equal(st.idb.has('reset'), false);
  assert.deepEqual(L.moves, ['replace /']);
  assert.equal(L.checkin(), null);
}

// untouched: everything as phone() made it, and no move.
function assertUntouched(st, L) {
  assert.deepEqual(st.regs.map((r) => r.scope), [SHELL_SCOPE, PUSH_SCOPE]);
  assert.deepEqual([...st.caches], ['pneu-shell-v1']);
  assert.equal(st.idb.get('reset'), M);
  assert.deepEqual(L.moves, []);
  assert.deepEqual(effects(st), []);
}

test('an admitted launch registers, checks in once after its first frame, and is current with the mark it recorded', async () => {
  const st = phone({ idb: new Map(), dbExists: false });
  const L = launch(st);
  assert.equal(L.attrs.has('data-admitted'), true);
  await flush();
  assert.equal(L.checkins(), 0);
  assert.deepEqual(L.sw, ['addEventListener', 'getRegistrations', 'register']);
  assert.deepEqual(st.log, ['register', 'update']);
  L.frame();
  await flush();
  assert.deepEqual(L.fetches, [{ url: '/phone/checkin', init: CHECKIN_INIT }]);
  assert.equal(st.idb.get('reset'), M);
  assert.equal(L.checkin(), 'current');
  assert.equal(L.line.textContent, 'pneu is installed on this phone. Nothing is saved on it yet.');

  const again = await launched(st);
  assert.equal(again.checkin(), 'current');
  assert.deepEqual(effects(st), ['put reset']);
  assert.deepEqual(again.moves, []);
});

test('another mark retires in order: the registration, then the shell caches, then the mark, then one move to /', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.caches.add('another-origin-thing');
  const L = await launched(st);
  assertRetired(st, L, ['another-origin-thing']);
  assert.deepEqual(effects(st), ['unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1', 'delete reset', 'replace /']);
  // Returns after it check in no more.
  L.show();
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 1);
});

test('no session, and a shell older than the oldest, retire', async () => {
  for (const a of [answer(200, 'application/json', '{"version":1,"session":false}'), sessionAnswer(M, N + 1)]) {
    const st = phone({ server: (s, url) => (url === '/phone/checkin' ? a : defaultServer(s, url)) });
    assertRetired(st, await launched(st));
  }
});

test('retiring waits for the register and update chain in flight, and then registers and updates nothing', async () => {
  // Held at the worker check: register is never called.
  let st = phone({ idb: new Map([['reset', OTHER]]) });
  const listed = deferred();
  st.hooks.getRegistrations = once(() => listed.promise);
  let L = await launched(st);
  assert.deepEqual(effects(st), []);
  listed.resolve();
  await flush();
  assert.equal(L.sw.includes('register'), false);
  assertRetired(st, L);

  // Held at register: update is never called, and nothing is unregistered
  // before it settles.
  st = phone({ idb: new Map([['reset', OTHER]]) });
  const registered = deferred();
  st.hooks.register = once(() => registered.promise);
  L = await launched(st);
  assert.deepEqual(effects(st), []);
  registered.resolve();
  await flush();
  assert.equal(st.log.includes('update'), false);
  assertRetired(st, L);
  assert.deepEqual(st.log.slice(0, 2), ['register', 'unregister ' + SHELL_SCOPE]);
});

test('a reload waiting on a finger is dropped when retiring begins, a new controller then moves nothing, and the one move to / waits for the finger', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  const unregistered = deferred();
  st.hooks.unregister = (r) => unregistered.promise.then((v) => { drop(st, r); return v; });
  const L = launch(st);
  await flush();
  L.touch('touchstart', 1);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.frame();
  await flush();
  assert.deepEqual(effects(st), ['unregister ' + SHELL_SCOPE]);
  L.touch('touchend', 0);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.touch('touchstart', 1);
  unregistered.resolve(true);
  await flush();
  assert.equal(st.idb.has('reset'), false);
  assert.deepEqual(L.moves, []);
  L.touch('touchend', 0);
  assert.deepEqual(L.moves, ['replace /']);
  L.touch('touchstart', 1);
  L.touch('touchend', 0);
  L.controllerchange();
  assert.deepEqual(L.moves, ['replace /']);
});

test('a new controller reloads once, never under a finger, and not for the first worker of a page the server answered', async () => {
  let st = phone();
  let L = await launched(st);
  L.touch('touchstart', 1);
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.touch('touchend', 0);
  L.controllerchange();
  L.touch('touchend', 0);
  assert.deepEqual(L.moves, ['reload']);

  st = phone({ controller: false });
  L = await launched(st);
  assert.equal(L.line.textContent, 'pneu is not installed on this phone yet. Nothing is saved on it yet.');
  L.controllerchange();
  assert.deepEqual(L.moves, []);
  L.controllerchange();
  assert.deepEqual(L.moves, ['reload']);
});

test('a retire that stops part way leaves the rest for the next launch, which finishes it', async () => {
  const other = () => new Map([['reset', OTHER]]);
  const stops = {
    'unregister rejects': (st) => { st.hooks.unregister = () => Promise.reject(new Error('no')); },
    'unregister answers false and the registration is still listed': (st) => { st.hooks.unregister = () => Promise.resolve(false); },
    'a cache delete leaves the cache': (st) => { st.hooks.cacheDelete = () => false; },
    'an install in flight makes a cache late': (st) => {
      st.hooks.cacheDelete = once((name) => { st.caches.delete(name); st.caches.add('pneu-shell-v2'); return true; });
    },
    'forgetting the mark fails': (st) => { st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? 'fail' : undefined); },
    'forgetting the mark aborts': (st) => { st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'delete') ? 'abort' : undefined); },
    'a cache delete rejects': (st) => { st.hooks.cacheDelete = () => Promise.reject(new Error('no')); },
    'the first listing of the caches fails': (st) => { st.hooks.cacheKeys = (n) => (n === 1 ? Promise.reject(new Error('no')) : undefined); },
    'the listing after the deletes fails': (st) => { st.hooks.cacheKeys = (n) => (n === 2 ? Promise.reject(new Error('no')) : undefined); },
  };
  for (const [name, setup] of Object.entries(stops)) {
    const st = phone({ idb: other() });
    setup(st);
    const L = await launched(st);
    assert.deepEqual(L.moves, [], name);
    assert.equal(st.idb.get('reset'), OTHER, name);
    const fx = effects(st);
    if (name.startsWith('unregister')) {
      assert.deepEqual(fx, ['unregister ' + SHELL_SCOPE], name);
      assert.deepEqual([...st.caches], ['pneu-shell-v1'], name);
    }
    if (name === 'the first listing of the caches fails') {
      assert.deepEqual(fx, ['unregister ' + SHELL_SCOPE], name);
      assert.deepEqual([...st.caches], ['pneu-shell-v1'], name);
    }
    if (name === 'the listing after the deletes fails') {
      assert.deepEqual(fx, ['unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1'], name);
    }
    // Stopped: a return doesn't check in again in this document.
    L.show();
    await flush();
    assert.equal(L.checkins(), 1, name);

    st.hooks = {};
    const next = await launched(st);
    assertRetired(st, next);
  }
});

test('a check-in asked for while a retire runs never runs, and the retire is not begun twice', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  const unregistered = deferred();
  st.hooks.unregister = (r) => unregistered.promise.then((v) => { drop(st, r); return v; });
  const L = await launched(st);
  L.show();
  L.pageshow(true);
  await flush();
  unregistered.resolve(true);
  await flush();
  assert.equal(L.checkins(), 1);
  assertRetired(st, L);
  assert.deepEqual(effects(st), ['unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1', 'delete reset', 'replace /']);
});

test('unregister answering false with the registration gone goes on', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.hooks.unregister = (r) => { drop(st, r); return Promise.resolve(false); };
  assertRetired(st, await launched(st));
});

test('data-checkin says what the latest check-in found: a success, then a 500 in the same document', async () => {
  const st = phone();
  const L = await launched(st);
  assert.equal(L.checkin(), 'current');
  const held = deferred();
  st.server = (s, url) => (url === '/phone/checkin' ? held.promise : defaultServer(s, url));
  L.show();
  await flush();
  assert.equal(L.checkin(), null);
  held.resolve(answer(500, 'text/plain', 'no'));
  await flush();
  assert.equal(L.checkin(), null);
  assertUntouched(st, L);
});

test('a failed write of the mark leaves the page not current, and the next check-in records it', async () => {
  const st = phone({ idb: new Map(), dbExists: false });
  st.hooks.tx = (mode, ops) => (ops.some((o) => o[0] === 'put') ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.has('reset'), false);
  st.hooks = {};
  L.show();
  await flush();
  assert.equal(L.checkin(), 'current');
  assert.equal(st.idb.get('reset'), M);
});

test('an unreadable database records nothing, retires nothing on a mark, and leaves the page not current', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.hooks.tx = (mode) => (mode === 'readonly' ? 'fail' : undefined);
  const L = await launched(st);
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.get('reset'), OTHER);
  assert.deepEqual(effects(st), []);
});

test('one check-in at a time: those asked for meanwhile run after it, once', async () => {
  const st = phone();
  const held = deferred();
  st.server = once(() => held.promise);
  const L = launch(st);
  await flush();
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  L.show();
  L.pageshow(true);
  L.show();
  await flush();
  assert.equal(L.checkins(), 1);
  st.server = defaultServer;
  held.resolve(sessionAnswer(M));
  await flush();
  assert.equal(L.checkins(), 2);
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.checkin(), 'current');
});

test('returns check in: shown again, and a pageshow restoring the page, not a pageshow that loads it', async () => {
  const st = phone();
  const L = await launched(st);
  assert.equal(L.checkins(), 1);
  L.pageshow(false);
  L.hide();
  await flush();
  assert.equal(L.checkins(), 1);
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 2);
  L.show();
  await flush();
  assert.equal(L.checkins(), 3);
});

test('the first check-in is after the first frame, and a page loaded hidden checks in once, after a frame once first shown', async () => {
  let st = phone();
  let L = launch(st);
  await flush();
  assert.equal(L.checkins(), 0);
  // A return before the first frame is no check-in of its own.
  L.show();
  L.pageshow(true);
  await flush();
  assert.equal(L.checkins(), 0);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);

  // Loaded hidden: shown, it waits for a frame, and checks in once.
  st = phone();
  L = launch(st, { hidden: true });
  await flush();
  assert.equal(L.checkins(), 0);
  L.show();
  await flush();
  assert.equal(L.checkins(), 0);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
  // Returns after the first check in at once.
  L.hide();
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);

  // A document still loading draws its line, and asks for its frame, at
  // DOMContentLoaded.
  st = phone();
  L = launch(st, { readyState: 'loading' });
  assert.equal(L.frames.length, 0);
  L.docOn.DOMContentLoaded[0]();
  L.frame();
  await flush();
  assert.equal(L.checkins(), 1);
});

test('a check-in that throws at once leaves no flight behind', async () => {
  const st = phone();
  const L = await launched(st);
  st.hooks.fetchThrow = once(() => true);
  L.show();
  await flush();
  assert.equal(L.checkins(), 1);
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.checkin(), 'current');
});

test('a launch not admitted touches nothing', async () => {
  for (const [name, over] of Object.entries({
    'not the Home Screen app': { standalone: false },
    'standalone undefined': { standalone: undefined },
    'a link from another origin': { referrer: 'https://elsewhere.example/' },
    'another port': { referrer: 'https://host.tailnet-example.ts.net:7322/' },
    'a referrer that is no URL': { referrer: 'not a url' },
  })) {
    const st = phone(over);
    const L = launch(st);
    await flush();
    L.frame();
    await flush();
    assert.deepEqual([L.fetches, L.frames, L.sw, L.moves, L.idbOpens, [...L.attrs.keys()], L.line.textContent, Object.keys(L.docOn), Object.keys(L.winOn), st.log],
      [[], [], [], [], 0, [], '', [], [], []], name);
  }
  // Its own origin's referrer is admitted.
  const st = phone({ referrer: ORIGIN + '/' });
  assert.equal((await launched(st)).checkin(), 'current');
});

test('a rollback is a 404 from pneu for the check-in and then for the worker script, asked apart from registering', async () => {
  const gone = answer(404, 'text/plain', 'not found');
  const st = phone({ server: () => gone });
  const L = await launched(st);
  assert.deepEqual(L.fetches, [{ url: '/phone/checkin', init: CHECKIN_INIT }, { url: '/phone/app/worker.js', init: PROBE_INIT }]);
  assert.equal(L.sw.filter((c) => c === 'register').length, 1);
  assertRetired(st, L);
});

test('an answer that is not the server\'s well-formed word removes nothing', async () => {
  const notPneu = (a) => ({ ...a, instance: null });
  const gone = answer(404, 'text/plain', 'not found');
  const cases = {
    'a 404 of the check-in alone, the worker script served': { checkin: gone },
    'a 404 of the check-in, the worker script a 404 not from pneu': { checkin: gone, worker: notPneu(gone) },
    'a 404 of the check-in, the worker script a 404 not basic': { checkin: gone, worker: { ...gone, type: 'cors' } },
    'a 404 of the check-in, the worker script redirected': { checkin: gone, worker: { ...gone, redirected: true } },
    'a 404 of the check-in, the worker script thrown': { checkin: gone, worker: 'throw' },
    'both 404s not from pneu': { checkin: notPneu(gone), worker: notPneu(gone), probe: false },
    'no session, not from pneu': { checkin: notPneu(answer(200, 'application/json', '{"version":1,"session":false}')) },
    'a 500': { checkin: answer(500, 'text/plain', 'no') },
    'a redirect': { checkin: answer(0, null, '', { type: 'opaqueredirect' }) },
    'no session as text': { checkin: answer(200, 'text/plain', '{"version":1,"session":false}') },
    'another mark spelled as a number': { checkin: answer(200, 'application/json', '{"version":1,"session":true,"reset":3,"oldest":1}') },
    'thrown': { checkin: 'throw' },
  };
  for (const [name, c] of Object.entries(cases)) {
    const st = phone({
      server: (s, url) => (url === '/phone/checkin' ? c.checkin : url === '/phone/app/worker.js' && c.worker ? c.worker : defaultServer(s, url)),
    });
    const L = await launched(st);
    assertUntouched(st, L);
    assert.equal(L.checkin(), null, name);
    const probed = L.fetches.some((f) => f.url === '/phone/app/worker.js');
    assert.equal(probed, c.checkin !== 'throw' && c.checkin.status === 404 && c.probe !== false, name);
  }
});

test('the page is not current while the mark\'s write is uncommitted, nor if the write aborts', async () => {
  // Held between its request's success and its transaction's completion.
  let st = phone({ idb: new Map(), dbExists: false });
  const committed = deferred();
  let put = null;
  st.hooks.tx = (mode, ops) => {
    const p = ops.find((o) => o[0] === 'put');
    if (!p) return undefined;
    put = p[3];
    return committed.promise;
  };
  let L = await launched(st);
  assert.equal(put && put.result, 'reset');
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.has('reset'), false);
  committed.resolve();
  await flush();
  assert.equal(L.checkin(), 'current');
  assert.equal(st.idb.get('reset'), M);

  // Aborted after its request succeeded: abort alone, no error. The
  // flight ends, and a return records it.
  st = phone({ idb: new Map(), dbExists: false });
  let aborted = false;
  st.hooks.tx = (mode, ops) => (!aborted && ops.some((o) => o[0] === 'put') ? (aborted = true, 'abort') : undefined);
  L = await launched(st);
  assert.equal(L.checkin(), null);
  assert.equal(st.idb.has('reset'), false);
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assert.equal(L.checkin(), 'current');
  assert.equal(st.idb.get('reset'), M);
});

test('a database that fails to open records and retires nothing, and the flight ends for the next check-in', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  st.hooks.open = once(() => 'fail');
  const L = await launched(st);
  assert.equal(L.idbOpens, 1);
  assert.equal(L.checkin(), null);
  assert.deepEqual(effects(st), []);
  // The next check-in reads the other mark, and retires.
  L.show();
  await flush();
  assert.equal(L.checkins(), 2);
  assertRetired(st, L);
});

test('retiring waits for an update() still held, then unregisters', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]) });
  const updated = deferred();
  st.hooks.update = once(() => updated.promise);
  const L = await launched(st);
  assert.equal(L.checkins(), 1);
  assert.deepEqual(st.log, ['register', 'update']);
  assert.deepEqual(effects(st), []);
  updated.resolve();
  await flush();
  assertRetired(st, L);
});

test('a registration whose only worker is installing or waiting is policed, and retired, as an active one is', async () => {
  for (const slot of ['installing', 'waiting']) {
    // Another script at the shell's scope: unregistered before the shell
    // registers; the push worker in the same slot is kept.
    let st = phone({ regs: [] });
    st.regs = [registration(st, '/phone/app/', '/phone/app/old.js', slot), registration(st, '/phone/push/', '/phone/push/worker.js', slot)];
    st.registerSlot = slot;
    let L = await launched(st);
    assert.deepEqual(st.log.slice(0, 3), ['unregister ' + SHELL_SCOPE, 'register', 'update'], slot);
    assert.deepEqual(st.regs.map((r) => [r.scope, r[slot] && r[slot].scriptURL]),
      [[PUSH_SCOPE, ORIGIN + '/phone/push/worker.js'], [SHELL_SCOPE, ORIGIN + '/phone/app/worker.js']], slot);
    assert.equal(L.checkin(), 'current', slot);

    // The shell's own, in that slot alone: retiring unregisters it.
    st = phone({ regs: [], idb: new Map([['reset', OTHER]]) });
    st.regs = [registration(st, '/phone/app/', '/phone/app/worker.js', slot), registration(st, '/phone/push/', '/phone/push/worker.js')];
    L = await launched(st);
    assertRetired(st, L);

    // Registered by this launch into that slot alone: the same.
    st = phone({ regs: [], idb: new Map([['reset', OTHER]]), registerSlot: slot });
    st.regs = [registration(st, '/phone/push/', '/phone/push/worker.js')];
    L = await launched(st);
    assert.equal(st.log[0], 'register', slot);
    assertRetired(st, L);
  }
});

test('retiring deletes every shell cache and no other', async () => {
  const st = phone({ idb: new Map([['reset', OTHER]]), caches: new Set(['pneu-shell-v1', 'unrelated', 'pneu-shell-v2']) });
  const L = await launched(st);
  assertRetired(st, L, ['unrelated']);
  assert.deepEqual(effects(st), ['unregister ' + SHELL_SCOPE, 'delete cache pneu-shell-v1', 'delete cache pneu-shell-v2', 'delete reset', 'replace /']);
});
