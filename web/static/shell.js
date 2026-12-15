// The local inbox's shell (docs/phone-local.md, "The design" and "As
// built: 1b" to "As built: 2b"). The document is mail-free; mail reaches
// it only as the snapshot, which shell-list.js validates, keeps and draws.
//
// A worker can't see where a navigation came from, so the shell does the
// part of admission the server did: it admits only the Home Screen app
// (navigator.standalone) with no referrer or its own origin's, and reads
// nothing from the URL's query or fragment. A launch it doesn't admit
// gets nothing from this script: no copy read or drawn, no worker check,
// no registration, no check-in, and never a redirect. The document's
// static fallback, a link to /, stands. The worker may have answered this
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
// It paints the copy the phone holds, or says there is none, before any
// answer from the network; then the check-in, once after the first paint
// and on every return, one refresh at a time. Only a well-formed answer
// from the server is acted on (readAnswer, decide): a session the server
// vouches for, with the reset mark this shell recorded, is current, and
// its snapshot hash proves the stored copy or sends for the snapshot; no
// session, another mark, a shell older than the server supports, or a
// rollback (the check-in and the worker script both gone from pneu)
// retires the shell, the copy first. Anything else removes nothing. The
// decisions are pure, and web/shell.test.js runs them, and the whole
// script against fakes, under node.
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
  var SNAPSHOT_PATH = '/phone/snapshot';
  var MAX_ANSWER = 512;
  var SNAPSHOT_MAX = 1 << 20;
  var GONE = 'gone';
  // A reset mark (checkin.go): a name for the pairing and its reset
  // count. The shell only ever compares one for equality.
  var MARK = /^[0-9a-f]{16}\.[0-9]{1,7}$/;
  // The snapshot's hash in a check-in: lowercase SHA-256 hex, or none.
  var SNAPSHOT = /^([0-9a-f]{64})?$/;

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

  // json is seen's body as a JSON answer from pneu: a 200 of
  // application/json, read whole and no longer than max; null otherwise.
  function json(seen, max) {
    if (!fromPneu(seen) || seen.status !== 200 || mediaType(seen.ctype) !== 'application/json') return null;
    if (typeof seen.text !== 'string' || typeof seen.bytes !== 'number' || seen.bytes > max) return null;
    return seen.text;
  }

  // readAnswer is a check-in's answer as the shell takes it: {session:
  // true, reset, oldest, snapshot}, {session: false}, GONE (a 404 from
  // pneu), or null for anything else. snapshot is the hash of the
  // snapshot the server would send now, "" when it has none (an answer
  // without the key has none). The body is judged as JSON.parse reads
  // it: a number spelled so that it parses to an allowed value (1.0, 1e0)
  // is that value, and a key given twice is its last value. The server's
  // bytes are fixed; what this guards is that nothing else is acted on.
  function readAnswer(seen) {
    if (!fromPneu(seen)) return null;
    if (seen.status === 404) return GONE;
    var t = json(seen, MAX_ANSWER);
    if (t === null) return null;
    var o;
    try { o = JSON.parse(t); } catch (e) { return null; }
    if (o === null || typeof o !== 'object' || Array.isArray(o) || Object.getPrototypeOf(o) !== Object.prototype) return null;
    if (o.version !== 1) return null;
    if (sameKeys(o, ['version', 'session']) && o.session === false) return { session: false };
    var snap = sameKeys(o, ['version', 'session', 'reset', 'oldest', 'snapshot']) && typeof o.snapshot === 'string' && SNAPSHOT.test(o.snapshot);
    if ((snap || sameKeys(o, ['version', 'session', 'reset', 'oldest'])) && o.session === true && typeof o.reset === 'string' && MARK.test(o.reset) &&
      safeFrom(o.oldest, 1)) {
      return { session: true, reset: o.reset, oldest: o.oldest, snapshot: snap ? o.snapshot : '' };
    }
    return null;
  }

  // snapshotText is a snapshot answer's body as text, when it is pneu's
  // 200 of JSON within the snapshot's bound; null otherwise. What it says
  // is shell-list.js's to judge.
  function snapshotText(seen) {
    return json(seen, SNAPSHOT_MAX);
  }

  // workerGone: the worker script's answer is a 404 from pneu too, so
  // the server is a build without the shell.
  function workerGone(seen) {
    return fromPneu(seen) && seen.status === 404;
  }

  // UNREAD stands for a recorded mark IndexedDB couldn't give.
  var UNREAD = {};

  // decide is what the shell does with an answer: 'current', 'record'
  // (the mark, then current), 'retire' or 'nothing'. rollback is
  // workerGone of the worker script's answer, asked only after GONE;
  // recorded the mark this shell recorded (undefined: none; UNREAD:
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

  // proof is what a current answer's hash does with the copy: 'proved'
  // (the stored bytes hash to it), 'keep' (the rows drawn from memory in
  // this load do, with nothing stored), 'fetch', or 'none' (the server
  // has no hash to give, so nothing is proved or fetched). copy is the
  // stored copy as read at the refresh's start, memory what this load
  // drew without storing; each {sum, complete}.
  function proof(hash, copy, memory) {
    if (hash === '') return 'none';
    if (copy && copy.sum === hash) return 'proved';
    if (!copy && memory && memory.complete && memory.sum === hash) return 'keep';
    return 'fetch';
  }

  var api = {
    SHELL_NUMBER: SHELL_NUMBER, GONE: GONE, UNREAD: UNREAD, readAnswer: readAnswer, snapshotText: snapshotText, workerGone: workerGone,
    decide: decide, proof: proof,
  };
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
    return;
  }

  var origin = location.origin;
  var list = typeof pneuList === 'object' && pneuList ? pneuList : null;
  if (!list) return;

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
  var root = document.documentElement;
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
  // its end. Retiring drops a reload still waiting, and sets its own move
  // only once everything before it is done. A redraw of the rows waits
  // for the finger the same way (present).
  var fingers = 0, next = null, moving = false, waiting;
  function move() {
    if (!next || fingers > 0 || moving) return;
    moving = true;
    next();
  }
  function touches(e) {
    fingers = e.touches ? e.touches.length : 0;
    if (fingers === 0 && waiting) present(waiting.copy, waiting.proved);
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

  // ---- what is drawn ----------------------------------------------------------

  // shown is the copy drawn: {text, doc, sum, stored (the store holds it),
  // at (when it was last proved, ms), complete (no account failed)}, or
  // null. proved: it was fetched, or matched the check-in's hash, in this
  // load. status is what the latest check-in found (checking, offline,
  // failed, ok); failed names the accounts a partial snapshot couldn't
  // read, until something proves a copy. erased: this load erased the
  // copy, and fetches and stores nothing more. epoch moves with every
  // erase and retire, and a refresh begun under another writes and draws
  // nothing. seenErase is the erase generation the latest read found.
  var els = null, shown = null, proved = false, status = 'checking', failed = null, erased = false, eraseFailed = false, epoch = 0, seenErase = null;

  function stored(c) {
    return { text: c.text, doc: c.doc, sum: c.sum, stored: true, at: c.proved, complete: true };
  }
  function memory(s, at) {
    return { text: s.text, doc: s.doc, sum: s.sum, stored: false, at: at, complete: s.doc.failed.length === 0 };
  }

  function say() {
    if (!els) return;
    var state = !shown ? 'none' : proved ? 'proved' : shown.stored ? 'stored' : 'memory';
    if (state === 'proved' || state === 'stored') root.setAttribute('data-copy', state);
    else root.removeAttribute('data-copy');
    root.setAttribute('data-sync', status);
    var now = Date.now();
    els.line.textContent = list.syncLine({ copy: state, at: shown ? shown.at : 0, status: status, unsaved: !!shown && !shown.stored, erased: erased }, now);
    var note = eraseFailed ? "The saved copy couldn't be erased." : failed && failed.length ? "Couldn't read " + failed.join(', ') + '.' : '';
    els.note.textContent = note;
    if (note) els.note.removeAttribute('hidden');
    else els.note.setAttribute('hidden', '');
    if (shown && shown.stored && !erased) els.erase.removeAttribute('hidden');
    else els.erase.setAttribute('hidden', '');
  }

  function same(a, b) {
    return a === b || !!a && !!b && a.sum === b.sum;
  }

  // present makes copy what is drawn, and ok whether it is proved: the
  // two change together. A new set of rows waits for a finger to lift,
  // and until then the old rows stay as they were, proved or not; a
  // redraw keeps the scroll position.
  function present(copy, ok) {
    if (retiring) return;
    if (same(copy, shown)) {
      waiting = undefined;
      shown = copy;
      proved = ok;
      say();
      return;
    }
    if (fingers > 0) {
      waiting = { copy: copy, proved: ok };
      return;
    }
    waiting = undefined;
    shown = copy;
    proved = ok;
    draw();
    say();
  }

  function draw() {
    var y = window.scrollY;
    var doc = shown ? shown.doc : null;
    list.draw(doc, els.rows, els.fold, Date.now());
    if (doc && doc.sections) els.main.setAttribute('data-sections', '');
    else els.main.removeAttribute('data-sections');
    if (!doc || doc.rows.length === 0) els.main.setAttribute('data-empty', '');
    else els.main.removeAttribute('data-empty');
    if (window.scrollY !== y) window.scrollTo(0, y);
  }

  // clear takes the rows away at once, a finger or not: what an erase or
  // a retire removes isn't kept on the screen.
  function clear() {
    waiting = undefined;
    shown = null;
    proved = false;
    if (els) draw();
    say();
  }

  // ---- the copy -------------------------------------------------------------------

  // examine reads the store at the start of a refresh: {at, copy}, at the
  // erase generation, copy the stored copy when it is whole, complete,
  // its own sum and inside its 7 days. Anything else stored is erased,
  // unread, and the store read once more; a storage failure is {at:
  // null}, and is never an erase.
  function examine(again) {
    return list.read().then(function (got) {
      return list.judge(got.copy, Date.now()).then(function (j) {
        if (!j.bad) return { at: got.erase, copy: j.copy || null };
        if (!again) return { at: got.erase, copy: null };
        return list.eraseIf(got.copy).then(function () { return examine(false); });
      });
    });
  }

  // load is a refresh's first step: the store examined, and what it holds
  // drawn when it isn't what is drawn (another window stored it), the
  // rows gone when the store is empty under a stored copy or the erase
  // generation moved.
  function load(ep) {
    return examine(true).then(function (r) {
      if (ep !== epoch) return r;
      var moved = seenErase !== null && r.at !== seenErase;
      seenErase = r.at;
      if (r.copy) {
        if (!same(r.copy, shown)) present(stored(r.copy), false);
        else {
          shown.stored = true;
          shown.at = r.copy.proved;
        }
      } else if (shown && (shown.stored || moved)) {
        present(null, false);
      }
      if (shown) list.dates(els.rows, shown.doc, Date.now());
      say();
      return r;
    }, function () {
      return { at: null, copy: null };
    });
  }

  // keep takes a snapshot fetched (or drawn) in this load: complete, it
  // is stored under the generation the refresh read and drawn proved; a
  // generation that moved drops both. Partial, it is never stored: the
  // copy drawn stays, or with none its rows are drawn for this load. A
  // storage failure draws it from memory, proved for this load.
  function keep(snap, ep, at, started) {
    if (ep !== epoch || erased) return null;
    if (snap.doc.failed.length > 0) {
      failed = snap.doc.failed.slice();
      status = 'ok';
      if (!shown || !shown.complete) present(memory(snap, Date.now()), false);
      else say();
      return null;
    }
    var now = Date.now();
    var fromMemory = function () {
      if (ep !== epoch || erased) return;
      failed = null;
      status = 'ok';
      present(memory(snap, now), true);
    };
    if (at === null) return fromMemory();
    return list.store({ text: snap.text, proved: now, sum: snap.sum }, at, started).then(function (how) {
      if (ep !== epoch || erased) return null;
      if (how !== 'stored') return settle(ep);
      failed = null;
      status = 'ok';
      present({ text: snap.text, doc: snap.doc, sum: snap.sum, stored: true, at: now, complete: true }, true);
    }, fromMemory);
  }

  // settle ends a refresh whose write found the store changed under it
  // (another window stored or erased): what the store now holds is
  // drawn, unproved, for the next return to prove.
  function settle(ep) {
    return load(ep).then(function () {
      if (ep !== epoch || erased) return;
      status = 'ok';
      say();
    });
  }

  // copyStep is a current answer's hash put to the copy (proof).
  function copyStep(hash, ep, r, started) {
    if (ep !== epoch || erased) return null;
    switch (proof(hash, r.copy, shown && !shown.stored ? shown : null)) {
      case 'none':
        status = 'failed';
        say();
        return null;
      case 'keep':
        return keep(shown, ep, r.at, started);
      case 'proved':
        return list.renew(r.copy, Date.now(), r.at).then(function (ok) {
          if (ep !== epoch || erased) return null;
          if (!ok) return settle(ep);
          failed = null;
          status = 'ok';
          present(stored({ text: r.copy.text, doc: r.copy.doc, sum: r.copy.sum, proved: Date.now() }), true);
        }, function () {
          if (ep !== epoch || erased) return;
          failed = null;
          status = 'ok';
          present(stored(r.copy), true);
        });
    }
    return ask(SNAPSHOT_PATH, {}, SNAPSHOT_MAX).then(function (got) {
      var t = snapshotText(got), doc = t === null ? null : list.snapshot(t);
      if (!doc) {
        if (ep === epoch && !erased) {
          status = 'failed';
          say();
        }
        return null;
      }
      return list.digest(t).then(function (sum) { return keep({ text: t, doc: doc, sum: sum }, ep, r.at, started); });
    });
  }

  // ---- retiring -------------------------------------------------------------------

  // Retiring (docs/phone-local.md, "As built: 1c" and "As built: 2b"), in
  // order, each step awaited; a step that fails, or finds what it removed
  // still there, stops it, and the next launch runs it again: nothing is
  // consumed, on the phone or at the server. The copy goes first, by the
  // erase that advances the generation, so no refresh of any window
  // writes after it. The caches go after the registration: an install
  // still in flight when it was removed can make one late.
  function eraseCopy() {
    clear();
    return list.eraseAll();
  }
  function shellRegs() {
    if (!sw || typeof sw.getRegistrations !== 'function') return Promise.resolve([]);
    return sw.getRegistrations().then(function (regs) {
      return (regs || []).filter(function (r) { return r.scope === origin + SHELL_WORKER[1]; });
    });
  }
  function unregisterShell() {
    return shellRegs().then(function (regs) {
      return regs.reduce(function (p, r) {
        return p.then(function () { return r.unregister(); }).then(function (gone) {
          if (gone === true) return null;
          return shellRegs().then(function (left) {
            if (left.length > 0) throw new Error('the shell is still registered');
          });
        });
      }, Promise.resolve());
    });
  }
  function shellCaches() {
    return caches.keys().then(function (keys) {
      return keys.filter(function (k) { return k.indexOf('pneu-shell-') === 0; });
    });
  }
  function deleteCaches() {
    return shellCaches().then(function (keys) {
      return Promise.all(keys.map(function (k) { return caches.delete(k); }));
    }).then(shellCaches).then(function (left) {
      if (left.length > 0) throw new Error('a shell cache is still there');
    });
  }
  function forgetMark() {
    return list.forgetMark();
  }
  function retire() {
    retiring = true;
    epoch++;
    next = null;
    root.removeAttribute('data-checkin');
    return eraseCopy().then(function () {
      return registering;
    }).then(unregisterShell).then(deleteCaches).then(forgetMark).then(function () {
      next = function () { location.replace('/'); };
      move();
    }).catch(noop);
  }

  // ---- the check-in -------------------------------------------------------------

  // ask fetches url as the check-in does, and reads what readAnswer
  // needs: with max, the body of a 200 no longer than max.
  function ask(url, headers, max) {
    return fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: headers }).then(function (res) {
      var seen = { type: res.type, redirected: res.redirected, status: res.status, instance: res.headers.get('Pneu-Instance'),
        ctype: res.headers.get('Content-Type'), bytes: 0, text: null };
      if (!max || res.status !== 200) return seen;
      return res.arrayBuffer().then(function (buf) {
        seen.bytes = buf.byteLength;
        if (buf.byteLength <= max) seen.text = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(buf);
        return seen;
      });
    });
  }

  function recordedMark() {
    return list.mark().catch(function () { return UNREAD; });
  }

  function current() {
    root.setAttribute('data-checkin', 'current');
  }

  // act runs inside a refresh's flight, and retiring begins only from
  // act, so no retire starts while act is running. A storage that can't
  // be read leaves the mark unchecked and nothing retired on it, and a
  // snapshot is still fetched and drawn from memory for this load.
  function act(answer, rollback, ep, r, started) {
    var read = answer && answer !== GONE && answer.session === true ? recordedMark() : Promise.resolve(undefined);
    return read.then(function (recorded) {
      switch (decide(answer, rollback, recorded, SHELL_NUMBER)) {
        case 'current':
          current();
          return copyStep(answer.snapshot, ep, r, started);
        case 'record':
          if (r.at === null) break;
          return list.recordMark(answer.reset, r.at).then(function (ok) {
            if (!ok) return settle(ep);
            current();
            return copyStep(answer.snapshot, ep, r, started);
          }, noop);
        case 'retire':
          return retire();
        default:
          if (recorded === UNREAD && r.at === null) return copyStep(answer.snapshot, ep, r, started);
      }
      status = 'failed';
      say();
      return null;
    });
  }

  function checkOnce(ep, r, started) {
    status = 'checking';
    say();
    return ask(CHECKIN, {}, MAX_ANSWER).then(function (seen) {
      var answer = readAnswer(seen);
      if (answer !== GONE) return act(answer, false, ep, r, started);
      return ask(SHELL_WORKER[0], { 'Service-Worker': 'script' }, 0).then(function (w) {
        return act(answer, workerGone(w), ep, r, started);
      });
    }).catch(function () {
      if (ep !== epoch || erased) return;
      status = 'offline';
      say();
    });
  }

  // refresh is one refresh: the store read (and what it holds drawn),
  // then, with check, the check-in and what follows from it. The erase
  // generation it read holds to its end.
  function refresh(check) {
    var ep = epoch, started = Date.now();
    return load(ep).then(function (r) {
      if (!check || ep !== epoch || retiring || erased) return null;
      return checkOnce(ep, r, started);
    });
  }

  // One refresh at a time: one asked for while another is in flight runs
  // after it, once. data-checkin says what the latest check-in found: it
  // is taken off as one starts and put back only by one that ends
  // current. The flight ends whatever the refresh does, a throw included.
  // Once retiring has begun, or the copy was erased here, this document
  // checks in no more.
  var inFlight = false, again = false;
  function fly(job) {
    if (retiring || erased) return;
    if (inFlight) { again = true; return; }
    inFlight = true;
    var p;
    try { p = Promise.resolve(job()); } catch (e) { p = Promise.resolve(); }
    p.catch(noop).then(function () {
      inFlight = false;
      if (again) {
        again = false;
        checkIn();
      }
    });
  }
  function checkIn() {
    fly(function () {
      root.removeAttribute('data-checkin');
      return refresh(true);
    });
  }

  // The first check-in is after the first paint, once: after a frame, as
  // the page is drawn, and for a page loaded hidden, after a frame once it
  // is first shown. Returns after the first check in at once.
  var first = false;
  function afterFrame() {
    requestAnimationFrame(function () {
      setTimeout(function () {
        if (first) return;
        first = true;
        checkIn();
      }, 0);
    });
  }
  function back() {
    if (first) checkIn();
    else afterFrame();
  }

  // erase is "Erase this phone's copy": one transaction, the copy
  // deleted and the generation advanced, the rows gone at once; and for
  // the rest of this load nothing is fetched or stored. The shell and
  // its worker stay. A storage failure is said, never taken for an erase.
  function erase() {
    erased = true;
    epoch++;
    failed = null;
    els.ask.setAttribute('hidden', '');
    clear();
    root.removeAttribute('data-checkin');
    list.eraseAll().then(noop, function () {
      eraseFailed = true;
      say();
    });
  }

  function show() {
    var byId = function (id) { return document.getElementById(id); };
    els = { main: byId('list'), line: byId('launch'), note: byId('note'), rows: byId('rows'), fold: byId('fold'), erase: byId('erase'),
      ask: byId('ask'), yes: byId('erase-yes'), no: byId('erase-no') };
    els.erase.addEventListener('click', function () {
      els.ask.removeAttribute('hidden');
      els.erase.setAttribute('hidden', '');
    });
    els.no.addEventListener('click', function () {
      els.ask.setAttribute('hidden', '');
      say();
    });
    els.yes.addEventListener('click', erase);
    window.addEventListener('scroll', function () {
      if (window.scrollY > 40) root.setAttribute('data-scrolled', '');
      else root.removeAttribute('data-scrolled');
    }, { passive: true });
    draw();
    say();
    // The list stays unpainted until the store has been read, so a launch
    // with a copy never shows the empty state first; a store that doesn't
    // answer within a second shows it.
    var reveal = function () { root.removeAttribute('data-loading'); };
    root.setAttribute('data-loading', '');
    setTimeout(reveal, 1000);
    fly(function () {
      var p = refresh(false);
      p.then(reveal, reveal);
      return p;
    });
    afterFrame();
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', show);
  else show();
  window.addEventListener('pageshow', function (e) { if (e.persisted) back(); });
  document.addEventListener('visibilitychange', function () { if (document.visibilityState === 'visible') back(); });
})();
