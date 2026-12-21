// node --test web/resume.test.js — the phone's stream (web/static/resume.js,
// docs/phone.md "The page on a phone"): a load opens one, every return
// closes the one the page holds and opens another, and nothing is
// reconciled or synced until that stream's hello; one stream at a time.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const R = require('./static/resume.js');

// page is a fake page: streams it opened, what it did, in order.
function page(startHidden) {
  const p = { streams: [], log: [] };
  p.r = R.create({
    open(onHello) {
      const s = { n: p.streams.length + 1, open: true, hello: (d) => onHello(d) };
      p.streams.push(s);
      p.log.push('open ' + s.n);
      return s;
    },
    close(s) {
      s.open = false;
      p.log.push('close ' + s.n);
    },
    hello(d) { p.log.push('hello ' + d); },
    back() { p.log.push('sync'); },
  }, startHidden);
  p.live = () => p.streams.filter((s) => s.open).map((s) => s.n);
  p.take = () => { const l = p.log; p.log = []; return l; };
  return p;
}

test('a load opens one stream, and asks for its sync only after its hello', () => {
  const p = page();
  p.r.start();
  assert.deepEqual(p.take(), ['open 1']);
  p.streams[0].hello('a');
  assert.deepEqual(p.take(), ['hello a', 'sync']);
  // The browser's own reconnect of that stream: hello again, no sync.
  p.streams[0].hello('b');
  assert.deepEqual(p.take(), ['hello b']);
});

test('a return closes the stream, opens one, and syncs only after its hello', () => {
  const p = page();
  p.r.start();
  p.streams[0].hello('a');
  p.take();
  p.r.visibility(true);
  assert.deepEqual(p.take(), [], 'going hidden does nothing');
  p.r.visibility(false);
  assert.deepEqual(p.take(), ['close 1', 'open 2'], 'nothing refreshed or synced before hello');
  assert.deepEqual(p.live(), [2]);
  p.streams[1].hello('c');
  assert.deepEqual(p.take(), ['hello c', 'sync']);
  // Its later hellos (a reconnect) owe nothing more.
  p.streams[1].hello('d');
  assert.deepEqual(p.take(), ['hello d']);
});

test("a closed stream's late hello is dropped", () => {
  const p = page();
  p.r.start();
  p.r.visibility(true);
  p.r.visibility(false);
  p.take();
  p.streams[0].hello('stale');
  assert.deepEqual(p.take(), []);
  p.streams[1].hello('fresh');
  assert.deepEqual(p.take(), ['hello fresh', 'sync']);
});

test('pageshow and visibilitychange for one return open one stream, in either order', () => {
  for (const order of [['show', 'visible'], ['visible', 'show']]) {
    const p = page();
    p.r.start();
    p.r.pagehide();
    p.r.visibility(true);
    p.take();
    for (const ev of order) {
      if (ev === 'show') p.r.pageshow(true);
      else p.r.visibility(false);
    }
    assert.deepEqual(p.take(), ['close 1', 'open 2'], order.join(' then '));
    assert.deepEqual(p.live(), [2]);
    p.streams[1].hello('x');
    assert.deepEqual(p.take(), ['hello x', 'sync']);
  }
});

test('a bfcache restore alone is a return; a first pageshow is not', () => {
  const p = page();
  p.r.start();
  p.r.pageshow(false);
  assert.deepEqual(p.take(), ['open 1'], 'the load');
  p.r.pagehide();
  p.r.pageshow(true);
  assert.deepEqual(p.take(), ['close 1', 'open 2']);
});

test('a return before the last one said hello opens another; the sync is owed once', () => {
  const p = page();
  p.r.start();
  p.r.visibility(true);
  p.r.visibility(false);
  // Suspended again before stream 2 said anything: it may be dead too.
  p.r.visibility(true);
  p.r.visibility(false);
  assert.deepEqual(p.take(), ['open 1', 'close 1', 'open 2', 'close 2', 'open 3']);
  assert.deepEqual(p.live(), [3]);
  p.streams[2].hello('y');
  assert.deepEqual(p.take(), ['hello y', 'sync']);
});

test('becoming visible without having been hidden is nothing', () => {
  const p = page();
  p.r.start();
  p.take();
  p.r.visibility(false);
  p.r.pageshow(false);
  assert.deepEqual(p.take(), []);
  assert.equal(p.r.current(), p.streams[0]);
});

test('settled: only a showing page whose current stream said hello', () => {
  const p = page();
  assert.equal(p.r.settled(), false); // no stream yet
  p.r.start();
  assert.equal(p.r.settled(), false); // before its hello: a timer waits
  p.streams[0].hello('a');
  assert.equal(p.r.settled(), true);
  p.r.visibility(true);
  assert.equal(p.r.settled(), false); // hidden: timers armed before wait
  p.r.visibility(false);
  assert.equal(p.r.settled(), false); // back, the new stream not yet heard
  p.streams[0].hello('late');         // the closed stream's: still not
  assert.equal(p.r.settled(), false);
  p.streams[1].hello('b');
  assert.equal(p.r.settled(), true);
  // A bfcache restore is the same.
  p.r.pagehide();
  p.r.pageshow(true);
  assert.equal(p.r.settled(), false);
  p.streams[2].hello('c');
  assert.equal(p.r.settled(), true);
});

