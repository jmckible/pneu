// The local inbox's shell (docs/phone-local.md, "The design", "As built:
// 1b" and "As built: 1c"). Mail-free: it says whether pneu is installed
// on this phone and links the inbox. Nothing of mail is stored yet.
//
// A worker can't see where a navigation came from, so the shell does the
// part of admission the server did: it admits only the Home Screen app
// (navigator.standalone) with no referrer or its own origin's, and reads
// nothing from the URL's query or fragment. A launch it doesn't admit
// gets nothing from this script: no line, no worker check, no
// registration, no check-in, and never a redirect. The document's static
// fallback, a link to /, stands. The worker may have answered this
// launch without the server seeing it, so sending it on to / by script
// would turn a cross-site navigation into a same-origin one; the tap is
// what keeps Strict meaning something (docs/agents/phone.md).
//
// An admitted launch: the worker check (as notify.js and app.js do it),
// every registration that isn't exactly one of WORKER_PAIRS in every slot
// it has unregistered, before the shell registers its own and asks it to
// update. A new worker taking control reloads the page, never under a
// finger, so one version's document never runs another's files.
//
// Then the check-in: once after the first paint and on every return, one
// at a time. Only a well-formed answer from the server is acted on
// (readAnswer, decide): a session the server vouches for, with the reset
// number this shell recorded, is current; no session, another number, a
// shell older than the server supports, or a rollback (the check-in and
// the worker script both gone from pneu) retires the shell. Anything
// else removes nothing. The decision is pure, and web/shell.test.js runs
// it under node.
(function () {
  'use strict';

  // The phone origin's two workers, [script, scope]: the push worker's
  // and the shell's. notify.js and app.js carry the same line, and a Go
  // test fails if the three differ.
  var WORKER_PAIRS = [['/phone/push/worker.js', '/phone/push/'], ['/phone/app/worker.js', '/phone/app/']];
  var SHELL_WORKER = WORKER_PAIRS[1];

  // This shell's number, which the check-in's oldest is compared with.
  // Raise it with any shell a later build may need to retire; the server's
  // oldestShell never passes it (TestShellNumber).
  var SHELL_NUMBER = 1;

  var CHECKIN = '/phone/checkin';
  var MAX_ANSWER = 512;
  var GONE = 'gone';

  // seen is what the shell read of one answer: {type, redirected,
  // status, instance (Pneu-Instance), ctype (Content-Type), bytes (the
  // body's length), text (the body, or null when unread)}.
  function fromPneu(seen) {
    return !!seen && seen.type === 'basic' && seen.redirected === false && typeof seen.instance === 'string' && seen.instance !== '';
  }

  function mediaType(ctype) {
    return typeof ctype === 'string' ? ctype.split(';')[0].trim().toLowerCase() : '';
  }

  function safeFrom(v, min) {
    return typeof v === 'number' && Number.isSafeInteger(v) && v >= min;
  }

  function sameKeys(o, keys) {
    var got = Object.keys(o).sort();
    var want = keys.slice().sort();
    return got.length === want.length && got.every(function (k, i) { return k === want[i]; });
  }

  // readAnswer is a check-in's answer as the shell takes it: {session:
  // true, reset, oldest}, {session: false}, GONE (a 404 from pneu), or
  // null for anything else.
  function readAnswer(seen) {
    if (!fromPneu(seen)) return null;
    if (seen.status === 404) return GONE;
    if (seen.status !== 200 || mediaType(seen.ctype) !== 'application/json') return null;
    if (typeof seen.text !== 'string' || typeof seen.bytes !== 'number' || seen.bytes > MAX_ANSWER) return null;
    var o;
    try { o = JSON.parse(seen.text); } catch (e) { return null; }
    if (o === null || typeof o !== 'object' || Array.isArray(o) || Object.getPrototypeOf(o) !== Object.prototype) return null;
    if (o.version !== 1) return null;
    if (sameKeys(o, ['version', 'session']) && o.session === false) return { session: false };
    if (sameKeys(o, ['version', 'session', 'reset', 'oldest']) && o.session === true && safeFrom(o.reset, 0) && safeFrom(o.oldest, 1)) {
      return { session: true, reset: o.reset, oldest: o.oldest };
    }
    return null;
  }

  // workerGone: the worker script's answer is a 404 from pneu too, so
  // the server is a build without the shell.
  function workerGone(seen) {
    return fromPneu(seen) && seen.status === 404;
  }

  // UNREAD stands for a recorded number IndexedDB couldn't give.
  var UNREAD = {};

  // decide is what the shell does with an answer: 'current', 'record'
  // (the number, then current), 'retire' or 'nothing'. rollback is
  // workerGone of the worker script's answer, asked only after GONE;
  // recorded the number this shell recorded (undefined: none; UNREAD:
  // unreadable); number this shell's.
  function decide(answer, rollback, recorded, number) {
    if (answer === GONE) return rollback === true ? 'retire' : 'nothing';
    if (!answer) return 'nothing';
    if (answer.session === false) return 'retire';
    if (number < answer.oldest) return 'retire';
    if (recorded === UNREAD) return 'nothing';
    if (recorded === undefined) return 'record';
    return recorded === answer.reset ? 'current' : 'retire';
  }

  var api = { SHELL_NUMBER: SHELL_NUMBER, GONE: GONE, UNREAD: UNREAD, readAnswer: readAnswer, workerGone: workerGone, decide: decide };
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
    return;
  }

  var origin = location.origin;

  function admitted() {
    if (navigator.standalone !== true) return false;
    var ref = document.referrer;
    if (ref === '') return true;
    try { return new URL(ref).origin === origin; } catch (e) { return false; }
  }
  if (!admitted()) return;
  // This script blocks the parser in the head, so the mark is on the root
  // before the body is parsed: shell.css shows main and hides the
  // fallback from it, with no frame of either drawn first.
  document.documentElement.setAttribute('data-admitted', '');

  var sw = navigator.serviceWorker || null;
  var served = !!(sw && sw.controller);
  var retiring = false;
  function noop() {}

  // allowed: r is one of the pairs, its scope and every populated slot's
  // script exactly that pair's; a registration with no worker isn't.
  function allowed(r) {
    var scripts = ['active', 'waiting', 'installing'].map(function (k) { return r[k]; }).filter(Boolean)
      .map(function (w) { return typeof w.scriptURL === 'string' ? w.scriptURL : ''; });
    return scripts.length > 0 && WORKER_PAIRS.some(function (p) {
      return r.scope === origin + p[1] && scripts.every(function (s) { return s === origin + p[0]; });
    });
  }

  // police unregisters every registration but the allowed ones, one at a
  // time, each awaited.
  function police() {
    return sw.getRegistrations().then(function (regs) {
      return (regs || []).filter(function (r) { return !allowed(r); }).reduce(function (p, r) {
        return p.then(function () { return r.unregister(); }).catch(function () { /* the next launch tries again */ });
      }, Promise.resolve());
    });
  }

  // The page moves (a reload on a new controller, or retiring's move to
  // /) once, and only with no finger down: a touch in progress waits for
  // its end. Retiring's move replaces a reload still waiting.
  var fingers = 0, next = null, moving = false;
  function move() {
    if (!next || fingers > 0 || moving) return;
    moving = true;
    next();
  }
  function touches(e) {
    fingers = e.touches ? e.touches.length : 0;
    move();
  }
  ['touchstart', 'touchend', 'touchcancel'].forEach(function (t) {
    window.addEventListener(t, touches, { capture: true, passive: true });
  });

  // registering is the register and update chain, which retiring waits
  // for before it unregisters; once retiring has begun nothing in it
  // registers or updates.
  var registering = Promise.resolve();
  if (sw && typeof sw.getRegistrations === 'function') {
    var had = served;
    sw.addEventListener('controllerchange', function () {
      // A page the server answered, taken by its first worker, keeps its
      // document: usually the same shell, but a server restarted on a new
      // build in between leaves this older page until the next navigation.
      if (!had) { had = true; return; }
      if (retiring) return;
      next = function () { location.reload(); };
      move();
    });
    registering = police().then(function () {
      if (retiring) return null;
      return sw.register(SHELL_WORKER[0], { scope: SHELL_WORKER[1], updateViaCache: 'none' });
    }).then(function (reg) {
      if (retiring || !reg) return null;
      return reg.update();
    }).catch(function () { /* the next launch tries again */ });
  }

  // The copy's database (docs/phone-local.md, "The copy"; step 2 adds its
  // rows): only ever opened, read and written in transactions, never
  // deleted. 1c keeps one thing in it, the reset number, under 'reset'.
  function openCopy() {
    return new Promise(function (resolve, reject) {
      var req = indexedDB.open('pneu-local', 1);
      req.onupgradeneeded = function () { req.result.createObjectStore('meta'); };
      req.onsuccess = function () {
        var db = req.result;
        db.onversionchange = function () { db.close(); };
        resolve(db);
      };
      req.onerror = function () { reject(req.error); };
      req.onblocked = function () { reject(new Error('blocked')); };
    });
  }

  // meta runs f on the meta store in one transaction of mode, resolving
  // with what f's request gave once the transaction is complete.
  function meta(mode, f) {
    return openCopy().then(function (db) {
      return new Promise(function (resolve, reject) {
        var tx, req;
        try {
          tx = db.transaction('meta', mode);
          req = f(tx.objectStore('meta'));
        } catch (e) {
          db.close();
          reject(e);
          return;
        }
        tx.oncomplete = function () { db.close(); resolve(req.result); };
        tx.onerror = tx.onabort = function () { db.close(); reject(tx.error || new Error('aborted')); };
      });
    });
  }

  function recordedNumber() {
    return meta('readonly', function (st) { return st.get('reset'); }).catch(function () { return UNREAD; });
  }

  // Retiring (docs/phone-local.md, "As built: 1c"), in order, each step
  // awaited; a step that fails stops it there, and the next launch runs
  // it again: nothing is consumed, on the phone or at the server.
  function eraseCopy() {
    // Step 2's rows; in 1c there are none.
    return Promise.resolve();
  }
  function deleteCaches() {
    return caches.keys().then(function (keys) {
      return Promise.all(keys.filter(function (k) { return k.indexOf('pneu-shell-') === 0; }).map(function (k) {
        return caches.delete(k);
      }));
    });
  }
  function unregisterShell() {
    if (!sw || typeof sw.getRegistrations !== 'function') return Promise.resolve();
    return sw.getRegistrations().then(function (regs) {
      return (regs || []).filter(function (r) { return r.scope === origin + SHELL_WORKER[1]; }).reduce(function (p, r) {
        return p.then(function () { return r.unregister(); });
      }, Promise.resolve());
    });
  }
  function forgetNumber() {
    return meta('readwrite', function (st) { return st.delete('reset'); });
  }
  function retire() {
    if (retiring) return Promise.resolve();
    retiring = true;
    document.documentElement.removeAttribute('data-checkin');
    return eraseCopy().then(deleteCaches).then(function () {
      return registering;
    }).then(unregisterShell).then(forgetNumber).then(function () {
      next = function () { location.replace('/'); };
      move();
    }).catch(noop);
  }

  // ask fetches url as the check-in does, and reads what readAnswer
  // needs: with body, the body of a 200.
  function ask(url, headers, body) {
    return fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: headers }).then(function (res) {
      var seen = { type: res.type, redirected: res.redirected, status: res.status, instance: res.headers.get('Pneu-Instance'),
        ctype: res.headers.get('Content-Type'), bytes: 0, text: null };
      if (!body || res.status !== 200) return seen;
      return res.arrayBuffer().then(function (buf) {
        seen.bytes = buf.byteLength;
        if (buf.byteLength <= MAX_ANSWER) seen.text = new TextDecoder('utf-8', { fatal: true }).decode(buf);
        return seen;
      });
    });
  }

  function act(answer, rollback) {
    if (retiring) return null;
    var read = answer && answer !== GONE && answer.session === true ? recordedNumber() : Promise.resolve(undefined);
    return read.then(function (recorded) {
      if (retiring) return null;
      switch (decide(answer, rollback, recorded, SHELL_NUMBER)) {
        case 'current':
          document.documentElement.setAttribute('data-checkin', 'current');
          return null;
        case 'record':
          return meta('readwrite', function (st) { return st.put(answer.reset, 'reset'); }).then(function () {
            if (!retiring) document.documentElement.setAttribute('data-checkin', 'current');
          }, noop);
        case 'retire':
          return retire();
      }
      return null;
    });
  }

  function checkOnce() {
    return ask(CHECKIN, {}, true).then(function (seen) {
      var answer = readAnswer(seen);
      if (answer !== GONE) return act(answer, false);
      return ask(SHELL_WORKER[0], { 'Service-Worker': 'script' }, false).then(function (w) {
        return act(answer, workerGone(w));
      });
    });
  }

  // One check-in at a time: one asked for while another is in flight
  // runs after it, once.
  var inFlight = false, again = false;
  function checkIn() {
    if (retiring) return;
    if (inFlight) { again = true; return; }
    inFlight = true;
    checkOnce().catch(noop).then(function () {
      inFlight = false;
      if (again) {
        again = false;
        checkIn();
      }
    });
  }

  function show() {
    document.getElementById('launch').textContent = served
      ? 'pneu is installed on this phone. Nothing is saved on it yet.'
      : 'pneu is not installed on this phone yet. Nothing is saved on it yet.';
    requestAnimationFrame(function () { setTimeout(checkIn, 0); });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', show);
  else show();
  window.addEventListener('pageshow', function (e) { if (e.persisted) checkIn(); });
  document.addEventListener('visibilitychange', function () { if (document.visibilityState === 'visible') checkIn(); });
})();
