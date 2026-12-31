// The local inbox's shell (docs/phone-local.md, "The design" and "As
// built: 1b" to "As built: 2b"). The document is mail-free; mail reaches
// it only as the snapshot, which shell-list.js validates, keeps and draws.
//
// A worker can't see where a navigation came from, so the shell does the
// part of admission the server did: it admits only the Home Screen app
// (navigator.standalone) with no referrer or its own origin's, and reads
// nothing from the URL's query or fragment. A launch it doesn't admit
// gets nothing from this script: no copy read or drawn, no worker check,
// no registration, no check-in, and never a redirect: only, in a browser
// tab, the mark that picks the fallback's words for one. The document's
// static fallback stands: in a tab, how to add the icon; in the app, a
// recovery line and a link to /. The worker may have answered this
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
// answer from the network; then the check-in, once after the first
// paint, on every return and whenever shell-act.js asks, one refresh at
// a time. Only a well-formed answer from the server is acted on
// (readAnswer, decide): a session the server vouches for, with the reset
// mark this shell recorded, is current, and its snapshot hash proves the
// stored copy or sends for the snapshot; no session, another mark, a
// shell older than the server supports, or a rollback (the check-in and
// the worker script both gone from pneu) retires the shell, the copy
// first. Anything else removes nothing.
//
// What a row's sheet sends, the toast and the server's events are
// shell-act.js's, started by show. This script keeps what they stand on:
// whether the rows drawn are vouched for, the marks a write puts on them
// until the server's own bytes say the same, and what holds a redraw. The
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
  // Each fetch, its body included, ends within this; past it the fetch is
  // aborted and its late completion ignored.
  var FETCH_MS = 20000;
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

  // In a browser tab the fallback says how to add the icon, and nothing
  // else of this script runs (not the app: never admitted). This is the
  // one thing it does before the files it stands on are known to be
  // there, and it only picks one of the fallback's two static blocks.
  if (navigator.standalone !== true) {
    document.documentElement.setAttribute('data-browser', '');
    return;
  }
  var origin = location.origin;
  var list = typeof pneuList === 'object' && pneuList ? pneuList : null;
  var actions = typeof pneuAct === 'object' && pneuAct ? pneuAct : null;
  // Every file shell-act.js stands on as well: with one that didn't load
  // the launch is left to the static fallback, which still has its link.
  var shared = window.Pneu || {}, tri = shared.triage;
  if (!list || !actions || !['triage', 'dialog', 'attn', 'resume', 'touch'].every(function (n) { return !!shared[n]; })) return;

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
  // And the list unpainted from before the first frame until the store has
  // been read (show): a launch with a copy never shows the empty state
  // first, and a list switched to waits behind the one left (shell.css). A
  // store that doesn't answer within a second shows the empty state, and
  // its read goes on.
  document.documentElement.setAttribute('data-loading', '');
  setTimeout(function () { document.documentElement.removeAttribute('data-loading'); }, 1000);
  // Before the first reveal, as the online pages' is: a thread's way back
  // slides in only rows that are already painted.
  shared.touch.start(function () { return items.length > 0 && !root.hasAttribute('data-loading'); });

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

  // The one way off the page. want is where the latest tap asked to go,
  // next a move of the page's own (a reload on a new controller,
  // retiring's move to /), and going the way out asked of the browser,
  // from then until the page has gone or is known to have stayed (stay).
  // move asks for one when nothing holds it: no finger down, and but for
  // retiring no lift whose click may be to come, write out, Erase under
  // way or sheet open. A tap goes before the page's own move, and takes
  // the place of whatever the page is leaving for; next waits for the page
  // to have stayed, and for the page to be in sight: a browser drops a move
  // made by a hidden one. Retiring drops every move there is, one already
  // asked for included, and sets its own only once everything before it is
  // done; that one is made hidden or not.
  var SAVING = 'Still saving. Try again in a moment.', ERASING = 'Still erasing. Try again in a moment.';
  var fingers = 0, lifting = 0, next = null, want = null, going = null;
  function move() {
    if (fingers > 0 || !want && (!next || going)) return;
    if (!retiring) {
      var busy = asks !== ends ? SAVING : eraseState === 'erasing' ? ERASING : '';
      if (want) want.busy = busy;
      if (want && late(want)) return;
      if (busy || lifting || acts && acts.holding() || document.visibilityState !== 'visible') return;
    }
    if (want) {
      if (want.out) return;
      if (want.sure || connected()) depart(want);
      else probe(want);
      return;
    }
    var f = next;
    next = null;
    leave({ line: 'Reloading…', again: f, hid: document.visibilityState !== 'visible' }, null, f);
  }

  // A finger that lifts may be about to say where to go, or what to do:
  // its click comes just after, and until it has run, or LIFT_MS have
  // passed without one, nothing is drawn again and nothing leaves. A touch
  // the browser took away has none. Any click drops a tap waiting, but one
  // touch.js swallows, which does nothing: its listener is ahead of this
  // one (show).
  var LIFT_MS = shared.touch.LIFT_MS;
  function settle(ms) {
    clearTimeout(lifting);
    lifting = setTimeout(function () {
      lifting = 0;
      ease();
      move();
    }, ms);
  }
  function settled() {
    clearTimeout(lifting);
    lifting = 0;
    ease();
  }
  ['touchstart', 'touchend', 'touchcancel'].forEach(function (t) {
    window.addEventListener(t, function (e) {
      fingers = e.touches ? e.touches.length : 0;
      if (fingers > 0) return;
      if (t === 'touchend' && !retiring) {
        settle(LIFT_MS);
        return;
      }
      settled();
      move();
    }, { capture: true, passive: true });
  });
  function clicked() {
    want = null;
    settle(0);
  }

  // Every tap that leaves goes through go. want is {to, thread (or it
  // names a list), line (what it says with no connection), under (the
  // threads from it down in the list tapped), until, busy (what it waits
  // for, '' once that has ended), out (a HEAD is), sure (a HEAD said it is
  // there)}. It waits GO_MS at most, then the page stays. A Home Screen
  // app that fails to load a page has no way back, so when nothing says
  // there is a connection, as the tap comes or as the page would leave, the
  // page is first asked for with a HEAD. A later tap takes its place, and
  // the page leaving the front drops it. heard: the latest check-in was
  // answered by pneu, since the page last came to the front.
  var GO_MS = 2000, heard = false;
  function connected() { return heard && navigator.onLine !== false; }
  function go(to, thread, line) {
    if (retiring) return;
    var doc = thread ? list.marked(shown ? shown.doc : null, marks) : null, under = doc ? doc.rows.map(function (r) { return r.url; }) : [];
    var w = want = { to: to, thread: thread, line: line, under: under.slice(Math.max(0, under.indexOf(to))), until: 0, busy: '', out: false, sure: false };
    bound(w);
    settled();
    if (connected()) move();
    else probe(w);
  }
  function bound(w) {
    w.until = Date.now() + GO_MS;
    setTimeout(function () { late(w); }, GO_MS);
  }
  // late drops w once its time is up by the clock, and says what it still
  // waits for; with a HEAD out that answer's own bound does.
  function late(w) {
    if (want !== w || w.out || Date.now() < w.until) return false;
    want = null;
    if (w.busy) acts.say(w.busy);
    move();
    return true;
  }
  // telling: a write's outcome is about to be said, and is the last word: a
  // tap whose time is up by then, its HEAD out or not, is dropped without
  // one.
  function telling() {
    if (want && Date.now() >= want.until) want = null;
  }
  function probe(w) {
    w.out = true;
    bound(w);
    acts.there(w.to, GO_MS).then(function (how) {
      if (want !== w) return;
      w.out = false;
      if (how === 'yes' || how === 'no' && !w.thread) {
        w.sure = true;
        move();
        return;
      }
      want = null;
      acts.say(how === 'no' ? "That thread isn't there any more." : w.line, 'error');
      if (how === 'no') checkIn();
      move();
    });
  }

  // depart leaves for w, a thread's with the handoff its page claims
  // (tri.handoff), a list's with the note its page fades in by (touch.js
  // viewNote; the card has none). left is what this page left for it, {w,
  // from (as it was last written)}: taken back once the page has stayed,
  // and left again if it hides after all, for it was only slow (pagehide).
  var left = null;
  function handoff(w) {
    if (!w.thread) return shared.touch.viewNote(w.to, Date.now());
    var h = tri.handoff(tri.SHELL_PATH, w.under, w.to, Date.now());
    return h ? JSON.stringify(h) : '';
  }
  function depart(w) {
    want = null;
    leave({ line: w.thread ? 'Opening the thread…' : w.to === COMPOSE ? 'Opening a new message…' : 'Opening the list…', again: null, hid: false }, { w: w, from: handoff(w) }, function () { location.assign(w.to); });
  }

  // leave begins going, {line (what a row says meanwhile), again (the
  // page's own move, to be asked for anew), hid (the page has left the
  // front since)}, in place of one before it. Until the page has gone or
  // stayed no write, Erase or reload begins; check-ins and the stream go
  // on. It has stayed when it is back at the front, or STAY_MS later if
  // still there: a tunnel can take seconds. Then what was held off
  // resumes: a move of its own, a return or a first frame passed over
  // (missed). The browser drops a move made as the page hides, so its own
  // is asked for again on a return; and a tap that takes its place leaves
  // it waiting.
  var STAY_MS = 10000, missed = false;
  function leave(g, l, f) {
    var was = left ? left.from : '';
    if (going && !next) next = going.again;
    going = g;
    left = l;
    if (acts) acts.leaving(l ? l.from : '', was);
    say();
    f();
    setTimeout(function () {
      if (going === g && document.visibilityState === 'visible') stay(false);
    }, STAY_MS);
  }
  function stay(returned) {
    var g = going;
    going = null;
    if (returned && !next) next = g.again;
    move();
    if (going) return;
    if (acts) acts.stayed(left ? left.from : '');
    say();
    if (missed && !returned) resume();
  }

  // tapped is every click on a link of the page: a row's goes to its
  // thread, the others' to an online list, and no other way out is left
  // to the browser. A tap on a row beside its link, where a swipe has bared
  // it, is the row's; one let go past the limit, or leaving, is out of
  // sight, and opens nothing.
  function tapped(e) {
    if (e.defaultPrevented || !e.target || !e.target.closest) return;
    var a = e.target.closest('a[href]'), li = e.target.closest('li.row');
    if (!a && li !== e.target) return;
    e.preventDefault();
    if (li) {
      if (li.getAttribute('data-swipe') === 'gone' || li.hasAttribute('data-leaving')) return;
      var x = items.filter(function (i) { return i.li === li; })[0], to = x && tri.threadPath(x.row.url);
      if (to) go(to, true, 'This thread needs a connection.');
      else acts.say('This row has no thread to open', 'error');
      return;
    }
    visit(a.getAttribute('href'), 'This list needs a connection.');
  }
  function visit(to, line) {
    if (tri.listURL(to) === to) go(to, false, line);
  }
  // write is the compose button's way out: compose's card, online, at its
  // one path (docs/phone-compose.md, section 9).
  var COMPOSE = '/compose';
  function write() { go(COMPOSE, false, 'A new message needs a connection.'); }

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

  // shown is the copy drawn: {text, doc, sum, complete (no account
  // failed), stored (the store holds these bytes), at (when they were
  // last proved, ms), saved (the store holds that proof), gen (the erase
  // generation of the refresh that read or fetched it; null when the
  // store couldn't say)}, or null. proved: the latest check-in's hash was
  // its sum, or it was fetched since, a partial's too. waiting is a
  // replacement held while the page holds (held), {copy, ok (its proved),
  // by}.
  var els = null, shown = null, proved = false, waiting = null;
  // behind: the server's latest word named other bytes than the rows
  // drawn, until rows are drawn or proved again. The line says so at once,
  // where rows only not yet asked about may say nothing (syncLine).
  var behind = false;
  // vouched: the bytes drawn were fetched, or their sum answered by a
  // check-in, by a refresh that began since the page last came to the
  // front. Only then does a row act (shell-act.js). fronts counts the
  // times the page has left the front, and a refresh says which it began
  // under (its front, -1 while hidden): by, here and in waiting, is the
  // front of the refresh whose answer the bytes are, null for a record
  // read from the store. returns counts the times the page came back, for
  // a read of the store one of them overtook (load).
  var vouched = false, fronts = 0, returns = 0;
  // marks are the writes shown over the bytes drawn before the server's
  // own say the same (pneuList.marked), in order, in memory alone. asks
  // and ends count the writes asked for and ended: a refresh one of them
  // overlapped adopts nothing (live), so bytes that are adopted hold
  // every write before them, and end every mark. unsettled: a write has
  // been asked for since bytes were last adopted, so a record in the store
  // may lack it, marks or none, and isn't drawn (load). older is the sum
  // of the record known to be older than what was shown: what the store
  // held before the server's word for other bytes (adopt). It is never
  // drawn over them, and is known so until the store holds other bytes, or
  // none of those (newer, their sums) is drawn or waits any more.
  // kept is the sum of the record the store held when last read or written,
  // null for none, for when it can't be read. due: a check-in was asked
  // for, or what one gave was let go of, and none since has adopted
  // anything (owe).
  var marks = [], asks = 0, ends = 0, unsettled = false, older = null, newer = [], kept = null, due = false;
  // drawn is the doc last put on the page, marks applied; items its rows,
  // [{li, row}]. owed: marks have changed since, and the rows are to be
  // drawn again once nothing holds. leaving are the rows closing their
  // gap, each as the function that ends it.
  var drawn = null, items = [], owed = false, leaving = [], LEAVE_MS = 200;
  // acts is shell-act.js's side, from show on.
  var acts = null;
  // status is what the latest check-in found: checking, offline, failed
  // or ok. failed names the accounts a partial snapshot couldn't read,
  // until a copy is proved, and failedBy is the front it was asked for
  // under. eraseState is this load's Erase: null,
  // erasing, erased or failed; once one has begun the load fetches,
  // stores and renews no copy, and still checks in and retires. epoch
  // moves with every Erase and retire, and a refresh begun under another
  // writes and draws no copy. seenErase is the erase generation the
  // latest read of the store found.
  var status = 'checking', failed = null, failedBy = -1, eraseState = null, asking = false, epoch = 0, seenErase = null;

  function storedOf(c, gen) {
    return { text: c.text, doc: c.doc, sum: c.sum, complete: true, stored: true, at: c.proved, saved: true, gen: gen };
  }
  function memoryOf(s, at, gen) {
    return { text: s.text, doc: s.doc, sum: s.sum, complete: s.doc.failed.length === 0, stored: false, at: at, saved: false, gen: gen };
  }

  // target is what will be drawn once every finger is up.
  function target() {
    return waiting ? waiting.copy : shown;
  }

  // on: the bytes of this sum are drawn, or wait to be.
  function on(sum) {
    return !!shown && shown.sum === sum || !!waiting && waiting.copy.sum === sum;
  }

  function same(a, b) {
    return a === b || !!a && !!b && a.sum === b.sum;
  }

  function say() {
    if (!els) return;
    var state = !shown ? 'none' : proved && shown.complete ? 'proved' : shown.stored ? 'stored' : 'memory';
    if (state === 'proved' || state === 'stored') root.setAttribute('data-copy', state);
    else root.removeAttribute('data-copy');
    root.setAttribute('data-sync', status);
    var look = acts ? acts.look() : null;
    moved(look);
    els.line.textContent = list.syncLine({ copy: state, at: shown ? shown.at : 0, saved: !!shown && shown.saved, stored: !!shown && shown.stored,
      status: status, behind: behind, erase: eraseState, mail: acts ? acts.syncing() : null, none: !!look && look.none }, Date.now());
    var note = eraseState === 'failed' ? "The saved copy couldn't be erased." : failed && failed.length ? "Couldn't read " + failed.join(', ') + '.' : '';
    els.note.textContent = note;
    if (note) els.note.removeAttribute('hidden');
    else els.note.setAttribute('hidden', '');
    if (shown && shown.stored && !asking && !retiring && eraseState !== 'erasing') els.erase.removeAttribute('hidden');
    else els.erase.setAttribute('hidden', '');
    if (acts) acts.changed();
  }

  // moved puts the marks' motion on the root for phone-sheets.css: data-mark,
  // what moves (shell-act.js look, ahead of the empty mark drawing itself
  // as a write here clears the last row), and data-pull, a pull has
  // crossed into a Sync. drawing ends with any of acts' motion, or rows.
  var drawing = false;
  function moved(look) {
    if (look && look.mark) drawing = false;
    var motion = look && look.mark || (drawing ? 'draw' : '');
    if (motion) root.setAttribute('data-mark', motion);
    else root.removeAttribute('data-mark');
    if (look && look.pull) root.setAttribute('data-pull', '');
    else root.removeAttribute('data-pull');
  }

  // held: something is under way that new rows would take away: a finger
  // down or its click to come, a sheet or the chooser, the erase question, a row leaving.
  function held() {
    return fingers > 0 || lifting !== 0 || asking || leaving.length > 0 || !!acts && acts.holding();
  }

  // ease: a hold may have ended. Looked at once the event that ended it
  // has run whole: a sheet's close comes before its pick, whose write
  // drops what waited. The way out is asked for whatever still holds a
  // redraw: move has its own holds, which are fewer.
  function ease() {
    Promise.resolve().then(function () {
      if (retiring) return;
      if (!held()) {
        if (waiting) release(waiting);
        else if (owed) redraw();
      }
      move();
    });
  }

  // redraw draws the rows again with the marks as they are, once nothing
  // holds.
  function redraw() {
    owed = true;
    if (held() || !els) return;
    var doc = list.marked(shown ? shown.doc : null, marks), built;
    owed = false;
    try { built = list.render(doc, Date.now()); } catch (e) { return; }
    swap(built, doc);
  }

  // resting is how far down the list was when a page gone back to was
  // left (keepPlace), null once it has been put back, or the user has
  // scrolled: it is put back once, when rows are drawn and in sight.
  var resting = null, steered = false;
  if (shared.touch.traversed()) {
    var st = history.state;
    if (st && safeFrom(st.scroll, 1)) resting = st.scroll;
  }
  function rest() {
    if (resting === null || items.length === 0 || document.visibilityState !== 'visible') return;
    var y = resting;
    resting = null;
    window.scrollTo(0, y);
  }
  function keepPlace() {
    var y = resting !== null ? resting : Math.round(window.scrollY);
    try { history.replaceState({ scroll: y }, ''); } catch (e) { /* Back starts at the top */ }
  }
  // A scroll with a finger, a wheel or a key behind it is the user's.
  function steer() { steered = true; }
  ['touchstart', 'wheel', 'keydown'].forEach(function (t) {
    window.addEventListener(t, steer, { capture: true, passive: true });
  });

  // mark puts m on the rows at once: a row it takes away closes its gap,
  // then the rows are drawn again. The timer ends a row's leaving, or the
  // page going hidden; none is seen under Reduce Motion.
  function mark(m) {
    marks.push(m);
    owed = true;
    var after = list.marked(shown ? shown.doc : null, marks);
    if (items.length > 0 && after && after.rows.length === 0) {
      drawing = true;
      moved(acts ? acts.look() : null);
    }
    var x = m.gone && items.filter(function (i) { return i.row.account === m.account && i.row.thread === m.thread; })[0];
    if (x && document.visibilityState === 'visible' && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      var timer = 0;
      var done = function () {
        clearTimeout(timer);
        leaving = leaving.filter(function (f) { return f !== done; });
        ease();
      };
      leaving.push(done);
      timer = setTimeout(done, LEAVE_MS);
      x.li.setAttribute('data-leaving', '');
      x.li.animate([{ height: x.li.offsetHeight + 'px', opacity: 1 }, { height: '0px', marginTop: '0px', opacity: 0 }], { duration: LEAVE_MS, easing: 'ease-in-out', fill: 'forwards' });
    }
    ease();
  }
  function unmark(m) {
    if (marks.indexOf(m) < 0) return;
    marks = marks.filter(function (x) { return x !== m; });
    owed = true;
    ease();
  }

  // was remembers the marks there are as a write on row is asked for, and
  // gives, as it is sent, the row it is sent on: the bytes drawn with
  // those of them that survive. Null when they have no such row any more.
  function was(row) {
    var before = marks.slice();
    return function () {
      var doc = list.marked(shown ? shown.doc : null, marks.filter(function (m) { return before.indexOf(m) >= 0; }));
      return doc && doc.rows.filter(function (r) { return r.account === row.account && r.thread === row.thread; })[0] || null;
    };
  }

  // stillDrawn: row is drawn, with the ids it had.
  function stillDrawn(row) {
    var ids = function (r) { return JSON.stringify([r.ids, r.rest]); };
    var doc = list.marked(shown ? shown.doc : null, marks);
    return !!doc && doc.rows.some(function (r) { return r.account === row.account && r.thread === row.thread && ids(r) === ids(row); });
  }

  // swap puts rows built off the document (pneuList.render) on the page
  // in one step, keeping the scroll position: doc's, marks applied. Later's
  // count in the capsule and the views sheet is set here with them, from
  // the same bytes (docs/inbox.md, 6 "The phone"), and goes with them, as
  // does More in the inbox.
  function swap(built, doc) {
    var y = window.scrollY;
    drawn = doc;
    items = built.rows.map(function (li, i) { return { li: li, row: built.of[i] }; }).filter(function (x) { return x.row; });
    els.rows.replaceChildren.apply(els.rows, built.rows);
    var w = shared.touch.laterWords(list.later(doc));
    els.laterN.textContent = w.cap;
    [els.toLater, els.laterCt].forEach(function (e) {
      if (w.unread) e.setAttribute('data-unread', '');
      else e.removeAttribute('data-unread');
    });
    els.laterSay.textContent = w.label;
    els.laterCt.replaceChildren.apply(els.laterCt, list.laterItems(w.full, w.tail));
    if (doc && doc.sections) els.main.setAttribute('data-sections', '');
    else els.main.removeAttribute('data-sections');
    if (!doc || doc.rows.length === 0) els.main.setAttribute('data-empty', '');
    else els.main.removeAttribute('data-empty');
    // More in the inbox is the rows' last, and only while there are rows
    // and Inbox holds more than they do.
    if (doc && doc.more && doc.rows.length > 0) els.more.removeAttribute('hidden');
    else els.more.setAttribute('hidden', '');
    if (drawing && doc && doc.rows.length > 0) {
      drawing = false;
      moved(acts ? acts.look() : null);
    }
    if (window.scrollY !== y) window.scrollTo(0, y);
    if (acts) acts.drawn();
  }

  // paint draws copy, proved or not, once its rows are built: a copy
  // whose rows won't build changes nothing on the screen. It ends every
  // mark in the same step: only bytes a refresh adopted come here while
  // there are any (load, wrote).
  function paint(copy, ok, by) {
    if (!list.fresh(copy.at, Date.now())) return false;
    var built;
    try { built = list.render(copy.doc, Date.now()); } catch (e) { return false; }
    waiting = null;
    marks = [];
    unsettled = false;
    owed = false;
    shown = copy;
    proved = ok;
    behind = false;
    vouched = by === fronts;
    swap(built, copy.doc);
    say();
    rest();
    return true;
  }

  // present makes copy what is drawn, proved but for a record read from
  // the store (by null): the two change together. A new set of rows waits
  // for whatever holds the page to end, the old ones staying as they were,
  // proved or not. The same bytes already drawn, which only an answer
  // brings here, take the new proof at once, and stay stored if they were;
  // the marks over them end, and the rows are drawn again once nothing
  // holds. What waited is dropped, but a complete copy never for a
  // partial. False when it was neither drawn nor set waiting.
  function present(copy, by) {
    if (retiring) return false;
    if (same(copy, shown)) {
      if (!list.fresh(copy.at, Date.now())) return false;
      if (shown.stored && !copy.stored) {
        copy = { text: copy.text, doc: copy.doc, sum: copy.sum, complete: copy.complete, stored: true, at: copy.at, saved: false, gen: copy.gen };
      }
      if (copy.complete || waiting && !waiting.copy.complete) waiting = null;
      shown = copy;
      proved = true;
      behind = false;
      vouched = vouched || by === fronts;
      unsettled = false;
      if (marks.length > 0) {
        marks = [];
        redraw();
      }
      say();
      return true;
    }
    if (held()) {
      waiting = { copy: copy, ok: by !== null, by: by };
      return true;
    }
    return paint(copy, by !== null, by);
  }

  // adopt presents copy as the server's word, given to the refresh c, and
  // with it nothing is due. Unless the store holds those bytes too
  // (saved), the record it last held is older than they are, if it isn't
  // what is drawn or waits.
  function adopt(copy, c, saved) {
    if (present(copy, c.front)) due = false;
    if (saved) {
      older = null;
      kept = copy.sum;
    } else if (kept !== null && kept !== copy.sum) {
      newer = (older === kept ? newer.filter(on) : []).concat(copy.sum);
      older = kept;
    }
  }

  // spoken: sum is the server's latest word in the refresh c, its
  // check-in's hash and then the snapshot's own sum. Rows drawn or waiting
  // with other bytes are proved no more; and a snapshot that isn't what
  // the hash named takes back what the hash adopted (matched), so a
  // check-in is due until it is adopted itself.
  function spoken(c, sum) {
    if (sum !== c.hash) due = true;
    c.hash = sum;
    if (shown && shown.sum !== sum) {
      proved = false;
      behind = true;
    }
    if (waiting && waiting.copy.sum !== sum) waiting.ok = false;
  }

  // clear takes the rows away at once, a finger or not: what an erase, a
  // retire or the 7 days remove isn't kept on the screen.
  function clear() {
    waiting = null;
    shown = null;
    proved = false;
    behind = false;
    vouched = false;
    marks = [];
    owed = false;
    if (els) swap({ rows: [], of: [] }, null);
    say();
  }

  // expire takes rows proved more than 7 days ago, or dated ahead, off
  // the screen and out of waiting, by the phone's clock alone: a store
  // that can't be read or erased keeps none of them drawn. The store's
  // copy is erased at the next read that works. Rows that wait and are
  // still fresh outlive those they were to replace.
  function expire(now) {
    if (waiting && !list.fresh(waiting.copy.at, now)) waiting = null;
    if (!shown || list.fresh(shown.at, now)) return;
    var w = waiting;
    clear();
    waiting = w;
  }

  // stands: the erase generation g, read now, is the one a copy read or
  // fetched under gen was, as far as the page knows; a refresh that
  // couldn't read the store has the generation the page saw last.
  function stands(gen, g) {
    var was = gen !== null ? gen : seenErase;
    return was === null || g === was;
  }

  // confirm is whether gen still stands: 'same', 'moved', or 'unknown'
  // when the store can't say.
  function confirm(gen) {
    return list.generation().then(function (g) {
      return stands(gen, g) ? 'same' : 'moved';
    }, function () { return 'unknown'; });
  }

  // release draws what waited once nothing holds the page, if its
  // generation still stands where the store can say; one that
  // doesn't is dropped, and the store read again for what it holds.
  function release(w) {
    confirm(w.copy.gen).then(function (how) {
      if (waiting !== w || held() || retiring) return;
      expire(Date.now());
      // Whatever becomes of it but its drawing as the server's last word.
      if (waiting !== w || how === 'moved' || !paint(w.copy, w.ok, w.by) || !w.ok) due = true;
      if (waiting === w) waiting = null;
      if (how === 'moved') fly(function () { return refresh(false); });
      owe();
    });
  }

  // ---- the copy -------------------------------------------------------------------

  // examine reads the store at the start of a refresh: {at, copy, raw},
  // at the erase generation, copy the stored copy when it is whole,
  // complete, its own sum and inside its 7 days, raw the value stored as
  // read. Anything else stored is erased, unread, while the store still
  // holds it (eraseIf), and the store read once more.
  function examine(again) {
    return list.read().then(function (got) {
      return list.judge(got.copy, Date.now()).then(function (j) {
        if (!j.bad) return { at: got.erase, copy: j.copy || null, raw: got.copy };
        if (!again) return { at: got.erase, copy: null, raw: got.copy };
        return list.eraseIf(got.copy, got.erase).then(function () { return examine(false); });
      });
    });
  }

  // load is a refresh's first step: the store examined, and what it
  // holds drawn when it is neither what is drawn nor what waits (another
  // window stored it); the rows gone when the erase generation moved, or
  // the store is empty under stored rows. While unsettled, a record that
  // isn't the bytes drawn isn't drawn: it may predate the writes asked
  // for. Nor is one known to be older than they are, nor does it take the
  // place of bytes that wait. An erase elsewhere takes the rows those
  // writes were on, and what is stored since is drawn. A store that can't
  // be read changes nothing drawn, and is {at: null}: never an erase. A
  // read the page came back during is of the store before that return, and
  // is made again before anything is done with it.
  function load(ep) {
    var n = returns;
    return examine(true).catch(function () { return null; }).then(function (r) {
      if (n !== returns && ep === epoch && !retiring) return load(ep);
      if (!r) return { at: null, copy: null, raw: undefined };
      if (ep !== epoch || retiring) return r;
      var moved = seenErase !== null && r.at !== seenErase;
      seenErase = r.at;
      kept = r.copy ? r.copy.sum : null;
      if (moved) {
        if (shown || waiting) clear();
        unsettled = false;
        older = null;
      }
      if (r.copy) {
        var c = r.copy;
        if (c.sum !== older || !newer.some(on)) older = null;
        if (waiting && same(c, waiting.copy)) {
          refreshed(waiting.copy, c, r.at);
        } else if (shown && same(c, shown)) {
          if (older === null) waiting = null;
          refreshed(shown, c, r.at);
        } else if (!unsettled && older === null) {
          present(storedOf(c, r.at), null);
        }
      } else {
        if (waiting && waiting.copy.stored) waiting = null;
        if (shown && shown.stored) clear();
      }
      if (shown) list.dates(els.rows, drawn, Date.now());
      say();
      return r;
    });
  }

  // refreshed brings drawn (or waiting) rows up to the store's record of
  // the same bytes, keeping the later proof.
  function refreshed(d, c, gen) {
    d.stored = true;
    d.gen = gen;
    if (c.proved >= d.at) {
      d.at = c.proved;
      d.saved = true;
    }
  }

  // live: the refresh c may still write and draw a copy. One that a write
  // overlapped, out as its check-in went out or asked for since, may not:
  // its bytes may lack it. The check-in owed in its place is the one
  // after the last write's end (answered).
  function live(c) {
    return c.ep === epoch && !retiring && eraseState === null && c.asks === c.ends && c.asks === asks;
  }

  // A write asked for drops bytes waiting under a hold, and aborts those
  // on their way into the store: they are from before it. One quiet
  // second after the last to end comes a check-in, whether or not its view
  // event came.
  var QUIET_MS = 1000, QUIET_MOST_MS = 60000, quiet = null, wait = QUIET_MS;
  function soon(ms) {
    quiet = setTimeout(function () {
      quiet = null;
      checkIn();
    }, ms);
  }
  function wrote() {
    asks++;
    unsettled = true;
    waiting = null;
    list.abortWrites();
    clearTimeout(quiet);
    quiet = null;
  }
  function answered() {
    ends++;
    if (retiring) return;
    if (asks === ends) soon(QUIET_MS);
    move();
  }

  // owe: while a check-in is due, rows or none, another is asked for at
  // the end of every refresh and as what waited is let go: one that a 502
  // answered is no answer. It comes after a quiet second, each in a row
  // twice as long after as the last, a minute at most. With no connection
  // or the page hidden, the next return or hello is it; a write out asks
  // as it ends; and an Erase has ended all that could be adopted.
  function owe() {
    if (!due) {
      wait = QUIET_MS;
      return;
    }
    if (!first || inFlight || quiet !== null || asks !== ends || retiring || eraseState !== null ||
      status === 'offline' || document.visibilityState !== 'visible') return;
    soon(wait);
    wait = Math.min(2 * wait, QUIET_MOST_MS);
  }

  // ended says the check-in answered and the copy work it would have done
  // was given up (an Erase or a retire since).
  function ended() {
    if (!retiring) status = 'ok';
    say();
  }

  // resettle ends a refresh whose write found the store changed under it
  // (another window stored, renewed or erased): what the store now holds
  // is drawn, proved only when its bytes are the ones the server just
  // vouched for (sum, null for none): a snapshot's once one has come,
  // else the check-in's. Anything else drawn or waiting, or nothing, is
  // owed a check-in, whatever the hash adopted before; rows of that sum
  // only if one already was.
  function resettle(c, sum) {
    return load(c.ep).then(function (r) {
      var t = target();
      if (!t || t.sum !== sum) due = true;
      if (live(c) && r.copy && r.copy.sum === sum) {
        failed = null;
        adopt(storedOf(r.copy, r.at), c, true);
      }
      ended();
    });
  }

  // keep takes a snapshot fetched (or held in memory) in this refresh,
  // once its rows have built. Complete, it is stored under the refresh's
  // generation over the record the refresh read, and drawn proved; a
  // store that changed under it settles. Partial, it is never stored: a
  // complete copy drawn or waiting stays, or with none its rows are drawn
  // for this load. Where the store can't take it, it is drawn from
  // memory, proved for this load, while the generation stands as far as
  // the store can say.
  function keep(snap, c) {
    if (!live(c)) return ended();
    try { list.render(snap.doc, Date.now()); } catch (e) {
      status = 'failed';
      say();
      return null;
    }
    var now = Date.now();
    var complete = snap.doc.failed.length === 0;
    var fromMemory = function () {
      return confirm(c.at).then(function (how) {
        if (!live(c)) return ended();
        if (how === 'moved') return resettle(c, snap.sum);
        status = 'ok';
        failed = complete ? null : snap.doc.failed.slice();
        failedBy = c.front;
        var t = target();
        if (complete || !t || !t.complete) adopt(memoryOf(snap, now, c.at), c, false);
        say();
      });
    };
    if (!complete || c.at === null || !c.write) return fromMemory();
    return list.store({ text: snap.text, proved: now, sum: snap.sum }, c.at, c.raw).then(function (how) {
      if (!live(c)) return ended();
      if (how !== 'stored') return resettle(c, snap.sum);
      failed = null;
      status = 'ok';
      adopt(storedOf({ text: snap.text, doc: snap.doc, sum: snap.sum, proved: now }, c.at), c, true);
    }, fromMemory);
  }

  // matched takes the hash for the bytes drawn, or waiting, when it is
  // theirs, though the store needs them sent again or can't have them (a
  // partial, rows held in memory): the server has spoken for them, so they
  // are as fresh as that, whatever the fetch that follows does.
  function matched(c) {
    var said = [waiting && waiting.copy, shown].filter(function (copy) { return copy && copy.sum === c.hash; })[0];
    if (!said) return;
    said.at = Date.now();
    said.saved = false;
    adopt(said, c, false);
  }

  // copyStep is a current answer's hash put to the copy (proof). c.write
  // is false when the store took no mark: the snapshot is then fetched for
  // this load alone.
  function copyStep(c) {
    spoken(c, c.hash);
    if (!live(c)) return ended();
    var t = target();
    switch (proof(c.hash, c.write ? c.copy : null, t && !t.stored ? t : null)) {
      case 'none':
        status = 'failed';
        say();
        return null;
      case 'keep':
        return keep(t, c);
      case 'proved':
        var now = Date.now();
        return list.renew(c.raw, now, c.at).then(function (ok) {
          if (!live(c)) return ended();
          if (!ok) return resettle(c, c.hash);
          failed = null;
          status = 'ok';
          adopt(storedOf({ text: c.copy.text, doc: c.copy.doc, sum: c.copy.sum, proved: now }, c.at), c, true);
        }, function () {
          return confirm(c.at).then(function (how) {
            if (!live(c)) return ended();
            if (how === 'moved') return resettle(c, c.hash);
            failed = null;
            status = 'ok';
            var m = storedOf(c.copy, c.at);
            m.at = now;
            m.saved = false;
            adopt(m, c, true);
          });
        });
    }
    matched(c);
    say();
    return ask(SNAPSHOT_PATH, {}, SNAPSHOT_MAX).then(function (got) {
      if (!live(c)) return ended();
      var text = snapshotText(got), doc = text === null ? null : list.snapshot(text);
      if (!doc) {
        status = 'failed';
        say();
        return null;
      }
      return list.digest(text).then(function (sum) {
        spoken(c, sum);
        return keep({ text: text, doc: doc, sum: sum }, c);
      }, function () {
        if (!live(c)) return ended();
        status = 'failed';
        say();
      });
    }, function () {
      heard = false;
      if (!live(c)) return ended();
      status = 'offline';
      say();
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
    list.abortWrites();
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
    if (retiring) return null;
    retiring = true;
    epoch++;
    next = null;
    want = null;
    going = null;
    clearTimeout(quiet);
    clearTimeout(tick);
    leaving = [];
    if (acts) acts.retire();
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
  // needs: with max, the body of a 200, read to max bytes and no further.
  // The whole of it, the body included, ends within FETCH_MS, by the clock
  // too: a page that was suspended can hear an answer before its timer.
  function ask(url, headers, max) {
    var ctl = new AbortController(), until = Date.now() + FETCH_MS;
    var timer = setTimeout(function () { ctl.abort(); }, FETCH_MS);
    return fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: headers, signal: ctl.signal }).then(function (res) {
      var seen = { type: res.type, redirected: res.redirected, status: res.status, instance: res.headers.get('Pneu-Instance'),
        ctype: res.headers.get('Content-Type'), bytes: 0, text: null };
      if (!max || res.status !== 200) return seen;
      var length = Number(res.headers.get('Content-Length'));
      if (length > max) {
        seen.bytes = length;
        ctl.abort();
        return seen;
      }
      return upTo(res, max, ctl).then(function (got) {
        seen.bytes = got.bytes;
        if (got.data) {
          try { seen.text = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(got.data); } catch (e) { seen.text = null; }
        }
        return seen;
      });
    }).then(function (seen) {
      clearTimeout(timer);
      if (Date.now() >= until) throw new Error('too late');
      return seen;
    }, function (e) {
      clearTimeout(timer);
      throw e;
    });
  }

  // upTo reads res's body until max bytes are passed, then stops and
  // aborts the fetch: {bytes, data}, data the body when it was within max.
  function upTo(res, max, ctl) {
    if (!res.body) return Promise.resolve({ bytes: 0, data: new Uint8Array(0) });
    var reader = res.body.getReader(), parts = [], n = 0;
    function more() {
      return reader.read().then(function (got) {
        if (got.done) {
          var data = new Uint8Array(n), at = 0;
          parts.forEach(function (p) { data.set(p, at); at += p.byteLength; });
          return { bytes: n, data: data };
        }
        n += got.value.byteLength;
        if (n > max) {
          ctl.abort();
          return { bytes: n, data: null };
        }
        parts.push(got.value);
        return more();
      });
    }
    return more();
  }

  function recordedMark() {
    return list.mark().catch(function () { return UNREAD; });
  }

  function current() {
    root.setAttribute('data-checkin', 'current');
  }

  // act runs inside a refresh's flight, and retiring begins only from
  // act, so no retire starts while act is running. Retiring stays live
  // after an Erase: a page left open learns a reset on its next return.
  // A mark that can't be read or recorded leaves the page not current,
  // retires nothing on it, and fetches the snapshot for this load alone
  // (one path, whichever of the reads and the write failed).
  function act(answer, rollback, c) {
    var read = answer && answer !== GONE && answer.session === true ? recordedMark() : Promise.resolve(undefined);
    return read.then(function (recorded) {
      if (retiring) return null;
      var d = decide(answer, rollback, recorded, SHELL_NUMBER);
      if (d === 'retire') return retire();
      if (d === 'current') {
        current();
        c.hash = answer.snapshot;
        c.write = c.at !== null;
        return copyStep(c);
      }
      if (d === 'record' && c.at !== null) {
        return list.recordMark(answer.reset, c.at).then(function (ok) {
          if (retiring) return null;
          if (!ok) return resettle(c, null);
          current();
          c.hash = answer.snapshot;
          c.write = true;
          return copyStep(c);
        }, function () { return unrecorded(answer, c); });
      }
      if (d === 'record' || recorded === UNREAD) return unrecorded(answer, c);
      status = 'failed';
      say();
      return null;
    });
  }

  function unrecorded(answer, c) {
    if (retiring) return null;
    c.hash = answer.snapshot;
    c.write = false;
    return copyStep(c);
  }

  // checkOnce is the check-in and what follows from it; whatever happens
  // in it, data-sync ends in a final state. The writes it overlaps and the
  // front it speaks to are those as it goes out.
  function checkOnce(c) {
    dispatched = true;
    heard = false;
    c.asks = asks;
    c.ends = ends;
    c.front = document.visibilityState === 'visible' ? fronts : -1;
    status = 'checking';
    say();
    return ask(CHECKIN, {}, MAX_ANSWER).then(function (seen) {
      var answer = readAnswer(seen);
      heard = fromPneu(seen) && c.front === fronts;
      if (answer !== GONE) return act(answer, false, c);
      return ask(SHELL_WORKER[0], { 'Service-Worker': 'script' }, 0).then(function (w) {
        return act(answer, workerGone(w), c);
      });
    }, function () {
      status = 'offline';
    }).catch(noop).then(function () {
      if (status === 'checking') status = 'failed';
      say();
    });
  }

  // refresh is one refresh: what is drawn held to the 7 days, the store
  // read (and what it holds drawn), then, with check, the check-in and
  // what follows from it. The erase generation it read holds to its end.
  function refresh(check) {
    var ep = epoch;
    expire(Date.now());
    return load(ep).then(function (r) {
      if (!check || retiring) return null;
      return checkOnce({ ep: ep, at: r.at, copy: r.copy, raw: r.raw, hash: '', write: false, front: -1, asks: 0, ends: 0 });
    });
  }

  // One refresh at a time: one asked for while another is in flight runs
  // after it, once; a check-in asked for before the one in flight has gone
  // out (dispatched) is that one. data-checkin says what the latest
  // check-in found: it is taken off as one starts and put back only by one
  // that ends current. The flight ends whatever the refresh does, a throw included,
  // and every step in it is bounded. Once retiring has begun this
  // document checks in no more. checking: one is out, or about to be.
  // begun counts the flights begun; one that ends tells acts how it found
  // the list (shell-act.js checked): as the server has it, waiting for a
  // hold to end, or unknown.
  var inFlight = false, again = false, flown = false, dispatched = false, begun = 0;
  function checking() { return !first || again || flown; }
  function fly(job) {
    if (retiring) return;
    if (inFlight) { again = true; return; }
    inFlight = true;
    var id = ++begun;
    var p;
    try { p = Promise.resolve(job()); } catch (e) { p = Promise.resolve(); }
    p.catch(noop).then(function () {
      inFlight = false;
      flown = false;
      dispatched = false;
      if (again) {
        again = false;
        checkIn();
        return;
      }
      owe();
      if (!acts) return;
      acts.changed();
      acts.checked(id, eraseState !== null || status !== 'ok' || failed && failed.length ? 'failed' : waiting ? 'held' : 'ok');
    });
  }
  function checkIn() {
    due = true;
    if (flown && !dispatched) return;
    fly(function () {
      flown = true;
      root.removeAttribute('data-checkin');
      return refresh(true);
    });
  }

  // reached: pneu answered something other than a check-in. With none to
  // the latest of those, that is there being a connection again.
  function reached() {
    if (status !== 'offline') return;
    status = 'checking';
    checkIn();
  }

  // The first check-in is after the first paint, once: after a frame, as
  // the page is drawn, and for a page loaded hidden, after a frame once it
  // is first shown. Returns after the first check in at once. A return
  // before show has run is no check-in of its own: show asks for the
  // first frame.
  var first = false;
  function afterFrame() {
    requestAnimationFrame(function () {
      setTimeout(function () {
        if (first) return;
        if (going) {
          missed = true;
          return;
        }
        first = true;
        checkIn();
        if (!retiring) acts.shown();
      }, 0);
    });
  }
  // A page on its way out does none of it yet: what is left in hand is
  // for the document that follows. Back from having left the front, it
  // has stayed. Brought back but not yet in sight, a page that has retired
  // waits until it is: its one move is asked for once a return.
  function back() {
    if (!els || retiring && document.visibilityState !== 'visible') return;
    returns++;
    clearBadge();
    if (going && going.hid) stay(true);
    else move();
    if (going) missed = true;
    else resume();
  }
  // The shell is what the app's icon opens, so it takes the badge off
  // whenever it is in sight, as the online pages do (notify.js).
  function clearBadge() {
    if (document.visibilityState === 'visible') shared.touch.clearBadge(navigator);
  }
  function resume() {
    missed = false;
    ticking();
    rest();
    if (first) checkIn();
    else afterFrame();
    acts.back();
  }

  // away: the page has left the front. Nothing drawn is vouched for until
  // a refresh begun after its return says so, nor is there known to be a
  // connection; a row leaving is gone, and a finger whose lift or click is
  // never heard of holds nothing.
  function away() {
    fronts++;
    vouched = false;
    heard = false;
    fingers = 0;
    clearTimeout(lifting);
    lifting = 0;
    want = null;
    leaving.slice().forEach(function (done) { done(); });
    move();
    if (going) going.hid = true;
    if (!acts) return;
    acts.away();
    acts.changed();
    ease();
  }

  // While the page is visible the line and the dates are said again each
  // minute, and the 7 days held, until the page retires.
  var tick = null;
  function ticking() {
    if (retiring || tick !== null || document.visibilityState !== 'visible') return;
    tick = setTimeout(function () {
      tick = null;
      if (document.visibilityState !== 'visible') return;
      expire(Date.now());
      if (shown) list.dates(els.rows, drawn, Date.now());
      say();
      ticking();
    }, 60000);
  }

  // The views sheet's last row is "Erase this phone's copy" (shell.html),
  // shown while a copy is stored and nothing retires or erases (say). A
  // tap on it closes nothing: the question takes its place in the sheet,
  // which Cancel gives back, and Erase closes the sheet and erases. The
  // sheet closed any other way drops the question. Its taps come through
  // the sheet's own (shell-act.js closing, touch.js armed), so the press
  // that opened it presses nothing in it; erasing says which was this
  // row's or its question's, and did what it asks.
  function question(on) {
    asking = on;
    if (on) els.ask.removeAttribute('hidden');
    else els.ask.setAttribute('hidden', '');
    say();
    if (els.views.open) (on ? els.no : els.erase).focus({ preventScroll: true });
    if (!on) ease();
  }
  function erasing(t) {
    var b = t && t.closest ? t.closest('button') : null;
    if (!els || !b) return false;
    if (b === els.erase) {
      if (!els.erase.hasAttribute('hidden')) question(true);
      return true;
    }
    if (b === els.no) {
      if (asking) question(false);
      return true;
    }
    if (b !== els.yes) return false;
    els.views.close();
    erase();
    return true;
  }

  // erase is "Erase this phone's copy": any write of a refresh in flight
  // aborted, then one transaction, the copy deleted and the generation
  // advanced; the rows go once it is done. A failed erase says so and
  // leaves the rows and the button to try again. From the first tap on,
  // this load fetches, stores and renews no copy, no row acts and no toast
  // says mail's words (acts.erased); it still checks in, and the writes
  // already asked for are still sent. The shell and its worker stay. The
  // question held a redraw that may be owed, and no longer does.
  function erase() {
    if (eraseState === 'erasing' || retiring) return;
    if (going) {
      acts.say(going.line);
      return;
    }
    eraseState = 'erasing';
    asking = false;
    epoch++;
    failed = null;
    waiting = null;
    els.ask.setAttribute('hidden', '');
    say();
    acts.erased();
    ease();
    list.abortWrites();
    list.eraseAll().then(function () {
      eraseState = 'erased';
      clear();
      move();
    }, function () {
      eraseState = 'failed';
      say();
      move();
    });
  }

  function show() {
    var byId = function (id) { return document.getElementById(id); };
    els = { main: byId('list'), line: byId('launch'), note: byId('note'), rows: byId('rows'), more: byId('more'), views: byId('views'), erase: byId('erase'),
      ask: byId('ask'), yes: byId('erase-yes'), no: byId('erase-no'), toLater: byId('to-later'), laterN: byId('later-n'), laterSay: byId('later-say'), laterCt: byId('later-ct') };
    acts = actions.start({
      els: { rows: els.rows, status: byId('status'), toViews: byId('to-views'), toFind: byId('to-find'), toCompose: byId('to-compose'), controls: byId('controls'),
        views: els.views, find: byId('find'), navMark: byId('nav-mark'), ink: byId('ink') },
      rows: function () { return items; },
      sorted: function () { return !!drawn && !!drawn.sections; },
      stands: stillDrawn,
      state: function () {
        return { erased: eraseState !== null, going: going ? going.line : '', vouched: vouched, checking: checking(), unsettled: unsettled,
          lacks: failed && failedBy === fronts && shown && shown.complete ? failed : null };
      },
      mark: mark, unmark: unmark, was: was, asked: wrote, telling: telling, ended: answered, ease: ease, checkIn: checkIn, visit: visit, write: write, reached: reached,
      said: say, begun: function () { return begun; }, erasing: erasing,
    });
    els.views.addEventListener('close', function () {
      if (asking) question(false);
    });
    window.addEventListener('click', clicked, true);
    document.addEventListener('click', tapped);
    window.addEventListener('scroll', function () {
      if (steered) resting = null;
      if (shared.touch.pastTitle(window.scrollY, document.documentElement.scrollHeight, window.innerHeight)) root.setAttribute('data-scrolled', '');
      else root.removeAttribute('data-scrolled');
    }, { passive: true });
    swap({ rows: [], of: [] }, null);
    say();
    // The list stays unpainted (data-loading, the root's since the head)
    // until the store has been read, or its second is up.
    var reveal = function () { root.removeAttribute('data-loading'); };
    fly(function () {
      var p = refresh(false);
      p.then(reveal, reveal);
      return p;
    });
    afterFrame();
    ticking();
    clearBadge();
    move(); // what was asked for before there was a page to hold it
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', show);
  else show();
  window.addEventListener('pagehide', function () {
    keepPlace();
    if (left && !going) {
      left.from = handoff(left.w);
      acts.leaving(left.from, '');
    }
    away();
  });
  // A page brought back whole had gone: what it left then is claimed, or
  // isn't wanted.
  window.addEventListener('pageshow', function (e) {
    if (!e.persisted) return;
    if (left && !going) acts.stayed(left.from);
    back();
    if (!going) left = null;
  });
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'visible') back();
    else away();
  });
})();
