// The phone's pull: touch.js's wiring (pulling), and the online lists' use
// of it (app.js startPull, cut from its own source as phoneback.test.js
// does), with a clock and timers of its own.
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (n) => fs.readFileSync(path.join(__dirname, 'static', n), 'utf8');
const m = [...read('app.js').matchAll(/^  function startPull\(.*\{\n[^]*?^  \}$/gm)];
assert.equal(m.length, 1);
const limits = /^  var PULL_HOLD = \d+, PULL_LONGEST = \d+;$/m.exec(read('app.js'))[0];
const pure = require('./static/touch.js');

// page is a list on its own page: P.empty, the empty mark is shown;
// P.out, a sync is out; P.synced and P.released, what was called.
function page({ empty = false, still = false } = {}) {
  let id = 0;
  const on = {}, docOn = {}, timers = new Map(), attrs = new Map();
  const mark = { style: { strokeDashoffset: '' } }, ink = { style: { strokeDashoffset: '' } };
  const P = { now: 1e6, attrs, mark, ink, empty, out: false, synced: 0, released: 0, dialog: false, tall: 2000,
    vars: { primary: 'list', split: false, maxed: false, sweeping: false, swipes: null } };
  const root = {
    setAttribute: (k, v) => attrs.set(k, v), removeAttribute: (k) => attrs.delete(k),
    toggleAttribute: (k, v) => { if (v) attrs.set(k, ''); else attrs.delete(k); }, get scrollHeight() { return P.tall; },
  };
  const listen = (to) => (t, f) => { (to[t] = to[t] || []).push(f); };
  const document = { hidden: false, documentElement: root, addEventListener: listen(docOn), getElementById: () => null,
    querySelector: (q) => (q === '#nav-mark .mark' ? mark : q === 'dialog[open]' && P.dialog ? {} : null) };
  const window = { scrollY: 0, innerHeight: 800, addEventListener: listen(on), document };
  const clock = {
    Date: { now: () => P.now },
    setTimeout: (f, ms) => { timers.set(++id, { f, at: P.now + ms }); return id; },
    clearTimeout: (t) => timers.delete(t),
  };
  const touch = Object.assign({}, pure, { traced: (e) => e, pulling: vm.runInThisContext('(function (root, Pull, PULL_PX, BOUNCE_MS, Date, setTimeout, clearTimeout) {\n' +
    /^  function pulling\(.*\{\n[^]*?^  \}$/m.exec(read('touch.js'))[0] + '\nreturn pulling; })')(window, pure.Pull, pure.PULL_PX, 1000, clock.Date, clock.setTimeout, clock.clearTimeout) });
  const names = Object.keys(P.vars);
  const pulls = vm.runInThisContext('(function (v, document, window, touch, L, still, syncOut, syncNow, touchReleased, Date, setTimeout, clearTimeout) { with (v) {\n' +
    limits + '\n' + m[0][0] + '\nreturn startPull(); } })')(P.vars, document, window, touch, { root: { querySelector: () => ink }, get items() { return P.empty ? [] : [{}]; } }, () => still,
    () => P.out, () => { P.synced++; P.out = true; pulls.tend(); }, () => { P.released++; }, clock.Date, clock.setTimeout, clock.clearTimeout);
  assert.equal(names.length, 5);
  P.pulls = pulls;
  P.fire = (t, e = {}) => (on[t] || []).forEach((f) => f(e));
  P.hide = () => { document.hidden = true; (docOn.visibilitychange || []).forEach((f) => f()); };
  P.to = (y) => { window.scrollY = y; P.fire('scroll'); };
  P.down = (n = 1) => P.fire('touchstart', { touches: { length: n } });
  P.up = () => P.fire('touchend');
  // pass runs the timers due within ms, in order.
  P.pass = (ms) => {
    const end = P.now + ms;
    for (;;) {
      const next = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!next) break;
      timers.delete(next[0]);
      P.now = Math.max(P.now, next[1].at);
      next[1].f();
    }
    P.now = end;
  };
  P.pull = (y) => { P.down(); P.to(y); P.up(); P.to(0); };
  return P;
}

test('a pull draws the mark by its distance, asks once past it, and holds the list until it is back', () => {
  const P = page();
  P.down();
  P.to(-18);
  assert.equal(P.mark.style.strokeDashoffset, '0.75');
  assert.equal(P.pulls.holds(), true);
  P.to(-71);
  assert.equal(P.synced, 0);
  P.to(-72);
  P.to(-90);
  assert.equal(P.synced, 1);
  assert.equal(P.attrs.get('data-mark'), 'loop');
  assert.ok(P.attrs.has('data-pull'));
  P.up();
  P.to(0);
  assert.equal(P.mark.style.strokeDashoffset, '');
  assert.ok(!P.attrs.has('data-pull'));
  // The answer after 200ms: the mark ends whole at its cycle's end, then
  // fades, and only then may the list be drawn again.
  P.pass(200);
  P.out = false;
  P.pulls.tend();
  P.pass(1299);
  assert.equal(P.attrs.get('data-mark'), 'loop');
  P.pass(1);
  assert.equal(P.attrs.get('data-mark'), 'fade');
  assert.equal(P.pulls.holds(), true);
  const was = P.released;
  P.pass(800);
  assert.ok(!P.attrs.has('data-mark'));
  assert.equal(P.pulls.holds(), false);
  assert.equal(P.released, was + 1);
});

test('a short pull asks for nothing and leaves nothing', () => {
  const P = page();
  P.pull(-60);
  assert.equal(P.synced, 0);
  assert.equal(P.mark.style.strokeDashoffset, '');
  assert.equal(P.pulls.holds(), false);
  assert.equal(P.released > 0, true);
  // A page that never comes back lets go all the same.
  P.pass(500);
  P.down();
  P.to(-60);
  P.up();
  assert.equal(P.pulls.holds(), true);
  P.pass(1000);
  assert.equal(P.pulls.holds(), false);
});

test('nothing pulls from a bounce, with two fingers, below the top, or while something has the page', () => {
  for (const [name, set, n] of [
    ['a bounce', (P) => P.to(0)],
    ['two fingers', () => {}, 2],
    ['below the top', (P) => { P.to(300); P.pass(500); }],
    ['a dialog', (P) => { P.dialog = true; }],
    ['a sync out', (P) => { P.out = true; }],
    ['the split', (P) => { P.vars.split = true; }],
    ['a thread', (P) => { P.vars.primary = 'thread'; }],
    ['a sweep', (P) => { P.vars.sweeping = true; }],
    ['a swiped row', (P) => { P.vars.swipes = { on: () => true }; }],
  ]) {
    const P = page();
    set(P);
    P.down(n);
    P.to(-100);
    assert.equal(P.synced, 0, name);
    assert.equal(P.mark.style.strokeDashoffset, '', name);
    assert.equal(P.pulls.holds(), false, name);
  }
  // A dialog that opens under one ends it.
  const P = page();
  P.down();
  P.to(-40);
  P.dialog = true;
  P.to(-100);
  assert.equal(P.synced, 0);
  assert.equal(P.pulls.holds(), false);
});

test('an empty list\'s own mark is what a pull draws, and what the sync moves', () => {
  const P = page({ empty: true });
  P.down();
  P.to(-36);
  assert.deepEqual([P.ink.style.strokeDashoffset, P.mark.style.strokeDashoffset], ['0.5', '']);
  P.to(-80);
  assert.equal(P.attrs.get('data-mark'), 'big');
  P.up();
  P.to(0);
  P.out = false;
  P.pulls.tend();
  P.pass(1500);
  assert.equal(P.attrs.get('data-mark'), 'done');
  // Mail came: the mark is gone with nothing to fade.
  const Q = page({ empty: true });
  Q.pull(-80);
  Q.empty = false;
  Q.out = false;
  Q.pulls.tend();
  Q.pass(1500);
  assert.ok(!Q.attrs.has('data-mark'));
});

test('a slow sync holds the list for 10 seconds, and its mark stops at a minute', () => {
  const P = page();
  P.pull(-80);
  P.pass(9999);
  assert.equal(P.pulls.holds(), true);
  const was = P.released;
  P.pass(1);
  assert.equal(P.pulls.holds(), false);
  assert.equal(P.released, was + 1);
  assert.equal(P.attrs.get('data-mark'), 'loop');
  P.pass(60000);
  assert.ok(!P.attrs.has('data-mark'));
});

test('Reduce Motion ends the mark with the sync, and a page put away drops it', () => {
  const P = page({ still: true });
  P.pull(-80);
  P.pass(100);
  P.out = false;
  P.pulls.tend();
  assert.equal(P.attrs.get('data-mark'), 'fade');
  const Q = page();
  Q.pull(-80);
  Q.hide();
  assert.ok(!Q.attrs.has('data-mark'));
  assert.equal(Q.pulls.holds(), false);
});

test('the small title shows once the large one has scrolled away, and not on a bounce past the end', () => {
  const P = page();
  for (const [y, tall, want] of [[0, 2000, false], [40, 2000, false], [41, 2000, true], [0, 2000, false], [60, 700, false], [60, 830, false], [60, 841, true]]) {
    P.tall = tall;
    P.to(y);
    assert.equal(P.attrs.has('data-scrolled'), want, `${y} of ${tall}`);
    assert.equal(pure.pastTitle(y, tall, 800), want);
  }
  assert.equal(pure.whole(0, 0), 1500);
  assert.equal(pure.whole(0, 1500), 1500);
  assert.equal(pure.whole(0, 1501), 3000);
});