test('a page loaded hidden opens nothing until it is first shown', () => {
  const p = page(true);
  p.r.start();
  assert.deepEqual(p.take(), []);
  assert.equal(p.r.settled(), false);
  p.r.visibility(true); // still hidden: nothing
  assert.deepEqual(p.take(), []);
  p.r.visibility(false); // first shown: that is its start
  assert.deepEqual(p.take(), ['open 1']);
  assert.equal(p.r.settled(), false);
  p.streams[0].hello('a');
  assert.deepEqual(p.take(), ['hello a', 'sync']);
  assert.equal(p.r.settled(), true);
  // A start called again (a layout change) opens no second stream.
  p.r.start();
  assert.deepEqual(p.take(), []);
});

// syncs is a fake of the shared storage, the server and the timers:
// posts waiting on an answer and timers waiting to run, in order.
function syncs(gap) {
  const f = { t: 1e6, stored: 0, posts: [], timers: [] };
  f.ask = R.syncer({
    last: () => f.stored,
    ack: (t) => { f.stored = t; },
    post: () => new Promise((resolve, reject) => f.posts.push({ resolve, reject })),
    later: (fn, ms) => { f.timers.push({ fn, ms }); return f.timers.length; },
    now: () => f.t,
  }, gap);
  return f;
}
const tick = () => new Promise((r) => setImmediate(r));

test('syncer: a sync counts once queued, one at a time, one a gap', async () => {
  const f = syncs(20000);
  assert.equal(f.ask(), true);
  assert.equal(f.ask(), false); // one in flight
  assert.equal(f.stored, 0);    // not yet counted
  f.posts[0].resolve({ queued: true });
  await tick();
  assert.equal(f.stored, 1e6);
  f.t += 5000;
  assert.equal(f.ask(), false); // inside the gap
  f.t += 20000;
  assert.equal(f.ask(), true);
  assert.equal(f.posts.length, 2);
});

test('syncer: one the server held off is owed, and asked again when it says', async () => {
  const f = syncs(20000);
  assert.equal(f.ask(), true);
  f.posts[0].resolve({ queued: false, wait: 2 });
  await tick();
  assert.equal(f.stored, 0); // nothing counted: a return now still asks
  assert.deepEqual(f.timers.map((x) => x.ms), [2000]);
  // A return meanwhile asks (and is held off again): still one owed ask.
  assert.equal(f.ask(), true);
  f.posts[1].resolve({ queued: false, wait: 1 });
  await tick();
  assert.equal(f.timers.length, 1);
  // The owed ask runs, and this time the server queues it.
  f.t += 2000;
  f.timers[0].fn();
  assert.equal(f.posts.length, 3);
  f.posts[2].resolve({ queued: true });
  await tick();
  assert.equal(f.stored, f.t);
});

test('syncer: a page that left before the answer leaves the sync owed', async () => {
  const f = syncs(20000);
  assert.equal(f.ask(), true);
  // The navigation cancels the fetch: it fails, and nothing is counted or scheduled.
  f.posts[0].reject(new Error('aborted'));
  await tick();
  assert.equal(f.stored, 0);
  assert.equal(f.timers.length, 0);
  // The next page (same storage) asks at once.
  assert.equal(f.ask(), true);
  assert.equal(f.posts.length, 2);
  // And a clock that went back doesn't hold one off.
  const g = syncs(20000);
  g.stored = g.t + 1e6;
  assert.equal(g.ask(), true);
});

test('an old icon\'s launch goes on to the shell only when marked and the Home Screen app', () => {
  assert.equal(R.oldIcon(true, true), true);
  for (const [marked, standalone] of [[false, true], [true, false], [true, undefined], [true, 'true'], ['', true], [false, false]]) {
    assert.equal(R.oldIcon(marked, standalone), false, JSON.stringify([marked, standalone]));
  }
});

// The wiring, as the page loads it: resume.js in a vm against a fake
// window. Only a marked load in the Home Screen app goes on, and it
// replaces itself (Back from the shell never lands on / again); a tab or
// an unmarked load goes nowhere.
const vm = require('node:vm');
const fs = require('node:fs');
const SRC = fs.readFileSync(require.resolve('./static/resume.js'), 'utf8');
function load(marked, standalone) {
  const went = [];
  const win = {
    document: { documentElement: { hasAttribute: (n) => n === 'data-launch' && marked } },
    navigator: standalone === undefined ? {} : { standalone },
    location: { replace: (u) => went.push('replace ' + u), assign: (u) => went.push('assign ' + u), set href(u) { went.push('href ' + u); } },
    Pneu: { triage: { SHELL_PATH: '/phone/app/' } },
  };
  vm.runInNewContext(SRC, win);
  return went;
}

test('a marked launch in the Home Screen app replaces itself with the shell; nothing else moves', () => {
  assert.deepEqual(load(true, true), ['replace /phone/app/']);
  for (const [marked, standalone] of [[true, false], [true, undefined], [true, 'true'], [false, true], [false, false]]) {
    assert.deepEqual(load(marked, standalone), [], JSON.stringify([marked, standalone]));
  }
});
